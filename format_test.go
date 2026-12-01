package mie

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestSendJSON(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/user", func(c *Ctx, _ struct{}) error {
		return c.Send(map[string]string{"name": "alice"})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"name":"alice"}` {
		t.Fatalf("body = %q", got)
	}
}

func TestSendCommitsPresetStatus(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/created", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusCreated)
		return c.Send(map[string]int{"id": 1})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/created", nil))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusCreated)
	}
}

func TestSendAfterInformationalWritesBodyWithFinalStatus(t *testing.T) {
	spy := &headerCodeSpy{h: make(http.Header)}
	c := newTestCtx(spy, httptest.NewRequest(http.MethodGet, "/", nil))

	c.Status(http.StatusEarlyHints)
	if err := c.Send(map[string]int{"id": 1}); err != nil {
		t.Fatal(err)
	}

	if got := c.StatusCode(); got != http.StatusOK {
		t.Fatalf("StatusCode = %d, want %d", got, http.StatusOK)
	}
	if want := []int{http.StatusEarlyHints, http.StatusOK}; !slices.Equal(spy.codes, want) {
		t.Fatalf("wire codes = %v, want %v", spy.codes, want)
	}
}

func TestSendJSONMarshalError(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/bad", func(c *Ctx, _ struct{}) error {
		return c.Send(make(chan int))
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/bad", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMETextPlainUTF8 {
		t.Fatalf("Content-Type = %q, want %q", got, MIMETextPlainUTF8)
	}
	if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, MIMEContentTypeNosniff)
	}
}

type xmlUser struct{ Name string }

// 声明的格式没有编码器、值也不是字节：这是代码写错了，报错而不是悄悄换个格式。
func TestSendFormattedWithoutEncoderFails(t *testing.T) {
	r := New()
	r.Get("/raw", func(c *Ctx, _ struct{}) *Result[struct{ A int }] {
		return new(Result[struct{ A int }]).Data(struct{ A int }{1}).As("application/x-unknown")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); !strings.Contains(got, "no encoder for application/x-unknown") {
		t.Fatalf("body = %q", got)
	}
}

// 渲染器声明了没有编码器的格式时，string/[]byte 也不回落：回落只属于裸值。
func TestSendFormattedBytesWithoutEncoderFails(t *testing.T) {
	for name, value := range map[string]any{
		"string": "a,b",
		"bytes":  []byte("a,b"),
	} {
		t.Run(name, func(t *testing.T) {
			r := New()
			r.Get("/raw", func(c *Ctx, _ struct{}) *Result[any] {
				return new(Result[any]).Data(value).As("text/csv")
			})

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw", nil))

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
			}
			if got := rec.Body.String(); !strings.Contains(got, "no encoder for text/csv") {
				t.Fatalf("body = %q", got)
			}
		})
	}
}

// failOnceWriter 第一次写失败，之后正常写：确认写错误交给 writeError，而不是被 Send 吞掉。
type failOnceWriter struct {
	h      http.Header
	body   string
	failed bool
}

func (w *failOnceWriter) Header() http.Header { return w.h }

func (w *failOnceWriter) WriteHeader(int) {}

func (w *failOnceWriter) Write(p []byte) (int, error) {
	if w.failed {
		w.body += string(p)
		return len(p), nil
	}
	w.failed = true
	return 0, errors.New("write failed")
}

func TestSendWriteErrorIsNotSwallowed(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/broken", func(c *Ctx, _ struct{}) error {
		return c.Send(map[string]string{"name": "alice"})
	})

	w := &failOnceWriter{h: make(http.Header)}
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/broken", nil))

	if got := w.body; got != "write failed" {
		t.Fatalf("body = %q, want %q（写错误应交给 writeError，而不是被吞掉）", got, "write failed")
	}
}

func TestSendStringWritesText(t *testing.T) {
	r := New()
	r.Get("/text", func(c *Ctx, _ struct{}) string { return "ok" })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/text", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMETextPlainUTF8 {
		t.Fatalf("Content-Type = %q, want %q", got, MIMETextPlainUTF8)
	}
	if got := rec.Body.String(); got != "ok" {
		t.Fatalf("body = %q, want %q", got, "ok")
	}
}

func TestSendBytesWritesRaw(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")
	r := New()
	r.Get("/img", func(c *Ctx, _ struct{}) []byte { return png })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/img", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("body = %q, want %q", rec.Body.Bytes(), png)
	}
}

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
		{"xml", MIMEXML, http.StatusOK, MIMEXML},
		{"mixed", "text/html, */*", http.StatusOK, MIMEJSON},
		{"application wildcard", "application/*", http.StatusOK, MIMEJSON},
		{"text wildcard", "text/*", http.StatusNotAcceptable, MIMETextPlainUTF8},
		{"html only", "text/html", http.StatusNotAcceptable, MIMETextPlainUTF8},
		{"other type", "text/csv", http.StatusNotAcceptable, MIMETextPlainUTF8},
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

// 结构体没有天然类型：通配符按 Order 的优先级选，未配 Order 时仍是 JSON。
func TestSendBareValueFollowsOrder(t *testing.T) {
	type user struct{ Name string }

	ordered := New(Config{Codecs: Codecs{Order: []string{MIMEXML, MIMEJSON}}})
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

	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) user { return user{Name: "alice"} })

	cases := []struct {
		accept string
		want   int
		wantCT string
	}{
		{"application/vnd.api+json", http.StatusOK, MIMEJSON},
		{"application/problem+json", http.StatusOK, MIMEJSON},
		{"application/atom+xml", http.StatusOK, MIMEXML},
		{"image/svg+xml", http.StatusNotAcceptable, MIMETextPlainUTF8},
		{"application/x-ndjson", http.StatusNotAcceptable, MIMETextPlainUTF8},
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
		{"png mismatched", "/png", "image/webp", http.StatusNotAcceptable, MIMETextPlainUTF8, ""},
		{"pdf exact", "/pdf", "application/pdf", http.StatusOK, "application/pdf", string(pdf)},
		{"pdf wildcard app", "/pdf", "application/*", http.StatusOK, "application/pdf", string(pdf)},
		{"pdf mismatched", "/pdf", "image/*", http.StatusNotAcceptable, MIMETextPlainUTF8, ""},
		{"text exact", "/b", "text/plain", http.StatusOK, MIMETextPlainUTF8, "hello"},
		{"text uppercase", "/b", "TEXT/PLAIN", http.StatusOK, MIMETextPlainUTF8, "hello"},
		{"text wildcard", "/b", "text/*", http.StatusOK, MIMETextPlainUTF8, "hello"},
		{"string named csv", "/s", "text/csv", http.StatusNotAcceptable, MIMETextPlainUTF8, ""},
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

func xmlEncoder(any) ([]byte, error) { return []byte("<user>bob</user>"), nil }

func TestSendUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: xmlEncoder}}})
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	tests := []struct {
		name     string
		accept   string
		wantCT   string
		wantBody string
	}{
		{"exact", MIMEXML, MIMEXML, "<user>bob</user>"},
		{"uppercase", "Application/XML", MIMEXML, "<user>bob</user>"},
		{"wildcard keeps json", MIMEAny, MIMEJSON, `{"name":"bob"}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/user", nil)
			req.Header.Set("Accept", tc.accept)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantCT {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantCT)
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %q, want %q", got, tc.wantBody)
			}
		})
	}
}

// 媒体填了编码器即提供该格式：协商与编码都用这张表。
func TestSendConfiguredMedia(t *testing.T) {
	r := New(Config{Codecs: Codecs{MsgPack: Codec{Encode: func(any) ([]byte, error) {
		return []byte("msgpack"), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set(HeaderAccept, MIMEMsgPack)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEMsgPack {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEMsgPack)
	}
	if got := rec.Body.String(); got != "msgpack" {
		t.Fatalf("body = %q, want msgpack", got)
	}
}

// 显式格式声明的媒体类型同样走该媒体的编码器，与 Accept 无关。
func TestSendFormattedUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{MsgPack: Codec{Encode: func(any) ([]byte, error) {
		return []byte("msgpack"), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[map[string]string] {
		return new(Result[map[string]string]).Data(map[string]string{"name": "bob"}).As(MIMEMsgPack)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEMsgPack {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEMsgPack)
	}
	if got := rec.Body.String(); got != "msgpack" {
		t.Fatalf("body = %q, want msgpack", got)
	}
}

// Order 决定通配符下谁先命中。
func TestCodecsOrderControlsPriority(t *testing.T) {
	r := New(Config{Codecs: Codecs{
		TOML:    Codec{Encode: func(any) ([]byte, error) { return []byte("toml"), nil }},
		MsgPack: Codec{Encode: func(any) ([]byte, error) { return []byte("msgpack"), nil }},
		Order:   []string{MIMEMsgPack, MIMETOML},
	}})
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")
	r.Get("/png", func(c *Ctx, _ struct{}) []byte { return png })

	req := httptest.NewRequest(http.MethodGet, "/png", nil)
	req.Header.Set(HeaderAccept, MIMEAppAny)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if got := rec.Header().Get(HeaderContentType); got != MIMEMsgPack {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEMsgPack)
	}
	if got := rec.Body.String(); got != "msgpack" {
		t.Fatalf("body = %q, want msgpack", got)
	}
}

// resolve 的优先级：Order 里列出的在前，其余按声明序（JSON、XML、TOML、YAML、MsgPack、Protobuf、CBOR、BSON）。
func TestCodecsResolveOrder(t *testing.T) {
	enc := Encoder(func(any) ([]byte, error) { return nil, nil })

	tests := []struct {
		name string
		cfg  Codecs
		ord  []string
		want []string
	}{
		{"default", Codecs{}, nil, []string{MIMEJSON, MIMEXML}},
		{"media appended", Codecs{MsgPack: Codec{Encode: enc}}, nil, []string{MIMEJSON, MIMEXML, MIMEMsgPack}},
		{"declaration order", Codecs{YAML: Codec{Encode: enc}, TOML: Codec{Encode: enc}}, nil, []string{MIMEJSON, MIMEXML, MIMETOML, MIMEYAML}},
		{"order pulls media forward", Codecs{MsgPack: Codec{Encode: enc}}, []string{MIMEMsgPack}, []string{MIMEMsgPack, MIMEJSON, MIMEXML}},
		{"order reorders builtins", Codecs{}, []string{MIMEXML, MIMEJSON}, []string{MIMEXML, MIMEJSON}},
		{"order skips unimplemented", Codecs{}, []string{MIMEMsgPack}, []string{MIMEJSON, MIMEXML}},
		{"decode-only media not offered", Codecs{MsgPack: Codec{Decode: func([]byte, any) error { return nil }}}, nil, []string{MIMEJSON, MIMEXML}},
		{"all media", Codecs{TOML: Codec{Encode: enc}, YAML: Codec{Encode: enc}, MsgPack: Codec{Encode: enc}, Protobuf: Codec{Encode: enc}, CBOR: Codec{Encode: enc}, BSON: Codec{Encode: enc}}, nil, []string{MIMEJSON, MIMEXML, MIMETOML, MIMEYAML, MIMEMsgPack, MIMEProtobuf, MIMECBOR, MIMEBSON}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.cfg
			f.Order = tc.ord
			f.resolve()
			if !slices.Equal(f.parsed, tc.want) {
				t.Fatalf("media = %v, want %v", f.parsed, tc.want)
			}
		})
	}
}

// Order 引用未知媒体或重复媒体是配置错误，构造时就 panic。
func TestCodecsOrderRejectsBadInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
	}{
		{"unknown media", Config{Codecs: Codecs{Order: []string{"application/x-unknown"}}}},
		{"duplicate media", Config{Codecs: Codecs{Order: []string{MIMEJSON, MIMEJSON}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("New(%+v) did not panic", tc.cfg)
				}
			}()
			New(tc.cfg)
		})
	}
}

func TestSendEncoderOverridesBuiltinJSON(t *testing.T) {
	r := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
		return []byte(`{"custom":true}`), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"custom":true}` {
		t.Fatalf("body = %q", got)
	}
}

func TestSendUnregisteredFormatIs406(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) map[string]string {
		return map[string]string{"name": "bob"}
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set("Accept", "image/tiff")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotAcceptable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotAcceptable)
	}
}

func TestJSONForcesJSON(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[map[string]string] {
		return new(Result[map[string]string]).Data(map[string]string{"name": "bob"}).As(MIMEJSON)
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Header().Get(HeaderVary); got != "" {
		t.Fatalf("Vary = %q, want empty", got)
	}
	if got := rec.Body.String(); got != `{"name":"bob"}` {
		t.Fatalf("body = %q", got)
	}
}

func TestJSONUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
		return []byte(`custom`), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[struct{}] {
		return new(Result[struct{}]).Data(struct{}{}).As(MIMEJSON)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != "custom" {
		t.Fatalf("body = %q, want custom", got)
	}
}

func TestXMLForcesXML(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[xmlUser] {
		return new(Result[xmlUser]).Data(xmlUser{Name: "bob"}).As(MIMEXML)
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set("Accept", MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if got := rec.Header().Get(HeaderContentType); got != MIMEXML {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEXML)
	}
	if got := rec.Body.String(); got != "<xmlUser><Name>bob</Name></xmlUser>" {
		t.Fatalf("body = %q", got)
	}
}

func TestXMLUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: func(any) ([]byte, error) {
		return []byte("<custom/>"), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[xmlUser] {
		return new(Result[xmlUser]).Data(xmlUser{Name: "bob"}).As(MIMEXML)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEXML {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEXML)
	}
	if got := rec.Body.String(); got != "<custom/>" {
		t.Fatalf("body = %q, want <custom/>", got)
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
			send:   func(c *Ctx) error { c.Type(MIMETextPlainUTF8); return c.Send("ok") },
			wantCT: MIMETextPlainUTF8,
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
			send:   func(c *Ctx) error { c.Type(MIMETextHTMLUTF8); return c.Send("<b>x</b>") },
			wantCT: MIMETextHTMLUTF8,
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
	r := New()
	r.Get("/html", func(c *Ctx, _ struct{}) error {
		c.Type(MIMETextHTMLUTF8)
		return c.Send(struct{ A int }{1})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/html", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); !strings.Contains(got, "no encoder for "+MIMETextHTMLUTF8) {
		t.Fatalf("body = %q, want contains %q", got, "no encoder for "+MIMETextHTMLUTF8)
	}
}

// 只配一个格式不会清掉另一个：内置格式始终存在。
func TestNewKeepsDefaultJSONWhenOnlyXMLConfigured(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: func(any) ([]byte, error) {
		return []byte("<x/>"), nil
	}}}})
	r.Get("/u", func(c *Ctx, _ struct{}) xmlUser { return xmlUser{Name: "bob"} })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/u", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"Name":"bob"}` {
		t.Fatalf("body = %q", got)
	}
}

// 每个 Codecs 字段都必须在 resolve() 的表里出现且映射到正确的媒体名：新增字段漏了映射行会在这里失败。
func TestCodecsEntriesCoversEveryMedia(t *testing.T) {
	typ := reflect.TypeFor[Codecs]()
	codecType := reflect.TypeFor[Codec]()
	marker := func(any) ([]byte, error) { return []byte("marker"), nil }
	want := map[string]string{
		"JSON": MIMEJSON, "XML": MIMEXML, "TOML": MIMETOML, "YAML": MIMEYAML,
		"MsgPack": MIMEMsgPack, "Protobuf": MIMEProtobuf, "CBOR": MIMECBOR, "BSON": MIMEBSON,
	}
	seen := make(map[string]bool)

	fields := 0
	for i := range typ.NumField() {
		if typ.Field(i).Type != codecType {
			continue
		}
		fields++
		name := typ.Field(i).Name

		var f Codecs
		reflect.ValueOf(&f).Elem().Field(i).Set(reflect.ValueOf(Codec{Encode: marker}))
		f.resolve()

		found := ""
		for media, codec := range f.entries {
			if codec.Encode == nil {
				continue
			}
			if b, err := codec.Encode(nil); err == nil && string(b) == "marker" {
				found = media
			}
		}
		if found != want[name] {
			t.Fatalf("field %s maps to %q, want %q", name, found, want[name])
		}
		if seen[found] {
			t.Fatalf("field %s reuses media %q", name, found)
		}
		seen[found] = true
	}

	if fields != len(want) {
		t.Fatalf("Codecs has %d Codec fields, test covers %d", fields, len(want))
	}
	if fields != len(mediaOffers) {
		t.Fatalf("Codecs has %d Codec fields, mediaOffers lists %d", fields, len(mediaOffers))
	}
}

// 没有东西可写时不写 body：nil 接口与 nil 载体（*Result、*F 等）同一语义。
func TestSendNothingWritesNoBody(t *testing.T) {
	tests := []struct {
		name string
		set  func(r *App)
		path string
	}{
		{"nil interface", func(r *App) {
			r.Handle(http.MethodGet, "/empty", func(c *Ctx, _ struct{}) error {
				return c.Send(nil)
			})
		}, "/empty"},
		{"nil carrier pointer", func(r *App) {
			r.Handle(http.MethodGet, "/page", func(*Ctx, struct{}) *Result[int] {
				return nil
			})
		}, "/page"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New()
			tt.set(r)

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("Code = %d，want 200", rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("body = %q，want 空", rec.Body.String())
			}
		})
	}
}

// 包外类型即使有同名方法也不算载体：Split、Split+Media 都靠未导出的 sealed() 封口，format 本身就是未导出方法，都按普通值编码。
type foreignSplit struct{ A int }

func (foreignSplit) Split() (any, error) { return "carrier", nil }

type foreignSplitMedia struct{ A int }

func (foreignSplitMedia) Split() (any, error) { return "carrier", nil }

func (foreignSplitMedia) Media() string { return MIMEJSON }

type foreignFormat struct{ A int }

func (foreignFormat) Format() (string, any) {
	return MIMEJSON, map[string]string{"carrier": "yes"}
}

func TestForeignCarrierMethodsAreIgnored(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/split", func(*Ctx, struct{}) foreignSplit { return foreignSplit{A: 1} })
	r.Handle(http.MethodGet, "/split-media", func(*Ctx, struct{}) foreignSplitMedia { return foreignSplitMedia{A: 1} })
	r.Handle(http.MethodGet, "/format", func(*Ctx, struct{}) foreignFormat { return foreignFormat{A: 1} })

	for path, want := range map[string]string{
		"/split":       `{"A":1}`,
		"/split-media": `{"A":1}`,
		"/format":      `{"A":1}`,
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d，want 200", path, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Fatalf("%s: body = %q，want %q", path, got, want)
		}
	}
}

// Split 返回 nil 数据时同样不写 body：这是 Send 里 out == nil 的分支，不是编码 null。
func TestResultNilDataWritesNoBody(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/nil-data", func(*Ctx, struct{}) Result[any] {
		res := &Result[any]{}
		return *res.With(nil, nil)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nil-data", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("Code = %d，want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q，want 空", rec.Body.String())
	}
}

// nil 接收者的构造方法都自愈：返回新指针，媒体与错误按传入值落位。
func TestResultNilReceiversSelfHeal(t *testing.T) {
	var res *Result[xmlUser]

	tests := []struct {
		name   string
		got    *Result[xmlUser]
		data   xmlUser
		media  string
		hasErr bool
	}{
		{"with", res.With(xmlUser{Name: "a"}, nil), xmlUser{Name: "a"}, "", false},
		{"data", res.Data(xmlUser{Name: "b"}), xmlUser{Name: "b"}, "", false},
		{"data-media", res.Data(xmlUser{Name: "c"}, MIMEJSON), xmlUser{Name: "c"}, MIMEJSON, false},
		{"as", res.As(MIMEXML), xmlUser{}, MIMEXML, false},
		{"error", res.Error(errors.New("boom")), xmlUser{}, "", true},
	}

	for _, tt := range tests {
		if tt.got == nil {
			t.Fatalf("%s：nil 接收者应返回新指针", tt.name)
		}
		if got := tt.got.Media(); got != tt.media {
			t.Errorf("%s：media = %q，want %q", tt.name, got, tt.media)
		}
		data, err := tt.got.Split()
		if data != tt.data {
			t.Errorf("%s：data = %#v，want %#v", tt.name, data, tt.data)
		}
		if (err != nil) != tt.hasErr {
			t.Errorf("%s：err = %v，want hasErr = %v", tt.name, err, tt.hasErr)
		}
	}
}
