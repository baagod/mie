package mie

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func routerOK(*Ctx, struct{}) error { return nil }

func TestGroupPrefix(t *testing.T) {
	cases := []struct {
		name    string
		group   string
		pattern string
		path    string
	}{
		{"plain", "/api", "/users", "/api/users"},
		{"no leading slash", "api", "/users", "/api/users"},
		{"root group", "/", "/health", "/health"},
		{"subtree", "/api", "/static/", "/api/static/a/b"},
		{"empty pattern", "/api", "", "/api"},
		{"empty pattern after trailing slash", "/api/", "", "/api/x"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			r.Group(tc.group).Get(tc.pattern, routerOK)

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s: status = %d, want %d", tc.path, rec.Code, http.StatusOK)
			}
		})
	}
}

func TestGroupNests(t *testing.T) {
	r := New()
	r.Group("/api").Group("v1").Get("/users", routerOK)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/users", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestGroupMiddlewareIsolation(t *testing.T) {
	hits := 0
	r := New()
	api := r.Group("/api")
	api.Use(counting(&hits))
	api.Get("/a", routerOK)
	r.Group("/other").Get("/c", routerOK)
	r.Get("/b", routerOK)

	for _, path := range []string{"/b", "/api/a", "/other/c"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want %d", path, rec.Code, http.StatusOK)
		}
	}

	if hits != 1 {
		t.Fatalf("hits = %d, want 1 (only /api/a)", hits)
	}
}

func TestChainedRegistration(t *testing.T) {
	r := New()
	r.Get("/a", routerOK).Post("/a", routerOK)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, "/a", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s /a: status = %d, want %d", method, rec.Code, http.StatusOK)
		}
	}
}

type routerInput struct {
	Name string `form:"name"`
}

type otherInput struct {
	ID int `form:"id"`
}

func TestUseTypedMiddleware(t *testing.T) {
	var seen string

	r := New()
	api := r.Group("/api")
	api.Use(func(c *Ctx, in routerInput) error {
		seen = in.Name
		return c.Next()
	})
	api.Get("/users", func(c *Ctx, in routerInput) routerInput {
		return in
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/users?name=bob", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if seen != "bob" {
		t.Fatalf("middleware input = %q, want bob", seen)
	}
	if got := rec.Body.String(); got != `{"Name":"bob"}` {
		t.Fatalf("body = %s, want %s", got, `{"Name":"bob"}`)
	}
}

// 指针 IN 在整条链上共享同一个对象：中间件写入的字段处理器能看到。
func TestUsePointerInputShared(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, in *routerInput) error {
		in.Name = "rewritten"
		return c.Next()
	})
	r.Get("/ptr", func(c *Ctx, in *routerInput) string { return in.Name })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ptr?name=bob", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "rewritten" {
		t.Fatalf("status = %d, body = %s, want 200 and rewritten", rec.Code, rec.Body.String())
	}
}

// 值 IN 是快照：中间件改自己的参数不会传下去，处理器仍看到首次绑定的值。
func TestUseValueInputIsSnapshot(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, in routerInput) error {
		in.Name = "rewritten"
		return c.Next()
	})
	r.Get("/val", func(c *Ctx, in routerInput) string { return in.Name })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/val?name=bob", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "bob" {
		t.Fatalf("status = %d, body = %s, want 200 and bob", rec.Code, rec.Body.String())
	}
}

// 组前缀带不带尾斜杠，决定组根是精确路径还是子树；两者可以同时注册。
func TestGroupRootTrailingSlash(t *testing.T) {
	r := New()
	r.Group("/api").Get("", func(*Ctx, struct{}) string { return "exact" })
	r.Group("/api/").Get("", func(*Ctx, struct{}) string { return "subtree" })

	cases := []struct{ path, body string }{
		{"/api", "exact"},
		{"/api/", "subtree"},
		{"/api/x", "subtree"},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

		if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Fatalf("GET %s: status = %d, body = %s, want 200 and %s", tc.path, rec.Code, rec.Body.String(), tc.body)
		}
	}
}

func TestUseInputMismatchPanics(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ routerInput) error { return c.Next() })

	mustPanicWith(t, "does not match middleware input", func() {
		r.Get("/users", func(_ *Ctx, in otherInput) otherInput { return in })
	})
}

func TestUseInputConflictPanics(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ routerInput) error { return c.Next() })

	mustPanicWith(t, "conflicts with", func() {
		r.Use(func(c *Ctx, _ otherInput) error { return c.Next() })
	})
}

// 多层指针 IN 在注册期就 panic，不该留给首个请求。
func TestRouteDoublePointerInputPanics(t *testing.T) {
	type in struct {
		Name string `form:"name"`
	}

	mustPanicWith(t, "pointer to a pointer", func() {
		New().Post[**in, error]("/x", func(*Ctx, **in) error { return nil })
	})
}

// nil 处理器在注册期就 panic：Router 的中间件、路由与 TypedRouter 的路由三条入口一致。
func TestNilHandlerPanicsAtRegistration(t *testing.T) {
	for _, tt := range []struct {
		name string
		reg  func(a *App)
		want string
	}{
		{"router-use", func(a *App) { a.Use[struct{}, error](nil) }, "Use requires a non-nil middleware"},
		{"router-route", func(a *App) { a.Get[struct{}, string]("/nil", nil) }, "Handle requires a non-empty method and a non-nil HandlerFunc"},
		{"typed-route", func(a *App) {
			a.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} }).
				Get[struct{}, string]("/nil", nil)
		}, "TypedHandler must not be nil"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mustPanicWith(t, tt.want, func() { tt.reg(New()) })
		})
	}
}

func mustPanicWith(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		v := recover()
		if v == nil {
			t.Fatalf("want panic containing %q", want)
		}
		if got, ok := v.(string); !ok || !strings.Contains(got, want) {
			t.Fatalf("panic = %v, want containing %q", v, want)
		}
	}()
	f()
}

// 注册之后再加中间件，不能改动已注册路由的链。
func TestRegisteredRouteKeepsChain(t *testing.T) {
	var calls []string

	r := New()
	r.Use(recording(&calls, "a")).Use(recording(&calls, "b")).Use(recording(&calls, "c"))
	r.Get("/x", func(*Ctx, struct{}) string {
		calls = append(calls, "handler")
		return "ok"
	})
	r.Use(recording(&calls, "d"))

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if got := strings.Join(calls, ","); got != "a,b,c,handler" {
		t.Fatalf("calls = %q, want %q", got, "a,b,c,handler")
	}
}

// 子组持有自己的中间件快照：父层在它之后再加，不能串进来。
func TestGroupKeepsOwnMiddleware(t *testing.T) {
	var calls []string

	r := New()
	r.Use(recording(&calls, "a")).Use(recording(&calls, "b")).Use(recording(&calls, "c"))
	api := r.Group("/api")
	api.Use(recording(&calls, "d"))
	r.Use(recording(&calls, "e"))
	api.Get("/x", routerOK)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))

	if got := strings.Join(calls, ","); got != "a,b,c,d" {
		t.Fatalf("calls = %q, want %q", got, "a,b,c,d")
	}
}

// 子组是新的注册面：不继承父层中间件的 IN，父层中间件照常运行。
func TestGroupDoesNotInheritMiddlewareInput(t *testing.T) {
	var seen string

	r := New()
	r.Use(func(c *Ctx, in routerInput) error {
		seen = in.Name
		return c.Next()
	})

	r.Group("/api").Get("/x", func(_ *Ctx, in otherInput) otherInput { return in })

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

// 根上 pattern 为空，落到 "/"。
func TestRootEmptyPattern(t *testing.T) {
	r := New()
	r.Get("", routerOK)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func recording(calls *[]string, name string) HandlerFunc[struct{}, error] {
	return func(c *Ctx, _ struct{}) error {
		*calls = append(*calls, name)
		return c.Next()
	}
}

func counting(hits *int) HandlerFunc[struct{}, error] {
	return func(c *Ctx, _ struct{}) error {
		*hits = *hits + 1
		return c.Next()
	}
}

// 中间件的 IN 在注册期走 bind.PlanFor 校验：非法字段类型、多层指针、非法 cookie 名、菱形字段冲突及 TypedRouter.Use 均直接 panic。
func TestUsePanicsOnInvalidInput(t *testing.T) {
	type badField struct {
		M map[string]string `form:"m"`
	}
	type badCookie struct {
		C string `cookie:"bad name"`
	}
	type appCtx struct {
		*Ctx
	}

	cases := []struct {
		name string
		fn   func()
	}{
		{"invalid field type", func() {
			New().Use(func(c *Ctx, _ badField) error { return c.Next() })
		}},
		{"multi-level pointer", func() {
			New().Use(func(c *Ctx, _ **routerInput) error { return c.Next() })
		}},
		{"invalid cookie name", func() {
			New().Use(func(c *Ctx, _ badCookie) error { return c.Next() })
		}},
		{"diamond field collision", func() {
			type a struct {
				ID int `form:"id"`
			}
			type b struct {
				ID int `form:"id"`
			}
			type dup struct {
				a
				b
			}
			New().Use(func(c *Ctx, _ dup) error { return c.Next() })
		}},
		{"typed router middleware", func() {
			tr := New().WithContext(func(c *Ctx) *appCtx { return &appCtx{Ctx: c} })
			tr.Use(func(c *appCtx, _ badField) error { return c.Next() })
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				v := recover()
				if v == nil {
					t.Fatal("expected panic")
				}
				if msg, ok := v.(string); !ok || !strings.HasPrefix(msg, "mie: Use: ") {
					t.Fatalf("panic = %v, want prefix %q", v, "mie: Use: ")
				}
			}()
			tc.fn()
		})
	}
}

func TestHandlePanicsOnEmptyMethod(t *testing.T) {
	for _, method := range []string{"", " ", "\t", " GET", "GET "} {
		mustPanicWith(t, "mie: Handle requires a non-empty method", func() {
			New().Handle(method, "/users", routerOK)
		})
	}
}

func TestRouterStaticDirectory(t *testing.T) {
	fsys := fstest.MapFS{
		"app.js":        {Data: []byte("console.log('mie')")},
		"sub/hello.txt": {Data: []byte("hello")},
	}

	r := New()
	r.Static("/static", fsys, "")
	r.Group("/api").Static("assets", fsys, "")

	for _, tc := range []struct {
		method string
		path   string
		status int
		body   string
	}{
		{http.MethodGet, "/static/app.js", http.StatusOK, "console.log('mie')"},
		{http.MethodHead, "/static/app.js", http.StatusOK, ""},
		{http.MethodGet, "/static/sub/hello.txt", http.StatusOK, "hello"},
		{http.MethodPost, "/static/app.js", http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/static", http.StatusTemporaryRedirect, ""},
		{http.MethodGet, "/api/assets/app.js", http.StatusOK, "console.log('mie')"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Fatalf("%s %s: body = %q, want %q", tc.method, tc.path, rec.Body.String(), tc.body)
		}
	}
}

func TestRouterStaticRoot(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<h1>mie</h1>")},
		"app.js":     {Data: []byte("ok")},
	}

	for _, pattern := range []string{"/", ""} {
		r := New()
		r.Static(pattern, fsys, "")

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("pattern=%q GET /app.js: status=%d body=%q", pattern, rec.Code, rec.Body.String())
		}
	}
}

func TestRouterStaticSingleFileAndMiddleware(t *testing.T) {
	fsys := fstest.MapFS{
		"assets/icon.txt": {Data: []byte("icon")},
		"robots.txt":      {Data: []byte("User-agent: *")},
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.W.Header().Set("X-Static", "yes")
		return c.Next()
	})
	r.Static("/favicon.ico", fsys, "assets/icon.txt")
	r.Group("/api").Static("robots.txt", fsys, "robots.txt")

	for _, tc := range []struct {
		path string
		body string
	}{
		{"/favicon.ico", "icon"},
		{"/api/robots.txt", "User-agent: *"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Fatalf("GET %s: status=%d body=%q, want 200 %q", tc.path, rec.Code, rec.Body.String(), tc.body)
		}
		if got := rec.Header().Get("X-Static"); got != "yes" {
			t.Fatalf("GET %s: X-Static=%q, want yes", tc.path, got)
		}
	}
}

func TestRouterStaticPanics(t *testing.T) {
	fsys := fstest.MapFS{"a.txt": {Data: []byte("a")}}

	mustPanicWith(t, "mie: Static requires a non-nil fs.FS", func() {
		New().Static("/static", nil, "")
	})
	mustPanicWith(t, "mie: Static requires a non-nil fs.FS and at most one StaticConfig", func() {
		New().Static("/static", fsys, "", StaticConfig{}, StaticConfig{Browse: true})
	})
	mustPanicWith(t, "mie: StaticConfig is only supported in directory mode", func() {
		New().Static("/a", fsys, "a.txt", StaticConfig{Browse: true})
	})
	mustPanicWith(t, "mie: StaticConfig is only supported in directory mode", func() {
		New().Static("/a", fsys, "a.txt", StaticConfig{Fallback: "index.html"})
	})
	mustPanicWith(t, "mie: Static directory pattern must not contain wildcards", func() {
		New().Group("/tenants/{id}").Static("/static", fsys, "")
	})
	mustPanicWith(t, "mie: Static directory pattern must not contain wildcards", func() {
		New().Static("/{$}", fsys, "")
	})
}

func TestRouterStaticEdgeCases(t *testing.T) {
	fsys := fstest.MapFS{
		"app.js":          {Data: []byte("js")},
		"assets/icon.txt": {Data: []byte("icon")},
	}

	// 1. 非根 Group 下空 pattern：GET /api/app.js 200，GET /api 307 -> /api/。
	r := New()
	r.Group("/api").Static("", fsys, "")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/app.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Fatalf("GET /api/app.js: status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api", nil))
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/api/" {
		t.Fatalf("GET /api: status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. 目录模式下缺失文件返回 FileServerFS 的 404，不触发 NoMatchHandler。
	noMatchCalled := false
	r2 := New(Config{NoMatchHandler: func(*Ctx) error {
		noMatchCalled = true
		return nil
	}})
	r2.Static("/static", fsys, "")
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/missing.js", nil))
	if rec.Code != http.StatusNotFound || noMatchCalled {
		t.Fatalf("GET /static/missing.js: status=%d noMatchCalled=%v", rec.Code, noMatchCalled)
	}

	// 3. 单文件模式方法约束：HEAD 200 空体，POST 405。
	r3 := New()
	r3.Static("/favicon.ico", fsys, "assets/icon.txt")
	rec = httptest.NewRecorder()
	r3.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/favicon.ico", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /favicon.ico: status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	r3.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/favicon.ico", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /favicon.ico: status=%d, want 405", rec.Code)
	}

	// 4. 同层 r.Use 锁定非 struct{} IN 时 Static 应 panic，派生 Group 后可正常挂载。
	r4 := New()
	r4.Use(func(c *Ctx, _ routerInput) error { return c.Next() })
	mustPanicWith(t, "does not match middleware input", func() {
		r4.Static("/static", fsys, "")
	})
	r4.Group("/pub").Static("/static", fsys, "")
	rec = httptest.NewRecorder()
	r4.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/pub/static/app.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Fatalf("GET /pub/static/app.js: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestRouterStaticIndexHTMLAndEncodedPrefix(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":              {Data: []byte("root")},
		"home.html":               {Data: []byte("<h1>home</h1>")},
		"app.js":                  {Data: []byte("console.log(1)")},
		"sub/index.html":          {Data: []byte("sub")},
		"valid.seg/bad%zz/app.js": {Data: []byte("shadow")},
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		wantPath, wantRaw := c.R.URL.Path, c.R.URL.RawPath
		err := c.Next()
		if c.R.URL.Path != wantPath || c.R.URL.RawPath != wantRaw {
			t.Errorf("Static mutated c.R.URL: got (%q, %q), want (%q, %q)",
				c.R.URL.Path, c.R.URL.RawPath, wantPath, wantRaw)
		}
		return err
	})
	r.Static("/docs/index.html", fsys, "home.html")
	r.Static("/index.html", fsys, "home.html")
	r.Static("/v1.0", fsys, "")
	r.Static("/v2%2E0", fsys, "")
	r.Static("/a%2Fb", fsys, "")
	r.Static("/valid%2Eseg/bad%zz", fsys, "")

	for _, target := range []string{"/docs/index.html", "/index.html"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "<h1>home</h1>" {
			t.Fatalf("GET %s: status=%d body=%q, want 200 <h1>home</h1>", target, rec.Code, rec.Body.String())
		}
	}

	for _, target := range []string{
		"/v1.0/app.js", "/v1%2E0/app.js", "/v2.0/app.js", "/v2%2E0/app.js",
		"/a%2Fb/app.js", "/valid%2Eseg/bad%25zz/app.js", "/valid.seg/bad%25zz/app.js",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "console.log(1)" {
			t.Fatalf("GET %s: status=%d body=%q, want 200 console.log(1)", target, rec.Code, rec.Body.String())
		}
	}

	for _, target := range []string{"/v1%2E0/", "/v2%2E0/", "/a%2Fb/", "/valid%2Eseg/bad%25zz/"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "root" {
			t.Fatalf("GET %s: status=%d body=%q, want 200 root", target, rec.Code, rec.Body.String())
		}
	}

	for _, target := range []string{"/v1%2E0/sub%2Findex.html", "/a%2Fb/sub%2Findex.html"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: status=%d, want 404", target, rec.Code)
		}
	}
}

type permDeniedFS struct {
	fsys   fs.FS
	denied string
	err    error
}

func (p permDeniedFS) Open(name string) (fs.File, error) {
	if name == p.denied {
		if p.err != nil {
			return nil, p.err
		}
		return nil, fs.ErrPermission
	}
	return p.fsys.Open(name)
}

// statOKOpenDeniedFS 模拟 Stat 成功但 Open 返回 ErrPermission 的场景（如 0755 目录下的 000 index.html）。
type statOKOpenDeniedFS struct {
	fsys   fs.FS
	denied string
}

func (s statOKOpenDeniedFS) Stat(name string) (fs.FileInfo, error) { return fs.Stat(s.fsys, name) }
func (s statOKOpenDeniedFS) Open(name string) (fs.File, error) {
	if name == s.denied {
		return nil, fs.ErrPermission
	}
	return s.fsys.Open(name)
}

func TestRouterStaticBrowseAndFallback(t *testing.T) {
	// 1. 默认禁用目录列表：无 index.html 的根目录和子目录均返回 404，有 index.html 的正常返回 200；
	// 同名 index.html 目录不泄露目录列表。
	dirFS := fstest.MapFS{
		"app.js":                      {Data: []byte("js")},
		"sub/hello.txt":               {Data: []byte("hello")},
		"withidx/index.html":          {Data: []byte("<h1>idx</h1>")},
		"diridx/index.html/nested.go": {Data: []byte("x")},
	}

	r := New()
	r.Static("/closed", dirFS, "")
	r.Static("/open", dirFS, "", StaticConfig{Browse: true})

	for _, tc := range []struct {
		path     string
		status   int
		contains string
	}{
		{"/closed/", http.StatusNotFound, ""},
		{"/closed/sub/", http.StatusNotFound, ""},
		{"/closed/sub", http.StatusNotFound, ""},
		{"/closed/diridx/", http.StatusNotFound, ""},
		{"/closed/withidx/", http.StatusOK, "<h1>idx</h1>"},
		{"/closed/app.js", http.StatusOK, "js"},
		{"/open/", http.StatusOK, "app.js"},
		{"/open/sub/", http.StatusOK, "hello.txt"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("GET %s: status=%d, want %d (body=%q)", tc.path, rec.Code, tc.status, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("GET %s: body=%q, want substring %q", tc.path, rec.Body.String(), tc.contains)
		}
	}

	// 2. SPA Fallback 模式：已有文件原样返回，缺失路径与无 index.html 的子目录回退到 Fallback，
	// 缺失的 */index.html 路径不触发 301 重定向，原始 c.R.URL 不被改写，权限错误返回 403 不误回退。
	spaFS := permDeniedFS{
		fsys: fstest.MapFS{
			"index.html":    {Data: []byte("<h1>SPA</h1>")},
			"app.html":      {Data: []byte("<h1>APP</h1>")},
			"assets/app.js": {Data: []byte("bundle")},
			"empty/a.txt":   {Data: []byte("a")},
		},
		denied: "secret.txt",
	}

	rSPA := New()
	rSPA.Use(func(c *Ctx, _ struct{}) error {
		wantPath, wantRaw := c.R.URL.Path, c.R.URL.RawPath
		err := c.Next()
		if err != nil {
			t.Errorf("Static returned non-nil error for %s: %v", c.R.URL.Path, err)
		}
		if c.R.URL.Path != wantPath || c.R.URL.RawPath != wantRaw {
			t.Errorf("Fallback mutated c.R.URL: got (%q, %q), want (%q, %q)",
				c.R.URL.Path, c.R.URL.RawPath, wantPath, wantRaw)
		}
		return err
	})
	rSPA.Static("/app", spaFS, "", StaticConfig{Fallback: "index.html"})
	rSPA.Static("/custom", spaFS, "", StaticConfig{Fallback: "app.html"})
	rSPA.Static("/browse-spa", spaFS, "", StaticConfig{Browse: true, Fallback: "index.html"})
	rSPA.Static("/broken", spaFS, "", StaticConfig{Fallback: "missing.html"})
	rSPA.Static("/dir-fb", spaFS, "", StaticConfig{Fallback: "empty"})
	rSPA.Static("/dot-fb", spaFS, "", StaticConfig{Fallback: "."})
	rSPA.Static("/file-is-dir", spaFS, "empty")

	for _, tc := range []struct {
		method   string
		path     string
		accept   string
		status   int
		contains string
	}{
		{http.MethodGet, "/app/", "", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/assets/app.js", "", http.StatusOK, "bundle"},
		{http.MethodGet, "/app/users/42", "text/html,application/xhtml+xml", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/users/42", "TEXT/HTML", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodHead, "/app/users/42", "text/html", http.StatusOK, ""},
		{http.MethodGet, "/app/api/typo", "application/json", http.StatusNotFound, ""},
		{http.MethodGet, "/app/assets/missing.js", "", http.StatusNotFound, ""},
		{http.MethodGet, "/app/empty", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/empty/", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/missing/index.html", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/secret.txt", "text/html", http.StatusForbidden, ""},
		{http.MethodGet, "/custom/dashboard", "text/html", http.StatusOK, "<h1>APP</h1>"},
		{http.MethodGet, "/browse-spa/empty/", "", http.StatusOK, "a.txt"},
		{http.MethodGet, "/browse-spa/users/42", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/broken/users/42", "text/html", http.StatusNotFound, ""},
		{http.MethodGet, "/dir-fb/users/42", "text/html", http.StatusNotFound, ""},
		{http.MethodGet, "/dot-fb/users/42", "text/html", http.StatusNotFound, ""},
		{http.MethodGet, "/file-is-dir", "", http.StatusNotFound, ""},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		rSPA.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s %s: status=%d, want %d (body=%q)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("%s %s: body=%q, want substring %q", tc.method, tc.path, rec.Body.String(), tc.contains)
		}
		if tc.method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s: expected empty body, got %q", tc.path, rec.Body.String())
		}
	}

	// SPA 回退分支必须带 Vary: Accept（无论 200 还是 404），且支持多行 Accept；已存在静态资源不加 Vary。
	for _, tc := range []struct {
		path     string
		accepts  []string
		status   int
		wantVary string
	}{
		{"/app/assets/app.js", nil, http.StatusOK, ""},
		{"/app/users/42", []string{"application/xhtml+xml", "text/html"}, http.StatusOK, HeaderAccept},
		{"/app/api/typo", []string{"application/json"}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{`application/json; profile="text/html"`}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{"application/vnd.text/html+json"}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{"text/html; charset=utf-8"}, http.StatusOK, HeaderAccept},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		for _, a := range tc.accepts {
			req.Header.Add(HeaderAccept, a)
		}
		rSPA.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Header().Get(HeaderVary) != tc.wantVary {
			t.Fatalf("GET %s accepts=%q: status=%d Vary=%q, want %d %q", tc.path, tc.accepts, rec.Code, rec.Header().Get(HeaderVary), tc.status, tc.wantVary)
		}
	}

	// 3. index.html 不可读时不回退目录列表，Stat 权限/IO 错误按 403/500 透传而非伪装 404 或 SPA。
	docsBase := fstest.MapFS{
		"index.html":      {Data: []byte("<h1>SPA</h1>")},
		"docs/index.html": {Data: []byte("<h1>docs</h1>")},
		"docs/secret.txt": {Data: []byte("secret")},
	}
	statOKFS := statOKOpenDeniedFS{fsys: docsBase, denied: "docs/index.html"}
	statPermFS := permDeniedFS{fsys: docsBase, denied: "docs/index.html"}
	statIOFS := permDeniedFS{fsys: docsBase, denied: "docs/index.html", err: errors.New("disk io")}

	rErr := New()
	rErr.Static("/closed", statOKFS, "")
	rErr.Static("/spa", statOKFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/perm-closed", statPermFS, "")
	rErr.Static("/perm-spa", statPermFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/io-closed", statIOFS, "")

	for _, tc := range []struct {
		path   string
		accept string
		status int
	}{
		{"/closed/docs/", "", http.StatusForbidden},
		{"/closed/docs", "", http.StatusMovedPermanently},
		{"/spa/docs/", "text/html", http.StatusForbidden},
		{"/perm-closed/docs/", "", http.StatusForbidden},
		{"/perm-spa/docs/", "text/html", http.StatusForbidden},
		{"/perm-spa/docs/", "application/json", http.StatusForbidden},
		{"/io-closed/docs/", "", http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		rErr.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("GET %s accept=%q: status=%d, want %d (body=%q)", tc.path, tc.accept, rec.Code, tc.status, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "secret.txt") || strings.Contains(rec.Body.String(), "<h1>SPA</h1>") {
			t.Fatalf("GET %s leaked listing or SPA fallback: %q", tc.path, rec.Body.String())
		}
	}
}
