package mie

import (
	"encoding/base64"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSendNegotiatesStructByAccept(t *testing.T) {
	type user struct{ Name string }
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) user { return user{Name: "alice"} })

	cases := []struct {
		name   string
		accept string
		want   int
		wantCT string
	}{
		{"missing", "", http.StatusOK, MIMEJSON},
		{"any", "*/*", http.StatusOK, MIMEJSON},
		{"json", "application/json", http.StatusOK, MIMEJSON},
		{"json uppercase", "Application/JSON", http.StatusOK, MIMEJSON},
		{"json with q", "application/json;q=0.8", http.StatusOK, MIMEJSON},
		{"json after miss with q", "text/html, application/json;q=0.9", http.StatusOK, MIMEJSON},
		{"xml unconfigured", MIMEXML, http.StatusNotAcceptable, MIMEText},
		{"browser default", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", http.StatusOK, MIMEJSON},
		{"mixed", "text/html, */*", http.StatusOK, MIMEJSON},
		{"application wildcard", "application/*", http.StatusOK, MIMEJSON},
		{"text wildcard", "text/*", http.StatusNotAcceptable, MIMEText},
		{"html only", "text/html", http.StatusNotAcceptable, MIMEText},
		{"other type", "text/csv", http.StatusNotAcceptable, MIMEText},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/user", nil)
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if got := rec.Header().Get("Vary"); got != "Accept" {
				t.Fatalf("Vary = %q, want Accept", got)
			}
		})
	}
}

// Accept 允许多行，逐行解析且各行引号状态互不干扰；既不能只看第一条，也不能让首行未闭合引号污染后续行。
func TestSendMergesRepeatedAccept(t *testing.T) {
	type user struct{ Name string }
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) user { return user{Name: "alice"} })

	for _, tc := range []struct {
		name    string
		accepts []string
	}{
		{"plain", []string{"text/html", MIMEJSON}},
		{"unclosed quote first line", []string{`text/plain;p="a,b\`, MIMEJSON}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/user", nil)
			for _, a := range tc.accepts {
				req.Header.Add(HeaderAccept, a)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
				t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
			}
		})
	}
}

// 结构体没有天然类型：通配符按 Order 的优先级选，未配 Order 时仍是 JSON。
func TestSendBareValueFollowsOrder(t *testing.T) {
	type user struct{ Name string }

	ordered := New(Config{Codecs: Codecs{XML: Codec{Encode: xml.Marshal}, Order: []string{MIMEXML, MIMEJSON}}})
	ordered.Get("/user", func(c *Ctx, _ struct{}) user { return user{Name: "alice"} })

	plain := New()
	plain.Get("/user", func(c *Ctx, _ struct{}) user { return user{Name: "alice"} })

	cases := []struct {
		name   string
		app    *App
		accept string
		wantCT string
	}{
		{"ordered missing", ordered, "", MIMEXML},
		{"ordered any", ordered, MIMEAny, MIMEXML},
		{"ordered application wildcard", ordered, "application/*", MIMEXML},
		{"ordered exact json", ordered, MIMEJSON, MIMEJSON},
		{"plain missing", plain, "", MIMEJSON},
		{"plain any", plain, MIMEAny, MIMEJSON},
		{"plain application wildcard", plain, "application/*", MIMEJSON},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/user", nil)
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			rec := httptest.NewRecorder()
			tc.app.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
		})
	}
}

// +json/+xml 后缀按同 top-level 的基类型满足，响应仍写基类型；不同 top-level 不匹配。
func TestSendStructuredSuffixAccept(t *testing.T) {
	type user struct{ Name string }

	r := New(Config{Codecs: Codecs{XML: Codec{Encode: xml.Marshal}}})
	r.Get("/user", func(c *Ctx, _ struct{}) user { return user{Name: "alice"} })

	cases := []struct {
		accept string
		want   int
		wantCT string
	}{
		{"application/vnd.api+json", http.StatusOK, MIMEJSON},
		{"application/problem+json", http.StatusOK, MIMEJSON},
		{"application/atom+xml", http.StatusOK, MIMEXML},
		{"image/svg+xml", http.StatusNotAcceptable, MIMEText},
		{"application/x-ndjson", http.StatusNotAcceptable, MIMEText},
	}

	for _, tc := range cases {
		t.Run(tc.accept, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/user", nil)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
		})
	}
}

// 显式声明的结构化媒体用基类型编码器，响应头保留原媒体。
func TestSendExplicitSuffixMediaUsesBaseEncoder(t *testing.T) {
	r := New()
	r.Get("/problem", func(c *Ctx, _ struct{}) error {
		c.Type("application/problem+json")
		return c.Send(map[string]string{"title": "boom"})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/problem", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get(HeaderContentType); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json", got)
	}
	if body := rec.Body.String(); body != `{"title":"boom"}` {
		t.Fatalf("body = %q, want JSON", body)
	}
}

// 值只能产出自己的类型：accept 只能接受或拒绝，不能把它改标成别的类型。
func TestSendBytesFeedAccept(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")
	pdf := []byte("%PDF-1.7\nraw-bytes")
	r := New()
	r.Get("/png", func(c *Ctx, _ struct{}) []byte { return png })
	r.Get("/pdf", func(c *Ctx, _ struct{}) []byte { return pdf })
	r.Get("/b", func(c *Ctx, _ struct{}) []byte { return []byte("hello") })
	r.Get("/s", func(c *Ctx, _ struct{}) string { return "ok" })

	cases := []struct {
		name     string
		path     string
		accept   string
		want     int
		wantCT   string
		wantBody string
	}{
		{"json bytes", "/b", MIMEJSON, http.StatusOK, MIMEJSON, `"aGVsbG8="`},
		{"json string", "/s", MIMEJSON, http.StatusOK, MIMEJSON, `"ok"`},
		{"png exact", "/png", "image/png", http.StatusOK, "image/png", string(png)},
		{"png wildcard", "/png", "image/*", http.StatusOK, "image/png", string(png)},
		{"png mismatched", "/png", "image/webp", http.StatusNotAcceptable, MIMEText, ""},
		{"pdf exact", "/pdf", "application/pdf", http.StatusOK, "application/pdf", string(pdf)},
		{"pdf wildcard app", "/pdf", "application/*", http.StatusOK, "application/pdf", string(pdf)},
		{"pdf mismatched", "/pdf", "image/*", http.StatusNotAcceptable, MIMEText, ""},
		{"text exact", "/b", "text/plain", http.StatusOK, MIMEText, "hello"},
		{"text uppercase", "/b", "TEXT/PLAIN", http.StatusOK, MIMEText, "hello"},
		{"text wildcard", "/b", "text/*", http.StatusOK, MIMEText, "hello"},
		{"string named csv", "/s", "text/csv", http.StatusNotAcceptable, MIMEText, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Fatalf("body = %q, want %q", rec.Body.String(), tc.wantBody)
			}
		})
	}
}

func TestSendKeepsExistingVary(t *testing.T) {
	r := New()
	r.Get("/text", func(c *Ctx, _ struct{}) string {
		c.Header(HeaderVary, "Accept-Encoding")
		return "ok"
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/text", nil))

	if got := rec.Header().Values(HeaderVary); len(got) != 2 || got[0] != "Accept-Encoding" || got[1] != "Accept" {
		t.Fatalf("Vary = %q, want [Accept-Encoding Accept]", got)
	}
}

// 字节的 natural 不在 application 族时，application/* 覆盖不了它，落到 JSON 变 base64。
func TestSendBytesOutsideFamilyGetJSON(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")
	r := New()
	r.Get("/png", func(c *Ctx, _ struct{}) []byte { return png })

	req := httptest.NewRequest(http.MethodGet, "/png", nil)
	req.Header.Set("Accept", MIMEAppAny)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	want := `"` + base64.StdEncoding.EncodeToString(png) + `"`
	if got := rec.Body.String(); got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// 处理器事先设了 Content-Type 时，它就是声明的格式：不再按 Accept 协商，也不加 Vary。
func TestSendRespectsPresetContentType(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")

	tests := []struct {
		name   string
		accept string
		send   func(c *Ctx) error
		wantCT string
		body   string
	}{
		{
			name:   "plain string",
			send:   func(c *Ctx) error { c.Type(MIMEText); return c.Send("ok") },
			wantCT: MIMEText,
			body:   "ok",
		},
		{
			name:   "json keeps encoder",
			send:   func(c *Ctx) error { c.Type(MIMEJSON); return c.Send("ok") },
			wantCT: MIMEJSON,
			body:   `"ok"`,
		},
		{
			name:   "raw bytes",
			send:   func(c *Ctx) error { c.Type("image/png"); return c.Send(png) },
			wantCT: "image/png",
			body:   string(png),
		},
		{
			name:   "json with parameters",
			send:   func(c *Ctx) error { c.Type(MIMEJSON + "; charset=utf-8"); return c.Send(struct{ Name string }{"bob"}) },
			wantCT: MIMEJSON + "; charset=utf-8",
			body:   `{"Name":"bob"}`,
		},
		{
			name:   "json uppercase",
			send:   func(c *Ctx) error { c.Type("Application/JSON"); return c.Send(struct{ Name string }{"bob"}) },
			wantCT: "Application/JSON",
			body:   `{"Name":"bob"}`,
		},
		{
			name:   "preset wins over accept",
			accept: MIMEJSON,
			send:   func(c *Ctx) error { c.Type(MIMEHTML); return c.Send("<b>x</b>") },
			wantCT: MIMEHTML,
			body:   "<b>x</b>",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			r.Get("/x", func(c *Ctx, _ struct{}) error {
				return tc.send(c)
			})

			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tc.accept != "" {
				req.Header.Set(HeaderAccept, tc.accept)
			}

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if got := rec.Header().Get(HeaderVary); got != "" {
				t.Fatalf("Vary = %q, want empty", got)
			}
			if got := rec.Body.String(); got != tc.body {
				t.Fatalf("body = %q, want %q", got, tc.body)
			}
		})
	}
}

// 预设的格式没有编码器、值也不能原样写：报错，不换成别的格式。
func TestSendPresetContentTypeWithoutEncoderFails(t *testing.T) {
	tests := []struct {
		name  string
		media string
		send  func(c *Ctx) error
	}{
		{
			name:  "unregistered media, struct",
			media: MIMEHTML,
			send: func(c *Ctx) error {
				c.Type(MIMEHTML)
				return c.Send(struct{ A int }{1})
			},
		},
		{
			name:  "registered media without encoder, string",
			media: MIMETOML,
			send: func(c *Ctx) error {
				c.Type(MIMETOML)
				return c.Send("x")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New()
			r.Get("/x", func(c *Ctx, _ struct{}) error { return tt.send(c) })

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
			}
			if got := rec.Body.String(); !strings.Contains(got, "no encoder for "+tt.media) {
				t.Fatalf("body = %q, want contains %q", got, "no encoder for "+tt.media)
			}
		})
	}
}
