package mie

import (
	"encoding/xml"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type testUnknownMedia struct{}

func (testUnknownMedia) Media() string { return "application/x-unknown" }

type testCSVMedia struct{}

func (testCSVMedia) Media() string { return "text/csv" }

// 没有东西可写时不写 body：nil 接口与 nil 载体（*Result、*JSON 等）同一语义。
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
		{"nil typed carrier pointer", func(r *App) {
			r.Handle(http.MethodGet, "/json", func(*Ctx, struct{}) *JSON[int] {
				return nil
			})
		}, "/json"},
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

// 包外类型即使有同名方法也不算载体：carrier 的 sendPtr/sendValue 未导出，只有本包的 Format 能实现，外部值一律按普通值编码。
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

// Split 返回 nil 数据时同样不写 body，但已设状态码与响应头仍应生效。
func TestResultNilDataWritesNoBody(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/nil-data", func(*Ctx, struct{}) Result[any] {
		var res *Result[any]
		return *res.With(nil, nil)
	})
	r.Handle(http.MethodGet, "/nil-data-meta", func(*Ctx, struct{}) (res *JSON[any]) {
		return res.Meta(http.StatusCreated).Header("X-Id", "42")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nil-data", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("/nil-data: Code/body = %d/%q，want 200 空", rec.Code, rec.Body.String())
	}

	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/nil-data-meta", nil))
	if rec2.Code != http.StatusCreated {
		t.Fatalf("/nil-data-meta: Code = %d，want 201", rec2.Code)
	}
	if got := rec2.Header().Get("X-Id"); got != "42" {
		t.Fatalf("/nil-data-meta: X-Id = %q，want 42", got)
	}
	if rec2.Body.Len() != 0 {
		t.Fatalf("/nil-data-meta: body = %q，want 空", rec2.Body.String())
	}
}

// nil 接收者的构造方法都自愈：返回新指针，数据、状态码、响应头与错误按传入值落位。
func TestResultNilReceiversSelfHeal(t *testing.T) {
	var res *Result[xmlUser]

	tests := []struct {
		name   string
		got    *Result[xmlUser]
		data   xmlUser
		status int
		hdrs   int
		hasErr bool
	}{
		{"with", res.With(xmlUser{Name: "a"}, nil), xmlUser{Name: "a"}, 0, 0, false},
		{"data", res.With(xmlUser{Name: "b"}), xmlUser{Name: "b"}, 0, 0, false},
		{"error", res.Error(errors.New("boom")), xmlUser{}, 0, 0, true},
		{"status", res.Meta(http.StatusCreated), xmlUser{}, http.StatusCreated, 0, false},
		{"header", res.Header("X-One", "1"), xmlUser{}, 0, 1, false},
		{"headers", res.Meta(0, Header{"X-A", "1"}, Header{"X-B", "2"}), xmlUser{}, 0, 2, false},
	}

	for _, tt := range tests {
		if tt.got == nil {
			t.Fatalf("%s：nil 接收者应返回新指针", tt.name)
		}
		if tt.got.Media() != "" {
			t.Errorf("%s：Result.Media() = %q，want 空", tt.name, tt.got.Media())
		}
		if tt.got.Status != tt.status {
			t.Errorf("%s：status = %d，want %d", tt.name, tt.got.Status, tt.status)
		}
		if len(tt.got.Headers) != tt.hdrs {
			t.Errorf("%s：len(headers) = %d，want %d", tt.name, len(tt.got.Headers), tt.hdrs)
		}
		if tt.got.Data != tt.data {
			t.Errorf("%s：Data = %#v，want %#v", tt.name, tt.got.Data, tt.data)
		}
		if (tt.got.Err != nil) != tt.hasErr {
			t.Errorf("%s：Err = %v，want hasErr = %v", tt.name, tt.got.Err, tt.hasErr)
		}
	}
}

func TestFormatStatusAndHeaders(t *testing.T) {
	t.Run("链式 Status 与多条 Header 正常写入并覆盖 Ctx 预设", func(t *testing.T) {
		r := New()
		r.Post("/users", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			c.Status(http.StatusAccepted).Header("X-Shared", "from-ctx").Header("X-Keep", "yes")
			return res.Meta(http.StatusCreated).
				Header("Location", "/users/1").
				Header("X-Shared", "from-res").
				Header("ETag", `"v1"`).
				With(xmlUser{Name: "mie"})
		})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/users", nil))

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/users/1" {
			t.Fatalf("Location = %q", got)
		}
		if got := rec.Header().Get("X-Shared"); got != "from-res" {
			t.Fatalf("X-Shared = %q, want from-res", got)
		}
		if got := rec.Header().Get("X-Keep"); got != "yes" {
			t.Fatalf("X-Keep = %q, want yes", got)
		}
		if got := rec.Header().Get("ETag"); got != `"v1"` {
			t.Fatalf("ETag = %q", got)
		}
		if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
			t.Fatalf("Content-Type = %q", got)
		}
	})

	t.Run("非 nil 接收者链式后置 Status 与 Header", func(t *testing.T) {
		r := New()
		r.Post("/after", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			return res.With(xmlUser{Name: "mie"}).Meta(http.StatusCreated).Header("X-Order", "after")
		})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/after", nil))

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201", rec.Code)
		}
		if got := rec.Header().Get("X-Order"); got != "after" {
			t.Fatalf("X-Order = %q, want after", got)
		}
		if got := rec.Body.String(); got != `{"Name":"mie"}` {
			t.Fatalf("body = %q", got)
		}
	})

	t.Run("出错时丢弃 Status 与 Header，绝不污染错误响应", func(t *testing.T) {
		r := New()
		r.Get("/fail", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			return res.Meta(http.StatusCreated).
				Header("Cache-Control", "public, max-age=60").
				With(xmlUser{Name: "mie"}, Status404NotFound("missing"))
		})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/fail", nil))

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "" {
			t.Fatalf("Cache-Control leaked into error response: %q", got)
		}
	})

	t.Run("res.Meta(204) 跳过编码且不写 Content-Type", func(t *testing.T) {
		r := New()
		r.Delete("/users", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			return res.Meta(http.StatusNoContent).Header("X-Deleted", "1")
		})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/users", nil))

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("body = %q, want empty", rec.Body.String())
		}
		if got := rec.Header().Get(HeaderContentType); got != "" {
			t.Fatalf("Content-Type = %q, want empty", got)
		}
		if got := rec.Header().Get("X-Deleted"); got != "1" {
			t.Fatalf("X-Deleted = %q, want 1", got)
		}
	})

	t.Run("Headers 整体替换且 slices.Clip 不污染外部切片", func(t *testing.T) {
		shared := make([]Header, 1, 4)
		shared[0] = Header{"Cache-Control", "no-store"}
		backing := shared[:cap(shared)]
		backing[1] = Header{"Sentinel", "untouched"}

		var res *JSON[string]
		res = res.Header("Old", "gone").
			Meta(0, shared...).
			Meta(0). // 不传 headers 保持原头不变
			Header("X-Extra", "ok").
			With("hi")

		if backing[1].Key != "Sentinel" || backing[1].Value != "untouched" {
			t.Fatalf("shared backing array mutated: %+v", backing[1])
		}

		r := New()
		r.Get("/h", func(c *Ctx, _ struct{}) *JSON[string] { return res })
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/h", nil))

		if got := rec.Header().Get("Old"); got != "" {
			t.Fatalf("Old header should be replaced, got %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control = %q", got)
		}
		if got := rec.Header().Get("X-Extra"); got != "ok" {
			t.Fatalf("X-Extra = %q", got)
		}
	})
}

func TestSendFormattedWithoutEncoderFails(t *testing.T) {
	r := New()
	r.Get("/raw", func(c *Ctx, _ struct{}) (res *Format[struct{ A int }, testUnknownMedia]) {
		return res.With(struct{ A int }{1})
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

// 表里注册了但没有 Encode 的媒体：注册期即 panic；直接调 c.Send 也在运行期报错、不把 string 当原样写。
func TestRegisteredMediaWithoutEncoderFails(t *testing.T) {
	t.Run("路由注册期 panic（指针与值）", func(t *testing.T) {
		mustPanicWith(t, "requires encoder for "+MIMETOML, func() {
			New().Get("/toml", func(c *Ctx, _ struct{}) *TOML[string] { return nil })
		})
		mustPanicWith(t, "requires encoder for "+MIMETOML, func() {
			New().Get("/toml", func(c *Ctx, _ struct{}) TOML[string] { return TOML[string]{} })
		})
	})

	t.Run("中间件注册期 panic", func(t *testing.T) {
		mustPanicWith(t, "requires encoder for "+MIMETOML, func() {
			New().Use(func(c *Ctx, _ struct{}) *TOML[string] { return nil })
		})
	})

	t.Run("TypedRouter 注册期同样校验", func(t *testing.T) {
		type appCtx struct{ *Ctx }
		mustPanicWith(t, "requires encoder for "+MIMETOML, func() {
			tr := New().WithContext(func(c *Ctx) *appCtx { return &appCtx{c} })
			tr.Get("/toml", func(c *appCtx, _ struct{}) *TOML[string] { return nil })
		})
	})

	t.Run("OUT 多重指针注册期 panic", func(t *testing.T) {
		mustPanicWith(t, "must not be a multi-level pointer", func() {
			New().Get("/bad-fmt", func(c *Ctx, _ struct{}) **JSON[int] { return nil })
		})
		mustPanicWith(t, "must not be a multi-level pointer", func() {
			New().Get("/bad-val", func(c *Ctx, _ struct{}) **xmlUser { return nil })
		})
	})

	t.Run("配置编码器后正常注册并通过", func(t *testing.T) {
		r := New(Config{Codecs: Codecs{TOML: Codec{Encode: func(any) ([]byte, error) {
			return []byte("k = 1\n"), nil
		}}}})
		r.Get("/toml", func(c *Ctx, _ struct{}) (res *TOML[string]) { return res.With("x") })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/toml", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "k = 1\n" {
			t.Fatalf("status/body = %d/%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("OUT = error 手动 c.Send 未配编码器的 TOML 仍报 500", func(t *testing.T) {
		r := New()
		r.Get("/toml", func(c *Ctx, _ struct{}) error {
			var res *TOML[string]
			return c.Send(res.With("x"))
		})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/toml", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if got := rec.Body.String(); !strings.Contains(got, "no encoder for "+MIMETOML) {
			t.Fatalf("body = %q", got)
		}
	})
}

// 没有编码器的格式按值类型决定：string/[]byte 原样写出，自定义 Media 同样生效。
func TestSendFormattedBytesWithoutEncoderWriteRaw(t *testing.T) {
	for name, value := range map[string]any{
		"string": "a,b",
		"bytes":  []byte("a,b"),
	} {
		t.Run(name, func(t *testing.T) {
			r := New()
			r.Get("/raw", func(c *Ctx, _ struct{}) (res *Format[any, testCSVMedia]) {
				return res.With(value)
			})

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw", nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != "text/csv" {
				t.Fatalf("Content-Type = %q, want text/csv", got)
			}
			if got := rec.Body.String(); got != "a,b" {
				t.Fatalf("body = %q, want %q", got, "a,b")
			}
		})
	}
}

func TestTextFormatsWriteRaw(t *testing.T) {
	type myBytes []byte

	r := New()
	r.Get("/html", func(c *Ctx, _ struct{}) (res *HTML[template.HTML]) {
		return res.With("<h1>mie</h1>")
	})
	r.Get("/text", func(c *Ctx, _ struct{}) (res *Text[myBytes]) {
		return res.With(myBytes("plain"))
	})
	r.Get("/md", func(c *Ctx, _ struct{}) (res *Markdown[string]) {
		return res.With("# title")
	})

	tests := []struct {
		path string
		ct   string
		body string
	}{
		{"/html", MIMEHTML, "<h1>mie</h1>"},
		{"/text", MIMEText, "plain"},
		{"/md", MIMEMarkdown, "# title"},
	}

	for _, tt := range tests {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", tt.path, rec.Code)
		}
		if got := rec.Header().Get(HeaderContentType); got != tt.ct {
			t.Fatalf("%s: Content-Type = %q, want %q", tt.path, got, tt.ct)
		}
		if got := rec.Body.String(); got != tt.body {
			t.Fatalf("%s: body = %q, want %q", tt.path, got, tt.body)
		}
	}
}

func TestJSONForcesJSON(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) (res *JSON[map[string]string]) {
		return res.With(map[string]string{"name": "bob"})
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

// 显式媒体优先于处理器已设的 Content-Type：声明了就不再读它。
func TestResultMediaOverridesHandlerContentType(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) (res *JSON[map[string]string]) {
		c.Type(MIMEXML)
		return res.With(map[string]string{"name": "bob"})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"name":"bob"}` {
		t.Fatalf("body = %q", got)
	}
}

func TestXMLForcesXML(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) (res *XML[xmlUser]) {
		return res.With(xmlUser{Name: "bob"})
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

func TestResultErr(t *testing.T) {
	want := errors.New("boom")
	if got := new(Result[int]).Error(want).Err; !errors.Is(got, want) {
		t.Fatalf("Err = %v, want %v", got, want)
	}

	if got := new(Result[int]).Err; got != nil {
		t.Fatalf("零值 Err = %v, want nil", got)
	}

	// 单参 With(v) 不覆盖已有 Err；双参 With(fn()) 接住 (T, error) 多返回值。
	r := new(Result[int]).Error(want).With(42)
	if r.Data != 42 || !errors.Is(r.Err, want) {
		t.Fatalf("单参 With 应保留 Err：got Data=%d Err=%v", r.Data, r.Err)
	}
	multi := func() (int, error) { return 7, want }
	var res *Result[int]
	res = res.With(multi())
	if res.Data != 7 || !errors.Is(res.Err, want) {
		t.Fatalf("双参 With(fn()) got Data=%d Err=%v", res.Data, res.Err)
	}
}

type headerSpyWriter struct {
	hdr       http.Header
	seenAt103 string
}

func (s *headerSpyWriter) Header() http.Header         { return s.hdr }
func (s *headerSpyWriter) Write(b []byte) (int, error) { return len(b), nil }
func (s *headerSpyWriter) WriteHeader(code int) {
	if code == http.StatusEarlyHints {
		s.seenAt103 = s.hdr.Get("Link")
	}
}

// 1xx（如 103 Early Hints）会立即 WriteHeader：sendFormat 必须先写头再调 SetStatus。
func TestFormatMetaWritesHeadersBefore1xxStatus(t *testing.T) {
	r := New()
	r.Get("/hints", func(c *Ctx, _ struct{}) (res *HTML[string]) {
		return res.Meta(http.StatusEarlyHints).
			Header("Link", "</app.css>; rel=preload").
			With("<h1>hi</h1>")
	})

	sw := &headerSpyWriter{hdr: http.Header{}}
	r.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/hints", nil))

	if sw.seenAt103 != "</app.css>; rel=preload" {
		t.Fatalf("Link header at 103 WriteHeader = %q, want %q", sw.seenAt103, "</app.css>; rel=preload")
	}
}

// M 传入接口类型（如 Media 本身）时注册期直接给出清晰 panic，而不是裸 nil 解引用。
func TestFormatInterfaceMediaPanicsClearly(t *testing.T) {
	mustPanicWith(t, "Format requires a concrete Media type", func() {
		New().Get("/bad-media", func(c *Ctx, _ struct{}) *Format[string, Media] {
			return nil
		})
	})
}

type literalTypedErr struct{}

func (*literalTypedErr) Error() string { return "typed" }

// 字面量直接写入 typed-nil 错误时，sendFormat 必须用 nilErr 清洗，不能误判为真错误。
func TestFormatLiteralTypedNilErr(t *testing.T) {
	var typedNil *literalTypedErr
	r := New()
	r.Get("/ok", func(c *Ctx, _ struct{}) *JSON[xmlUser] {
		return &JSON[xmlUser]{
			Data:   xmlUser{Name: "mie"},
			Err:    typedNil,
			Status: http.StatusCreated,
		}
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"Name":"mie"}` {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// Meta(0, headers...) 只替换响应头，不覆盖此前已设置的 Status。
func TestFormatMetaZeroStatusPreservesExisting(t *testing.T) {
	var res *JSON[string]
	res = res.Meta(http.StatusCreated).Meta(0, Header{"X-A", "1"})
	if res.Status != http.StatusCreated {
		t.Fatalf("Status = %d, want 201", res.Status)
	}
	if len(res.Headers) != 1 || res.Headers[0].Key != "X-A" || res.Headers[0].Value != "1" {
		t.Fatalf("Headers = %+v, want [X-A:1]", res.Headers)
	}
}

// 锁定：Format 只拆最外层一次，内层 Format 按普通数据编码，不二次拆包、不漏外层头也不覆盖外层媒体。
func TestFormatUnwrapsOnlyOuterLayer(t *testing.T) {
	r := New()
	r.Get("/nested-err", func(c *Ctx, _ struct{}) (res *JSON[any]) {
		var inner *JSON[string]
		return res.Meta(http.StatusCreated).Header("X-Outer", "1").With(inner.Error(Status404NotFound("nope")))
	})
	r.Get("/nested-media", func(c *Ctx, _ struct{}) (res *XML[JSON[xmlUser]]) {
		return res.With(JSON[xmlUser]{Data: xmlUser{Name: "mie"}})
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nested-err", nil))
	if rec.Code != http.StatusCreated || rec.Header().Get("X-Outer") != "1" {
		t.Fatalf("nested-err: code=%d X-Outer=%q body=%q", rec.Code, rec.Header().Get("X-Outer"), rec.Body.String())
	}
	if rec.Header().Get(HeaderContentType) != MIMEJSON {
		t.Fatalf("nested-err: Content-Type=%q, want %q", rec.Header().Get(HeaderContentType), MIMEJSON)
	}

	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/nested-media", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get(HeaderContentType) != MIMEXML {
		t.Fatalf("nested-media: code=%d Content-Type=%q body=%q", rec2.Code, rec2.Header().Get(HeaderContentType), rec2.Body.String())
	}
}

type ptrXMLUser struct{ Name string }

func (u *ptrXMLUser) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	return e.EncodeElement("PTR:"+u.Name, start)
}

// 锁定：Format[struct, M] 按值 T 交给编码器，与处理器直接返回 T 的编码语义一致，不误触发指针接收者方法。
func TestFormatEncodesStructByValue(t *testing.T) {
	r := New()
	r.Get("/direct", func(c *Ctx, _ struct{}) ptrXMLUser {
		return ptrXMLUser{Name: "bob"}
	})
	r.Get("/wrapped", func(c *Ctx, _ struct{}) (res *XML[ptrXMLUser]) {
		return res.With(ptrXMLUser{Name: "bob"})
	})

	reqDirect := httptest.NewRequest(http.MethodGet, "/direct", nil)
	reqDirect.Header.Set(HeaderAccept, MIMEXML)
	recDirect := httptest.NewRecorder()
	r.ServeHTTP(recDirect, reqDirect)

	recWrapped := httptest.NewRecorder()
	r.ServeHTTP(recWrapped, httptest.NewRequest(http.MethodGet, "/wrapped", nil))

	if recWrapped.Body.String() != recDirect.Body.String() {
		t.Fatalf("wrapped = %q, direct = %q", recWrapped.Body.String(), recDirect.Body.String())
	}
}

// 锁定：With 在 nil 与非 nil 接收者下都用 nilErr 清洗 typed-nil 错误，公开 Err 字段恒为真实 nil。
func TestFormatWithNormalizesTypedNilErr(t *testing.T) {
	var typedNil *literalTypedErr
	var nilRes *Result[int]
	if got := nilRes.With(1, typedNil); got.Err != nil {
		t.Fatalf("nil receiver With(typedNil).Err = %#v, want nil", got.Err)
	}
	if got := new(Result[int]).With(2, typedNil); got.Err != nil {
		t.Fatalf("non-nil receiver With(typedNil).Err = %#v, want nil", got.Err)
	}
}

// 锁定：字面量预分配 Headers 容量后链式调用 Header，不覆盖原有容量。
func TestFormatHeaderPreservesPreallocatedCap(t *testing.T) {
	res := (&JSON[string]{Headers: make([]Header, 0, 8)}).Header("X-A", "1")
	if cap(res.Headers) != 8 || len(res.Headers) != 1 || res.Headers[0].Key != "X-A" {
		t.Fatalf("Headers len=%d cap=%d val=%+v, want len=1 cap=8", len(res.Headers), cap(res.Headers), res.Headers)
	}
}
