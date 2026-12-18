package mie

import (
	"cmp"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/baagod/mie/internal/bind"
	"github.com/baagod/mie/internal/xslices"
)

// route 是注册期固化的只读路由元数据，跨并发请求共享。
type route struct {
	chain []Handler
	in    reflect.Type
	p     *bind.Plan
}

func (r *route) len() int {
	if r == nil {
		return 0
	}
	return len(r.chain)
}

func (r *route) at(i int) Handler {
	if r == nil || i < 0 || i >= len(r.chain) {
		return nil
	}
	return r.chain[i]
}

func (r *route) plan(in reflect.Type) *bind.Plan {
	if r != nil && r.in == in {
		return r.p
	}
	return nil
}

// Router 是注册面：前缀、本层中间件，以及最终落到的 ServeMux（由 App 持有）。
// Group 返回的 Router 没有 Run，分组只影响注册，不影响服务生命周期。
type Router struct {
	app         *App
	prefix      string
	middlewares []Handler
	in          reflect.Type // 本层中间件声明的 IN，nil 表示没有
}

// Use 追加中间件，只影响之后注册的路由；中间件必须调用 c.Next() 推进链。
// 声明非 struct{} 的 IN 会锁定本层：同层后续带输入中间件及本层直接注册的路由（含 struct{}）
// 的 IN 必须与之一致，否则 panic；IN 为 struct{} 时不锁定。
// 若需父层带输入中间件（如鉴权头）与不同输入的业务路由组合，通过 Group 派生子注册面即可。
func (r *Router) Use[IN, OUT any](m HandlerFunc[IN, OUT]) *Router {
	if m == nil {
		panic("mie: Use requires a non-nil middleware")
	}

	if in := reflect.TypeFor[IN](); in != reflect.TypeFor[struct{}]() {
		if r.in != nil && r.in != in {
			panic("mie: middleware input " + in.String() + " conflicts with " + r.in.String())
		}
		if _, err := bind.PlanFor(in); err != nil {
			panic("mie: Use: " + err.Error())
		}
		r.in = in
	}

	r.checkStaticMedia[OUT]("Use")
	r.middlewares = append(r.middlewares, ctxHandler(m))
	return r
}

// Group 返回带前缀的子注册面。中间件取当前层的快照：父层之后再 Use 不影响已创建的子组，
// 子层再 Use 也不影响兄弟；子组不继承父层的 IN 约束，可独立声明各自的中间件与路由输入。
func (r *Router) Group(prefix string) *Router {
	return r.snapshot(prefix)
}

// Get 注册 GET 路由
func (r *Router) Get[IN, OUT any](pattern string, h HandlerFunc[IN, OUT]) *Router {
	return r.Handle(http.MethodGet, pattern, h)
}

// Post 注册 POST 路由
func (r *Router) Post[IN, OUT any](pattern string, h HandlerFunc[IN, OUT]) *Router {
	return r.Handle(http.MethodPost, pattern, h)
}

// Put 注册 PUT 路由
func (r *Router) Put[IN, OUT any](pattern string, h HandlerFunc[IN, OUT]) *Router {
	return r.Handle(http.MethodPut, pattern, h)
}

// Patch 注册 PATCH 路由
func (r *Router) Patch[IN, OUT any](pattern string, h HandlerFunc[IN, OUT]) *Router {
	return r.Handle(http.MethodPatch, pattern, h)
}

// Delete 注册 DELETE 路由
func (r *Router) Delete[IN, OUT any](pattern string, h HandlerFunc[IN, OUT]) *Router {
	return r.Handle(http.MethodDelete, pattern, h)
}

// Handle 校验非空且不含空格/Tab 的方法、中间件输入与 IN 的绑定声明，然后把链注册到 ServeMux。
func (r *Router) Handle[IN, OUT any](method, pattern string, h HandlerFunc[IN, OUT]) *Router {
	if method == "" || strings.ContainsAny(method, " \t") || h == nil {
		panic("mie: Handle requires a non-empty method and a non-nil HandlerFunc")
	}

	in := reflect.TypeFor[IN]()
	if r.in != nil && r.in != in {
		panic("mie: " + method + " " + pattern + " input " + in.String() +
			" does not match middleware input " + r.in.String())
	}

	p, err := bind.PlanFor(in)
	if err != nil {
		panic("mie: " + method + " " + pattern + ": " + err.Error())
	}
	r.checkStaticMedia[OUT](method + " " + pattern)

	rt := &route{
		chain: slices.Concat(r.middlewares, []Handler{ctxHandler(h)}),
		in:    in,
		p:     p,
	}

	r.app.mux.Handle(method+" "+r.join(pattern), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(*ResponseWriter).mux.route = rt
	}))

	return r
}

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

	h := http.FileServerFS(fsys)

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

		if !sc.Browse || sc.Fallback != "" {
			rel := cmp.Or(strings.TrimPrefix(path.Clean("/"+req.URL.Path), "/"), ".")
			fi, statErr := fs.Stat(fsys, rel)
			if statErr == nil && fi.IsDir() && !sc.Browse {
				idxPath := path.Join(rel, "index.html")
				idx, iErr := fs.Stat(fsys, idxPath)
				switch {
				case iErr == nil && idx.IsDir(), errors.Is(iErr, fs.ErrNotExist):
					statErr = fs.ErrNotExist
				case errors.Is(iErr, fs.ErrPermission):
					http.Error(c.W, http.StatusText(http.StatusForbidden), http.StatusForbidden)
					return
				case iErr != nil:
					http.Error(c.W, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
					return
				case strings.HasSuffix(req.URL.Path, "/"):
					// 禁止浏览时直接发 index.html，避免 FileServerFS 在 Open 失败后回退到目录列表。
					serveFile(c.W, req, fsys, idxPath)
					return
				}
			}
			if errors.Is(statErr, fs.ErrNotExist) {
				if sc.Fallback != "" {
					c.W.Header().Add(HeaderVary, HeaderAccept)
					if acceptsHTML(req.Header[HeaderAccept]) {
						serveFile(c.W, req, fsys, sc.Fallback)
						return
					}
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
	if fi, err := fs.Stat(fsys, name); err == nil && fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/index.html") {
		r2, u := *r, *r.URL
		u.Path, u.RawPath = "/", ""
		r2.URL, r = &u, &r2
	}
	http.ServeFileFS(w, r, fsys, name)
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

// mieCtxCarrier 判定 C 是否指针嵌入了 *Ctx：值嵌入时方法只提升给 *C，值 C 拿不到 mieCtx。
type mieCtxCarrier interface{ mieCtx() *Ctx }

func (c *Ctx) mieCtx() *Ctx { return c }

// WithContext 为每个请求用 factory 构造上下文 C，处理器接收 *C。
func (r *Router) WithContext[C mieCtxCarrier](factory func(*Ctx) *C) *TypedRouter[*C] {
	if factory == nil || reflect.TypeFor[C]().Kind() != reflect.Struct {
		panic("mie: WithContext requires a non-nil factory and a struct context")
	}
	return &TypedRouter[*C]{r: r.snapshot(""), key: new(int), factory: func(c *Ctx) *C {
		if tc := factory(c); tc != nil && (*tc).mieCtx() == c {
			return tc
		}
		panic("mie: WithContext factory returned nil or a " + reflect.TypeFor[*C]().String() + " with wrong *Ctx")
	}}
}

// snapshot 以相对当前前缀的 prefix 派生注册面；prefix 为空表示沿用当前前缀。
// 中间件是独立副本，IN 约束不随快照继承。
func (r *Router) snapshot(prefix string) *Router {
	return &Router{
		app:         r.app,
		prefix:      r.join(prefix), // 左边是最终前缀，右边是相对当前前缀。
		middlewares: slices.Clone(r.middlewares),
	}
}

// join 把本层前缀与注册 pattern 合成 ServeMux 的 pattern。
// 空 pattern 就是前缀本身（保留末尾的 "/"，它表示子树）；根上前缀为空，落到 "/"。
// 其余用 path.Join 归一并保证有前导 "/"，它还会吃掉 pattern 末尾的 "/"，补回来。
func (r *Router) join(pattern string) string {
	if pattern == "" {
		return cmp.Or(r.prefix, "/")
	}

	joined := path.Join(r.prefix, "/"+pattern)
	if strings.HasSuffix(pattern, "/") && !strings.HasSuffix(joined, "/") {
		joined += "/"
	}

	return joined
}

// checkStaticMedia 在注册期校验 OUT：拒绝多重指针，并在声明了表内固定媒体时确认编码器已配置。
func (r *Router) checkStaticMedia[OUT any](label string) {
	t := reflect.TypeFor[OUT]()
	if t.Kind() == reflect.Pointer {
		if t = t.Elem(); t.Kind() == reflect.Pointer {
			panic("mie: " + label + " output " + reflect.TypeFor[OUT]().String() + " must not be a multi-level pointer")
		}
	}
	if s, ok := reflect.TypeAssert[carrier](reflect.Zero(t)); ok {
		if m := s.Media(); m != "" {
			if codec, ok := r.app.config.Codecs.lookup(m); ok && codec.Encode == nil {
				panic("mie: " + label + " requires encoder for " + m)
			}
		}
	}
}
