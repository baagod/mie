package mie

import (
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type bindSources struct {
	ID     int     `path:"id"`
	Page   int     `form:"page"`
	Trace  string  `header:"X-Trace-Id"`
	Active bool    `form:"active"`
	Ratio  float64 `form:"ratio"`
	Count  uint    `form:"count"`
	Limit  *int    `form:"limit"`
}

func TestBindPathQueryHeader(t *testing.T) {
	var got bindSources
	r := New()
	r.Get("/items/{id}", func(c *Ctx, in bindSources) error {
		got = in
		return nil
	})

	rec := doReq(r, http.MethodGet, "/items/42?page=3&active=true&ratio=0.5&count=7&limit=9", nil, "X-Trace-Id", "t-1")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got.ID != 42 || got.Page != 3 || got.Trace != "t-1" || !got.Active || got.Ratio != 0.5 || got.Count != 7 {
		t.Fatalf("bound = %+v", got)
	}
	if got.Limit == nil || *got.Limit != 9 {
		t.Fatalf("Limit = %v, want 9", got.Limit)
	}
}

func TestBindMissingSourceKeepsZero(t *testing.T) {
	var got bindSources
	r := New()
	r.Get("/items/{id}", func(c *Ctx, in bindSources) error {
		got = in
		return nil
	})

	doGet(r, "/items/7")

	if got.ID != 7 || got.Page != 0 || got.Trace != "" || got.Active || got.Limit != nil {
		t.Fatalf("bound = %+v", got)
	}
}

func TestBindJSONContentTypeWithParams(t *testing.T) {
	for _, ct := range []string{
		MIMEJSON + "; charset=utf-8",
		"Application/JSON",
	} {
		t.Run(ct, func(t *testing.T) {
			var got bodyIn
			r := New()
			r.Post("/users", func(c *Ctx, in bodyIn) error {
				got = in
				return nil
			})

			doReq(r, http.MethodPost, "/users", strings.NewReader(`{"name":"alice"}`), HeaderContentType, ct)

			if got.Name != "alice" {
				t.Fatalf("CT %q: Name = %q, want alice", ct, got.Name)
			}
		})
	}
}

func TestBindLocationOverridesBody(t *testing.T) {
	type in struct {
		ID int `path:"id" json:"id"`
	}
	for _, tc := range []struct{ name, body string }{
		{"location last", `{"id":999}`},
		{"path fills key omitted by body", `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got in
			r := New()
			r.Post("/items/{id}", func(c *Ctx, v in) error { got = v; return nil })
			doJSON(r, http.MethodPost, "/items/7", tc.body)
			if got.ID != 7 {
				t.Fatalf("ID = %d, want 7", got.ID)
			}
		})
	}
}

func TestBindPointerIN(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}

	var got *in
	r := New()
	r.Post("/ptr", func(c *Ctx, v *in) error {
		got = v
		return nil
	})

	doJSON(r, http.MethodPost, "/ptr", `{"name":"bob"}`)

	if got == nil || got.Name != "bob" {
		t.Fatalf("bound = %+v, want 非 nil 且 Name=bob", got)
	}
}

func TestBindBodyDecoderReceivesPointer(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}

	var got *in
	var target reflect.Type
	r := New(Config{Codecs: Codecs{JSON: Codec{Decode: func(b []byte, v any) error {
		target = reflect.TypeOf(v)
		return nil
	}}}})
	r.Post("/ptr", func(c *Ctx, v *in) error {
		got = v
		return nil
	})

	doJSON(r, http.MethodPost, "/ptr", `null`)

	if want := reflect.TypeFor[*in](); target != want {
		t.Fatalf("decoder in = %v, want %v", target, want)
	}
	if got == nil {
		t.Fatal("null body 时 *IN 仍应分配")
	}
}

func TestBindPointerINWithNullBodyIsAllocated(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}

	var got *in
	r := New()
	r.Post("/ptr", func(c *Ctx, v *in) error {
		got = v
		return nil
	})

	rec := doJSON(r, http.MethodPost, "/ptr", `null`)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got == nil || got.Name != "" {
		t.Fatalf("got = %+v, want 非 nil 零值", got)
	}
}

func TestBindNonStructIN(t *testing.T) {
	r := New()
	r.Post("/sum", func(_ *Ctx, in []int) int {
		n := 0
		for _, v := range in {
			n += v
		}
		return n
	})
	r.Post("/ptr", func(_ *Ctx, in *[]int) int {
		n := 0
		for _, v := range *in {
			n += v
		}
		return n
	})

	for _, path := range []string{"/sum", "/ptr"} {
		rec := doJSON(r, http.MethodPost, path, `[1,2,3]`)

		if rec.Code != http.StatusOK || rec.Body.String() != "6" {
			t.Fatalf("%s status=%d body=%q, want 200 6", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
			t.Fatalf("%s Content-Type = %q, want %q", path, got, MIMEJSON)
		}
	}
}

func TestBindNonStructINRequiresJSONContentType(t *testing.T) {
	r := New()
	r.Post("/echo", func(_ *Ctx, in string) string {
		return in
	})

	rec := doReq(r, http.MethodPost, "/echo", strings.NewReader(`"hi"`), HeaderContentType, "text/plain")

	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status=%d, want 415（CT 不是 JSON 不解析）", rec.Code)
	}
}

func TestBindEmptyBodyKeepsZero(t *testing.T) {
	var got bodyIn
	r := New()
	r.Post("/empty", func(c *Ctx, in bodyIn) error {
		got = in
		return nil
	})

	rec := doReq(r, http.MethodPost, "/empty", nil, HeaderContentType, MIMEJSON)

	if rec.Code != http.StatusOK || got.Name != "" {
		t.Fatalf("status=%d bound=%+v, want 200 与零值", rec.Code, got)
	}
}

func TestBindNestedStructBody(t *testing.T) {
	type profile struct {
		Name string `json:"name"`
	}
	type in struct {
		Profile profile  `json:"profile"`
		Tags    []string `json:"tags"`
	}

	r := New()
	r.Post("/nested", func(c *Ctx, v in) string {
		return v.Profile.Name + "|" + strings.Join(v.Tags, ",")
	})

	rec := doJSON(r, http.MethodPost, "/nested", `{"profile":{"name":"alice"},"tags":["a","b"]}`)

	if rec.Code != http.StatusOK || rec.Body.String() != "alice|a,b" {
		t.Fatalf("status/body = %d/%q, want 200 with alice|a,b", rec.Code, rec.Body.String())
	}
}

func TestBindPathInputStillDecodesBody(t *testing.T) {
	type in struct {
		ID   int    `path:"id"`
		Name string `json:"name"`
	}

	var got in
	r := New()
	r.Post("/items/{id}", func(c *Ctx, v in) string {
		got = v
		return v.Name
	})

	rec := doJSON(r, http.MethodPost, "/items/7", `{"name":"alice"}`)

	if rec.Code != http.StatusOK || rec.Body.String() != "alice" {
		t.Fatalf("status/body = %d/%q, want 200/alice", rec.Code, rec.Body.String())
	}
	if got.ID != 7 || got.Name != "alice" {
		t.Fatalf("bound = %+v, want ID=7 Name=alice", got)
	}
}

func TestBindConversionErrorGoesThroughErrorHandler(t *testing.T) {
	var seen error
	r := New(Config{ErrorHandler: func(c *Ctx, err error) error {
		seen = err
		return err
	}})
	r.Get("/list", func(c *Ctx, in bindSources) error {
		return nil
	})

	rec := doGet(r, "/list?page=abc")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := rec.Body.String(); !strings.Contains(got, "bind: form.page") {
		t.Fatalf("body = %q, want 来源与字段名", got)
	}

	var e *Error
	if !errors.As(seen, &e) || e.Status != http.StatusBadRequest {
		t.Fatalf("ErrorHandler 收到 %v, want *Error 400", seen)
	}
}

func TestBindSkipsUnexportedAndEmptyTags(t *testing.T) {
	type in struct {
		ID    int    `path:"id"`
		id    int    `path:"id"` // 未导出：带 tag 也跳过
		Empty int    `form:""`   // 空 tag：等同没写
		Name  string `json:"name"`
	}

	var got in
	r := New()
	r.Post("/items/{id}", func(c *Ctx, v in) error {
		got = v
		return nil
	})

	doJSON(r, http.MethodPost, "/items/7?Empty=9", `{"name":"alice"}`)

	if got.ID != 7 || got.id != 0 || got.Empty != 0 || got.Name != "alice" {
		t.Fatalf("got = %+v, want ID=7 id=0 Empty=0 Name=alice", got)
	}
}

// 锁定：缓存按 IN 类型分槽——中间件写下的那份不会被处理器换一种类型绑定顶掉。
func TestBindCacheIsPerInputType(t *testing.T) {
	type nameIn struct {
		Name string `header:"X-Name"`
	}
	type idIn struct {
		ID int `header:"X-Id"`
	}

	var gotID int
	var gotName string

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		var id idIn
		if err := c.Bind(&id); err != nil {
			return err
		}
		c.R.Header.Set("X-Id", "5")
		c.R.Header.Set("X-Name", "fresh")
		return c.Next()
	})
	r.Get("/multi", func(c *Ctx, in nameIn) error {
		var again idIn
		if err := c.Bind(&again); err != nil {
			return err
		}
		gotID, gotName = again.ID, in.Name
		return nil
	})

	doGet(r, "/multi", "X-Id", "9", "X-Name", "original")

	if gotID != 9 {
		t.Fatalf("idIn = %d, want 9（处理器读到中间件缓存的那份）", gotID)
	}
	if gotName != "fresh" {
		t.Fatalf("nameIn = %q, want fresh（处理器是最后一环，不缓存，读当前请求）", gotName)
	}
}

// 锁定：缓存键是 IN 的类型身份，不是缓存值的动态类型——接口 IN 不能命中别的类型那份。
func TestBindCacheKeyIsInputType(t *testing.T) {
	type idIn struct {
		ID int `header:"X-Id"`
	}

	var got any = idIn{}
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		var id idIn
		if err := c.Bind(&id); err != nil {
			return err
		}
		return c.Next()
	})
	r.Get("/any", func(c *Ctx, in any) error {
		got = in
		return nil
	})

	doGet(r, "/any", "X-Id", "9")

	if got != nil {
		t.Fatalf("in = %#v, want nil（any 不应读到 idIn 的缓存）", got)
	}
}

// 锁定：缓存只由链上还有后续环节的那次 Bind 写入。
// 中间件里重复 Bind 冻结在第一次的结果；处理器再 Bind 重新读请求（body 仍走 Body 缓存）。
func TestBindCachesOnlyBeforeLastHandler(t *testing.T) {
	type in struct {
		ID int `header:"X-Id"`
	}

	t.Run("middleware freezes", func(t *testing.T) {
		var second int
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			var first in
			if err := c.Bind(&first); err != nil {
				return err
			}
			c.R.Header.Set("X-Id", "5")

			var again in
			if err := c.Bind(&again); err != nil {
				return err
			}
			second = again.ID
			return c.Next()
		})
		r.Get("/cached", func(c *Ctx, v in) int { return v.ID })

		rec := doReq(r, http.MethodGet, "/cached", nil, "X-Id", "9")

		if second != 9 {
			t.Fatalf("中间件第二次 Bind = %d, want 9", second)
		}
		if rec.Body.String() != "9" {
			t.Fatalf("body = %q, want 9（处理器读到中间件缓存的那份）", rec.Body.String())
		}
	})

	t.Run("handler rebinds", func(t *testing.T) {
		r := New()
		r.Get("/rebind", func(c *Ctx, v in) (res Result[int]) {
			c.R.Header.Set("X-Id", "7")

			var again in
			if err := c.Bind(&again); err != nil {
				return *res.With(0, err)
			}
			return *res.With(v.ID*10 + again.ID)
		})

		rec := doReq(r, http.MethodGet, "/rebind", nil, "X-Id", "9")
		if rec.Code != http.StatusOK || rec.Body.String() != "97" {
			t.Fatalf("status/body = %d/%q, want 200 with 97", rec.Code, rec.Body.String())
		}
	})
}

func TestConcurrentFirstRequest(t *testing.T) {
	type in struct {
		ID int `form:"id"`
	}

	r := New()
	r.Get("/c", func(c *Ctx, v in) int { return v.ID })

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			rec := doGet(r, "/c?id=7")
			if rec.Code != http.StatusOK || rec.Body.String() != "7" {
				t.Errorf("status/body = %d/%q, want 200/\"7\"", rec.Code, rec.Body.String())
			}
		})
	}
	wg.Wait()
}

// 锁定：同一结构体多个字段绑定同名 form 参数时共享同一份值。
func TestDuplicateBindingSharesValue(t *testing.T) {
	type in struct {
		A int `form:"page"`
		B int `form:"page"`
	}

	r := New()
	r.Get("/dup", func(c *Ctx, v in) int { return v.A*10 + v.B })

	rec := doGet(r, "/dup?page=1")
	if rec.Code != http.StatusOK || rec.Body.String() != "11" {
		t.Fatalf("status/body = %d/%q, want 200 with 11", rec.Code, rec.Body.String())
	}
}

type bindErrorText struct{}

func (bindErrorText) UnmarshalText([]byte) error {
	return Status422UnprocessableEntity("bad value")
}

// 锁定：绑定错误本身是框架 *Error 时保留状态码，不被统一改成 400。
func TestBindKeepsFrameworkError(t *testing.T) {
	type in struct {
		Value bindErrorText `form:"value"`
	}

	var seen error
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error {
		seen = err
		return err
	}})
	r.Post("/form", func(_ *Ctx, _ in) error { return nil })

	rec := doReq(r, http.MethodPost, "/form", strings.NewReader("value=x"), HeaderContentType, MIMEFormURLEncoded)

	e, ok := errors.AsType[*Error](seen)
	if !ok || e.Status != http.StatusUnprocessableEntity || rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("err = %v, status = %d, want *Error 422", seen, rec.Code)
	}
}

// 锁定：纯 Body 指针入参（*T）命中预缓存空方案时，遇 GET / 空 body 仍拿到非 nil 指针。
func TestBindPointerBodyOnlyIsNonNilOnEmptyRequest(t *testing.T) {
	type bodyOnly struct {
		Name string `json:"name"`
	}

	app := New()
	app.Get("/get", func(_ *Ctx, in *bodyOnly) string {
		if in == nil {
			t.Error("GET: pointer IN is nil")
		}
		return "ok"
	})
	app.Post("/post", func(_ *Ctx, in *bodyOnly) string {
		if in == nil {
			t.Error("POST empty: pointer IN is nil")
		}
		return "ok"
	})

	for _, mp := range [][2]string{{http.MethodGet, "/get"}, {http.MethodPost, "/post"}} {
		rec := doReq(app, mp[0], mp[1], nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s status = %d, want 200", mp[0], mp[1], rec.Code)
		}
	}
}

// 锁定：路由主 IN 与手调 c.Bind(&other) 不同时，route.plan 返回 nil 并正确回落查表绑定 other。
func TestBindManualDifferentTypeFallsBackFromRoutePlan(t *testing.T) {
	type mainIn struct {
		Name string `json:"name"`
	}
	type extraIn struct {
		Tag string `header:"X-Tag"`
	}

	app := New()
	app.Post("/mixed", func(c *Ctx, in mainIn) string {
		var ex extraIn
		if err := c.Bind(&ex); err != nil {
			t.Fatalf("manual Bind(&ex) err = %v", err)
		}
		return in.Name + ":" + ex.Tag
	})

	rec := doJSON(app, http.MethodPost, "/mixed", `{"name":"alice"}`, "X-Tag", "vip")

	if rec.Code != http.StatusOK || rec.Body.String() != "alice:vip" {
		t.Fatalf("got (%d, %q), want (200, %q)", rec.Code, rec.Body.String(), "alice:vip")
	}
}

// 锁定：纯 Body 路由下手动调用 c.Bind(nil)（中间件、handler 及命中缓存后）均返回 400，不 panic 也不静默成功。
func TestBindNilDestinationReturns400OnBodyOnlyRoute(t *testing.T) {
	type bodyOnly struct {
		Name string `json:"name"`
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		if e, ok := errors.AsType[*Error](err); !ok || e.Status != http.StatusBadRequest {
			t.Fatalf("Bind(nil) err = %v, want *Error 400", err)
		}
	}
	for _, tc := range []struct {
		name  string
		path  string
		setup func(*testing.T, *App)
	}{
		{"middleware", "/mw", func(t *testing.T, app *App) {
			app.Use(func(c *Ctx, _ struct{}) error { check(t, c.Bind[bodyOnly](nil)); return c.Next() })
			app.Post("/mw", func(*Ctx, bodyOnly) string { return "ok" })
		}},
		{"handler", "/h", func(t *testing.T, app *App) {
			app.Post("/h", func(c *Ctx, _ bodyOnly) string { check(t, c.Bind[bodyOnly](nil)); return "ok" })
		}},
		{"cached", "/api/cached", func(t *testing.T, app *App) {
			g := app.Group("/api")
			g.Use(func(c *Ctx, _ bodyOnly) error { return c.Next() })
			g.Post("/cached", func(c *Ctx, _ bodyOnly) string { check(t, c.Bind[bodyOnly](nil)); return "ok" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := New()
			tc.setup(t, app)
			if rec := doReq(app, http.MethodPost, tc.path, nil); rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
		})
	}
}

func TestBindDuration(t *testing.T) {
	t.Run("Ctx.Form", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/form?timeout=2s&bad=100",
			strings.NewReader("timeout=300ms&formOnly=250ms"))
		req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
		c := newTestCtx(httptest.NewRecorder(), req)

		if got := c.Form[time.Duration]("timeout"); got != 2*time.Second {
			t.Fatalf("query 优先: Form[time.Duration] = %s, want 2s", got)
		}
		if got := c.Form[time.Duration]("bad"); got != 0 {
			t.Fatalf("非法纯数字: Form[time.Duration] = %s, want 0", got)
		}
		if got := c.Form[time.Duration]("formOnly"); got != 250*time.Millisecond {
			t.Fatalf("仅 form: Form[time.Duration] = %s, want 250ms", got)
		}
	})

	t.Run("Ctx.Bind", func(t *testing.T) {
		type durationIn struct {
			Timeout time.Duration `form:"timeout"`
		}

		t.Run("success", func(t *testing.T) {
			var got durationIn
			r := New()
			r.Get("/d", func(_ *Ctx, in durationIn) error {
				got = in
				return nil
			})

			rec := doGet(r, "/d?timeout=5s")
			if rec.Code != http.StatusOK || got.Timeout != 5*time.Second {
				t.Fatalf("status/Timeout = %d/%s, want 200/5s", rec.Code, got.Timeout)
			}
		})

		t.Run("invalid", func(t *testing.T) {
			called := false
			r := New()
			r.Get("/d", func(_ *Ctx, _ durationIn) error {
				called = true
				return nil
			})

			rec := doGet(r, "/d?timeout=5000")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %q)", rec.Code, rec.Body.String())
			}
			if got := rec.Body.String(); !strings.Contains(got, "bind: form.timeout:") {
				t.Fatalf("body = %q, want bind: form.timeout:", got)
			}
			if called {
				t.Fatal("invalid duration still called handler")
			}
		})
	})
}

type RoutePageQuery struct {
	Page int `form:"page" json:"page"`
	Size int `form:"size" json:"size"`
}

type routeUnexpPtr struct {
	Token string `header:"X-Token"`
}

type RouteUpload struct {
	Doc *multipart.FileHeader `form:"doc"`
}

func TestEmbeddedStructBindBodyOverrideAndPoolReuse(t *testing.T) {
	type in struct {
		*RoutePageQuery
		Name string `json:"name"`
	}

	r := New()
	r.Post("/search", func(c *Ctx, req in) string {
		if req.RoutePageQuery == nil {
			return fmt.Sprintf("nil:%s", req.Name)
		}
		return fmt.Sprintf("%d/%d:%s", req.Page, req.Size, req.Name)
	})

	// 1. JSON 预分配嵌入指针，URL 仅覆盖 page，size 保持 JSON 原值。
	rec1 := doJSON(r, http.MethodPost, "/search?page=9", `{"page":1,"size":50,"name":"alice"}`)
	if rec1.Code != http.StatusOK || rec1.Body.String() != "9/50:alice" {
		t.Fatalf("req1 = %d %q, want 200 9/50:alice", rec1.Code, rec1.Body.String())
	}

	// 2. 紧接着复用池化对象：无嵌入参数且 JSON 不含嵌入字段，嵌入指针必须为 nil（无跨请求残留）。
	rec2 := doJSON(r, http.MethodPost, "/search", `{"name":"bob"}`)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "nil:bob" {
		t.Fatalf("req2 = %d %q, want 200 nil:bob", rec2.Code, rec2.Body.String())
	}
}

func TestRouterPanicsOnInvalidEmbeddedStruct(t *testing.T) {
	t.Run("diamond conflict panics at registration", func(t *testing.T) {
		type common struct {
			Page int `form:"page"`
		}
		type a struct{ common }
		type b struct{ common }
		type in struct {
			a
			b
		}
		mustPanicWith(t, "ambiguous embedded field", func() {
			New().Get("/bad", func(c *Ctx, _ in) string { return "" })
		})
	})

	t.Run("unexported pointer with positional tag panics at registration", func(t *testing.T) {
		type in struct {
			*routeUnexpPtr
		}
		mustPanicWith(t, "unexported embedded pointer struct cannot bind", func() {
			New().Get("/bad-unexp", func(c *Ctx, _ in) string { return "" })
		})
	})
}

func TestJSONCannotForgeMultipartFileHeader(t *testing.T) {
	type in struct {
		*RouteUpload
		Avatar *multipart.FileHeader `form:"avatar"`
		Name   string                `json:"name"`
	}

	r := New()
	r.Post("/upload", func(c *Ctx, req in) string {
		hasAvatar := req.Avatar != nil
		hasDoc := req.RouteUpload != nil && req.Doc != nil
		return fmt.Sprintf("name=%s,avatar=%v,doc=%v", req.Name, hasAvatar, hasDoc)
	})

	body := `{"name":"alice","Avatar":{"Filename":"fake.png","Size":10},"RouteUpload":{"Doc":{"Filename":"evil.pdf","Size":20}}}`
	rec := doJSON(r, http.MethodPost, "/upload", body)
	if rec.Code != http.StatusOK || rec.Body.String() != "name=alice,avatar=false,doc=false" {
		t.Fatalf("resp = %d %q, want 200 name=alice,avatar=false,doc=false", rec.Code, rec.Body.String())
	}
}
