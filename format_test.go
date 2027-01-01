package mie

import (
	"encoding/xml"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"slices"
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

			rec := doGet(r, tt.path)

			if rec.Code != http.StatusOK {
				t.Fatalf("Code = %d，want 200", rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("body = %q，want 空", rec.Body.String())
			}
		})
	}
}

// Format 返回 nil 数据时同样不写 body，但已设状态码与响应头仍应生效。
func TestResultNilDataWritesNoBody(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/nil-data", func(*Ctx, struct{}) Result[any] {
		var res *Result[any]
		return *res.With(nil, nil)
	})
	r.Handle(http.MethodGet, "/nil-data-meta", func(*Ctx, struct{}) *JSON[any] {
		return &JSON[any]{Status: http.StatusCreated, Headers: []KV{{Key: "X-Id", Val: "42"}}}
	})

	rec := doGet(r, "/nil-data")
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("/nil-data: Code/body = %d/%q，want 200 空", rec.Code, rec.Body.String())
	}

	rec2 := doGet(r, "/nil-data-meta")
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

// nil 接收者调用 With 自动分配新指针：数据与错误按传入值落位，其余元信息保持零值。
func TestResultNilReceiversSelfHeal(t *testing.T) {
	var res *Result[xmlUser]

	tests := []struct {
		name   string
		got    *Result[xmlUser]
		data   xmlUser
		hasErr bool
	}{
		{"with", res.With(xmlUser{Name: "a"}, nil), xmlUser{Name: "a"}, false},
		{"data", res.With(xmlUser{Name: "b"}), xmlUser{Name: "b"}, false},
		{"with_err", res.With(xmlUser{}, errors.New("boom")), xmlUser{}, true},
	}

	for _, tt := range tests {
		if tt.got == nil {
			t.Fatalf("%s：nil 接收者应返回新指针", tt.name)
		}
		if tt.got.Media() != "" {
			t.Errorf("%s：Result.Media() = %q，want 空", tt.name, tt.got.Media())
		}
		if tt.got.Status != 0 {
			t.Errorf("%s：status = %d，want 0", tt.name, tt.got.Status)
		}
		if len(tt.got.Headers) != 0 {
			t.Errorf("%s：len(headers) = %d，want 0", tt.name, len(tt.got.Headers))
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
	t.Run("字面量 Status 与多条 Headers 正常写入并覆盖 Ctx 预设", func(t *testing.T) {
		r := New()
		r.Post("/users", func(c *Ctx, _ struct{}) *JSON[xmlUser] {
			c.Status(http.StatusAccepted).Header("X-Shared", "from-ctx").Header("X-Keep", "yes")
			return &JSON[xmlUser]{
				Data:   xmlUser{Name: "mie"},
				Status: http.StatusCreated,
				Headers: []KV{
					{Key: "Location", Val: "/users/1"},
					{Key: "X-Shared", Val: "from-res"},
					{Key: "ETag", Val: `"v1"`},
				},
			}
		})

		rec := doReq(r, http.MethodPost, "/users", nil)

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

	t.Run("With 初始化后设置 Status 与 Headers", func(t *testing.T) {
		r := New()
		r.Post("/after", func(c *Ctx, _ struct{}) (res *JSON[xmlUser]) {
			res = res.With(xmlUser{Name: "mie"})
			res.Status = http.StatusCreated
			res.Headers = []KV{{Key: "X-Order", Val: "after"}}
			return res
		})

		rec := doReq(r, http.MethodPost, "/after", nil)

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

	t.Run("出错时丢弃 Status 与 Headers，绝不污染错误响应", func(t *testing.T) {
		r := New()
		r.Get("/fail", func(c *Ctx, _ struct{}) *JSON[xmlUser] {
			return &JSON[xmlUser]{
				Data:    xmlUser{Name: "mie"},
				Err:     Status404NotFound("missing"),
				Status:  http.StatusCreated,
				Headers: []KV{{Key: "Cache-Control", Val: "public, max-age=60"}},
			}
		})

		rec := doGet(r, "/fail")

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "" {
			t.Fatalf("Cache-Control leaked into error response: %q", got)
		}
	})

	t.Run("Headers 同切片重复同名 Key（含大小写差异）按多值保留并覆盖前置预设", func(t *testing.T) {
		r := New()
		r.Get("/multi", func(c *Ctx, _ struct{}) *JSON[string] {
			c.Header("Set-Cookie", "stale=0")
			return &JSON[string]{
				Data: "ok",
				Headers: []KV{
					{Key: "Set-Cookie", Val: "a=1"},
					{Key: "set-cookie", Val: "b=2"},
					{Key: "Link", Val: "</a.css>; rel=preload"},
					{Key: "Link", Val: "</b.js>; rel=preload"},
				},
			}
		})

		rec := doGet(r, "/multi")
		if got := rec.Header().Values("Set-Cookie"); len(got) != 2 || got[0] != "a=1" || got[1] != "b=2" {
			t.Fatalf("Set-Cookie = %v, want [a=1 b=2]", got)
		}
		if got := rec.Header().Values("Link"); len(got) != 2 || got[0] != "</a.css>; rel=preload" || got[1] != "</b.js>; rel=preload" {
			t.Fatalf("Link = %v, want 2 preload links", got)
		}
	})

	t.Run("Headers 预设覆盖、打散同名追加与 Clip 隔离相邻槽位", func(t *testing.T) {
		r := New()
		r.Get("/scattered", func(c *Ctx, _ struct{}) error {
			c.Header("X-A", "stale-a").Header("X-B", "stale-b")
			if err := c.Send(&JSON[string]{
				Data:   "ok",
				Status: http.StatusNoContent,
				Headers: []KV{
					{Key: "X-A", Val: "a1"},
					{Key: "X-B", Val: "b1"},
					{Key: "x-a", Val: "a2"},
					{Key: "X-C", Val: "c1"},
				},
			}); err != nil {
				return err
			}
			// applyMeta 写完头后再向中间头追加值，验证 slices.Clip 未写穿相邻槽位。
			c.W.Header().Add("X-B", "b2")
			return nil
		})

		rec := doGet(r, "/scattered")
		if got := rec.Header().Values("X-A"); !slices.Equal(got, []string{"a1", "a2"}) {
			t.Fatalf("X-A = %v, want [a1 a2]", got)
		}
		if got := rec.Header().Values("X-B"); !slices.Equal(got, []string{"b1", "b2"}) {
			t.Fatalf("X-B = %v, want [b1 b2]", got)
		}
		if got := rec.Header().Values("X-C"); !slices.Equal(got, []string{"c1"}) {
			t.Fatalf("X-C = %v, want [c1]", got)
		}
	})

	t.Run("Headers 空头名在单条与多条路径均不越界", func(t *testing.T) {
		r := New()
		r.Get("/empty1", func(c *Ctx, _ struct{}) *JSON[string] {
			return &JSON[string]{Data: "ok", Headers: []KV{{Key: "", Val: "v1"}}}
		})
		r.Get("/empty2", func(c *Ctx, _ struct{}) *JSON[string] {
			return &JSON[string]{Data: "ok", Headers: []KV{{Key: "", Val: "v1"}, {Key: "X-Ok", Val: "1"}}}
		})

		if rec := doGet(r, "/empty1"); rec.Code != 200 || rec.Header().Get("") != "v1" {
			t.Fatalf("empty1: code=%d val=%q", rec.Code, rec.Header().Get(""))
		}
		if rec := doGet(r, "/empty2"); rec.Code != 200 || rec.Header().Get("") != "v1" || rec.Header().Get("X-Ok") != "1" {
			t.Fatalf("empty2: code=%d empty=%q x-ok=%q", rec.Code, rec.Header().Get(""), rec.Header().Get("X-Ok"))
		}
	})
}

func TestSendFormattedWithoutEncoderFails(t *testing.T) {
	r := New()
	r.Get("/raw", func(c *Ctx, _ struct{}) (res *Format[struct{ A int }, testUnknownMedia]) {
		return res.With(struct{ A int }{1})
	})

	rec := doGet(r, "/raw")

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

		rec := doGet(r, "/toml")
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

		rec := doGet(r, "/toml")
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

			rec := doGet(r, "/raw")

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
		rec := doGet(r, tt.path)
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

func TestFormatForcesMediaType(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: xml.Marshal}}})
	r.Get("/json", func(c *Ctx, _ struct{}) (res *JSON[map[string]string]) {
		return res.With(map[string]string{"name": "bob"})
	})
	r.Get("/xml", func(c *Ctx, _ struct{}) (res *XML[xmlUser]) {
		return res.With(xmlUser{Name: "bob"})
	})

	cases := []struct {
		path, accept, wantType, wantBody string
	}{
		{"/json", "text/html", MIMEJSON, `{"name":"bob"}`},
		{"/xml", MIMEJSON, MIMEXML, "<xmlUser><Name>bob</Name></xmlUser>"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := doReq(r, http.MethodGet, tc.path, nil, "Accept", tc.accept)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.wantType {
				t.Fatalf("Content-Type = %q, want %q", got, tc.wantType)
			}
			if got := rec.Header().Get(HeaderVary); got != "" {
				t.Fatalf("Vary = %q, want empty", got)
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Fatalf("body = %q, want %q", got, tc.wantBody)
			}
		})
	}
}

// 显式媒体优先于处理器已设的 Content-Type：声明了就不再读它。
func TestResultMediaOverridesHandlerContentType(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) (res *JSON[map[string]string]) {
		c.Type(MIMEXML)
		return res.With(map[string]string{"name": "bob"})
	})

	rec := doGet(r, "/user")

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

func TestResultErr(t *testing.T) {
	want := errors.New("boom")
	if got := new(Result[int]).Err; got != nil {
		t.Fatalf("零值 Err = %v, want nil", got)
	}

	// 单参 With(v) 不覆盖已有 Err；双参 With(fn()) 接住 (T, error) 多返回值。
	r := (&Result[int]{Err: want}).With(42)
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

// 1xx（如 103 Early Hints）会立即 WriteHeader：applyMeta 必须先写头再调 SetStatus。
func TestFormatWritesHeadersBefore1xxStatus(t *testing.T) {
	r := New()
	r.Get("/hints", func(c *Ctx, _ struct{}) *HTML[string] {
		return &HTML[string]{
			Data:    "<h1>hi</h1>",
			Status:  http.StatusEarlyHints,
			Headers: []KV{{Key: "Link", Val: "</app.css>; rel=preload"}},
		}
	})

	var seenAt103 string
	sw := &spyWriter{
		h: http.Header{},
		onWrite: func(code int, h http.Header) {
			if code == http.StatusEarlyHints {
				seenAt103 = h.Get("Link")
			}
		},
	}
	r.ServeHTTP(sw, httptest.NewRequest(http.MethodGet, "/hints", nil))

	if seenAt103 != "</app.css>; rel=preload" {
		t.Fatalf("Link header at 103 WriteHeader = %q, want %q", seenAt103, "</app.css>; rel=preload")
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

// 字面量直接写入 typed-nil 错误时，Format.sendPtr 必须用 nilErr 清洗，不能误判为真错误。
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

	rec := doGet(r, "/ok")
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"Name":"mie"}` {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// 锁定：Format 只拆最外层一次，内层 Format 按普通数据编码，不二次拆包、不漏外层头也不覆盖外层媒体。
func TestFormatUnwrapsOnlyOuterLayer(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: xml.Marshal}}})
	r.Get("/nested-err", func(c *Ctx, _ struct{}) *JSON[any] {
		return &JSON[any]{
			Data:    &JSON[string]{Err: Status404NotFound("nope")},
			Status:  http.StatusCreated,
			Headers: []KV{{Key: "X-Outer", Val: "1"}},
		}
	})
	r.Get("/nested-media", func(c *Ctx, _ struct{}) (res *XML[JSON[xmlUser]]) {
		return res.With(JSON[xmlUser]{Data: xmlUser{Name: "mie"}})
	})

	rec := doGet(r, "/nested-err")
	if rec.Code != http.StatusCreated || rec.Header().Get("X-Outer") != "1" {
		t.Fatalf("nested-err: code=%d X-Outer=%q body=%q", rec.Code, rec.Header().Get("X-Outer"), rec.Body.String())
	}
	if rec.Header().Get(HeaderContentType) != MIMEJSON {
		t.Fatalf("nested-err: Content-Type=%q, want %q", rec.Header().Get(HeaderContentType), MIMEJSON)
	}

	rec2 := doGet(r, "/nested-media")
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
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: xml.Marshal}}})
	r.Get("/direct", func(c *Ctx, _ struct{}) ptrXMLUser {
		return ptrXMLUser{Name: "bob"}
	})
	r.Get("/wrapped", func(c *Ctx, _ struct{}) (res *XML[ptrXMLUser]) {
		return res.With(ptrXMLUser{Name: "bob"})
	})

	recDirect := doGet(r, "/direct", HeaderAccept, MIMEXML)
	recWrapped := doGet(r, "/wrapped")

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

func TestFormat_Type(t *testing.T) {
	if got := (Result[[]byte]{Type: "image/png"}).Media(); got != "image/png" {
		t.Fatalf("Result.Media() = %q, want image/png", got)
	}
	if got := (JSON[int]{Type: "application/xml"}).Media(); got != MIMEJSON {
		t.Fatalf("JSON.Media() = %q, want %q", got, MIMEJSON)
	}

	app := New()
	app.Get("/img", func(*Ctx, struct{}) Result[[]byte] {
		return Result[[]byte]{Data: []byte("PNGDATA"), Type: "image/png"}
	})
	app.Post("/u", func(*Ctx, struct{}) Result[map[string]int] {
		return Result[map[string]int]{Status: 201, Type: MIMEJSON, Data: map[string]int{"id": 1}}
	})
	app.Get("/type-ignored", func(*Ctx, struct{}) JSON[map[string]int] {
		return JSON[map[string]int]{
			Data:    map[string]int{"id": 1},
			Status:  201,
			Type:    "application/xml",
			Headers: []KV{{Key: "X-Ok", Val: "1"}},
		}
	})
	app.Get("/same-ignored", func(*Ctx, struct{}) JSON[map[string]int] {
		return JSON[map[string]int]{Data: map[string]int{"id": 2}, Type: MIMEJSON}
	})
	app.Get("/ptr", func(*Ctx, struct{}) *Result[[]byte] {
		return &Result[[]byte]{Data: []byte("OK"), Type: "image/webp"}
	})
	app.Get("/param", func(*Ctx, struct{}) Result[map[string]int] {
		return Result[map[string]int]{Data: map[string]int{"a": 1}, Type: "application/json; charset=utf-8"}
	})
	app.Get("/hdr-ct", func(c *Ctx, _ struct{}) Result[string] {
		c.Type("text/csv")
		return Result[string]{Data: "a,b"}
	})
	app.Get("/unknown", func(*Ctx, struct{}) Result[struct{ A int }] {
		return Result[struct{ A int }]{Data: struct{ A int }{1}, Type: "application/x-unknown"}
	})
	app.Get("/err", func(*Ctx, struct{}) Result[[]byte] {
		return Result[[]byte]{Data: []byte("PNG"), Type: "image/png", Err: Status409Conflict("conflict")}
	})

	if rec := doReq(app, http.MethodGet, "/img", nil, HeaderAccept, "application/xml"); rec.Code != 200 || rec.Body.String() != "PNGDATA" || rec.Header().Get(HeaderContentType) != "image/png" || rec.Header().Get(HeaderVary) != "" {
		t.Fatalf("img: code=%d body=%q ct=%q vary=%q", rec.Code, rec.Body.String(), rec.Header().Get(HeaderContentType), rec.Header().Get(HeaderVary))
	}
	if rec := doReq(app, http.MethodPost, "/u", nil); rec.Code != 201 || rec.Body.String() != `{"id":1}` {
		t.Fatalf("u: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := doGet(app, "/type-ignored"); rec.Code != 201 || rec.Body.String() != `{"id":1}` || rec.Header().Get(HeaderContentType) != MIMEJSON || rec.Header().Get("X-Ok") != "1" {
		t.Fatalf("type-ignored: code=%d body=%q ct=%q x-ok=%q", rec.Code, rec.Body.String(), rec.Header().Get(HeaderContentType), rec.Header().Get("X-Ok"))
	}
	if rec := doGet(app, "/same-ignored"); rec.Code != 200 || rec.Body.String() != `{"id":2}` || rec.Header().Get(HeaderContentType) != MIMEJSON {
		t.Fatalf("same-ignored: code=%d body=%q ct=%q", rec.Code, rec.Body.String(), rec.Header().Get(HeaderContentType))
	}
	if rec := doGet(app, "/ptr"); rec.Code != 200 || rec.Header().Get(HeaderContentType) != "image/webp" || rec.Body.String() != "OK" {
		t.Fatalf("ptr: code=%d ct=%q body=%q", rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
	}
	if rec := doGet(app, "/param"); rec.Code != 200 || rec.Header().Get(HeaderContentType) != "application/json; charset=utf-8" || rec.Body.String() != `{"a":1}` {
		t.Fatalf("param: code=%d ct=%q body=%q", rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
	}
	if rec := doGet(app, "/hdr-ct"); rec.Code != 200 || rec.Header().Get(HeaderContentType) != "text/csv" || rec.Body.String() != "a,b" {
		t.Fatalf("hdr-ct: code=%d ct=%q body=%q", rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
	}
	if rec := doGet(app, "/unknown"); rec.Code != 500 || !strings.Contains(rec.Body.String(), "no encoder for application/x-unknown") {
		t.Fatalf("unknown: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec := doGet(app, "/err"); rec.Code != 409 || rec.Header().Get(HeaderContentType) != MIMEText {
		t.Fatalf("err: code=%d ct=%q", rec.Code, rec.Header().Get(HeaderContentType))
	}
}

func TestFormatDeferredMeta(t *testing.T) {
	t.Run("协商或编码失败时不泄露 Headers 与 Status", func(t *testing.T) {
		app := New()
		app.Get("/no-enc", func(*Ctx, struct{}) Result[struct{ A int }] {
			return Result[struct{ A int }]{
				Data:    struct{ A int }{1},
				Status:  201,
				Type:    "application/x-unknown",
				Headers: []KV{{Key: "X-Leak", Val: "1"}, {Key: "Set-Cookie", Val: "a=1"}},
			}
		})
		app.Get("/406", func(*Ctx, struct{}) Result[map[string]int] {
			return Result[map[string]int]{Data: map[string]int{"a": 1}, Status: 201, Headers: []KV{{Key: "X-Leak", Val: "1"}}}
		})
		app.Get("/marshal-err", func(*Ctx, struct{}) JSON[func()] {
			return JSON[func()]{Data: func() {}, Status: 201, Headers: []KV{{Key: "X-Leak", Val: "1"}}}
		})
		app.Get("/early-103", func(*Ctx, struct{}) Result[struct{ A int }] {
			return Result[struct{ A int }]{
				Data:    struct{ A int }{1},
				Status:  http.StatusEarlyHints,
				Type:    "application/x-unknown",
				Headers: []KV{{Key: "Link", Val: "</a.css>; rel=preload"}},
			}
		})

		if rec := doGet(app, "/no-enc"); rec.Code != 500 || rec.Header().Get("X-Leak") != "" || rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("no-enc: code=%d leak=%q cookie=%q", rec.Code, rec.Header().Get("X-Leak"), rec.Header().Get("Set-Cookie"))
		}
		if rec := doReq(app, http.MethodGet, "/406", nil, HeaderAccept, "image/png"); rec.Code != 406 || rec.Header().Get("X-Leak") != "" || rec.Header().Get(HeaderVary) != HeaderAccept {
			t.Fatalf("406: code=%d leak=%q vary=%q", rec.Code, rec.Header().Get("X-Leak"), rec.Header().Get(HeaderVary))
		}
		if rec := doGet(app, "/marshal-err"); rec.Code != 500 || rec.Header().Get("X-Leak") != "" {
			t.Fatalf("marshal-err: code=%d leak=%q", rec.Code, rec.Header().Get("X-Leak"))
		}
		if rec := doGet(app, "/early-103"); rec.Code != 500 || rec.Header().Get("Link") != "" {
			t.Fatalf("early-103: code=%d link=%q", rec.Code, rec.Header().Get("Link"))
		}
	})

	t.Run("Vary 合并保留预设与协商头", func(t *testing.T) {
		app := New()
		app.Get("/vary-merge", func(c *Ctx, _ struct{}) Result[map[string]int] {
			c.Header(HeaderVary, "Origin")
			return Result[map[string]int]{Data: map[string]int{"a": 1}, Headers: []KV{{Key: "Vary", Val: "Accept-Language"}}}
		})
		app.Get("/vary-header-only", func(*Ctx, struct{}) Result[map[string]int] {
			return Result[map[string]int]{Data: map[string]int{"a": 1}, Headers: []KV{{Key: "Vary", Val: "Origin"}}}
		})
		app.Get("/vary-json", func(c *Ctx, _ struct{}) JSON[map[string]int] {
			c.Header(HeaderVary, "Origin")
			return JSON[map[string]int]{Data: map[string]int{"a": 1}, Headers: []KV{{Key: "Vary", Val: "Accept-Language"}}}
		})

		if rec := doReq(app, http.MethodGet, "/vary-merge", nil, HeaderAccept, MIMEJSON); rec.Code != 200 || !slices.Equal(rec.Header().Values(HeaderVary), []string{"Origin", HeaderAccept, "Accept-Language"}) {
			t.Fatalf("vary-merge: code=%d vary=%v", rec.Code, rec.Header().Values(HeaderVary))
		}
		if rec := doReq(app, http.MethodGet, "/vary-header-only", nil, HeaderAccept, MIMEJSON); rec.Code != 200 || !slices.Equal(rec.Header().Values(HeaderVary), []string{HeaderAccept, "Origin"}) {
			t.Fatalf("vary-header-only: code=%d vary=%v", rec.Code, rec.Header().Values(HeaderVary))
		}
		if rec := doGet(app, "/vary-json"); rec.Code != 200 || !slices.Equal(rec.Header().Values(HeaderVary), []string{"Origin", "Accept-Language"}) {
			t.Fatalf("vary-json: code=%d vary=%v", rec.Code, rec.Header().Values(HeaderVary))
		}
	})

	t.Run("非法 Format.Status 在编码与写头前 fail-fast panic", func(t *testing.T) {
		encoded := false
		var recovered string
		app := New(Config{
			Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
				encoded = true
				return []byte("{}"), nil
			}}},
			RecoverHandler: func(_ *Ctx, p *Panic) error {
				recovered = p.Error
				return Status500InternalServerError("panic")
			},
		})
		app.Get("/bad-status", func(*Ctx, struct{}) *JSON[struct{ A int }] {
			return &JSON[struct{ A int }]{Data: struct{ A int }{1}, Status: 99, Headers: []KV{{Key: "X-Leak", Val: "1"}}}
		})

		rec := doGet(app, "/bad-status")
		if rec.Code != http.StatusInternalServerError || recovered != "mie: invalid status code 99" || encoded || rec.Header().Get("X-Leak") != "" {
			t.Fatalf("got code=%d recovered=%q encoded=%v leak=%q", rec.Code, recovered, encoded, rec.Header().Get("X-Leak"))
		}
	})

	t.Run("101/204/205/304 跳过编码与 Content-Type", func(t *testing.T) {
		var code int
		var encoded bool
		app := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
			encoded = true
			return []byte("{}"), nil
		}}}})
		app.Get("/nobody", func(*Ctx, struct{}) *JSON[struct{ A int }] {
			return &JSON[struct{ A int }]{Data: struct{ A int }{1}, Status: code, Headers: []KV{{Key: "X-NoBody", Val: "1"}}}
		})

		for _, code = range []int{http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusResetContent, http.StatusNotModified} {
			encoded = false
			rec := doGet(app, "/nobody")
			if encoded || rec.Code != code || rec.Body.Len() != 0 || rec.Header().Get(HeaderContentType) != "" || rec.Header().Get("X-NoBody") != "1" {
				t.Fatalf("status %d: encoded=%v code=%d body=%q ct=%q hdr=%q", code, encoded, rec.Code, rec.Body.String(), rec.Header().Get(HeaderContentType), rec.Header().Get("X-NoBody"))
			}
		}
	})

	t.Run("响应已提交后忽略 Format.Status，不触发 panic 也不吞掉写出", func(t *testing.T) {
		var status int
		var panicked string
		app := New(Config{
			RecoverHandler: func(_ *Ctx, p *Panic) error {
				panicked = p.Error
				return Status500InternalServerError("panic")
			},
		})
		app.Get("/committed", func(c *Ctx, _ struct{}) error {
			c.W.WriteHeader(http.StatusOK)
			return c.Send(&JSON[string]{Data: "ok", Status: status})
		})

		for _, status = range []int{http.StatusNoContent, 99} {
			panicked = ""
			rec := doGet(app, "/committed")
			if panicked != "" || rec.Code != http.StatusOK || rec.Body.String() != `"ok"` {
				t.Fatalf("status %d: panicked=%q code=%d body=%q", status, panicked, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("c.Status 与 Format.Status 在 204 上的双向覆盖", func(t *testing.T) {
		app := New()
		app.Use(func(c *Ctx, _ struct{}) error {
			c.Status(http.StatusNoContent)
			return c.Next()
		})
		app.Get("/override", func(*Ctx, struct{}) *JSON[struct{ A int }] {
			return &JSON[struct{ A int }]{Data: struct{ A int }{1}, Status: http.StatusCreated}
		})
		if rec := doGet(app, "/override"); rec.Code != http.StatusCreated || rec.Body.String() != `{"A":1}` {
			t.Fatalf("override: code=%d body=%q", rec.Code, rec.Body.String())
		}

		encoded := false
		app2 := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
			encoded = true
			return []byte("{}"), nil
		}}}})
		app2.Get("/committed-204", func(c *Ctx, _ struct{}) error {
			c.W.WriteHeader(http.StatusNoContent)
			return c.Send(&JSON[struct{ A int }]{
				Data:    struct{ A int }{1},
				Status:  http.StatusCreated,
				Headers: []KV{{Key: "X-Skip", Val: "1"}, {Key: "X-Skip-2", Val: "2"}},
			})
		})
		if rec := doGet(app2, "/committed-204"); encoded || rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || rec.Header().Get("X-Skip") != "" {
			t.Fatalf("committed-204: encoded=%v code=%d body=%q x-skip=%q", encoded, rec.Code, rec.Body.String(), rec.Header().Get("X-Skip"))
		}
	})
}
