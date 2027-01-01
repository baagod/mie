package mie

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestSendJSON(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/user", func(c *Ctx, _ struct{}) error {
		return c.Send(map[string]string{"name": "alice"})
	})

	rec := doGet(r, "/user")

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

	rec := doGet(r, "/created")

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusCreated)
	}
}

func TestSendAfterInformationalWritesBodyWithFinalStatus(t *testing.T) {
	spy := &spyWriter{h: make(http.Header)}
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

	rec := doGet(r, "/bad")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEText {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEText)
	}
	if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, MIMEContentTypeNosniff)
	}
	wh := rec.Header()
	ct, xcto := wh[HeaderContentType], wh[HeaderXContentTypeOptions]
	if len(ct) != 1 || cap(ct) != 1 || len(xcto) != 1 || cap(xcto) != 1 {
		t.Fatalf("header slice len/cap = (%d/%d, %d/%d), want (1/1, 1/1)", len(ct), cap(ct), len(xcto), cap(xcto))
	}
	_ = append(ct, "mutated")
	if xcto[0] != MIMEContentTypeNosniff {
		t.Fatalf("X-Content-Type-Options clobbered by Content-Type append: %q", xcto[0])
	}
}

type xmlUser struct{ Name string }

// 声明的格式没有编码器、值也不是字节：这是代码写错了，报错而不是悄悄换个格式。

// failOnceWriter 第一次写失败；写失败时响应已提交，writeError 只记日志，不再追加错误文本。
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

func TestSendWriteErrorDoesNotAppendAfterCommit(t *testing.T) {
	var gotErr error
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error {
		gotErr = err
		return err
	}})
	r.Handle(http.MethodGet, "/broken", func(c *Ctx, _ struct{}) error {
		return c.Send(map[string]string{"name": "alice"})
	})

	w := &failOnceWriter{h: make(http.Header)}
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/broken", nil))

	if gotErr == nil || gotErr.Error() != "write failed" {
		t.Fatalf("ErrorHandler err = %v, want %q（写错误不应被 Send 吞掉）", gotErr, "write failed")
	}
	if got := w.body; got != "" {
		t.Fatalf("body = %q, want empty（写失败已提交，错误文本不再追加）", got)
	}
}

func TestSendStringWritesText(t *testing.T) {
	r := New()
	r.Get("/text", func(c *Ctx, _ struct{}) string { return "ok" })

	rec := doGet(r, "/text")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEText {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEText)
	}
	if got := rec.Body.String(); got != "ok" {
		t.Fatalf("body = %q, want %q", got, "ok")
	}
}

func TestSendBytesWritesRaw(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nraw-bytes")
	r := New()
	r.Get("/img", func(c *Ctx, _ struct{}) []byte { return png })

	rec := doGet(r, "/img")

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

// 定义类型只在「表外媒体 + 原样写」时看底层类型；声明表内媒体仍然交编码器，自定义 MarshalJSON 必须生效。
type definedText string

type definedBytes []byte

type marshaledText string

func (marshaledText) MarshalJSON() ([]byte, error) { return []byte(`"custom"`), nil }

func TestSendWritesDefinedTextTypesRaw(t *testing.T) {
	for name, tc := range map[string]struct {
		media string
		out   any
		body  string
	}{
		"defined string":              {MIMEHTML, definedText("<b>x</b>"), "<b>x</b>"},
		"defined bytes":               {"application/octet-stream", definedBytes("raw"), "raw"},
		"codec media keeps marshaler": {MIMEJSON, marshaledText("x"), `"custom"`},
	} {
		t.Run(name, func(t *testing.T) {
			r := New()
			r.Get("/v", func(c *Ctx, _ struct{}) any {
				c.Type(tc.media)
				return tc.out
			})

			rec := doGet(r, "/v")

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != tc.media {
				t.Fatalf("Content-Type = %q, want %q", got, tc.media)
			}
			if got := rec.Body.String(); got != tc.body {
				t.Fatalf("body = %q, want %q", got, tc.body)
			}
		})
	}
}

// 预设 Status/Header/Type 后直接返回 T 或 *Result[T]，由框架统一编码，出错回流 ErrorHandler。
func TestPresetMetaReturn(t *testing.T) {
	type User struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}

	t.Run("裸结构体 OUT=User 预设 Status+Header 后返回不双写", func(t *testing.T) {
		app := New()
		app.Post("/users", func(c *Ctx, _ struct{}) User {
			c.Status(201).Header("Location", "/users/7").Type(MIMEJSON)
			return User{ID: 7, Name: "ada"}
		})

		rec := doReq(app, http.MethodPost, "/users", nil)

		if rec.Code != 201 {
			t.Fatalf("status = %d, want 201", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/users/7" {
			t.Fatalf("Location = %q, want /users/7", got)
		}
		if got := rec.Body.String(); got != `{"id":7,"name":"ada"}` {
			t.Fatalf("body = %q, want single JSON", got)
		}
	})

	t.Run("OUT=*Result[User] 预设状态码且业务出错时回流 ErrorHandler 并覆盖状态码", func(t *testing.T) {
		var caught error
		app := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				caught = err
				return err
			},
		})
		app.Post("/fail", func(c *Ctx, _ struct{}) (out *Result[User]) {
			c.Status(201).Type(MIMEJSON)
			return out.With(User{}, Status409Conflict("exists"))
		})

		rec := doReq(app, http.MethodPost, "/fail", nil)

		if rec.Code != 409 {
			t.Fatalf("status = %d, want 409", rec.Code)
		}
		if caught == nil || caught.Error() != "exists" {
			t.Fatalf("ErrorHandler caught = %v, want exists", caught)
		}
		if ct := rec.Header().Get(HeaderContentType); ct != "text/plain; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", ct)
		}
	})

	t.Run("OUT=User 预设状态码触发 406 时错误完整回流 ErrorHandler", func(t *testing.T) {
		var caught error
		app := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				caught = err
				return err
			},
		})
		app.Get("/u", func(c *Ctx, _ struct{}) User {
			c.Status(201)
			return User{ID: 1, Name: "bob"}
		})

		rec := doReq(app, http.MethodGet, "/u", nil, "Accept", "application/yaml")

		if rec.Code != 406 {
			t.Fatalf("status = %d, want 406", rec.Code)
		}
		var ce *Error
		if !errors.As(caught, &ce) || ce.Status != http.StatusNotAcceptable {
			t.Fatalf("ErrorHandler caught = %v, want *Error 406", caught)
		}
	})

	t.Run("ErrorHandler 里调 c.Send 编码失败时不静默吞错", func(t *testing.T) {
		app := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				return c.Status(400).Type(MIMEJSON).Send(make(chan int))
			},
		})
		app.Get("/err", func(c *Ctx, _ struct{}) error {
			return errors.New("boom")
		})

		rec := doReq(app, http.MethodGet, "/err", nil)

		if rec.Code != 500 {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
	})

	t.Run("OUT=error 处理器里 Send 失败时错误交给 ErrorHandler", func(t *testing.T) {
		var caught error
		app := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				caught = err
				return err
			},
		})
		app.Get("/bad", func(c *Ctx, _ struct{}) error {
			return c.Type(MIMEJSON).Send(make(chan int))
		})

		rec := doGet(app, "/bad")

		if caught == nil {
			t.Fatalf("Send 错误没有到达 ErrorHandler")
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
	})
}

// 验证 send[T] 流水线在显式 c.Type、Accept 协商、101/204/304 无 body、
// OUT=any 动态返回下的全部边界语义。
func TestSendPipelineEdges(t *testing.T) {
	type item struct {
		Name string `json:"name"`
	}

	t.Run("string 与 []byte 显式 c.Type(MIMEHTML) 不被覆盖也不写 Vary", func(t *testing.T) {
		app := New()
		app.Get("/s", func(c *Ctx, _ struct{}) string {
			c.Type(MIMEHTML)
			return "<h1>hi</h1>"
		})
		app.Get("/b", func(c *Ctx, _ struct{}) []byte {
			c.Type(MIMEHTML)
			return []byte("<h1>hi</h1>")
		})

		for _, path := range []string{"/s", "/b"} {
			for _, accept := range []string{"text/html", MIMEAny, ""} {
				rec := doGet(app, path, HeaderAccept, accept)

				if rec.Code != http.StatusOK {
					t.Fatalf("%s Accept=%q: status = %d, want 200", path, accept, rec.Code)
				}
				if got := rec.Header().Get(HeaderContentType); got != MIMEHTML {
					t.Fatalf("%s Accept=%q: Content-Type = %q, want %q", path, accept, got, MIMEHTML)
				}
				if got := rec.Header().Get(HeaderVary); got != "" {
					t.Fatalf("%s Accept=%q: Vary = %q, want empty", path, accept, got)
				}
				if got := rec.Body.String(); got != "<h1>hi</h1>" {
					t.Fatalf("%s Accept=%q: body = %q", path, accept, got)
				}
			}
		}
	})

	t.Run("string 显式 c.Type(MIMEJSON) 走 JSON 编码器", func(t *testing.T) {
		app := New()
		app.Get("/js", func(c *Ctx, _ struct{}) string {
			c.Type(MIMEJSON)
			return "hello"
		})

		rec := doGet(app, "/js")
		if rec.Code != http.StatusOK || rec.Body.String() != `"hello"` {
			t.Fatalf("code=%d body=%q, want 200 \"hello\"", rec.Code, rec.Body.String())
		}
	})

	t.Run("204/205/304/101 对 string/[]byte/struct 跳过 body", func(t *testing.T) {
		for _, code := range []int{http.StatusNoContent, http.StatusResetContent, http.StatusNotModified, http.StatusSwitchingProtocols} {
			app := New()
			app.Get("/s", func(c *Ctx, _ struct{}) string { c.Status(code); return "ignored" })
			app.Get("/b", func(c *Ctx, _ struct{}) []byte { c.Status(code); return []byte("ignored") })
			app.Get("/u", func(c *Ctx, _ struct{}) item { c.Status(code); return item{Name: "ignored"} })

			for _, path := range []string{"/s", "/b", "/u"} {
				rec := doGet(app, path)
				if rec.Code != code || rec.Body.Len() != 0 {
					t.Fatalf("code=%d %s: got code=%d body=%q", code, path, rec.Code, rec.Body.String())
				}
			}
		}
	})

	t.Run("OUT=any 动态返回多种形态", func(t *testing.T) {
		app := New()
		app.Get("/any", func(c *Ctx, _ struct{}) any {
			switch c.R.URL.Query().Get("k") {
			case "str":
				return "hello"
			case "struct":
				return item{Name: "alice"}
			case "json":
				var res *JSON[item]
				return res.With(item{Name: "bob"})
			case "result":
				return &Result[item]{Data: item{Name: "carol"}, Status: http.StatusCreated}
			default:
				return nil
			}
		})

		cases := []struct {
			q      string
			status int
			ct     string
			body   string
		}{
			{"str", 200, MIMEText, "hello"},
			{"struct", 200, MIMEJSON, `{"name":"alice"}`},
			{"json", 200, MIMEJSON, `{"name":"bob"}`},
			{"result", 201, MIMEJSON, `{"name":"carol"}`},
			{"nil", 200, "", ""},
		}
		for _, tc := range cases {
			rec := doGet(app, "/any?k="+tc.q)
			if rec.Code != tc.status || rec.Header().Get(HeaderContentType) != tc.ct || rec.Body.String() != tc.body {
				t.Fatalf("k=%s: got (%d, %q, %q), want (%d, %q, %q)", tc.q, rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String(), tc.status, tc.ct, tc.body)
			}
		}
	})
}

// 锁定：send[T] 与 Format 载体对裸 string / []byte、动态 Type、Status 及单/多 Headers 路径的分配预算。
func TestSendRawTwoAllocs(t *testing.T) {
	app := New(Config{Logger: slog.New(slog.DiscardHandler)})
	req := httptest.NewRequest(http.MethodGet, "/raw", nil)
	rw := &discardRW{h: make(http.Header, 4)}
	c := &Ctx{W: new(ResponseWriter)}
	payload := []byte("hello")

	checkAllocs := func(name string, want float64, fn func() error) {
		t.Helper()
		if allocs := testing.AllocsPerRun(100, func() {
			clear(rw.h)
			c.reset(rw, req, app)
			if err := fn(); err != nil {
				t.Fatal(err)
			}
			c.release()
		}); allocs != want {
			t.Fatalf("%s allocs = %v, want %v", name, allocs, want)
		}
	}

	checkAllocs("send[string]", 2, func() error { return c.send("hello") })
	checkAllocs("send[[]byte]", 2, func() error { return c.send(payload) })
	// 锁定：Format.sendPtr / sendAny 对精确 string / []byte 载体保持零装箱（固定媒体不走协商，仅 Content-Type 1 次分配）。
	htmlRes := &HTML[string]{Data: strings.Repeat("a", 8)}
	checkAllocs("send[*HTML[string]]", 1, func() error { return c.send(htmlRes) })
	textRes := &Text[[]byte]{Data: payload}
	checkAllocs("send[*Text[[]byte]]", 1, func() error { return c.send(textRes) })
	// 锁定：动态 Type 跳过协商、仅 Status 无额外分配、单/多 Headers 走单次分配。
	dynRes := &Result[string]{Data: htmlRes.Data, Type: "text/csv"}
	checkAllocs("send[*Result[string]{Type}]", 1, func() error { return c.send(dynRes) })
	statusRes := &HTML[string]{Data: htmlRes.Data, Status: http.StatusCreated}
	checkAllocs("send[*HTML[string]{Status}]", 1, func() error { return c.send(statusRes) })
	oneHdrRes := &HTML[string]{Data: htmlRes.Data, Headers: []KV{{Key: "X-A", Val: "1"}}}
	checkAllocs("send[*HTML[string]{1 Header}]", 2, func() error { return c.send(oneHdrRes) })
	multiHdrRes := &HTML[string]{Data: htmlRes.Data, Headers: []KV{{Key: "X-A", Val: "1"}, {Key: "X-B", Val: "2"}, {Key: "X-C", Val: "3"}}}
	checkAllocs("send[*HTML[string]{3 Headers}]", 2, func() error { return c.send(multiHdrRes) })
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
			rec := doGet(r, "/user", HeaderAccept, tc.accept)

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
			rec := doGet(tc.app, "/user", HeaderAccept, tc.accept)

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
			rec := doReq(r, http.MethodGet, "/user", nil, "Accept", tc.accept)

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

	rec := doGet(r, "/problem")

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
		{"png outside application family falls back to json", "/png", MIMEAppAny, http.StatusOK, MIMEJSON, `"` + base64.StdEncoding.EncodeToString(png) + `"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(r, http.MethodGet, tc.path, nil, "Accept", tc.accept)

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

	rec := doGet(r, "/text")

	if got := rec.Header().Values(HeaderVary); len(got) != 2 || got[0] != "Accept-Encoding" || got[1] != "Accept" {
		t.Fatalf("Vary = %q, want [Accept-Encoding Accept]", got)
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

			rec := doGet(r, "/x", HeaderAccept, tc.accept)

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

			rec := doGet(r, "/x")

			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
			}
			if got := rec.Body.String(); !strings.Contains(got, "no encoder for "+tt.media) {
				t.Fatalf("body = %q, want contains %q", got, "no encoder for "+tt.media)
			}
		})
	}
}
