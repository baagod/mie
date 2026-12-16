package mie

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
