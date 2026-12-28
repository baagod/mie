package mie

import (
	"bytes"
	"io"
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

	doGet(r, "/form?name=alice&page=2&q=url")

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

	doReq(r, http.MethodPost, "/form?q=url", strings.NewReader("name=alice&page=3"), HeaderContentType, MIMEFormURLEncoded)

	if got.Name != "alice" || got.Page != 3 || got.Q != "url" {
		t.Fatalf("bound = %+v", got)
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

	rec := doJSON(r, http.MethodPost, "/form", `{"name":"json"}`)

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

		rec := doGet(r, "/p/7?id=9")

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

		rec := doGet(r, "/p/7")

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

		rec := doReq(r, http.MethodGet, "/h?id=9", nil, "X-Id", "7")

		if rec.Code != http.StatusOK || rec.Body.String() != "7" {
			t.Fatalf("status/body = %d/%q, want 200/\"7\"", rec.Code, rec.Body.String())
		}
	})

	for _, tc := range []struct{ name, target, body, want string }{
		{"query overrides form", "/q?name=query", "name=form", "query"},
		{"form fills from body when query missing", "/q", "name=form", "form"},
		{"empty query clears form value", "/q?name=", "name=form", ""},
		{"form falls back to query", "/q?name=query", "x=1", "query"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type in struct {
				Name string `form:"name"`
			}
			r := New()
			r.Post("/q", func(c *Ctx, v in) string { return v.Name })
			if rec := doReq(r, http.MethodPost, tc.target, strings.NewReader(tc.body), HeaderContentType, MIMEFormURLEncoded); rec.Code != http.StatusOK || rec.Body.String() != tc.want {
				t.Fatalf("status/body = %d/%q, want 200/%q", rec.Code, rec.Body.String(), tc.want)
			}
		})
	}

	t.Run("form multivalue overridden by query", func(t *testing.T) {
		type in struct {
			Name []string `form:"name"`
		}
		r := New()
		r.Post("/q", func(c *Ctx, v in) []string { return v.Name })
		if rec := doReq(r, http.MethodPost, "/q?name=q", strings.NewReader("name=a&name=b"), HeaderContentType, MIMEFormURLEncoded); rec.Code != http.StatusOK || rec.Body.String() != `["q"]` {
			t.Fatalf("status/body = %d/%q, want 200/%q", rec.Code, rec.Body.String(), `["q"]`)
		}
	})

	t.Run("location overrides body", func(t *testing.T) {
		type in struct {
			Name string `form:"name" json:"name"`
		}
		r := New()
		r.Post("/f", func(c *Ctx, v in) string { return v.Name })

		rec := doJSON(r, http.MethodPost, "/f?name=query", `{"name":"json"}`)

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
	rec = doGet(r, "/x?name=abc")
	if rec.Code != http.StatusOK || rec.Body.String() != "abc" {
		t.Fatalf("missing status/body = %d/%q, want 200/abc", rec.Code, rec.Body.String())
	}
}

func TestBindFormAndQueryParseError(t *testing.T) {
	type in struct {
		Page int    `form:"page"`
		Name string `form:"name"`
	}

	r := New()
	r.Get("/f", func(c *Ctx, v in) int { return v.Page })
	r.Post("/f", func(c *Ctx, v in) string { return v.Name })

	cases := []struct {
		name        string
		method      string
		target      string
		body        string
		contentType string
	}{
		{"post form body", http.MethodPost, "/f", "a=%zz", MIMEFormURLEncoded},
		{"post query override", http.MethodPost, "/f?x=%zz", "name=alice", MIMEFormURLEncoded},
		{"get query", http.MethodGet, "/f?page=%zz", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			rec := doReq(r, tc.method, tc.target, body, HeaderContentType, tc.contentType)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid URL escape") {
				t.Fatalf("status/body = %d/%q, want 400 with the parse error", rec.Code, rec.Body.String())
			}
		})
	}
}

// 没有 form 来源就不解析 URL 参数：畸形 query 不影响只读 header 的绑定。
func TestBindHeaderOnlySkipsQueryParse(t *testing.T) {
	type in struct {
		User string `header:"X-User"`
	}

	r := New()
	r.Get("/h", func(c *Ctx, v in) string { return v.User })

	rec := doReq(r, http.MethodGet, "/h?bad=%zz", nil, "X-User", "u")

	if rec.Code != http.StatusOK || rec.Body.String() != "u" {
		t.Fatalf("status/body = %d/%q, want 200/u", rec.Code, rec.Body.String())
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

func TestBindCookieExceedsLimitReturns400(t *testing.T) {
	type in struct {
		SID string `cookie:"sid"`
	}

	r := New()
	r.Get("/c", func(c *Ctx, v in) string { return v.SID })

	rec := doReq(r, http.MethodGet, "/c", nil, "Cookie", strings.Repeat("k=v;", 3000)+"sid=ok")

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "number of cookies exceeded limit") {
		t.Fatalf("status/body = %d/%q, want 400 with cookie limit error", rec.Code, rec.Body.String())
	}
}

func TestBindCookieExceedsLimitDoesNotAffectOtherSources(t *testing.T) {
	type in struct {
		Who string `header:"X-Who"`
	}

	r := New()
	r.Get("/h", func(c *Ctx, v in) string { return v.Who })

	rec := doGet(r, "/h", "X-Who", "me", "Cookie", strings.Repeat("k=v;", 3000)+"sid=ok")

	if rec.Code != http.StatusOK || rec.Body.String() != "me" {
		t.Fatalf("status/body = %d/%q, want 200/%q", rec.Code, rec.Body.String(), "me")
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
			rec := doGet(r, tc.url)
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

	rec := doGet(r, "/h", "X-Tag", "a", "X-Tag", "b")
	if rec.Code != http.StatusOK || rec.Body.String() != `["a","b"]` {
		t.Fatalf("status/body = %d/%q, want 200/[\"a\",\"b\"]", rec.Code, rec.Body.String())
	}
}

// 前一个来源写满数组后，后一个来源值更少：尾部必须清掉旧值，而不是保留成合并结果。

func TestBindArrayMultiSourceClearsTail(t *testing.T) {
	type in struct {
		Pair [2]int `header:"X-P" form:"p"`
	}

	r := New()
	r.Get("/a", func(c *Ctx, v in) [2]int { return v.Pair })

	rec := doReq(r, http.MethodGet, "/a?p=1&p=2", nil, "X-P", "9")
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

	rec := doJSON(r, http.MethodPost, "/b", `{"tags":["a","b"]}`)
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

	rec := doGet(r, "/e?id=1&id=x")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bind: form.id") {
		t.Fatalf("status/body = %d/%q, want 400 with bind: form.id", rec.Code, rec.Body.String())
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

	rec := doReq(r, http.MethodPost, "/upload", &b, HeaderContentType, w.FormDataContentType())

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

	rec := doReq(r, http.MethodPost, "/upload", strings.NewReader("not multipart"), "Content-Type", "multipart/form-data; boundary=missing")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
}
