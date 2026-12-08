package mie

import (
	"bytes"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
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

	req := httptest.NewRequest(http.MethodGet, "/items/42?page=3&active=true&ratio=0.5&count=7&limit=9", nil)
	req.Header.Set("X-Trace-Id", "t-1")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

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

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/items/7", nil))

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

			req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"name":"alice"}`))
			req.Header.Set(HeaderContentType, ct)
			r.ServeHTTP(httptest.NewRecorder(), req)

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

	t.Run("location last", func(t *testing.T) {
		var got in
		r := New()
		r.Post("/items/{id}", func(c *Ctx, v in) error {
			got = v
			return nil
		})

		req := httptest.NewRequest(http.MethodPost, "/items/7", strings.NewReader(`{"id":999}`))
		req.Header.Set(HeaderContentType, MIMEJSON)
		r.ServeHTTP(httptest.NewRecorder(), req)

		if got.ID != 7 {
			t.Fatalf("ID = %d, want 7（位置来源最后绑定，覆盖 body）", got.ID)
		}
	})

	t.Run("path fills key omitted by body", func(t *testing.T) {
		var got in
		r := New()
		r.Post("/items/{id}", func(c *Ctx, v in) error {
			got = v
			return nil
		})

		req := httptest.NewRequest(http.MethodPost, "/items/7", strings.NewReader(`{}`))
		req.Header.Set(HeaderContentType, MIMEJSON)
		r.ServeHTTP(httptest.NewRecorder(), req)

		if got.ID != 7 {
			t.Fatalf("ID = %d, want 7（body 缺键，path 值保留）", got.ID)
		}
	})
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

	req := httptest.NewRequest(http.MethodPost, "/ptr", strings.NewReader(`{"name":"bob"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	r.ServeHTTP(httptest.NewRecorder(), req)

	if got == nil || got.Name != "bob" {
		t.Fatalf("bound = %+v, want 非 nil 且 Name=bob", got)
	}
}

func TestBindPointerINWithEmptyBodyIsAllocated(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}

	var got *in
	r := New()
	r.Post("/ptr", func(c *Ctx, v *in) error {
		got = v
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/ptr", nil)
	req.Header.Set(HeaderContentType, MIMEJSON)
	r.ServeHTTP(httptest.NewRecorder(), req)

	if got == nil {
		t.Fatal("空 body 时 *IN 仍应分配")
	}
	if got.Name != "" {
		t.Fatalf("Name = %q, want 空", got.Name)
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

	req := httptest.NewRequest(http.MethodPost, "/ptr", strings.NewReader(`null`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	r.ServeHTTP(httptest.NewRecorder(), req)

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

	req := httptest.NewRequest(http.MethodPost, "/ptr", strings.NewReader(`null`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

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
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`[1,2,3]`))
		req.Header.Set(HeaderContentType, MIMEJSON)
		r.ServeHTTP(rec, req)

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

	req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(`"hi"`))
	req.Header.Set(HeaderContentType, "text/plain")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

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

	req := httptest.NewRequest(http.MethodPost, "/empty", nil)
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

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

	req := httptest.NewRequest(
		http.MethodPost,
		"/nested",
		strings.NewReader(`{"profile":{"name":"alice"},"tags":["a","b"]}`),
	)
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "alice|a,b" {
		t.Fatalf("status/body = %d/%q, want 200 with alice|a,b", rec.Code, rec.Body.String())
	}
}

type formIn struct {
	Name string `form:"name"`
	Page int    `form:"page"`
	Q    string `form:"q"`
}

func TestBindFormGETUsesQuery(t *testing.T) {
	var got formIn
	r := New()
	r.Get("/form", func(c *Ctx, in formIn) error {
		got = in
		return nil
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/form?name=alice&page=2&q=url", nil))

	if got.Name != "alice" || got.Page != 2 || got.Q != "url" {
		t.Fatalf("bound = %+v", got)
	}
}

func TestBindFormPOSTUsesBody(t *testing.T) {
	var got formIn
	r := New()
	r.Post("/form", func(c *Ctx, in formIn) error {
		got = in
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/form?q=url", strings.NewReader("name=alice&page=3"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	r.ServeHTTP(httptest.NewRecorder(), req)

	if got.Name != "alice" || got.Page != 3 || got.Q != "url" {
		t.Fatalf("bound = %+v", got)
	}
}

func TestBindFormQueryOverridesBody(t *testing.T) {
	var got formIn
	r := New()
	r.Post("/form", func(c *Ctx, in formIn) error {
		got = in
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/form?name=query", strings.NewReader("name=body"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	r.ServeHTTP(httptest.NewRecorder(), req)

	if got.Name != "query" {
		t.Fatalf("Name = %q, want query", got.Name)
	}
}

func TestBindFormQueryFallback(t *testing.T) {
	var got formIn
	r := New()
	r.Post("/form", func(c *Ctx, in formIn) error {
		got = in
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/form?name=alice", strings.NewReader("page=3"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded+"; charset=utf-8")
	r.ServeHTTP(httptest.NewRecorder(), req)

	if got.Name != "alice" || got.Page != 3 {
		t.Fatalf("bound = %+v, want Name 回退 query、Page 来自 body", got)
	}
}

func TestBindFormContentTypeMismatchIsIgnored(t *testing.T) {
	var got formIn
	served := false
	r := New()
	r.Post("/form", func(c *Ctx, in formIn) error {
		got = in
		served = true
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader(`{"name":"json"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !served {
		t.Fatalf("status=%d served=%v, want 200 且 handler 执行", rec.Code, served)
	}
	if got.Name != "" {
		t.Fatalf("Name = %q, want 零值（JSON 键 name 与字段 Name 不匹配，body 仍会先被解码）", got.Name)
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

	req := httptest.NewRequest(http.MethodPost, "/items/7", strings.NewReader(`{"name":"alice"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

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

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/list?page=abc", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := rec.Body.String(); !strings.Contains(got, "bind: form.Page") {
		t.Fatalf("body = %q, want 来源与字段名", got)
	}

	var e *Error
	if !errors.As(seen, &e) || e.Status != http.StatusBadRequest {
		t.Fatalf("ErrorHandler 收到 %v, want *Error 400", seen)
	}
}

func TestBindSourceOrder(t *testing.T) {
	t.Run("path overrides query", func(t *testing.T) {
		type in struct {
			ID int `path:"id" form:"id"`
		}
		r := New()
		r.Get("/p/{id}", func(c *Ctx, v in) int { return v.ID })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p/7?id=9", nil))

		if rec.Code != http.StatusOK || rec.Body.String() != "7" {
			t.Fatalf("status/body = %d/%q, want 200/\"7\"", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing query keeps path", func(t *testing.T) {
		type in struct {
			ID int `path:"id" form:"id"`
		}
		r := New()
		r.Get("/p/{id}", func(c *Ctx, v in) int { return v.ID })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p/7", nil))

		if rec.Code != http.StatusOK || rec.Body.String() != "7" {
			t.Fatalf("status/body = %d/%q, want 200/\"7\"", rec.Code, rec.Body.String())
		}
	})

	t.Run("header overrides query", func(t *testing.T) {
		type in struct {
			ID int `header:"X-Id" form:"id"`
		}
		r := New()
		r.Get("/h", func(c *Ctx, v in) int { return v.ID })

		req := httptest.NewRequest(http.MethodGet, "/h?id=9", nil)
		req.Header.Set("X-Id", "7")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != "7" {
			t.Fatalf("status/body = %d/%q, want 200/\"7\"", rec.Code, rec.Body.String())
		}
	})

	t.Run("query overrides form", func(t *testing.T) {
		type in struct {
			Name string `form:"name"`
		}
		r := New()
		r.Post("/q", func(c *Ctx, v in) string { return v.Name })

		req := httptest.NewRequest(http.MethodPost, "/q?name=query", strings.NewReader("name=form"))
		req.Header.Set("Content-Type", MIMEFormURLEncoded)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != "query" {
			t.Fatalf("status/body = %d/%q, want 200/query", rec.Code, rec.Body.String())
		}
	})

	t.Run("form fills from body when query missing", func(t *testing.T) {
		type in struct {
			Name string `form:"name"`
		}
		r := New()
		r.Post("/q", func(c *Ctx, v in) string { return v.Name })

		req := httptest.NewRequest(http.MethodPost, "/q", strings.NewReader("name=form"))
		req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != "form" {
			t.Fatalf("status/body = %d/%q, want 200/form", rec.Code, rec.Body.String())
		}
	})

	t.Run("form multivalue overridden by query", func(t *testing.T) {
		type in struct {
			Name []string `form:"name"`
		}
		r := New()
		r.Post("/q", func(c *Ctx, v in) []string { return v.Name })

		req := httptest.NewRequest(http.MethodPost, "/q?name=q", strings.NewReader("name=a&name=b"))
		req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != `["q"]` {
			t.Fatalf("status/body = %d/%q, want 200/%q", rec.Code, rec.Body.String(), `["q"]`)
		}
	})

	t.Run("empty query clears form value", func(t *testing.T) {
		type in struct {
			Name string `form:"name"`
		}
		r := New()
		r.Post("/q", func(c *Ctx, v in) string { return v.Name })

		req := httptest.NewRequest(http.MethodPost, "/q?name=", strings.NewReader("name=form"))
		req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != "" {
			t.Fatalf("status/body = %d/%q, want 200/\"\"", rec.Code, rec.Body.String())
		}
	})

	t.Run("form falls back to query", func(t *testing.T) {
		type in struct {
			Name string `form:"name"`
		}
		r := New()
		r.Post("/q", func(c *Ctx, v in) string { return v.Name })

		req := httptest.NewRequest(http.MethodPost, "/q?name=query", strings.NewReader("x=1"))
		req.Header.Set("Content-Type", MIMEFormURLEncoded)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != "query" {
			t.Fatalf("status/body = %d/%q, want 200/query", rec.Code, rec.Body.String())
		}
	})

	t.Run("location overrides body", func(t *testing.T) {
		type in struct {
			Name string `form:"name" json:"name"`
		}
		r := New()
		r.Post("/f", func(c *Ctx, v in) string { return v.Name })

		req := httptest.NewRequest(http.MethodPost, "/f?name=query", strings.NewReader(`{"name":"json"}`))
		req.Header.Set(HeaderContentType, MIMEJSON)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK || rec.Body.String() != "query" {
			t.Fatalf("status/body = %d/%q, want 200/query", rec.Code, rec.Body.String())
		}
	})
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

	req := httptest.NewRequest(http.MethodPost, "/items/7?Empty=9", strings.NewReader(`{"name":"alice"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	r.ServeHTTP(httptest.NewRecorder(), req)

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

	req := httptest.NewRequest(http.MethodGet, "/multi", nil)
	req.Header.Set("X-Id", "9")
	req.Header.Set("X-Name", "original")
	r.ServeHTTP(httptest.NewRecorder(), req)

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

	req := httptest.NewRequest(http.MethodGet, "/any", nil)
	req.Header.Set("X-Id", "9")
	r.ServeHTTP(httptest.NewRecorder(), req)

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

		req := httptest.NewRequest(http.MethodGet, "/cached", nil)
		req.Header.Set("X-Id", "9")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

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

		req := httptest.NewRequest(http.MethodGet, "/rebind", nil)
		req.Header.Set("X-Id", "9")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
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
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c?id=7", nil))
			if rec.Code != http.StatusOK || rec.Body.String() != "7" {
				t.Errorf("status/body = %d/%q, want 200/\"7\"", rec.Code, rec.Body.String())
			}
		})
	}
	wg.Wait()
}

func TestBindExplicitEmptyClearsValue(t *testing.T) {
	type in struct {
		Name string `form:"name" header:"X-Name"`
	}

	r := New()
	r.Get("/x", func(c *Ctx, v in) string { return v.Name })

	// 显式空值：后写来源的清零语义不变，空 header 覆盖 query。
	req := httptest.NewRequest(http.MethodGet, "/x?name=abc", nil)
	req.Header.Set("X-Name", "")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "" {
		t.Fatalf("explicit empty status/body = %d/%q, want 200 empty", rec.Code, rec.Body.String())
	}

	// 缺失：保留前面来源写入的值。
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x?name=abc", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "abc" {
		t.Fatalf("missing status/body = %d/%q, want 200/abc", rec.Code, rec.Body.String())
	}
}

func TestBindParseFormError(t *testing.T) {
	type in struct {
		Page int `form:"page"`
	}

	r := New()
	r.Post("/f", func(c *Ctx, v in) int { return v.Page })

	req := httptest.NewRequest(http.MethodPost, "/f", strings.NewReader("a=%zz"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid URL escape") {
		t.Fatalf("status/body = %d/%q, want 400 with the parse error", rec.Code, rec.Body.String())
	}
}

func TestBindFormParseQueryError(t *testing.T) {
	type in struct {
		Name string `form:"name"`
	}

	r := New()
	r.Post("/f", func(c *Ctx, v in) string { return v.Name })

	req := httptest.NewRequest(http.MethodPost, "/f?x=%zz", strings.NewReader("name=alice"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid URL escape") {
		t.Fatalf("status/body = %d/%q, want 400: form 覆盖也要暴露 query 的解析错误", rec.Code, rec.Body.String())
	}
}

// 没有 form 来源就不解析 URL 参数：畸形 query 不影响只读 header 的绑定。
func TestBindHeaderOnlySkipsQueryParse(t *testing.T) {
	type in struct {
		User string `header:"X-User"`
	}

	r := New()
	r.Get("/h", func(c *Ctx, v in) string { return v.User })

	req := httptest.NewRequest(http.MethodGet, "/h?bad=%zz", nil)
	req.Header.Set("X-User", "u")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "u" {
		t.Fatalf("status/body = %d/%q, want 200/u", rec.Code, rec.Body.String())
	}
}

func TestBindQueryParseError(t *testing.T) {
	type in struct {
		Page int `form:"page"`
	}

	r := New()
	r.Get("/f", func(c *Ctx, v in) int { return v.Page })

	req := httptest.NewRequest(http.MethodGet, "/f?page=%zz", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid URL escape") {
		t.Fatalf("status/body = %d/%q, want 400 with the parse error", rec.Code, rec.Body.String())
	}
}

func TestBindCookieOnlyPOSTLeavesBody(t *testing.T) {
	type in struct {
		SID string `cookie:"sid"`
	}

	r := New()
	var got, gotSID string
	r.Post("/c", func(c *Ctx, v in) error {
		b, err := c.Body()
		got, gotSID = string(b), v.SID
		return err
	})

	req := httptest.NewRequest(http.MethodPost, "/c", strings.NewReader("raw=body"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	req.AddCookie(&http.Cookie{Name: "sid", Value: "abc"})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || got != "raw=body" || gotSID != "abc" {
		t.Fatalf("status/body/cookie = %d/%q/%q, want 200/raw=body/abc", rec.Code, got, gotSID)
	}
}

func TestBindSliceValues(t *testing.T) {
	type in struct {
		Tags []string `form:"tag"`
		IDs  []int    `form:"id"`
	}

	r := New()
	r.Get("/s", func(c *Ctx, v in) in { return v })

	cases := []struct{ name, url, want string }{
		{"all", "/s?tag=a&tag=b&id=1&id=2", `{"Tags":["a","b"],"IDs":[1,2]}`},
		{"missing", "/s", `{"Tags":[],"IDs":[]}`},
		{"empty first is zero element", "/s?tag=&tag=b", `{"Tags":["","b"],"IDs":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
			if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
				t.Fatalf("status/body = %d/%q, want 200/%q", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestBindSliceHeaderValues(t *testing.T) {
	type in struct {
		Tags []string `header:"X-Tag"`
	}

	r := New()
	r.Get("/h", func(c *Ctx, v in) []string { return v.Tags })

	req := httptest.NewRequest(http.MethodGet, "/h", nil)
	req.Header.Add("X-Tag", "a")
	req.Header.Add("X-Tag", "b")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `["a","b"]` {
		t.Fatalf("status/body = %d/%q, want 200/[\"a\",\"b\"]", rec.Code, rec.Body.String())
	}
}

func TestBindArrayValues(t *testing.T) {
	type in struct {
		Pair [2]int `form:"p"`
	}

	r := New()
	r.Get("/a", func(c *Ctx, v in) [2]int { return v.Pair })

	cases := []struct{ name, url, want string }{
		{"exact", "/a?p=1&p=2", `[1,2]`},
		{"more than length", "/a?p=1&p=2&p=3", `[1,2]`},
		{"less than length", "/a?p=1", `[1,0]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
			if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
				t.Fatalf("status/body = %d/%q, want 200/%q", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

// 前一个来源写满数组后，后一个来源值更少：尾部必须清掉旧值，而不是保留成合并结果。

func TestBindArrayMultiSourceClearsTail(t *testing.T) {
	type in struct {
		Pair [2]int `header:"X-P" form:"p"`
	}

	r := New()
	r.Get("/a", func(c *Ctx, v in) [2]int { return v.Pair })

	req := httptest.NewRequest(http.MethodGet, "/a?p=1&p=2", nil)
	req.Header.Set("X-P", "9")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "[9,0]" {
		t.Fatalf("status/body = %d/%q, want 200/[9,0]", rec.Code, rec.Body.String())
	}
}

func TestBindSliceBody(t *testing.T) {
	type in struct {
		Tags []string `json:"tags"`
	}

	r := New()
	r.Post("/b", func(c *Ctx, v in) []string { return v.Tags })

	req := httptest.NewRequest(http.MethodPost, "/b", strings.NewReader(`{"tags":["a","b"]}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `["a","b"]` {
		t.Fatalf("status/body = %d/%q, want 200/[\"a\",\"b\"]", rec.Code, rec.Body.String())
	}
}

func TestBindSliceConversionError(t *testing.T) {
	type in struct {
		IDs []int `form:"id"`
	}

	r := New()
	r.Get("/e", func(c *Ctx, v in) in { return v })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/e?id=1&id=x", nil))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bind: form.IDs") {
		t.Fatalf("status/body = %d/%q, want 400 with bind: form.IDs", rec.Code, rec.Body.String())
	}
}

// 锁定：同一结构体多个字段绑定同名 form 参数时共享同一份值。
func TestDuplicateBindingSharesValue(t *testing.T) {
	type in struct {
		A int `form:"page"`
		B int `form:"page"`
	}

	r := New()
	r.Get("/dup", func(c *Ctx, v in) int { return v.A*10 + v.B })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dup?page=1", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "11" {
		t.Fatalf("status/body = %d/%q, want 200 with 11", rec.Code, rec.Body.String())
	}
}

func TestBindMultipartFileAndValue(t *testing.T) {
	// 文件字段在前：若 form 绑定在文件成功后提前返回，后面的 Name 会漏绑。
	type in struct {
		Avatar *multipart.FileHeader `form:"avatar"`
		Name   string                `form:"name"`
	}

	var got in
	r := New()
	r.Post("/upload", func(c *Ctx, i in) error {
		got = i
		return nil
	})

	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.WriteField("name", "x"); err != nil {
		t.Fatal(err)
	}
	f, err := w.CreateFormFile("avatar", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/upload", &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got.Name != "x" {
		t.Fatalf("Name = %q, want x", got.Name)
	}
	if got.Avatar == nil || got.Avatar.Filename != "a.txt" {
		t.Fatalf("Avatar = %+v, want a.txt", got.Avatar)
	}
}

func TestBindMultipartMalformed400(t *testing.T) {
	type in struct {
		Name string `form:"name"`
	}

	r := New()
	r.Post("/upload", func(c *Ctx, i in) error {
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader("not multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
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

	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("value=x"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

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

	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/get", nil),
		httptest.NewRequest(http.MethodPost, "/post", nil),
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s status = %d, want 200", req.Method, req.URL.Path, rec.Code)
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

	req := httptest.NewRequest(http.MethodPost, "/mixed", strings.NewReader(`{"name":"alice"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	req.Header.Set("X-Tag", "vip")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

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
		e, ok := errors.AsType[*Error](err)
		if !ok || e.Status != http.StatusBadRequest {
			t.Fatalf("Bind(nil) err = %v, want *Error 400", err)
		}
	}

	t.Run("middleware", func(t *testing.T) {
		app := New()
		app.Use(func(c *Ctx, _ struct{}) error {
			check(t, c.Bind[bodyOnly](nil))
			return c.Next()
		})
		app.Post("/mw", func(_ *Ctx, _ bodyOnly) string { return "ok" })

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mw", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("handler", func(t *testing.T) {
		app := New()
		app.Post("/h", func(c *Ctx, _ bodyOnly) string {
			check(t, c.Bind[bodyOnly](nil))
			return "ok"
		})

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/h", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})

	t.Run("cached", func(t *testing.T) {
		app := New()
		app.Use(func(c *Ctx, _ bodyOnly) error { return c.Next() })
		app.Post("/cached", func(c *Ctx, _ bodyOnly) string {
			check(t, c.Bind[bodyOnly](nil))
			return "ok"
		})

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/cached", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
	})
}
