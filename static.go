package mie

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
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

// StaticConfig 控制 Router.Static 目录模式的行为。
type StaticConfig struct {
	// Browse 允许列举不含 index.html 的目录内容；默认 false 返回 404。
	Browse bool
	// Fallback 指定目录模式下未命中文件时的回退路径（如 "index.html"），仅对 Accept 含 text/html 的请求生效；默认空返回 404。
	Fallback string
}

// staticFS 包装 fs.FS：目录访问控制由 stat 统一执行（index 为 false 时拒绝一切目录；
// 为 true 时优先放行含可读普通文件 index.html 的目录，browse 为 true 时回落放行目录列表）。
type staticFS struct {
	fs.FS
	browse, index bool
}

// serveFile 打开并发送单个普通文件（单文件模式与 SPA Fallback 共用）。
func (s staticFS) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	if cf, _, err := s.stat(name, false); err != nil {
		writeFSError(w, err)
	} else {
		serveOpenFile(w, r, cf)
	}
}

// cachedFile 复用预检阶段已取得的 FileInfo，避免标准库回落时对同一句柄再次调用 f.Stat()。
type cachedFile struct {
	fs.File
	fi fs.FileInfo
}

func (f cachedFile) Stat() (fs.FileInfo, error) { return f.fi, nil }

type readDir interface {
	ReadDir(int) ([]fs.DirEntry, error)
}

type cachedDirFile struct {
	cachedFile
	readDir
}

// cachedServer 预绑定 http.FileServerFS 与复用槽位并由 sync.Pool 池化：
// 首次 Open 零分配返回已打开句柄与 FileInfo，后续探测（如列目录时的二次 index.html Open）直接返回 ErrNotExist；
// 内置 req/u 槽位零堆分配重写路径为 "/"（列目录免二次拼接 index.html）或 "/_"（普通文件跳过 301）。
var (
	cachedDirURL  = url.URL{Path: "/"}
	cachedFileURL = url.URL{Path: "/_"}
)

type cachedServer struct {
	file    cachedFile
	dirFile cachedDirFile
	req     http.Request
	h       http.Handler
}

var cachedServerPool = sync.Pool{
	New: func() any {
		s := new(cachedServer)
		s.h = http.FileServerFS(s)
		return s
	},
}

func (s *cachedServer) Open(string) (fs.File, error) {
	f := s.file
	if f.File == nil {
		return nil, fs.ErrNotExist
	}
	s.file.File = nil
	if rdf, ok := f.File.(readDir); ok {
		s.dirFile = cachedDirFile{f, rdf}
		return &s.dirFile, nil
	}
	s.dirFile.cachedFile = f
	return &s.dirFile.cachedFile, nil
}

// stat 校验并打开目标路径，始终保留已读取的 FileInfo；direct 为 true 表示返回句柄为可直接发送的普通文件
// （含已切换好的目录入口 index.html），false 表示需交由上层处理 301 重定向或列目录。
func (s staticFS) stat(name string, hasSlash bool) (cf cachedFile, direct bool, err error) {
	if cf.File, err = s.FS.Open(name); err != nil {
		return cachedFile{}, false, mapNotDir(s.FS, name, err)
	}

	if cf.fi, err = cf.File.Stat(); err != nil || cf.fi.IsDir() {
		if err == nil && s.index {
			if !hasSlash && s.browse {
				return
			}

			// 递归用 index: false 校验 index.html 必须是可读普通文件（拒绝同名 index.html/ 目录），
			// 同时透传 403/500 权限与 IO 错误；hasSlash 时直接交付已打开的 idx 避免二次 Open/Stat 与 TOCTOU。
			idxName := "index.html"
			if name != "." {
				idxName = name + "/index.html"
			}

			if idx, _, iErr := (staticFS{FS: s.FS}).stat(idxName, false); iErr == nil {
				if hasSlash {
					_ = cf.Close()
					return idx, true, nil
				}
				_ = idx.Close()
				return
			} else if s.browse && errors.Is(iErr, fs.ErrNotExist) {
				return
			} else {
				err = iErr
			}
		}

		_ = cf.Close()
		// Stat 或 index.html 失败时透传原错（403/500）；单纯命中无 index.html 的目录时归一为 ErrNotExist。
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

	fileFS, name := staticFS{FS: fsys}, cleanFSPath(file)
	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		fileFS.serveFile(c.W, c.R, name)
		return
	})
}

// staticDir 注册目录模式静态路由：4 种模式（默认、Browse、SPA、Browse+SPA）统一经单次 Open/Stat 预检，
// 普通文件与目录入口 index.html 直走 ServeContent，301 直接写出 Location，列目录与非 Seek 复用池化 cachedServer。
func (r *Router) staticDir(pattern string, fsys fs.FS, sc StaticConfig) *Router {
	// 目录模式需以 "/" 结尾才能在 ServeMux 中匹配整棵子树；前缀含通配符无法按字面剥离。
	if !strings.HasSuffix(pattern, "/") {
		pattern += "/"
	}

	p := r.join(pattern)
	if strings.ContainsAny(p, "{}") {
		panic("mie: Static directory pattern must not contain wildcards: " + p)
	}

	// 不用 http.StripPrefix：它要求 RawPath 也字面匹配前缀，会把 /v1%2E0/ 这类等价编码误判 404。
	// ServeMux 注册时逐段解码模式字面段（单段非法转义仅保留该段原文），裁剪 Path 用解码后的 prefix；
	// RawPath 仍按原始 p 计段数，避免 /a%2Fb/ 多切一段。根挂载 prefix 为空，跳过裁剪。
	prefix, slashes := "", 0
	if p != "/" {
		segs := strings.Split(p, "/")
		for i, seg := range segs {
			if u, err := url.PathUnescape(seg); err == nil {
				segs[i] = u
			}
		}
		prefix, slashes = strings.Join(segs[:len(segs)-1], "/"), len(segs)-1
	}

	sfs, fallback := staticFS{FS: fsys, browse: sc.Browse, index: true}, cleanFSPath(sc.Fallback)
	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		rel, raw := trimPath(c.R.URL, prefix, slashes)
		openErr := fs.ErrNotExist

		// RawPath 含编码斜杠或解码后出现 ./.. 时跳过文件系统查找，直接视作不存在：
		// 既封死双视图绕过读取受保护文件（零存在性侧信道），又保留 SPA 客户端路由回退能力。
		if !hasUnsafeRawPath(rel, raw) {
			if sc.Browse && sc.Fallback == "" && strings.HasSuffix(rel, "/index.html") {
				localRedirect(c.W, c.R, "./")
				return
			}

			name, hasSlash := cleanFSPath(rel), strings.HasSuffix(rel, "/")
			cf, direct, sErr := sfs.stat(name, hasSlash)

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

		// 无论回退 200 HTML 还是返回 404，结果均取决于 Accept，必须一律带 Vary: Accept 防代理串缓存；
		// 仅匹配显式 text/html（不匹配 */*，同 negotiate 忽略 q 权重），防止缺失 .js/.css 或 API 路径误返回 200 HTML。
		c.W.Header().Add(HeaderVary, HeaderAccept)
		for _, hdr := range c.R.Header[HeaderAccept] {
			for media, rest := "", hdr; rest != ""; {
				if media, rest = nextAccept(rest); media == "text/html" {
					(staticFS{FS: fsys}).serveFile(c.W, c.R, fallback)
					return
				}
			}
		}

		writeFSError(c.W, fs.ErrNotExist)
		return
	})
}

// serveOpenFile 发送已打开的普通文件：实现 io.ReadSeeker 时直走 http.ServeContent（零逃逸、免 URL 拷贝），
// 否则通过池化的 cachedServer 复用已打开句柄与 FileInfo（零额外堆分配）。
func serveOpenFile(w http.ResponseWriter, r *http.Request, cf cachedFile) {
	if rs, ok := cf.File.(io.ReadSeeker); ok {
		defer cf.Close()
		http.ServeContent(w, r, cf.fi.Name(), cf.fi.ModTime(), rs)
		return
	}
	serveCached(w, r, cf, &cachedFileURL)
}

// serveCached 借助池化的 http.FileServerFS 处理非 ReadSeeker 普通文件与 Browse 目录列表，
// 消除每次请求的 cachedFS / fileHandler / ioFS / URL / 接口装箱分配，并在返回后清空槽位防止内存滞留。
func serveCached(w http.ResponseWriter, r *http.Request, cf cachedFile, u *url.URL) {
	s := cachedServerPool.Get().(*cachedServer)
	s.file, s.req = cf, *r
	s.req.URL = u
	s.h.ServeHTTP(w, &s.req)
	s.file = cachedFile{}
	s.dirFile = cachedDirFile{}
	s.req = http.Request{}
	cachedServerPool.Put(s)
}

// localRedirect 写出相对路径 301 重定向并保留原始查询参数（对齐 net/http.localRedirect；
// 调用前提：已通过 hasUnsafeRawPath 过滤 %2f/%2F）。
func localRedirect(w http.ResponseWriter, r *http.Request, target string) {
	if q := r.URL.RawQuery; q != "" {
		target += "?" + q
	}
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusMovedPermanently)
}

// mapNotDir 在底层 Open 返回非 ErrNotExist/ErrPermission 错误时，将非法本地路径
// （filepath.Localize、fs.ErrInvalid、ENAMETOOLONG 及 Windows ERROR_INVALID_NAME=123 / ERROR_FILENAME_EXCED_RANGE=206）
// 及含普通文件前缀的路径（如 Linux ENOTDIR）归一为 fs.ErrNotExist；真实 IO 错误原样透传。
// 不变量：name 已由 cleanFSPath 规范化（无首尾 "/" 与 ".."），故可按 "/" 下标零分配切片；任一前缀 Stat 报错立即透传原错，避免深路径 Stat 放大。
func mapNotDir(fsys fs.FS, name string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return err
	}

	if _, lErr := filepath.Localize(name); lErr != nil || // 非法本地路径（如 NUL 字节、Windows 保留设备名 CON/NUL）
		errors.Is(err, fs.ErrInvalid) || // 自定义或标准 fs.FS 返回的非法路径名
		errors.Is(err, syscall.ENOTDIR) || // 路径中间段为普通文件（短路避免后续逐段 Stat）
		errors.Is(err, syscall.ENAMETOOLONG) || // 文件名或路径超出文件系统长度上限
		// 123: ERROR_INVALID_NAME（Windows 非法字符如 * ? : < > | 或控制字符）
		// 206: ERROR_FILENAME_EXCED_RANGE（Windows 路径超出 MAX_PATH 上限）
		(runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(123)) || errors.Is(err, syscall.Errno(206)))) {
		return fs.ErrNotExist
	}

	// 兜底不返回 syscall.ENOTDIR 的自定义 fs.FS，逐段检查前缀是否为普通文件。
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

// writeFSError 清理预置缓存与编码头（对齐 net/http.serveError）后，按标准 HTTP 状态码写出文件系统错误（404 / 403 / 500）。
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
		// 按前缀里 "/" 的个数逐段裁 RawPath（如 "/v1%2E0/app.js" 切 2 次得 "app.js"），
		// 保留后缀里的 %2F 供安全校验检测，并补回前导 "/" 与 rel 对齐。
		for range slashes {
			_, raw, _ = strings.Cut(raw, "/")
		}
		raw = "/" + raw
	}
	return
}

// hasUnsafeRawPath 拦截 RawPath 非常规转义造成的 ServeMux 与文件系统双视图分歧：
// 正常请求 RawPath 为空或与 Path 相等直接返回 false；否则拒绝解码前后 "/" 数量不等或还原出 ./.. 及空段的路径。
func hasUnsafeRawPath(p, rawPath string) bool {
	if rawPath == "" || rawPath == p {
		return false
	}
	rel := strings.TrimSuffix(strings.TrimPrefix(p, "/"), "/")
	// fs.ValidPath(".") 为 true，必须单独拦 rel == "."（如 /%2E、/%2e/）。
	return strings.Count(p, "/") != strings.Count(rawPath, "/") || rel == "." || !fs.ValidPath(rel)
}

// cleanFSPath 将路径规范化为适用于 fs.FS 的相对路径，根路径归一为 "."。
func cleanFSPath(p string) string {
	// 先补前导 "/" 再 path.Clean，把相对路径里的 ".." 钳制在根目录内（如 "../index.html" -> "/index.html"）。
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return cmp.Or(strings.TrimPrefix(path.Clean(p), "/"), ".")
}
