package mie

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/baagod/mie/internal/xhttp"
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
	g := r.Group("/api")
	g.Use(func(c *Ctx, in *routerInput) error {
		in.Name = "rewritten"
		return c.Next()
	})
	g.Get("/ptr", func(c *Ctx, in *routerInput) string { return in.Name })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/ptr?name=bob", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "rewritten" {
		t.Fatalf("status = %d, body = %s, want 200 and rewritten", rec.Code, rec.Body.String())
	}
}

// 值 IN 是快照：中间件改自己的参数不会传下去，处理器仍看到首次绑定的值。
func TestUseValueInputIsSnapshot(t *testing.T) {
	r := New()
	g := r.Group("/api")
	g.Use(func(c *Ctx, in routerInput) error {
		in.Name = "rewritten"
		return c.Next()
	})
	g.Get("/val", func(c *Ctx, in routerInput) string { return in.Name })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/val?name=bob", nil))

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
	g := r.Group("/api")
	g.Use(func(c *Ctx, _ routerInput) error { return c.Next() })

	mustPanicWith(t, "does not match middleware input", func() {
		g.Get("/users", func(_ *Ctx, in otherInput) otherInput { return in })
	})
}

func TestUseInputConflictPanics(t *testing.T) {
	r := New()
	g := r.Group("/api")
	g.Use(func(c *Ctx, _ routerInput) error { return c.Next() })

	mustPanicWith(t, "conflicts with", func() {
		g.Use(func(c *Ctx, _ otherInput) error { return c.Next() })
	})
}

func TestRootUseTypedInputPanics(t *testing.T) {
	r := New()
	mustPanicWith(t, "root App.Use does not support input binding", func() {
		r.Use(func(c *Ctx, _ routerInput) error { return c.Next() })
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
		{"router-route", func(a *App) { a.Get[struct{}, string]("/nil", nil) }, "Handle requires a non-empty method without spaces or tabs and a non-nil HandlerFunc"},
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
	g := r.Group("/v1")
	g.Use(func(c *Ctx, in routerInput) error {
		seen = in.Name
		return c.Next()
	})

	g.Group("/api").Get("/x", func(_ *Ctx, in otherInput) otherInput { return in })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/x?id=7&name=bob", nil))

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
			New().Group("/api").Use(func(c *Ctx, _ badField) error { return c.Next() })
		}},
		{"multi-level pointer", func() {
			New().Group("/api").Use(func(c *Ctx, _ **routerInput) error { return c.Next() })
		}},
		{"invalid cookie name", func() {
			New().Group("/api").Use(func(c *Ctx, _ badCookie) error { return c.Next() })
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
			New().Group("/api").Use(func(c *Ctx, _ dup) error { return c.Next() })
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
	for _, method := range []string{"", " ", "\t", " GET", "GET ", "GE T", "GE\tT"} {
		mustPanicWith(t, "mie: Handle requires a non-empty method", func() {
			New().Handle(method, "/users", routerOK)
		})
	}
}

func TestQueryRoute(t *testing.T) {
	type searchIn struct {
		Keyword string `json:"keyword" form:"keyword"`
	}

	r := New()
	r.Query("/search", func(_ *Ctx, in searchIn) string {
		return in.Keyword
	})

	t.Run("json body", func(t *testing.T) {
		req := httptest.NewRequest(xhttp.MethodQuery, "/search", strings.NewReader(`{"keyword":"mie"}`))
		req.Header.Set("Content-Type", MIMEJSON)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "mie" {
			t.Fatalf("QUERY json: status = %d, body = %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("form body", func(t *testing.T) {
		req := httptest.NewRequest(xhttp.MethodQuery, "/search", strings.NewReader("keyword=cors"))
		req.Header.Set("Content-Type", MIMEFormURLEncoded)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "cors" {
			t.Fatalf("QUERY form: status = %d, body = %q", rec.Code, rec.Body.String())
		}
	})
}
