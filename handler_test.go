package mie

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestErrorOnlyHandler(t *testing.T) {
	type in struct {
		ID int `path:"id"`
	}

	r := New()
	r.Delete("/he/{id}", func(c *Ctx, v in) error {
		if v.ID == 0 {
			return NewError(http.StatusBadRequest, "bad id")
		}
		return nil
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/he/0", nil))
	if rec.Code != http.StatusBadRequest || rec.Body.String() != "bad id" {
		t.Fatalf("status=%d body=%q, want 400 bad id", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/he/5", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("status=%d body=%q, want 200 空 body", rec.Code, rec.Body.String())
	}
}

func TestDataOnlyHandler(t *testing.T) {
	type in struct {
		ID int `path:"id"`
	}

	r := New()
	r.Get("/ho/{id}", func(c *Ctx, v in) int {
		return v.ID * 2
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ho/7", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "14" {
		t.Fatalf("status=%d body=%q, want 200 14", rec.Code, rec.Body.String())
	}
}

func TestOUTRules(t *testing.T) {
	r := New()
	r.Get("/zero", func(c *Ctx, _ struct{}) int { return 0 })
	r.Get("/nil", func(c *Ctx, _ struct{}) *int { return nil })
	r.Get("/none", func(c *Ctx, _ struct{}) struct{} { return struct{}{} })
	r.Get("/bad", func(c *Ctx, _ struct{}) chan int { return make(chan int) })

	cases := []struct {
		path   string
		status int
		body   string
		ctype  string
	}{
		{"/zero", http.StatusOK, "0", MIMEJSON},
		{"/nil", http.StatusOK, "null", MIMEJSON},
		{"/none", http.StatusOK, "{}", MIMEJSON},
		{"/bad", http.StatusInternalServerError, "", MIMETextPlainUTF8},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s status = %d, want %d", tc.path, rec.Code, tc.status)
		}
		if tc.path == "/bad" {
			if rec.Body.Len() == 0 {
				t.Fatalf("%s body 为空，want 编码错误文本", tc.path)
			}
		} else if got := rec.Body.String(); got != tc.body {
			t.Fatalf("%s body = %q, want %q", tc.path, got, tc.body)
		}
		if got := rec.Header().Get(HeaderContentType); got != tc.ctype {
			t.Fatalf("%s Content-Type = %q, want %q", tc.path, got, tc.ctype)
		}
	}
}

func TestMiddlewareRunsAroundHandler(t *testing.T) {
	var steps []string
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		steps = append(steps, "before")
		err := c.Next()
		steps = append(steps, "after")
		return err
	})
	r.Get("/m", func(c *Ctx, _ struct{}) error {
		steps = append(steps, "handler")
		return nil
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/m", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if want := []string{"before", "handler", "after"}; !slices.Equal(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("body = %q, want 空（OUT=error 不写 body）", got)
	}
}

func TestNoInputHandlerWritesNoBody(t *testing.T) {
	r := New()
	r.Get("/health", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusNoContent)
		return nil
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want 空", rec.Body.String())
	}
}

func TestErrorBeatsNoBodyStatus(t *testing.T) {
	r := New()
	r.Get("/x", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusNoContent)
		return Status500InternalServerError()
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "Internal Server Error" {
		t.Fatalf("status=%d body=%q, want 500 Internal Server Error", rec.Code, rec.Body.String())
	}
}

// Result 里的 error 也必须先于 204/304 判定，否则 data 与 err 一起被静默丢弃。
func TestResultErrorBeatsNoBodyStatus(t *testing.T) {
	r := New()
	r.Get("/x", func(c *Ctx, _ struct{}) (res Result[string]) {
		c.Status(http.StatusNoContent)
		return *res.With("dropped", Status500InternalServerError())
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "Internal Server Error" {
		t.Fatalf("status=%d body=%q, want 500 Internal Server Error", rec.Code, rec.Body.String())
	}
}

func TestRegisterRejectsUnbindableInput(t *testing.T) {
	type bad struct {
		Items map[string]int `form:"items"`
	}

	// 字段类型非法是服务端声明错误：注册时 panic，避免每个请求都拿到 400。
	t.Run("value", func(t *testing.T) {
		mustPanicWith(t, "unsupported binding type map[string]int", func() {
			New().Get("/lazy", func(c *Ctx, v bad) error { return nil })
		})
	})

	t.Run("pointer", func(t *testing.T) {
		mustPanicWith(t, "unsupported binding type map[string]int", func() {
			New().Get("/lazy", func(c *Ctx, v *bad) error { return nil })
		})
	})
}

func TestResultCarriesDataAndError(t *testing.T) {
	r := New()
	r.Get("/data", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.Data("ok")
	})
	r.Get("/err", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.Error(NewError(http.StatusTeapot, "nope"))
	})
	r.Get("/both", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.With("ignored", NewError(http.StatusBadRequest, "bad"))
	})
	r.Get("/ptr", func(c *Ctx, _ struct{}) (res *Result[string]) {
		return res.With("ptr", nil)
	})
	r.Get("/nil", func(c *Ctx, _ struct{}) (res *Result[string]) {
		return res
	})

	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/data", http.StatusOK, "ok"},
		{"/err", http.StatusTeapot, "nope"},
		{"/both", http.StatusBadRequest, "bad"},
		{"/ptr", http.StatusOK, "ptr"},
		{"/nil", http.StatusOK, ""},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Fatalf("%s: status=%d body=%q, want %d %q", tc.path, rec.Code, rec.Body.String(), tc.status, tc.body)
		}
	}
}
