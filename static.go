package mie

import (
	"cmp"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/baagod/mie/internal/xslices"
)

// StaticConfig 控制 Router.Static 目录模式的行为。
type StaticConfig struct {
	// Browse 允许列举不含 index.html 的目录内容；默认 false 返回 404。
	Browse bool
	// Fallback 指定目录模式下未命中文件时的回退路径（如 "index.html"），仅对 Accept 含 text/html 的请求生效；默认空返回 404。
	Fallback string
}

// Static 挂静态目录（file 为 ""）或单个文件（file 非空）。
// 目录模式默认禁止列出无 index.html 的目录，可通过可选的 StaticConfig 开启 Browse 或配置 SPA Fallback；
// 仅传公开资源目录（如 embed.FS 或 os.Root.FS，避免用会跟随越界符号链接的 os.DirFS），勿传工作区根目录。
func (r *Router) Static(pattern string, fsys fs.FS, file string, cfg ...StaticConfig) *Router {
	if fsys == nil || len(cfg) > 1 {
		panic("mie: Static requires a non-nil fs.FS and at most one StaticConfig")
	}

	sc := xslices.First(cfg)
	if file != "" {
		if sc != (StaticConfig{}) {
			panic("mie: StaticConfig is only supported in directory mode")
		}
		return r.staticFile(pattern, fsys, file)
	}

	return r.staticDir(pattern, fsys, sc)
}

func (r *Router) staticFile(pattern string, fsys fs.FS, file string) *Router {
	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		serveFile(c.W, c.R, fsys, file)
		return
	})
}

func (r *Router) staticDir(pattern string, fsys fs.FS, sc StaticConfig) *Router {
	// 目录模式需以 "/" 结尾才能在 ServeMux 中匹配整棵子树；前缀含通配符无法按字面剥离。
	if !strings.HasSuffix(pattern, "/") {
		pattern += "/"
	}

	p := r.join(pattern)
	if strings.ContainsAny(p, "{}") {
		panic("mie: Static directory pattern must not contain wildcards: " + p)
	}

	serveFS := fsys
	if !sc.Browse {
		serveFS = noBrowseFS{fsys}
	}
	h := http.FileServerFS(serveFS)

	// 不用 http.StripPrefix：它要求 RawPath 也字面匹配前缀，会把 /v1%2E0/ 这类等价编码误判 404。
	// ServeMux 注册时逐段解码模式字面段（单段非法转义仅保留该段原文），裁剪 u.Path 用解码后的 prefix；
	// RawPath 仍按原始 p 计段数，避免 /a%2Fb/ 多切一段。
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if u, err := url.PathUnescape(seg); err == nil {
			segs[i] = u
		}
	}
	prefix, slashes := strings.Join(segs, "/"), len(segs)-1

	return r.Get(pattern, func(c *Ctx, _ struct{}) (err error) {
		req := c.R
		if p != "/" {
			// 浅拷贝 Request 和 URL 指向新副本，保证不修改原始 c.R。
			r2, u := *req, *req.URL
			if u.Path = "/" + strings.TrimPrefix(u.Path, prefix); u.RawPath != "" {
				// 按前缀里 "/" 的个数逐段裁 RawPath（如 "/v1%2E0/app.js" 切 2 次得 "app.js"），
				// 保留后缀里的 %2F 供 FileServerFS 重定向防护检测，并补回前导 "/" 与 u.Path 对齐。
				for range slashes {
					_, u.RawPath, _ = strings.Cut(u.RawPath, "/")
				}
				u.RawPath = "/" + u.RawPath
			}
			r2.URL, req = &u, &r2
		}

		if sc.Fallback != "" {
			rel := cmp.Or(strings.TrimPrefix(path.Clean("/"+req.URL.Path), "/"), ".")
			if _, statErr := fs.Stat(serveFS, rel); errors.Is(statErr, fs.ErrNotExist) {
				c.W.Header().Add(HeaderVary, HeaderAccept)
				if acceptsHTML(req.Header[HeaderAccept]) {
					serveFile(c.W, req, fsys, sc.Fallback)
					return
				}
				http.NotFound(c.W, req)
				return
			}
		}

		h.ServeHTTP(c.W, req)
		return
	})
}

// serveFile 用 http.ServeFileFS 返回单个文件（拒绝目录，防止误配泄露目录列表）；
// ServeFileFS 会把 */index.html 301 重定向到 ./，仅在副本上重置路径以跳过重定向。
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	name = cmp.Or(strings.TrimPrefix(path.Clean("/"+name), "/"), ".")
	if strings.HasSuffix(r.URL.Path, "/index.html") {
		r2, u := *r, *r.URL
		u.Path, u.RawPath = "/", ""
		r2.URL, r = &u, &r2
	}
	http.ServeFileFS(w, r, fileOnlyFS{fsys}, name)
}

// fileOnlyFS 包装 fs.FS 拒绝一切目录（含带 index.html 的目录），避免单文件/回退路径二次 Stat 及 TOCTOU 列目录。
type fileOnlyFS struct{ fs.FS }

func (o fileOnlyFS) Open(name string) (fs.File, error) {
	f, err := o.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if fi, sErr := f.Stat(); sErr == nil && fi.IsDir() {
		_ = f.Close()
		return nil, fs.ErrNotExist
	}
	return f, nil
}

// noBrowseFS 包装 fs.FS 以禁止目录列表：无可用 index.html 的目录返回 ErrNotExist（或底层权限/IO 错误），
// 同时遮蔽目录的 ReadDirFile 接口，防止 TOCTOU 下 FileServerFS 回退列目录。
type noBrowseFS struct{ fs.FS }

func (n noBrowseFS) Open(name string) (fs.File, error) {
	f, err := n.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err == nil && fi.IsDir() {
		idx, err := n.FS.Open(path.Join(name, "index.html"))
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		ifi, sErr := idx.Stat()
		_ = idx.Close()
		if sErr != nil {
			_ = f.Close()
			return nil, sErr
		}
		if ifi.IsDir() {
			_ = f.Close()
			return nil, fs.ErrNotExist
		}
		return struct{ fs.File }{f}, nil
	}
	return f, nil
}

func (n noBrowseFS) Stat(name string) (fs.FileInfo, error) {
	fi, err := fs.Stat(n.FS, name)
	if err == nil && fi.IsDir() {
		idx, iErr := fs.Stat(n.FS, path.Join(name, "index.html"))
		if iErr != nil {
			return nil, iErr
		}
		if idx.IsDir() {
			return nil, fs.ErrNotExist
		}
	}
	return fi, err
}

// acceptsHTML 报告 Accept 头列表中是否包含精确媒体类型 text/html（忽略参数与大小写，q 权重同 negotiate 不参与）。
func acceptsHTML(headers []string) bool {
	for _, h := range headers {
		for part := range strings.SplitSeq(h, ",") {
			if baseMedia(part) == "text/html" {
				return true
			}
		}
	}
	return false
}
