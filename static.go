package mie

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/baagod/mie/internal/xslices"
)

type readDir interface {
	ReadDir(int) ([]fs.DirEntry, error)
}

// StaticConfig 控制 Router.Static 目录模式的行为。
type StaticConfig struct {
	// Browse 允许列举不含 index.html 的目录内容；默认 false 返回 404。
	Browse bool
	// Fallback 指定目录模式下未命中文件时的回退路径（如 "index.html"），仅对 Accept 含 text/html 的请求生效；默认空返回 404。
	Fallback string
}

// cachedFile 复用预检阶段已取得的 FileInfo，避免标准库回落时二次 Stat；
// prefix 暂存非 ReadSeeker 文件 MIME 嗅探已预读的开头字节，供后续 Read 无缝续读。
type cachedFile struct {
	fs.File
	fi     fs.FileInfo
	prefix []byte
}

func (f *cachedFile) Stat() (fs.FileInfo, error) { return f.fi, nil }

func (f *cachedFile) Read(p []byte) (int, error) {
	if len(f.prefix) > 0 {
		n := copy(p, f.prefix)
		f.prefix = f.prefix[n:]
		return n, nil
	}
	return f.File.Read(p)
}

type cachedDirFile struct {
	cachedFile
	readDir
}

type cachedServer struct {
	http.ResponseWriter
	dirFile cachedDirFile
	req     http.Request
	h       http.Handler
	sniff   [512]byte
	opened  bool
}

func (s *cachedServer) WriteHeader(code int) {
	h := s.Header()
	delete(h, HeaderAcceptRanges)
	if code == http.StatusPreconditionFailed && s.dirFile.prefix != nil {
		delete(h, HeaderContentType)
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *cachedServer) ReadFrom(r io.Reader) (int64, error) { return io.Copy(s.ResponseWriter, r) }

func (s *cachedServer) Open(string) (fs.File, error) {
	if s.opened {
		return nil, fs.ErrNotExist
	}

	s.opened = true
	if rdf, ok := s.dirFile.File.(readDir); ok {
		s.dirFile.readDir = rdf
		return &s.dirFile, nil
	}

	return &s.dirFile.cachedFile, nil
}

// cachedServer 预绑定 http.FileServerFS 与复用槽位，由 sync.Pool 池化供 serveCached 复用；
// 首次 Open 返回已打开句柄，后续探测直接返回 ErrNotExist，配合只读 URL 零分配切到 "/"（列目录）或 "/_"（普通文件）。
var (
	cachedDirURL  = url.URL{Path: "/"}
	cachedFileURL = url.URL{Path: "/_"}
)

var cachedServerPool = sync.Pool{
	New: func() any {
		s := new(cachedServer)
		s.h = http.FileServerFS(s)
		return s
	},
}

// statFS 打开并预检路径；direct 为 true 表示可直接发送普通文件（含已切换的 index.html），false 交上层 301 或列目录。
func statFS(fsys fs.FS, name string, hasSlash, browse, index bool) (cf cachedFile, direct bool, err error) {
	if cf.File, err = fsys.Open(name); err != nil {
		return cachedFile{}, false, mapNotDir(fsys, name, err)
	}

	if cf.fi, err = cf.File.Stat(); err != nil || cf.fi.IsDir() {
		if err == nil && index {
			if !hasSlash && browse {
				return
			}

			// index=false 递归校验 index.html 必为可读普通文件并透传 403/500；hasSlash 直接交付 idx 消除二次 Open 与 TOCTOU。
			idxName := "index.html"
			if name != "." {
				idxName = name + "/index.html"
			}

			if idx, _, iErr := statFS(fsys, idxName, false, false, false); iErr == nil {
				if hasSlash {
					_ = cf.Close()
					return idx, true, nil
				}
				_ = idx.Close()
				return
			} else if browse && errors.Is(iErr, fs.ErrNotExist) {
				return
			} else {
				err = iErr
			}
		}

		_ = cf.Close()
		// 透传 403/500 原错；无 index.html 的目录归一为 ErrNotExist。
		return cachedFile{}, false, cmp.Or(err, fs.ErrNotExist)
	}

	return cf, !hasSlash, nil
}

// Static 挂静态目录（file 为 ""）或单个文件（file 非空）。
// 目录模式默认禁止列出无 index.html 的目录，可通过可选的 StaticConfig 开启 Browse 或配置 SPA Fallback；
// 仅传公开资源目录（如 embed.FS 或 os.Root.FS，避免用会跟随越界符号链接的 os.DirFS），勿传工作区根目录，
// 也勿在目录内存放敏感文件并依赖同级路由或中间件鉴权（大小写不敏感文件系统如 Windows/macOS 可改变大小写绕过）。
func (r *Router) Static(pattern string, fsys fs.FS, file string, cfg ...StaticConfig) *Router {
	if fsys == nil || len(cfg) > 1 {
		panic("mie: Static requires a non-nil fs.FS and at most one StaticConfig")
	}

	sc := xslices.First(cfg)
	if file == "" {
		return r.staticDir(pattern, fsys, sc)
	}

	if sc != (StaticConfig{}) {
		panic("mie: StaticConfig is only supported in directory mode")
	}

	name := cleanFSPath(file)
	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		serveFile(c.W, c.R, fsys, name)
		return
	})
}

// staticDir 注册目录模式静态路由（默认、Browse、SPA、Browse+SPA）。
func (r *Router) staticDir(pattern string, fsys fs.FS, sc StaticConfig) *Router {
	// 目录模式需以 "/" 结尾以匹配子树；前缀含通配符无法字面剥离。
	if !strings.HasSuffix(pattern, "/") {
		pattern += "/"
	}

	p := r.join(pattern)
	if strings.ContainsAny(p, "{}") {
		panic("mie: Static directory pattern must not contain wildcards: " + p)
	}

	// 不用 http.StripPrefix（要求 RawPath 字面匹配会误杀 /v1%2E0/）：Path 按逐段解码后的 prefix 裁剪，
	// RawPath 按原始段数 slashes 裁剪以防 /a%2Fb/ 多切；根挂载跳过裁剪。
	prefix, slashes := "", 0
	if p != "/" {
		segs := strings.Split(p[:len(p)-1], "/")
		for i, seg := range segs {
			if u, err := url.PathUnescape(seg); err == nil {
				segs[i] = u
			}
		}
		prefix, slashes = strings.Join(segs, "/"), len(segs)
	}

	fallback := cleanFSPath(sc.Fallback)
	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		rel, raw := trimPath(c.R.URL, prefix, slashes)
		openErr := fs.ErrNotExist

		// 拦截 RawPath 编码斜杠或 ./.. 双视图绕过，视作不存在（封死存在性侧信道并保留 SPA 回退）。
		if !hasUnsafeRawPath(rel, raw) {
			if sc.Browse && sc.Fallback == "" && strings.HasSuffix(rel, "/index.html") {
				localRedirect(c.W, c.R, "./")
				return
			}

			name, hasSlash := cleanFSPath(rel), strings.HasSuffix(rel, "/")
			cf, direct, sErr := statFS(fsys, name, hasSlash, sc.Browse, true)

			if openErr = sErr; sErr == nil {
				switch {
				case direct && strings.HasSuffix(rel, "/index.html"):
					_ = cf.Close()
					localRedirect(c.W, c.R, "./")
				case direct:
					serveOpenFile(c.W, c.R, cf)
				case !cf.fi.IsDir():
					_ = cf.Close()
					if base := path.Base(rel); base == "/" {
						writeFSError(c.W, fs.ErrInvalid)
					} else {
						localRedirect(c.W, c.R, "../"+base)
					}
				case !hasSlash:
					_ = cf.Close()
					localRedirect(c.W, c.R, path.Base(rel)+"/")
				default:
					serveCached(c.W, c.R, cf, &cachedDirURL)
				}
				return
			}
		}

		if sc.Fallback == "" || !errors.Is(openErr, fs.ErrNotExist) {
			writeFSError(c.W, openErr)
			return
		}

		// 结果取决于 Accept，无论回退 200 HTML 或 404 均须带 Vary: Accept 防代理串缓存；
		// 仅匹配显式 text/html（不匹配 */*，同 negotiate 忽略 q 权重），防止缺失静态资源或 API 误返 HTML。
		c.W.Header().Add(HeaderVary, HeaderAccept)
		for _, hdr := range c.R.Header[HeaderAccept] {
			for media, rest := "", hdr; rest != ""; {
				if media, rest = nextAccept(rest); media == "text/html" {
					serveFile(c.W, c.R, fsys, fallback)
					return
				}
			}
		}

		writeFSError(c.W, fs.ErrNotExist)
		return
	})
}

// serveFile 打开并发送单个普通文件（单文件模式与 SPA Fallback 共用）。
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	if cf, _, err := statFS(fsys, name, false, false, false); err != nil {
		writeFSError(w, err)
	} else {
		serveOpenFile(w, r, cf)
	}
}

// serveOpenFile 优先直走 http.ServeContent（io.ReadSeeker），否则回落池化 serveCached。
func serveOpenFile(w http.ResponseWriter, r *http.Request, cf cachedFile) {
	if rs, ok := cf.File.(io.ReadSeeker); ok {
		defer cf.Close()
		http.ServeContent(w, r, cf.fi.Name(), cf.fi.ModTime(), rs)
		return
	}
	serveCached(w, r, cf, &cachedFileURL)
}

// serveCached 复用池化 cachedServer 处理非 ReadSeeker 文件与目录列表，返回前清空槽位防内存滞留。
// 非 ReadSeeker 文件不支持随机定位，剥离 Range 并清除响应 Accept-Ranges，避免 416、截断 206 或误导客户端续传。
func serveCached(w http.ResponseWriter, r *http.Request, cf cachedFile, u *url.URL) {
	s := cachedServerPool.Get().(*cachedServer)
	s.dirFile.cachedFile, s.opened, s.req = cf, false, *r

	if s.req.URL = u; u == &cachedFileURL {
		if _, haveType := w.Header()[HeaderContentType]; !haveType && mime.TypeByExtension(filepath.Ext(cf.fi.Name())) == "" {
			n, err := io.ReadFull(cf.File, s.sniff[:])
			//goland:noinspection GoDirectComparisonOfErrors
			if err != nil && err != io.EOF && (err != io.ErrUnexpectedEOF || n == 0) {
				_ = cf.Close()
				writeFSError(w, err)
				return
			}
			w.Header().Set(HeaderContentType, http.DetectContentType(s.sniff[:n]))
			s.dirFile.prefix = s.sniff[:n]
		}

		if len(r.Header[HeaderRange]) > 0 {
			s.req.Header = r.Header.Clone()
			delete(s.req.Header, HeaderRange)
		}

		s.ResponseWriter, w = w, s
	}

	s.h.ServeHTTP(w, &s.req)
	s.ResponseWriter, s.dirFile, s.req = nil, cachedDirFile{}, http.Request{}
	cachedServerPool.Put(s)
}

// localRedirect 写出相对 301（经 url.URL.String 编码特殊字符与首段冒号）并保留 RawQuery（调用前已过滤 %2f/%2F）。
func localRedirect(w http.ResponseWriter, r *http.Request, target string) {
	w.Header().Set(HeaderLocation, (&url.URL{Path: target, RawQuery: r.URL.RawQuery}).String())
	w.WriteHeader(http.StatusMovedPermanently)
}

// mapNotDir 将非法本地路径及普通文件中间段错误归一为 fs.ErrNotExist，真实 IO 错误原样透传。
// 不变量：name 已经 cleanFSPath 规范化；任一前缀 Stat 报错立即透传原错，防深路径放大。
func mapNotDir(fsys fs.FS, name string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return err
	}

	if _, lErr := filepath.Localize(name); lErr != nil ||
		errors.Is(err, fs.ErrInvalid) ||
		errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ENAMETOOLONG) ||
		// 123: ERROR_INVALID_NAME, 206: ERROR_FILENAME_EXCED_RANGE
		(runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(123)) || errors.Is(err, syscall.Errno(206)))) {
		return fs.ErrNotExist
	}

	// 兜底不返回 ENOTDIR 的自定义 fs.FS。
	for i := range len(name) {
		if name[i] == '/' {
			if fi, sErr := fs.Stat(fsys, name[:i]); sErr != nil {
				return err
			} else if !fi.IsDir() {
				return fs.ErrNotExist
			}
		}
	}

	return err
}

// writeFSError 清理预置缓存与编码头（对齐 net/http.serveError）后写出 404 / 403 / 500。
func writeFSError(w http.ResponseWriter, err error) {
	h := w.Header()
	delete(h, HeaderCacheControl)
	delete(h, HeaderContentEncoding)
	delete(h, HeaderETag)
	delete(h, HeaderLastModified)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(w, "404 page not found", http.StatusNotFound)
	case errors.Is(err, fs.ErrPermission):
		http.Error(w, "403 Forbidden", http.StatusForbidden)
	default:
		http.Error(w, "500 Internal Server Error", http.StatusInternalServerError)
	}
}

// trimPath 剥离路由前缀并返回裁剪后的 Path 与 RawPath（不拷贝 Request/URL）。
func trimPath(u *url.URL, prefix string, slashes int) (rel, raw string) {
	if rel, raw = u.Path, u.RawPath; prefix == "" {
		return
	}
	if rel = strings.TrimPrefix(rel, prefix); raw != "" {
		// prefix 非空时 slashes >= 2 恒成立；少切最后一段直接原地切片复用 "/"，零堆分配保留后缀 %2F 供校验。
		for range slashes - 1 {
			_, raw, _ = strings.Cut(raw, "/")
		}
		if i := strings.IndexByte(raw, '/'); i >= 0 {
			return rel, raw[i:]
		}
		raw = "/"
	}
	return
}

// hasUnsafeRawPath 拦截 RawPath 非常规转义造成的 ServeMux 与文件系统双视图分歧。
func hasUnsafeRawPath(p, rawPath string) bool {
	if rawPath == "" || rawPath == p {
		return false
	}
	rel := strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/")
	// fs.ValidPath(".") 为 true，必须单独拦 rel == "."（如 /%2E、/%2e/）。
	return strings.Count(p, "/") != strings.Count(rawPath, "/") || rel == "." || !fs.ValidPath(rel)
}

// cleanFSPath 补前导 "/" 并 path.Clean 将 ".." 钳制在根内，根路径归一为 "."。
func cleanFSPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return cmp.Or(strings.TrimPrefix(path.Clean(p), "/"), ".")
}
