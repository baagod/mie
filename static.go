package mie

import (
	"bytes"
	"cmp"
	"errors"
	"html"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/baagod/mie/internal/xslices"
)

// StaticConfig 控制 Router.Static 目录模式的行为。
type StaticConfig struct {
	// Browse 允许列举不含 index.html 的目录内容（GET 全量加载并排序，仅适用于公开且规模受控的目录）；默认 false 返回 404。
	Browse bool
	// Fallback 指定目录模式下未命中文件时的回退路径（如 "index.html"），仅对 Accept 含 text/html 的请求生效；默认空返回 404。
	Fallback string
}

// noSeekFile 为非 io.ReadSeeker 的 fs.File 适配 http.ServeContent 入口的 sizeFunc：
// 仅在尚未 Read 时响应 (0, SeekEnd) 与 (0, SeekStart)，开始 Read 后任何 Seek 一律报错，防止静默假倒带。
type noSeekFile struct {
	fs.File
	size int64
	read bool
}

func (f *noSeekFile) Read(p []byte) (int, error) {
	f.read = true
	return f.File.Read(p)
}

func (f *noSeekFile) Seek(offset int64, whence int) (int64, error) {
	if !f.read && offset == 0 {
		switch whence {
		case io.SeekEnd:
			return f.size, nil
		case io.SeekStart:
			return 0, nil
		}
	}
	return 0, fs.ErrInvalid
}

type serveWriter struct {
	http.ResponseWriter
	nsf   noSeekFile
	err   error
	ioErr error
}

// 拦截标准库 5xx 改由 fsFinish 统一走 ErrorHandler；4xx（412/416）先清 14 个预置头再按需还原 416 头。
func (s *serveWriter) WriteHeader(code int) {
	if code >= http.StatusInternalServerError {
		s.err = errors.New(http.StatusText(code))
		return
	}

	if wh := s.Header(); code >= http.StatusBadRequest {
		cr := canonHeader(wh, HeaderContentRange)
		if clearStaleHeaders(wh); code == http.StatusRequestedRangeNotSatisfiable {
			if wh[HeaderContentType] = []string{MIMEText}; cr != "" {
				wh[HeaderContentRange] = []string{cr}
			}
		}
	} else if s.nsf.File != nil {
		// 仅非 ReadSeeker 路径（s.nsf.File!=nil）删掉 ServeContent 刚写入的 Accept-Ranges，ReadSeeker 原样保留。
		delete(wh, HeaderAcceptRanges)
	}

	s.ResponseWriter.WriteHeader(code)
}

func (s *serveWriter) Write(p []byte) (n int, err error) {
	if s.err != nil {
		if msg := strings.TrimSpace(string(p)); msg != "" {
			s.err = errors.New(msg)
		}
		return len(p), nil
	}
	n, err = s.ResponseWriter.Write(p)
	s.ioErr = cmp.Or(s.ioErr, err)
	return
}

// 透传 io.ReaderFrom 保住底层 sendfile 零拷贝，并捕获 ServeContent 忽略的读写错误与提前 EOF。
func (s *serveWriter) ReadFrom(r io.Reader) (n int64, err error) {
	var want int64
	if lr, ok := r.(*io.LimitedReader); ok {
		want = lr.N
	}

	if n, err = io.Copy(s.ResponseWriter, r); err == nil && n < want {
		s.ioErr = cmp.Or(s.ioErr, io.ErrUnexpectedEOF)
	} else {
		s.ioErr = cmp.Or(s.ioErr, err)
	}

	return
}

var sfWriterPool = sync.Pool{New: func() any { return new(serveWriter) }}

// Static 挂静态目录（file 为 ""）或单个文件（file 非空）。
// 目录模式默认禁止列出无 index.html 的目录，可通过可选的 StaticConfig 开启 Browse 或配置 SPA Fallback；
// 仅传公开资源目录（如 embed.FS 或 os.Root.FS，避免用会跟随越界符号链接的 os.DirFS；os.Root.FS 仅防越界逃逸，不提供目录内鉴权隔离），
// 勿传工作区根目录，也勿在目录内存放敏感文件并依赖同级路由或中间件鉴权
// （大小写不敏感、Windows 8.3 短文件名、macOS Unicode 归一化等文件系统别名均可绕过路径匹配）。
func (r *Router) Static(pattern string, fsys fs.FS, file string, cfg ...StaticConfig) *Router {
	if fsys == nil || len(cfg) > 1 {
		panic("mie: Static requires a non-nil fs.FS and at most one StaticConfig")
	}

	sc := xslices.First(cfg)
	if file != "" {
		if sc != (StaticConfig{}) {
			panic("mie: StaticConfig is only supported in directory mode")
		}
		file = cleanFSPath(file)
		return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
			return fsFinish(c.W, serveFile(c.W, c.R, fsys, file))
		})
	}

	// 目录模式需以 "/" 结尾以匹配子树；前缀含通配符无法字面剥离。
	if !strings.HasSuffix(pattern, "/") {
		pattern += "/"
	}

	p := r.join(pattern)
	if strings.IndexByte(p, '{') >= 0 || strings.IndexByte(p, '}') >= 0 {
		panic("mie: Static directory pattern must not contain wildcards: " + p)
	}

	// 不用 http.StripPrefix（要求 RawPath 字面匹配会误杀 /v1%2E0/）：Path 按逐段解码后的 prefix 裁剪，
	// RawPath 校验按原始前缀斜杠数 cuts 扣减以防 /a%2Fb/ 误判；根挂载 p="/" 时自然得 prefix=""、cuts=0。
	segs := strings.Split(p[:len(p)-1], "/")
	for i, seg := range segs {
		if u, err := url.PathUnescape(seg); err == nil {
			segs[i] = u
		}
	}

	prefix, cuts := strings.Join(segs, "/"), len(segs)-1
	if sc.Fallback != "" {
		sc.Fallback = cleanFSPath(sc.Fallback)
	}

	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		rel, raw := strings.TrimPrefix(c.R.URL.Path, prefix), c.R.URL.RawPath
		hasSlash, safe := strings.HasSuffix(rel, "/"), raw == ""

		// 拦截 RawPath 编码斜杠或 ./.. 双视图绕过，视作不存在（封死存在性侧信道并保留 SPA 回退）；
		// fs.ValidPath(".") 为 true，须单独拦 "."（如 /%2E、/%2e/）；rel == "/" 时去斜杠后为空但合法。
		if !safe && strings.Count(rel, "/") == strings.Count(raw, "/")-cuts {
			s := strings.TrimSuffix(strings.TrimPrefix(rel, "/"), "/")
			safe = rel == "/" || (s != "." && fs.ValidPath(s))
		}

		f, fi, direct := fs.File(nil), fs.FileInfo(nil), false
		if err = fs.ErrNotExist; safe {
			// 拒绝尾随点/空格路径段（Windows 与 FAT 卷打开时会静默剥离，可能绕过同级鉴权中间件）。
			name := cleanFSPath(rel)
			if name == "." || (name[len(name)-1] != '.' && name[len(name)-1] != ' ' &&
				!strings.Contains(name, "./") && !strings.Contains(name, " /")) {
				f, fi, direct, err = statFS(fsys, name, hasSlash, sc.Browse, true)
			}
		}

		if err != nil {
			if sc.Fallback != "" && errors.Is(err, fs.ErrNotExist) {
				// 200/404 均由框架自动补 Vary: Accept 防串缓存（外部无需重复写，RFC 9110 允许重复）；
				// 仅匹配显式 text/html（忽略 */* 与 q 权重），防缺失资源或 API 误返 HTML。
				addCanonHeader(c.W.Header(), HeaderVary, HeaderAccept)
				for _, rest := range c.R.Header[HeaderAccept] {
					for media := ""; rest != ""; {
						if media, rest = nextAccept(rest); media == "text/html" {
							return fsFinish(c.W, serveFile(c.W, c.R, fsys, sc.Fallback))
						}
					}
				}
			}
			return fsFinish(c.W, err)
		}

		switch {
		case direct && strings.HasSuffix(rel, "/index.html"):
			_ = f.Close()
			localRedirect(c.W, c.R, "./")
		case direct:
			err = serveOpenFile(c.W, c.R, f, fi)
		case !fi.IsDir():
			// 普通文件带尾斜杠重定向去斜杠；base == "/" 防御异常根句柄拼出 "..//"。
			_ = f.Close()
			if base := path.Base(rel); base == "/" {
				err = fs.ErrInvalid
			} else {
				localRedirect(c.W, c.R, "../"+base)
			}
		case !hasSlash:
			_ = f.Close()
			localRedirect(c.W, c.R, path.Base(rel)+"/")
		default:
			err = serveDir(c.W, c.R, f, fi)
		}

		return fsFinish(c.W, err)
	})
}

// statFS 打开并预检路径；direct 为 true 表示可直接发送普通文件（含已切换的 index.html），false 交上层 301 或列目录。
func statFS(fsys fs.FS, name string, hasSlash, browse, index bool) (f fs.File, fi fs.FileInfo, direct bool, err error) {
	if f, err = fsys.Open(name); err != nil {
		// 非法本地路径、普通文件中间段及 os.Root 越界链接归一为 fs.ErrNotExist，真实 IO 错误原样透传。
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			return
		}

		_, lErr := filepath.Localize(name)
		pe, isPathErr := errors.AsType[*fs.PathError](err)
		if lErr != nil ||
			errors.Is(err, fs.ErrInvalid) ||
			errors.Is(err, syscall.ENOTDIR) ||
			errors.Is(err, syscall.ENAMETOOLONG) ||
			// Go 标准库未导出 os.Root 的 errPathEscapes，越界 symlink/junction 返回的 *fs.PathError 在此窄匹配归一。
			(isPathErr && pe.Err != nil && pe.Err.Error() == "path escapes from parent") ||
			// 123: ERROR_INVALID_NAME, 206: ERROR_FILENAME_EXCED_RANGE
			(runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(123)) || errors.Is(err, syscall.Errno(206)))) {
			return nil, nil, false, fs.ErrNotExist
		}

		return
	}

	if fi, err = f.Stat(); err != nil || fi.IsDir() {
		if err == nil && index {
			// 开启 Browse 时无尾斜杠目录必 301 补斜杠，跳过 index.html 探测；关闭 Browse 时须先确认存在 index.html 才 301，防目录存在性泄漏。
			if !hasSlash && browse {
				return
			}

			// index=false 递归校验 index.html 必为可读普通文件并透传 403/500；hasSlash 直接交付 idx 消除二次 Open 与 TOCTOU。
			idxName := "index.html"
			if name != "." {
				idxName = name + "/index.html"
			}

			idxF, idxFI, _, idxErr := statFS(fsys, idxName, false, false, false)
			switch {
			case idxErr == nil:
				if hasSlash {
					_ = f.Close()
					return idxF, idxFI, true, nil
				}
				_ = idxF.Close()
				return
			case browse && errors.Is(idxErr, fs.ErrNotExist):
				return
			default:
				err = idxErr
			}
		}

		_ = f.Close()
		// 透传 403/500 原错；无 index.html 的目录归一为 ErrNotExist。
		return nil, nil, false, cmp.Or(err, fs.ErrNotExist)
	}

	return f, fi, !hasSlash, nil
}

// serveFile 打开并发送单个普通文件（单文件模式与 SPA Fallback 共用）。
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) error {
	f, fi, _, err := statFS(fsys, name, false, false, false)
	if err != nil {
		return err
	}
	return serveOpenFile(w, r, f, fi)
}

// serveOpenFile 统一通过 http.ServeContent 发送已打开文件：
// 支持 io.ReadSeeker 时直走零拷贝与 Range；否则经由内嵌 noSeekFile 顺序写出并剥离 Range。
func serveOpenFile(w http.ResponseWriter, r *http.Request, f fs.File, fi fs.FileInfo) (err error) {
	defer f.Close()

	// 进入 ServeContent 前清掉中间件预置的 Content-Range，防非法 Range 触发 416 时残留旧值。
	wh := w.Header()
	delete(wh, HeaderContentRange)

	s := sfWriterPool.Get().(*serveWriter)
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		// 非 ReadSeeker 不支持倒带嗅探，未知扩展名且未预设 Content-Type 时回退二进制流（尊重显式 nil 抑制）。
		_, hasCT := wh[HeaderContentType]
		if !hasCT && mime.TypeByExtension(filepath.Ext(fi.Name())) == "" {
			wh[HeaderContentType] = []string{MIMEOctetStream}
		}
		if len(r.Header[HeaderRange]) > 0 {
			// 仅在存在 Range 头时浅拷 Request 并克隆 Header，避免污染调用方原始 c.R.Header。
			rc := *r
			rc.Header = r.Header.Clone()
			delete(rc.Header, HeaderRange)
			r = &rc
		}
		s.nsf = noSeekFile{File: f, size: fi.Size()}
		rs = &s.nsf
	}

	s.ResponseWriter = w
	http.ServeContent(s, r, fi.Name(), fi.ModTime(), rs)
	err = cmp.Or(s.ioErr, s.err) // 优先保留底层原始读写错，避免被标准库泛化文案覆盖
	*s = serveWriter{}
	sfWriterPool.Put(s)
	return
}

// serveDir 写出 Browse 目录列表（对齐 FileServer 仅判 If-Modified-Since、不解析 If-None-Match），错误统一交回 fsFinish。
func serveDir(w http.ResponseWriter, r *http.Request, f fs.File, fi fs.FileInfo) error {
	defer f.Close()

	d, ok := f.(fs.ReadDirFile)
	if !ok {
		return fs.ErrInvalid
	}

	wh := w.Header()
	delete(wh, HeaderAcceptRanges)
	delete(wh, HeaderContentRange)
	delete(wh, HeaderContentLength)

	mod := fi.ModTime()
	validMod := !mod.IsZero() && !mod.Equal(time.Unix(0, 0))
	if validMod {
		wh[HeaderLastModified] = []string{mod.UTC().Format(http.TimeFormat)}
	}

	ims := canonHeader(r.Header, HeaderIfModifiedSince)
	if validMod && ims != "" && canonHeader(r.Header, HeaderIfNoneMatch) == "" {
		if t, err := http.ParseTime(ims); err == nil && !mod.Truncate(time.Second).After(t) {
			delete(wh, HeaderContentType)
			if delete(wh, HeaderContentEncoding); canonHeader(wh, HeaderETag) != "" {
				delete(wh, HeaderLastModified)
			}
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
	}

	if _, hasCT := wh[HeaderContentType]; !hasCT {
		wh[HeaderContentType] = []string{MIMEHTML}
	}

	if r.Method == http.MethodHead {
		// 按 64 项分批扫到 EOF：内存 O(1) 且与 GET 一致捕获中途 ReadDir 错误；判空防违约 FS 死循环。
		for {
			entries, err := d.ReadDir(64)
			if errors.Is(err, io.EOF) || (err == nil && len(entries) == 0) {
				break
			}
			if err != nil {
				return err
			}
		}
		w.WriteHeader(http.StatusOK)
		return nil
	}

	// 对齐 net/http dirList 全量加载、排序并缓冲后写出，不做分页。
	entries, err := d.ReadDir(-1)
	if err != nil {
		return err
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return cmp.Compare(a.Name(), b.Name())
	})

	var buf bytes.Buffer
	buf.Grow(96 + len(entries)*64)
	buf.WriteString("<!doctype html>\n<meta name=\"viewport\" content=\"width=device-width\">\n<pre>\n")

	// 遵循 io/fs.DirEntry.Name() 单段名契约（对齐 net/http dirList），不对违约自定义 fs.FS 的 "/" 做额外过滤。
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		buf.WriteString(`<a href="`)
		buf.WriteString(html.EscapeString((&url.URL{Path: name}).String()))
		buf.WriteString(`">`)
		buf.WriteString(html.EscapeString(name))
		buf.WriteString("</a>\n")
	}

	buf.WriteString("</pre>\n")
	w.WriteHeader(http.StatusOK) // 显式写 200，覆盖中间件可能预置的 c.Status（如 202/204）
	_, err = w.Write(buf.Bytes())
	return err
}

// localRedirect 写出相对 301（经 url.URL.String 编码特殊字符与首段冒号）并保留 RawQuery（调用前已过滤 %2f/%2F）。
func localRedirect(w http.ResponseWriter, r *http.Request, target string) {
	wh := w.Header()
	clearStaleHeaders(wh)
	wh[HeaderLocation] = []string{(&url.URL{Path: target, RawQuery: r.URL.RawQuery}).String()}
	w.WriteHeader(http.StatusMovedPermanently)
}

// cleanFSPath 补前导 "/" 并 path.Clean 将 ".." 钳制在根内，根路径归一为 "."。
func cleanFSPath(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return cmp.Or(strings.TrimPrefix(path.Clean(p), "/"), ".")
}

// fsFinish 清理中间件预置的 14 个静态缓存、表示层、分片与传输头（含自定义 ErrorHandler 自行写出返回 nil 时），
// 并将文件系统错误映射为对应 HTTP 状态码的 *Error 保留底层根因。
func fsFinish(w *ResponseWriter, err error) error {
	if err != nil {
		// 响应已提交（如流式读错）不再清头，也避免把中途读错误映射成 404/403。
		if w.committed() {
			return Status500InternalServerError().Wrap(err)
		}
		clearStaleHeaders(w.Header())
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return Status404NotFound().Wrap(err)
		case errors.Is(err, fs.ErrPermission):
			return Status403Forbidden().Wrap(err)
		default:
			return Status500InternalServerError().Wrap(err)
		}
	}
	return err
}
