package mie

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/baagod/mie/internal/xhttp"
	"testing/fstest"
)

type typedApp struct {
	*Ctx
	User string
}

func TestTypedRouterUsePlainMiddleware(t *testing.T) {
	var order []string
	runs := 0
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp {
		runs++
		order = append(order, "factory")
		return &typedApp{Ctx: c, User: c.Get[string]("user")}
	})
	app.Use(func(c *Ctx, _ struct{}) error {
		order = append(order, "plain")
		c.Set("user", "alice")
		return c.Next()
	})
	app.Use(HandlerFunc[struct{}, error](func(c *Ctx, _ struct{}) error {
		order = append(order, "named")
		return c.Next()
	}))
	app.Use(func(a *typedApp, _ struct{}) error {
		order = append(order, "typed")
		return a.Next()
	})
	app.Get("/mixed", func(a *typedApp, _ struct{}) string { return a.User })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mixed", nil))

	if got := strings.Join(order, ","); got != "plain,named,factory,typed" {
		t.Fatalf("order = %s, want plain,named,factory,typed", got)
	}
	if rec.Body.String() != "alice" {
		t.Fatalf("body = %q, want alice", rec.Body.String())
	}
	if runs != 1 {
		t.Fatalf("factory runs = %d, want 1", runs)
	}
}

func TestTypedRouterUseRejectsForeignContext(t *testing.T) {
	app := New().WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })

	mustPanicWith(t, "*Ctx or *mie.typedApp", func() {
		app.Use(func(x int, _ struct{}) error { return nil })
	})
}

func TestTypedRouterUseRequiresMiddleware(t *testing.T) {
	app := New().WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })

	mustPanicWith(t, "mie: TypedHandler must not be nil", func() {
		app.Use[*typedApp, struct{}, error](nil)
	})
}

func TestTypedHandlerCachesContextPerRequest(t *testing.T) {
	r := New()
	runs := 0
	app := r.WithContext(func(c *Ctx) *typedApp {
		runs++
		return &typedApp{Ctx: c}
	})
	app.Use(func(a *typedApp, _ struct{}) error {
		a.User = "alice"
		return a.Next()
	})
	app.Get("/app", func(a *typedApp, _ struct{}) string { return a.User })

	for range 2 {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app", nil))

		if body := rec.Body.String(); body != "alice" {
			t.Fatalf("body = %q, want %q", body, "alice")
		}
	}

	if runs != 2 {
		t.Fatalf("factory runs = %d, want 2 (once per request, not once per use)", runs)
	}
}

func TestTypedRouterUseInputConflict(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, in routerInput) error { return a.Next() })

	defer func() {
		if recover() == nil {
			t.Fatal("want panic on input mismatch")
		}
	}()

	app.Get("/x", func(a *typedApp, _ struct{}) string { return "" })
}

func TestTypedRouterGroupKeepsFactory(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c, User: "bob"} })
	app.Group("/api").Get("/me", func(a *typedApp, _ struct{}) string { return a.User })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "bob" {
		t.Fatalf("status = %d, body = %s, want 200 and bob", rec.Code, rec.Body.String())
	}
}

func TestTypedRouterPerRequestIsolation(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Get("/n", func(a *typedApp, _ struct{}) string {
		a.User += "x"
		return a.User
	})

	for i := range 2 {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/n", nil))

		if rec.Body.String() != "x" {
			t.Fatalf("request %d body = %s, want x", i, rec.Body.String())
		}
	}
}

func TestTypedRouterCoexistsWithPlain(t *testing.T) {
	r := New()
	r.Get("/plain", func(c *Ctx, _ struct{}) string { return "p" })
	r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} }).
		Get("/typed", func(a *typedApp, _ struct{}) string { return "t" })

	cases := []struct{ path, body string }{
		{"/plain", "p"},
		{"/typed", "t"},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

		if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Fatalf("GET %s: status = %d, body = %s, want 200 and %s", tc.path, rec.Code, rec.Body.String(), tc.body)
		}
	}
}

func TestTypedMiddlewareBindsInput(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, in routerInput) error {
		a.User = in.Name
		return a.Next()
	})
	app.Get("/in", func(a *typedApp, in routerInput) string {
		return a.User + "/" + in.Name
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/in?name=alice", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "alice/alice" {
		t.Fatalf("status = %d, body = %s, want 200 and alice/alice", rec.Code, rec.Body.String())
	}
}

func TestWithContextRequiresFactory(t *testing.T) {
	mustPanicWith(t, "mie: WithContext requires a non-nil factory", func() {
		New().WithContext[typedApp](nil)
	})
}

// 指针类型能过接口约束（*Ctx 自身有 mieCtx），但 C 必须是结构体。
func TestWithContextRejectsPointerContext(t *testing.T) {
	mustPanicWith(t, "mie: WithContext requires a non-nil factory and a struct context", func() {
		New().WithContext(func(c *Ctx) **Ctx { return &c })
	})
}

// typedBase 指针嵌入 *Ctx；typedNestedApp 值嵌入 typedBase 属于允许的跨层形态。
type typedBase struct{ *Ctx }
type typedNestedApp struct{ typedBase }

// typedValueInner 值嵌入 Ctx；typedValueNested 指针嵌入它，能通过约束，但持有的是 Ctx 拷贝。
type typedValueInner struct{ Ctx }
type typedValueNested struct{ *typedValueInner }

// 工厂返回 nil 属于配置错误：在首次用到上下文处 panic，而不是把 nil 缓存进 c.typed。
func TestWithContextFactoryNilPanics(t *testing.T) {
	var got any
	r := New(Config{RecoverHandler: func(_ *Ctx, p *Panic) error {
		got = p.Value
		return nil
	}})
	r.WithContext(func(*Ctx) *typedApp { return nil }).
		Get[struct{}, string]("/nil", func(*typedApp, struct{}) string { return "x" })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nil", nil))

	if s, _ := got.(string); s != "mie: WithContext factory returned nil or a *mie.typedApp with wrong *Ctx" {
		t.Fatalf("panic = %v, want factory returned nil or wrong *Ctx", got)
	}
}

// 工厂返回的 *C 里的 *Ctx 必须就是本次请求的 c；遗忘字段或值嵌入拷贝都会在这里暴露。
func TestWithContextRejectsCopiedCtx(t *testing.T) {
	cases := []struct {
		name string
		run  func(r *App)
		want string
	}{
		{"nil-ctx", func(r *App) {
			r.WithContext(func(*Ctx) *typedApp { return &typedApp{} }).
				Get[struct{}, string]("/x", func(*typedApp, struct{}) string { return "x" })
		}, "mie: WithContext factory returned nil or a *mie.typedApp with wrong *Ctx"},
		{"nested-value", func(r *App) {
			r.WithContext(func(*Ctx) *typedValueNested {
				return &typedValueNested{typedValueInner: &typedValueInner{}}
			}).Get[struct{}, string]("/x", func(*typedValueNested, struct{}) string { return "x" })
		}, "mie: WithContext factory returned nil or a *mie.typedValueNested with wrong *Ctx"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got any
			r := New(Config{RecoverHandler: func(_ *Ctx, p *Panic) error {
				got = p.Value
				return nil
			}})
			tc.run(r)

			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

			if s, _ := got.(string); s != tc.want {
				t.Fatalf("panic = %v, want %q", got, tc.want)
			}
		})
	}
}

// 跨层指针嵌入是允许的：typedNestedApp 值嵌入 typedBase 时拷贝的是 *Ctx 指针，整链仍共享真实 *Ctx。
func TestWithContextAcceptsNestedPointerEmbed(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedNestedApp {
		return &typedNestedApp{Ctx: c}
	})
	app.Use(func(a *typedNestedApp, _ struct{}) error { return a.Next() })
	app.Get("/nested", func(a *typedNestedApp, _ struct{}) string { return "nested" })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nested", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "nested" {
		t.Fatalf("status = %d, body = %s, want 200 and nested", rec.Code, rec.Body.String())
	}
}

func TestTypedRouterInheritsParentMiddleware(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.Set("mw", true)
		return c.Next()
	})
	r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} }).
		Get("/p", func(a *typedApp, _ struct{}) string {
			if a.Get[bool]("mw") {
				return "seen"
			}
			return "missed"
		})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p", nil))

	if rec.Body.String() != "seen" {
		t.Fatalf("body = %s, want seen", rec.Body.String())
	}
}

// TypedRouter 也是新的注册面：不继承父层中间件的 IN，父层中间件照常运行。
func TestTypedRouterDoesNotInheritParentInput(t *testing.T) {
	var seen string

	r := New()
	g := r.Group("/api")
	g.Use(func(c *Ctx, in routerInput) error {
		seen = in.Name
		return c.Next()
	})

	g.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} }).
		Get("/x", func(_ *typedApp, in otherInput) otherInput { return in })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x?id=7&name=bob", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if seen != "bob" {
		t.Fatalf("middleware input = %q, want bob", seen)
	}
	if got := rec.Body.String(); got != `{"ID":7}` {
		t.Fatalf("body = %s, want %s", got, `{"ID":7}`)
	}
}

func TestTypedRouterHandleCustomMethod(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, _ struct{}) error {
		a.User = "alice"
		return a.Next()
	})
	app.Handle("PROPFIND", "/p", func(a *typedApp, _ struct{}) string { return a.User })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("PROPFIND", "/p", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "alice" {
		t.Fatalf("status = %d, body = %s, want 200 and alice", rec.Code, rec.Body.String())
	}
}

// 六个动词必须各自注册到对应方法：写错一个，那条请求会掉进 405。
func TestTypedRouterVerbs(t *testing.T) {
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, _ struct{}) error {
		a.User = "alice"
		return a.Next()
	})

	h := func(a *typedApp, _ struct{}) string { return a.User }
	app.Get("/verb", h)
	app.Post("/verb", h)
	app.Put("/verb", h)
	app.Patch("/verb", h)
	app.Delete("/verb", h)
	app.Query("/verb", h)

	for _, method := range []string{
		http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, xhttp.MethodQuery,
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, "/verb", nil))

		if rec.Code != http.StatusOK || rec.Body.String() != "alice" {
			t.Fatalf("%s /verb: status = %d, body = %s, want 200 and alice", method, rec.Code, rec.Body.String())
		}
	}
}

// typedAdmin 指针嵌入 typedApp：WithContext 派的 D 必须是结构体类型，且沿指针链摸到本次 *Ctx。
type typedAdmin struct {
	*typedApp
	Level string
}

// 父上下文惰性构造：只打 C 路由时 D 的工厂不跑，打 D 路由时父与子各构造一次。
func TestTypedWithContextParentIsLazy(t *testing.T) {
	var appRuns, adminRuns int
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { appRuns++; return &typedApp{Ctx: c} })
	admin := app.WithContext[typedAdmin](func(a *typedApp) *typedAdmin {
		adminRuns++
		return &typedAdmin{typedApp: a}
	})
	app.Get("/plain", func(a *typedApp, _ struct{}) string { return "ok" })
	admin.Get("/admin", func(a *typedAdmin, _ struct{}) string { return "ok" })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/plain", nil))
	if appRuns != 1 || adminRuns != 0 {
		t.Fatalf("after /plain: app = %d, admin = %d, want 1 and 0", appRuns, adminRuns)
	}

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/admin", nil))
	if appRuns != 2 || adminRuns != 1 {
		t.Fatalf("after /admin: app = %d, admin = %d, want 2 and 1", appRuns, adminRuns)
	}
}

// 同一请求里 C 中间件与 D 的工厂必须拿到同一个父实例，否则两层状态会分叉。
func TestTypedWithContextReusesParent(t *testing.T) {
	var middleware, parent *typedApp
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, _ struct{}) error {
		middleware = a
		return a.Next()
	})
	admin := app.WithContext[typedAdmin](func(a *typedApp) *typedAdmin {
		parent = a
		return &typedAdmin{typedApp: a}
	})
	admin.Get("/x", func(a *typedAdmin, _ struct{}) string { return "ok" })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	if middleware == nil || parent != middleware {
		t.Fatalf("middleware = %p, factory parent = %p, want same instance", middleware, parent)
	}
}

// 派生不丢前缀：Group 之后再 WithContext，pattern 仍拼在父前缀下，且两层共享同一个父实例。
func TestTypedWithContextInheritsPrefix(t *testing.T) {
	var fromMiddleware, fromHandler *typedApp
	r := New()
	app := r.Group("/api").WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, _ struct{}) error { fromMiddleware = a; return a.Next() })
	admin := app.Group("/admin").WithContext[typedAdmin](func(a *typedApp) *typedAdmin {
		return &typedAdmin{typedApp: a}
	})
	admin.Get("/x", func(a *typedAdmin, _ struct{}) string { fromHandler = a.typedApp; return "ok" })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/x", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("/api/admin/x: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if fromMiddleware == nil || fromHandler != fromMiddleware {
		t.Fatalf("group lost the layer cache: middleware = %p, handler = %p", fromMiddleware, fromHandler)
	}
}

// D 工厂返回 nil 属于配置错误：首次请求 panic，被 recoverer 接住并报出具体上下文类型。
func TestTypedWithContextFactoryNilPanics(t *testing.T) {
	var got any
	r := New(Config{RecoverHandler: func(_ *Ctx, p *Panic) error {
		got = p.Value
		return nil
	}})
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.WithContext[typedAdmin](func(*typedApp) *typedAdmin { return nil }).
		Get[struct{}, string]("/nil", func(*typedAdmin, struct{}) string { return "x" })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nil", nil))

	want := "mie: WithContext factory returned nil or a *mie.typedAdmin with wrong *Ctx"
	if s, _ := got.(string); s != want {
		t.Fatalf("panic = %v, want %q", got, want)
	}
}

// 每层有独立缓存键：同类型派生也是独立一层，工厂照常执行。
func TestTypedWithContextSameTypeKeepsLayers(t *testing.T) {
	var appRuns, againRuns int
	var middleware, handler *typedApp
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { appRuns++; return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, _ struct{}) error { middleware = a; return a.Next() })
	again := app.WithContext[typedApp](func(a *typedApp) *typedApp {
		againRuns++
		return &typedApp{Ctx: a.Ctx}
	})
	again.Get("/x", func(a *typedApp, _ struct{}) string { handler = a; return "ok" })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	if appRuns != 1 || againRuns != 1 || handler == middleware {
		t.Fatalf("app = %d, again = %d, same pointer = %v", appRuns, againRuns, handler == middleware)
	}
}

// 祖先同类型也必须是独立一层：app → admin → 派生回 *typedApp。
func TestTypedWithContextAncestorSameType(t *testing.T) {
	var appRuns, backRuns int
	var middleware, handler *typedApp
	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { appRuns++; return &typedApp{Ctx: c} })
	app.Use(func(a *typedApp, _ struct{}) error { middleware = a; return a.Next() })
	admin := app.WithContext[typedAdmin](func(a *typedApp) *typedAdmin { return &typedAdmin{typedApp: a} })
	back := admin.WithContext[typedApp](func(a *typedAdmin) *typedApp {
		backRuns++
		return &typedApp{Ctx: a.Ctx}
	})
	back.Get("/x", func(a *typedApp, _ struct{}) string { handler = a; return "ok" })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))

	if appRuns != 1 || backRuns != 1 || handler == middleware {
		t.Fatalf("app = %d, back = %d, same pointer = %v", appRuns, backRuns, handler == middleware)
	}
}

func TestTypedWithContextRequiresFactory(t *testing.T) {
	app := New().WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	mustPanicWith(t, "mie: WithContext requires a non-nil factory", func() {
		app.WithContext[typedAdmin](nil)
	})
}

func TestTypedRouterHandlePanicsOnEmptyMethod(t *testing.T) {
	app := New().WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	for _, method := range []string{"", " ", "\t", " GET", "GET ", "GE T", "GE\tT"} {
		mustPanicWith(t, "mie: Handle requires a non-empty method", func() {
			app.Handle(method, "/users", func(a *typedApp, _ struct{}) error { return nil })
		})
	}
}

func TestTypedRouterStatic(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":      {Data: []byte("spa")},
		"app.js":          {Data: []byte("typed")},
		"assets/icon.txt": {Data: []byte("icon")},
	}

	r := New()
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c, User: "alice"} })
	app.Use(func(a *typedApp, _ struct{}) error {
		a.W.Header().Set("X-User", a.User)
		return a.Next()
	})
	app.Static("/static", fsys, "").
		Static("/spa", fsys, "", StaticConfig{Fallback: "index.html"}).
		Static("/favicon.ico", fsys, "assets/icon.txt")

	for _, tc := range []struct {
		path   string
		accept string
		body   string
	}{
		{"/static/app.js", "", "typed"},
		{"/spa/users/1", "text/html", "spa"},
		{"/favicon.ico", "", "icon"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Fatalf("GET %s: status=%d body=%q, want 200 %q", tc.path, rec.Code, rec.Body.String(), tc.body)
		}
		if got := rec.Header().Get("X-User"); got != "alice" {
			t.Fatalf("GET %s: X-User=%q, want alice", tc.path, got)
		}
	}
}
