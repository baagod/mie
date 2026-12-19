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

// staticFS 包装 fs.FS 统一归一打开错误并控制目录访问：browse 为 true 时原样放行；
// 否则 index 为 false 时拒绝一切目录，为 true 时仅放行含可读普通文件 index.html 的目录，并遮蔽 ReadDirFile 防 TOCTOU 列目录。
type staticFS struct {
	fs.FS
	browse, index bool
}

// Open 实现 fs.FS 接口：browse 模式直接打开并归一错误（避免与 FileServerFS 重复 Stat），其余委托 stat 校验。
func (s staticFS) Open(name string) (f fs.File, err error) {
	if s.browse {
		if f, err = s.FS.Open(name); err != nil {
			err = mapNotDir(s.FS, name, err)
		}
		return
	}
	f, _, err = s.stat(name, false)
	return
}

// stat 校验并打开目标路径；当返回句柄可直接走 http.ServeContent 时同步返回其 FileInfo（非 nil），
// 否则 fi 为 nil 交由调用方走 fsHandler（如普通文件误带斜杠、无斜杠目录重定向或 browse 模式）。
func (s staticFS) stat(name string, hasSlash bool) (f fs.File, fi fs.FileInfo, err error) {
	if f, err = s.FS.Open(name); err != nil {
		return nil, nil, mapNotDir(s.FS, name, err)
	}

	if fi, err = f.Stat(); err != nil || fi.IsDir() {
		if err == nil && s.browse {
			return f, nil, nil
		}

		if err == nil && s.index {
			// 递归用 index: false 校验 index.html 必须是可读普通文件（拒绝同名 index.html/ 目录），
			// 同时透传 403/500 权限与 IO 错误；hasSlash 时直接交付已打开的 idx 避免二次 Open/Stat 与 TOCTOU。
			if idx, idxFi, iErr := (staticFS{FS: s.FS}).stat(path.Join(name, "index.html"), false); iErr == nil {
				if hasSlash {
					_ = f.Close()
					return idx, idxFi, nil
				}
				_ = idx.Close()
				// 匿名结构体仅暴露 fs.File，遮蔽 fs.ReadDirFile；
				// 即使放行后 index.html 被删（TOCTOU），FileServerFS 也无法退化成列目录。
				return struct{ fs.File }{f}, nil, nil
			} else {
				err = iErr
			}
		}

		_ = f.Close()
		// Stat 或 index.html 失败时透传原错（403/500）；单纯命中无 index.html 的目录时归一为 ErrNotExist。
		return nil, nil, cmp.Or(err, fs.ErrNotExist)
	}

	if hasSlash {
		fi = nil
	}

	return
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

// staticDir 注册目录模式静态路由：在注册期固化禁列目录、SPA 回退与前缀裁剪分支，热路径仅保留最小逻辑。
func (r *Router) staticDir(pattern string, fsys fs.FS, sc StaticConfig) *Router {
	// 目录模式需以 "/" 结尾才能在 ServeMux 中匹配整棵子树；前缀含通配符无法按字面剥离。
	if !strings.HasSuffix(pattern, "/") {
		pattern += "/"
	}

	p := r.join(pattern)
	if strings.ContainsAny(p, "{}") {
		panic("mie: Static directory pattern must not contain wildcards: " + p)
	}

	sfs := staticFS{FS: fsys, browse: sc.Browse, index: true}
	fsHandler := http.FileServerFS(sfs).ServeHTTP

	// 纯 Browse 模式不预检直走 fsHandler（Open 已跳过 f.Stat()），保住列目录与非 Seek 文件的最小 Open/Stat 次数。
	serve := func(w http.ResponseWriter, req *http.Request) {
		if hasUnsafeRawPath(req.URL) {
			writeFSError(w, fs.ErrNotExist)
			return
		}
		fsHandler(w, req)
	}

	if !sc.Browse || sc.Fallback != "" {
		// index: false 禁止 Fallback 指向目录；非纯 Browse 模式共用 stat + ServeContent 直出快路径。
		fallback, fileFS := cleanFSPath(sc.Fallback), staticFS{FS: fsys}
		serve = func(w http.ResponseWriter, req *http.Request) {
			f, fi, openErr := fs.File(nil), fs.FileInfo(nil), fs.ErrNotExist
			// RawPath 含编码斜杠或解码后出现 ./.. 时跳过文件系统查找，直接视作不存在：
			// 既封死双视图绕过读取受保护文件（零存在性侧信道），又保留 SPA 客户端路由回退能力。
			if !hasUnsafeRawPath(req.URL) {
				f, fi, openErr = sfs.stat(cleanFSPath(req.URL.Path), strings.HasSuffix(req.URL.Path, "/"))
			}

			if openErr == nil {
				// 命中普通文件或目录入口 index.html 时直接复用预检句柄与 fi 走 ServeContent（零逃逸、不二次 Open/Stat）；
				// 其余（*/index.html、Browse 列目录、无斜杠目录或普通文件误带斜杠重定向）交给 fsHandler。
				if rs, ok := f.(io.ReadSeeker); ok && fi != nil && !strings.HasSuffix(req.URL.Path, "/index.html") {
					defer f.Close()
					http.ServeContent(w, req, fi.Name(), fi.ModTime(), rs)
					return
				}
				_ = f.Close()
				fsHandler(w, req)
				return
			}

			if sc.Fallback == "" || !errors.Is(openErr, fs.ErrNotExist) {
				writeFSError(w, openErr)
				return
			}

			// 无论回退 200 HTML 还是返回 404，结果均取决于 Accept，必须一律带 Vary: Accept 防代理串缓存；
			// 仅匹配显式 text/html（不匹配 */*，同 negotiate 忽略 q 权重），防止缺失 .js/.css 或 API 路径误返回 200 HTML。
			w.Header().Add(HeaderVary, HeaderAccept)
			for _, hdr := range req.Header[HeaderAccept] {
				for media, rest := "", hdr; rest != ""; {
					if media, rest = nextAccept(rest); media == "text/html" {
						fileFS.serveFile(w, req, fallback)
						return
					}
				}
			}

			writeFSError(w, fs.ErrNotExist)
		}
	}

	// 根路径挂载无需浅拷贝 Request/URL 与裁剪前缀，注册期直接分流。
	if p == "/" {
		return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
			serve(c.W, c.R)
			return
		})
	}

	// 不用 http.StripPrefix：它要求 RawPath 也字面匹配前缀，会把 /v1%2E0/ 这类等价编码误判 404。
	// ServeMux 注册时逐段解码模式字面段（单段非法转义仅保留该段原文），裁剪 u.Path 用解码后的 prefix；
	// RawPath 仍按原始 p 计段数，避免 /a%2Fb/ 多切一段。
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if u, err := url.PathUnescape(seg); err == nil {
			segs[i] = u
		}
	}
	prefix, slashes := strings.Join(segs[:len(segs)-1], "/"), len(segs)-1

	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		// 浅拷贝 Request 和 URL 指向新副本，保证不修改原始 c.R。
		r2, u := *c.R, *c.R.URL
		if u.Path = strings.TrimPrefix(u.Path, prefix); u.RawPath != "" {
			// 按前缀里 "/" 的个数逐段裁 RawPath（如 "/v1%2E0/app.js" 切 2 次得 "app.js"），
			// 保留后缀里的 %2F 供 FileServerFS 重定向防护检测，并补回前导 "/" 与 u.Path 对齐。
			for range slashes {
				_, u.RawPath, _ = strings.Cut(u.RawPath, "/")
			}
			u.RawPath = "/" + u.RawPath
		}
		r2.URL = &u
		serve(c.W, &r2)
		return
	})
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

// serveFile 优先复用 stat 句柄与 FileInfo 直走 http.ServeContent（单次 Open/Stat、免 URL 拷贝）；
// 非 io.ReadSeeker 的自定义 fs.FS 回落 http.ServeFileFS，并在副本上重置路径跳过 */index.html 301 与 ".." 400。
func (s staticFS) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	f, fi, err := s.stat(name, false)
	if err != nil {
		writeFSError(w, err)
		return
	}

	if rs, ok := f.(io.ReadSeeker); ok {
		defer f.Close()
		http.ServeContent(w, r, fi.Name(), fi.ModTime(), rs)
		return
	}

	_ = f.Close()
	if strings.HasSuffix(r.URL.Path, "/index.html") || strings.Contains(r.URL.Path, "..") {
		r2, u := *r, *r.URL
		u.Path, u.RawPath = "/", ""
		r2.URL, r = &u, &r2
	}

	http.ServeFileFS(w, r, s, name)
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

// hasUnsafeRawPath 拦截 RawPath 非常规转义造成的 ServeMux 与文件系统双视图分歧：
// 正常请求 RawPath 为空或与 Path 相等直接返回 false；否则拒绝解码前后 "/" 数量不等或还原出 ./.. 及空段的路径。
func hasUnsafeRawPath(u *url.URL) bool {
	if u.RawPath == "" || u.RawPath == u.Path {
		return false
	}
	rel := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/")
	count := strings.Count(u.Path, "/")
	// fs.ValidPath(".") 为 true，必须单独拦 rel == "."（如 /%2E、/%2e/）。
	return count != strings.Count(u.RawPath, "/") || rel == "." || !fs.ValidPath(rel)
}

// cleanFSPath 将路径规范化为适用于 fs.FS 的相对路径，根路径归一为 "."。
func cleanFSPath(p string) string {
	// 先补前导 "/" 再 path.Clean，把相对路径里的 ".." 钳制在根目录内（如 "../index.html" -> "/index.html"）。
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return cmp.Or(strings.TrimPrefix(path.Clean(p), "/"), ".")
}
