package mie

import (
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

// 包外类型即使有同名方法也不算载体：Split、Split+Media 都靠未导出的 applyMeta() 封口，都按普通值编码。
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
		return res.Status(http.StatusCreated).Header("X-Id", "42")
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
		{"data", res.Data(xmlUser{Name: "b"}), xmlUser{Name: "b"}, 0, 0, false},
		{"error", res.Error(errors.New("boom")), xmlUser{}, 0, 0, true},
		{"status", res.Status(http.StatusCreated), xmlUser{}, http.StatusCreated, 0, false},
		{"header", res.Header("X-One", "1"), xmlUser{}, 0, 1, false},
		{"headers", res.Headers([]Header{{"X-A", "1"}, {"X-B", "2"}}), xmlUser{}, 0, 2, false},
	}

	for _, tt := range tests {
		if tt.got == nil {
			t.Fatalf("%s：nil 接收者应返回新指针", tt.name)
		}
		if tt.got.Media() != "" {
			t.Errorf("%s：Result.Media() = %q，want 空", tt.name, tt.got.Media())
		}
		if tt.got.status != tt.status {
			t.Errorf("%s：status = %d，want %d", tt.name, tt.got.status, tt.status)
		}
		if len(tt.got.headers) != tt.hdrs {
			t.Errorf("%s：len(headers) = %d，want %d", tt.name, len(tt.got.headers), tt.hdrs)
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

func TestFormatStatusAndHeaders(t *testing.T) {
	t.Run("链式 Status 与多条 Header 正常写入并覆盖 Ctx 预设", func(t *testing.T) {
		r := New()
		r.Post("/users", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			c.Status(http.StatusAccepted).Header("X-Shared", "from-ctx").Header("X-Keep", "yes")
			return res.Status(http.StatusCreated).
				Header("Location", "/users/1").
				Header("X-Shared", "from-res").
				Header("ETag", `"v1"`).
				Data(xmlUser{Name: "mie"})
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
			return res.Data(xmlUser{Name: "mie"}).Status(http.StatusCreated).Header("X-Order", "after")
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
			return res.Status(http.StatusCreated).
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

	t.Run("res.Status(204) 跳过编码且不写 Content-Type", func(t *testing.T) {
		r := New()
		r.Delete("/users", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			return res.Status(http.StatusNoContent).Header("X-Deleted", "1")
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
			Headers(shared).
			Headers(nil). // 空切片保持原头不变
			Header("X-Extra", "ok").
			Data("hi")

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
		return res.Data(struct{ A int }{1})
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
		r.Get("/toml", func(c *Ctx, _ struct{}) (res *TOML[string]) { return res.Data("x") })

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
			return c.Send(res.Data("x"))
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
				return res.Data(value)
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
		return res.Data("<h1>mie</h1>")
	})
	r.Get("/text", func(c *Ctx, _ struct{}) (res *Text[myBytes]) {
		return res.Data(myBytes("plain"))
	})
	r.Get("/md", func(c *Ctx, _ struct{}) (res *Markdown[string]) {
		return res.Data("# title")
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
		return res.Data(map[string]string{"name": "bob"})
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
		return res.Data(map[string]string{"name": "bob"})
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

func TestJSONUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
		return []byte(`custom`), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) (res *JSON[struct{}]) {
		return res.Data(struct{}{})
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
	r.Get("/user", func(c *Ctx, _ struct{}) (res *XML[xmlUser]) {
		return res.Data(xmlUser{Name: "bob"})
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
	r.Get("/user", func(c *Ctx, _ struct{}) (res *XML[xmlUser]) {
		return res.Data(xmlUser{Name: "bob"})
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

func TestResultErr(t *testing.T) {
	want := errors.New("boom")
	if got := new(Result[int]).Error(want).Err(); !errors.Is(got, want) {
		t.Fatalf("Err() = %v, want %v", got, want)
	}

	if got := new(Result[int]).Err(); got != nil {
		t.Fatalf("零值 Err() = %v, want nil", got)
	}

	var r *Result[int]
	if got := r.Err(); got != nil {
		t.Fatalf("nil 接收者 Err() = %v, want nil", got)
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

// 1xx（如 103 Early Hints）会立即 WriteHeader：applyMeta 必须先写头再调 SetStatus。
func TestFormatApplyMetaWritesHeadersBefore1xxStatus(t *testing.T) {
	r := New()
	r.Get("/hints", func(c *Ctx, _ struct{}) (res *HTML[string]) {
		return res.Status(http.StatusEarlyHints).
			Header("Link", "</app.css>; rel=preload").
			Data("<h1>hi</h1>")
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
