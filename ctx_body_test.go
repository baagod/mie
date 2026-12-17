package mie

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type bodyIn struct {
	Name  string `json:"name"`
	Extra string // 无 tag：按字段名精确匹配 "Extra"，小写 "extra" 不写
}

func TestBindBodyOnlyExplicitJSONFields(t *testing.T) {
	var got bodyIn
	r := New()
	r.Post("/users", func(c *Ctx, in bodyIn) error {
		got = in
		return nil
	})

	// 只有 CT 明确是 JSON 才解 body；键名精确匹配：Extra 写字段，extra/unknown 忽略。
	req := httptest.NewRequest(
		http.MethodPost,
		"/users",
		strings.NewReader(`{"name":"alice","Extra":"hack","extra":"low","unknown":1}`),
	)
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got.Name != "alice" || got.Extra != "hack" {
		t.Fatalf("bound = %+v, want Name=alice、Extra=hack", got)
	}

	// CT 没有解码器：返回 415，不读 body，字段保持零值。
	got = bodyIn{}
	req = httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"name":"alice"}`))
	req.Header.Set(HeaderContentType, "text/plain")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnsupportedMediaType || got != (bodyIn{}) {
		t.Fatalf("text/plain: status=%d in=%+v, want 415 且零值", rec.Code, got)
	}
}

func TestBindBodyKeyIsCaseSensitive(t *testing.T) {
	var got bodyIn
	r := New()
	r.Post("/users", func(c *Ctx, in bodyIn) error {
		got = in
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"Name":"alice"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	r.ServeHTTP(httptest.NewRecorder(), req)

	if got.Name != "" {
		t.Fatalf("Name = %q, want 空（键名精确匹配）", got.Name)
	}
}

func TestEmptyStructInputSkipsBody(t *testing.T) {
	served := false
	r := New()
	r.Post("/noin", func(c *Ctx, _ struct{}) error {
		served = true
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/noin", strings.NewReader("not json"))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !served || rec.Body.Len() != 0 {
		t.Fatalf("status=%d served=%v body=%q, want 200、handler 执行、空 body", rec.Code, served, rec.Body.String())
	}
}

func TestBindBodyNonObjectAndNull(t *testing.T) {
	var got bodyIn
	r := New()
	r.Post("/users", func(c *Ctx, in bodyIn) error {
		got = in
		return nil
	})

	// 数组不是对象：解进 map 失败，仍然是 400。
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`[1,2]`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bind body") {
		t.Fatalf("array: status=%d body=%q, want 400 且含 bind body", rec.Code, rec.Body.String())
	}

	// null 等同空 body：handler 拿到零值 IN。
	got = bodyIn{}
	req = httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`null`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || got != (bodyIn{}) {
		t.Fatalf("null: status=%d in=%+v, want 200 且零值", rec.Code, got)
	}
}

func TestBindBodyTooLargeByMiddleware(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 8)
		return c.Next()
	})
	r.Post("/users", func(c *Ctx, in bodyIn) error {
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"name":"0123456789"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}

func TestMaxBodyBytesRejects(t *testing.T) {
	cases := []struct {
		name    string
		ct      string
		body    string
		chunked bool // 无 Content-Length：上限只能靠 MaxBytesReader 兜住
	}{
		{"json", MIMEJSON, `{"name":"0123456789"}`, false},
		{"form", MIMEFormURLEncoded, "name=" + strings.Repeat("a", 100), false},
		{"chunked", MIMEJSON, `{"name":"0123456789"}`, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := New(Config{MaxBodyBytes: 8})
			r.Post("/users", func(ctx *Ctx, in formIn) error {
				return nil
			})

			req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(c.body))
			req.Header.Set(HeaderContentType, c.ct)
			if c.chunked {
				req.ContentLength = -1
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413", rec.Code)
			}
		})
	}
}

func TestMaxBodyBytesDefaultIs1MiB(t *testing.T) {
	// 行为测试只能证明默认值落在一个窗口内，这里直接钉住配置值本身。
	if got, want := New().config.MaxBodyBytes, int64(1<<20); got != want {
		t.Fatalf("default MaxBodyBytes = %d, want %d", got, want)
	}

	r := New()
	r.Post("/users", func(c *Ctx, in bodyIn) error {
		return nil
	})

	body := `{"name":"` + strings.Repeat("a", 1<<20) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(body))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
}

func TestMaxBodyBytesDisabled(t *testing.T) {
	r := New(Config{MaxBodyBytes: -1})
	r.Post("/echo", func(c *Ctx, in bodyIn) error {
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(`{"name":"0123456789"}`))
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestMaxBodyBytesSkipsMultipart(t *testing.T) {
	r := New(Config{MaxBodyBytes: 8})
	r.Post("/upload", func(c *Ctx, _ struct{}) (res Result[int]) {
		b, err := c.Body()
		return *res.With(len(b), err)
	})

	body := "--x\r\nContent-Disposition: form-data; name=\"f\"\r\n\r\n" + strings.Repeat("a", 64) + "\r\n--x--\r\n"
	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
	req.Header.Set(HeaderContentType, "multipart/form-data; boundary=x")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

type bodyErrorReader struct{}

func (bodyErrorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestBindBodyReadErrorIs500(t *testing.T) {
	r := New()
	r.Post("/users", func(c *Ctx, in bodyIn) error {
		return nil
	})

	req := httptest.NewRequest(http.MethodPost, "/users", bodyErrorReader{})
	req.Header.Set(HeaderContentType, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestBodyIsCached(t *testing.T) {
	r := New()
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[string]) {
		first, err := c.Body()
		if err != nil {
			return *res.With("", err)
		}
		second, err := c.Body()
		if err != nil {
			return *res.With("", err)
		}
		return *res.With(string(first) + "|" + string(second))
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader("hi")))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "hi|hi" {
		t.Fatalf("body = %s, want %q", got, "hi|hi")
	}
}

// 锁定：读取失败也进缓存，重复调用拿到同一个错误，而不是再去读已消耗的 body。
func TestBodyErrorIsCached(t *testing.T) {
	r := New(Config{MaxBodyBytes: 4})

	var first, second error
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[string]) {
		_, first = c.Body()
		_, second = c.Body()
		return *res.With("", first)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader("0123456789")))

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	if first == nil || second != first {
		t.Fatalf("两次读取应返回同一错误：%v / %v", first, second)
	}
}

func TestBodyReadsPayloadAbovePreallocLimit(t *testing.T) {
	payload := strings.Repeat("a", preallocBody+1)

	r := New()
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[string]) {
		b, err := c.Body()
		return *res.With(string(b), err)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(payload)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != payload {
		t.Fatalf("body length = %d, want %d", rec.Body.Len(), len(payload))
	}
}

func TestBodyReadsPastDeclaredLength(t *testing.T) {
	const body = "hello world"

	r := New()
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[string]) {
		b, err := c.Body()
		return *res.With(string(b), err)
	})

	// 模拟解压类中间件：改写后的 body 比声明长度更长，不能被截断。
	req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(body))
	req.ContentLength = 5
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != body {
		t.Fatalf("body = %q, want %q", got, body)
	}
}

type truncatedBody struct{}

func (truncatedBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestBodyTruncatedConnectionIs500(t *testing.T) {
	r := New()
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[int]) {
		b, err := c.Body()
		return *res.With(len(b), err)
	})

	req := httptest.NewRequest(http.MethodPost, "/echo", truncatedBody{})
	req.ContentLength = 10
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

func TestBodyPreallocatesDeclaredLength(t *testing.T) {
	const body = "0123456789"

	r := New()
	var capacity int
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[int]) {
		b, err := c.Body()
		capacity = cap(b)
		return *res.With(len(b), err)
	})

	req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(body))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if want := len(body) + 1; capacity != want {
		t.Fatalf("cap(body) = %d, want %d（按声明长度预分配，留 1 字节余量）", capacity, want)
	}
}

func TestBodyPreallocationIgnoresOversizedDeclaredLength(t *testing.T) {
	r := New()
	var capacity int
	r.Post("/echo", func(c *Ctx, _ struct{}) (res Result[string]) {
		b, err := c.Body()
		capacity = cap(b)
		return *res.With(string(b), err)
	})

	// 声明远大于实际：读多少由 EOF 决定，不能按谎报的长度向堆要大块内存。
	req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader("x"))
	req.ContentLength = 64 << 10
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "x" {
		t.Fatalf("body = %q, want %q", got, "x")
	}
	if capacity > 1<<10 {
		t.Fatalf("cap(body) = %d，超过预分配上限后仍按声明长度分配", capacity)
	}
}

func TestBindBodyByContentType(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}

	r := New()
	h := func(c *Ctx, v in) string { return v.Name }
	r.Post("/p", h)
	r.Put("/p", h)
	r.Patch("/p", h)
	r.Get("/p", h)

	body := `{"name":"alice"}`
	cases := []struct {
		method string
		ct     string
		want   string
	}{
		{http.MethodPost, MIMEJSON, "alice"},
		{http.MethodPut, MIMEJSON, "alice"},
		{http.MethodPatch, MIMEJSON, "alice"},
		{http.MethodGet, MIMEJSON, ""}, // GET 没有 body 可绑
		{http.MethodPost, "application/vnd.api+json", "alice"},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, "/p", strings.NewReader(body))
		req.Header.Set(HeaderContentType, tc.ct)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Fatalf("%s %s status/body = %d/%q, want 200/%q", tc.method, tc.ct, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

// 未配解码器、缺失 Content-Type 或通配符 Content-Type 均返回 415，不能落到 nil 或随机解码器。
func TestBindBodyUnsupportedMediaType(t *testing.T) {
	type in struct {
		Name string `json:"name"`
	}

	r := New()
	r.Post("/p", func(c *Ctx, v in) string { return v.Name })

	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{"unconfigured media", MIMECBOR, "x"},
		{"missing content-type", "", `{"name":"alice"}`},
		{"wildcard content-type", "*/*", `{"name":"alice"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set(HeaderContentType, tc.contentType)
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnsupportedMediaType {
				t.Fatalf("status = %d, want 415", rec.Code)
			}
		})
	}
}

// XML 解码默认不开启（返回 415），显式配置 Codecs.XML.Decode 后按 XML 解析。

func TestBindBodyXMLOptIn(t *testing.T) {
	type in struct {
		Name string
	}

	plain := New()
	plain.Post("/p", func(c *Ctx, v in) string { return v.Name })

	req := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader("<in><Name>alice</Name></in>"))
	req.Header.Set(HeaderContentType, MIMEXML)
	rec := httptest.NewRecorder()
	plain.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("default status = %d, want 415", rec.Code)
	}

	withXML := New(Config{Codecs: Codecs{XML: Codec{Decode: xml.Unmarshal}}})
	withXML.Post("/p", func(c *Ctx, v in) string { return v.Name })

	req2 := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader("<in><Name>alice</Name></in>"))
	req2.Header.Set(HeaderContentType, MIMEXML)
	rec2 := httptest.NewRecorder()
	withXML.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "alice" {
		t.Fatalf("status/body = %d/%q, want 200/alice", rec2.Code, rec2.Body.String())
	}
}

// multipart 归 Bind，BindBody 直接跳过：不读 body，也不报 415。

func TestBindBodySkipsMultipart(t *testing.T) {
	type in struct {
		Name string
	}

	r := New()
	r.Post("/p", func(c *Ctx, v in) string { return v.Name })

	req := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader("--x--"))
	req.Header.Set(HeaderContentType, MIMEMultipartForm+"; boundary=x")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "" {
		t.Fatalf("status/body = %d/%q, want 200/empty", rec.Code, rec.Body.String())
	}
}

// chunked 请求的 ContentLength 是 -1，零字节 body 不能被当成非法 JSON。
func TestBindBodyEmptyChunkedIsIgnored(t *testing.T) {
	r := New()
	r.Post("/p", func(c *Ctx, v bodyIn) error { return nil })

	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty", "", http.StatusOK},
		{"blank", "  ", http.StatusBadRequest},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/p", strings.NewReader(c.body))
			req.Header.Set(HeaderContentType, MIMEJSON)
			req.ContentLength = -1
			req.TransferEncoding = []string{"chunked"}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)

			if rec.Code != c.want {
				t.Fatalf("status = %d, want %d", rec.Code, c.want)
			}
		})
	}
}

func TestBindBodyStructuredSuffixUsesBaseDecoder(t *testing.T) {
	type in struct {
		Name string
	}

	decode := func(b []byte, v any) error {
		v.(*in).Name = strings.TrimSpace(string(b))
		return nil
	}
	r := New(Config{Codecs: Codecs{XML: Codec{Decode: decode}}})
	r.Post("/s", func(c *Ctx, v in) string { return v.Name })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/s", strings.NewReader("alice"))
	req.Header.Set(HeaderContentType, "application/atom+xml")
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "alice" {
		t.Fatalf("status/body = %d/%q, want 200/alice", rec.Code, rec.Body.String())
	}
}

func TestBindBodyUsesConfiguredDecoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{Msgpack: Codec{
		Decode: func(b []byte, in any) error {
			p, ok := in.(*string)
			if !ok {
				return errors.New("decoder: want *string")
			}
			*p = "decoded:" + string(b)
			return nil
		},
	}}})
	r.Post("/decode", func(c *Ctx, in string) string { return in })

	req := httptest.NewRequest(http.MethodPost, "/decode", strings.NewReader("raw"))
	req.Header.Set(HeaderContentType, MIMEMsgpack)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "decoded:raw" {
		t.Fatalf("status/body = %d/%q, want 200 with decoded body", rec.Code, rec.Body.String())
	}
}

// 中间件改写请求的 Content-Type 后，body 必须按改写后的类型解码。
func TestBindSeesContentTypeRewrittenByMiddleware(t *testing.T) {
	l, _ := testLogger()
	r := New(Config{Logger: l})
	r.Use(func(c *Ctx, _ struct{}) error {
		if strings.HasPrefix(c.HeaderGet(HeaderContentType), "text/plain") {
			c.R.Header.Set(HeaderContentType, "application/json")
		}
		return c.Next()
	})
	r.Post("/rewrite", func(c *Ctx, in *bodyIn) string { return in.Name })

	req := httptest.NewRequest(http.MethodPost, "/rewrite", strings.NewReader(`{"name":"x"}`))
	req.Header.Set(HeaderContentType, "text/plain")
	req.Header.Set(HeaderAccept, MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != `"x"` {
		t.Fatalf("status/body = %d/%q, want 200 with \"x\"", rec.Code, rec.Body.String())
	}
}

// 中间件先读 c.Body() 后，x-www-form-urlencoded 表单绑定仍能从缓存字节解析。
func TestBodyBeforeFormBind(t *testing.T) {
	type in struct {
		Name string `form:"name"`
	}

	var raw string
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		b, err := c.Body()
		raw = string(b)
		if err != nil {
			return err
		}
		return c.Next()
	})
	r.Post("/form", func(c *Ctx, in in) string { return in.Name })

	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("name=alice"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "alice" || raw != "name=alice" {
		t.Fatalf("status=%d body=%q raw=%q, want 200/alice/name=alice", rec.Code, rec.Body.String(), raw)
	}
}

// 中间件先调 r.ParseForm() 后，urlencoded 表单绑定复用已解析结果，不能因 body 已耗尽而变空。
func TestFormBindAfterMiddlewareParseForm(t *testing.T) {
	type in struct {
		Name string `form:"name"`
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		if err := c.R.ParseForm(); err != nil {
			return err
		}
		return c.Next()
	})
	r.Post("/form", func(c *Ctx, in in) string { return in.Name })

	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("name=alice"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "alice" {
		t.Fatalf("status=%d body=%q, want 200/alice", rec.Code, rec.Body.String())
	}
}

// 先完成 x-www-form-urlencoded 表单绑定后，处理器内调 c.Body() 也能拿到原始字节。
func TestFormBindBeforeBody(t *testing.T) {
	type in struct {
		Name string `form:"name"`
	}

	var raw string
	r := New()
	r.Post("/form", func(c *Ctx, in in) string {
		b, _ := c.Body()
		raw = string(b)
		return in.Name
	})

	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("name=bob"))
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "bob" || raw != "name=bob" {
		t.Fatalf("status=%d body=%q raw=%q, want 200/bob/name=bob", rec.Code, rec.Body.String(), raw)
	}
}

type bodyCancelReader struct{}

func (bodyCancelReader) Read([]byte) (int, error) { return 0, context.Canceled }

// 锁定：urlencoded 表单体读取失败返回 500，与 BindBody 一致。
func TestBindFormReadErrorIs500(t *testing.T) {
	r := New()
	r.Post("/form", func(c *Ctx, in formIn) error { return nil })

	req := httptest.NewRequest(http.MethodPost, "/form", bodyErrorReader{})
	req.Header.Set(HeaderContentType, MIMEFormURLEncoded)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
}

// 锁定：表单体读取遇客户端取消时记 499，不进入 ErrorHandler。
func TestBindFormCanceledIs499(t *testing.T) {
	for _, tc := range []struct {
		name string
		ct   string
	}{
		{"urlencoded", MIMEFormURLEncoded},
		{"multipart", "multipart/form-data; boundary=x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			r := New(Config{ErrorHandler: func(_ *Ctx, err error) error {
				calls++
				return err
			}})
			r.Post("/form", func(c *Ctx, in formIn) error { return nil })

			req := httptest.NewRequest(http.MethodPost, "/form", bodyCancelReader{})
			req.Header.Set(HeaderContentType, tc.ct)
			ctx, cancel := context.WithCancel(req.Context())
			cancel()
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req.WithContext(ctx))

			if rec.Code != Status499ClientClosedRequest || calls != 0 {
				t.Fatalf("status=%d calls=%d, want 499/0", rec.Code, calls)
			}
		})
	}
}

// 锁定：同一 Ctx 跨请求复用小包 bodyBuf，不串台且底层数组一致。
func TestBodyReusesPooledBuffer(t *testing.T) {
	app := New()
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hello world")), app)

	b1, err := c.Body()
	if err != nil || string(b1) != "hello world" {
		t.Fatalf("first Body() = (%q, %v), want (%q, nil)", b1, err, "hello world")
	}
	ptr1 := &b1[0]
	cap1 := cap(b1)

	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hi")), app)

	b2, err := c.Body()
	if err != nil || string(b2) != "hi" {
		t.Fatalf("second Body() = (%q, %v), want (%q, nil)", b2, err, "hi")
	}
	if &b2[0] != ptr1 || cap(b2) != cap1 {
		t.Fatalf("bodyBuf not reused: ptr=%p/%p cap=%d/%d", &b2[0], ptr1, cap(b2), cap1)
	}
}

// 锁定：超过 preallocBody 的大包单独读取，不常驻池中也不冲掉原有小缓冲。
func TestBodyOversizedDoesNotOverwritePooledBuffer(t *testing.T) {
	app := New()
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hello")), app)

	b1, err := c.Body()
	if err != nil || string(b1) != "hello" {
		t.Fatalf("warmup Body() = (%q, %v)", b1, err)
	}
	ptr1 := &b1[0]
	cap1 := cap(b1)

	large := strings.Repeat("x", preallocBody+10)
	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(large)), app)

	bLarge, err := c.Body()
	if err != nil || string(bLarge) != large {
		t.Fatalf("large Body() len=%d err=%v, want %d", len(bLarge), err, len(large))
	}
	if cap(c.body.buf) != cap1 {
		t.Fatalf("cap(bodyBuf) = %d after large body, want preserved %d", cap(c.body.buf), cap1)
	}

	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("yo")), app)

	b3, err := c.Body()
	if err != nil || string(b3) != "yo" {
		t.Fatalf("third Body() = (%q, %v)", b3, err)
	}
	if &b3[0] != ptr1 {
		t.Fatalf("preserved bodyBuf not reused after large body")
	}
}

// 锁定：解压类场景实际体超过 preallocBody+1 时，不把扩容后的大缓冲留进 bodyBuf。
func TestBodyPastDeclaredLengthAboveLimitDoesNotRetain(t *testing.T) {
	app := New()
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hello")), app)

	b1, err := c.Body()
	if err != nil {
		t.Fatalf("warmup Body() err = %v", err)
	}
	cap1 := cap(b1)

	expanded := strings.Repeat("z", preallocBody+100)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(expanded))
	req.ContentLength = 10 // 模拟解压中间件：声明长度很小，实际体超过 preallocBody+1

	c.release()
	c.reset(httptest.NewRecorder(), req, app)

	bExp, err := c.Body()
	if err != nil || string(bExp) != expanded {
		t.Fatalf("expanded Body() len=%d err=%v, want %d", len(bExp), err, len(expanded))
	}
	if cap(c.body.buf) != cap1 {
		t.Fatalf("cap(bodyBuf) = %d, want %d (oversized expanded buffer leaked into pool)", cap(c.body.buf), cap1)
	}
}

type errAfterReader struct {
	data []byte
	done bool
	err  error
}

func (r *errAfterReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		n := copy(p, r.data)
		return n, nil
	}
	return 0, r.err
}

// 锁定：读取中途报错时，不把这次新建的缓冲回写覆盖已预热的 bodyBuf。
func TestBodyReadErrorDoesNotOverwritePooledBuffer(t *testing.T) {
	app := New()
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hello")), app)

	b1, err := c.Body()
	if err != nil || string(b1) != "hello" {
		t.Fatalf("warmup Body() = (%q, %v)", b1, err)
	}
	ptr1 := &b1[0]
	cap1 := cap(b1)

	req := httptest.NewRequest(http.MethodPost, "/", &errAfterReader{data: []byte("part"), err: io.ErrUnexpectedEOF})
	req.ContentLength = 64 // 比 cap1 大，会触发新 make([]byte, 0, 65)
	c.release()
	c.reset(httptest.NewRecorder(), req, app)

	if _, err := c.Body(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("Body() err = %v, want io.ErrUnexpectedEOF", err)
	}
	if cap(c.body.buf) != cap1 {
		t.Fatalf("cap(bodyBuf) = %d after read error, want preserved %d", cap(c.body.buf), cap1)
	}

	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("yo")), app)
	b3, err := c.Body()
	if err != nil || string(b3) != "yo" || &b3[0] != ptr1 {
		t.Fatalf("after error: Body() = (%q, %v) ptr=%p/%p", b3, err, &b3[0], ptr1)
	}
}

// 锁定：Body(true) 返回脱离池化缓冲的独立副本，跨请求不被覆写，且不破坏 bodyBuf 复用与同请求缓存。
func TestBodyCloneDetachesFromPooledBuffer(t *testing.T) {
	app := New()
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hello world")), app)

	// 先默认读（命中池化缓冲），再传 true 脱离
	bPool, err := c.Body()
	if err != nil || string(bPool) != "hello world" {
		t.Fatalf("Body() = (%q, %v)", bPool, err)
	}
	poolPtr := &bPool[0]

	// 显式传 false 仍复用池化缓冲，不触发克隆
	bFalse, err := c.Body(false)
	if err != nil || &bFalse[0] != poolPtr {
		t.Fatalf("Body(false) ptr=%p/%p err=%v, want pooled buffer", &bFalse[0], poolPtr, err)
	}

	b1, err := c.Body(true)
	if err != nil || string(b1) != "hello world" {
		t.Fatalf("Body(true) = (%q, %v)", b1, err)
	}
	if &b1[0] == poolPtr {
		t.Fatalf("Body(true) still aliases pooled buffer %p", poolPtr)
	}

	// 同请求内再次调 Body(true) 复用已脱离的缓存，不再重复拷贝
	b2, err := c.Body(true)
	if err != nil || &b2[0] != &b1[0] {
		t.Fatalf("second Body(true) ptr=%p/%p err=%v, want same detached slice", &b2[0], &b1[0], err)
	}

	// 归还并复用到下个请求：池化缓冲仍被复用，但之前 clone 的 b1 内容不受影响
	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("next req")), app)

	bNext, err := c.Body()
	if err != nil || string(bNext) != "next req" {
		t.Fatalf("next Body() = (%q, %v)", bNext, err)
	}
	if &bNext[0] != poolPtr {
		t.Fatalf("bodyBuf not preserved after clone: ptr=%p/%p", &bNext[0], poolPtr)
	}
	if string(b1) != "hello world" {
		t.Fatalf("cloned slice corrupted after next request: got %q, want %q", b1, "hello world")
	}
}

// 锁定：大包/chunked 本身独立分配，Body(true) 不重复拷贝；读错时原样返回错误。
func TestBodyCloneNonPooledAndError(t *testing.T) {
	app := New()
	large := strings.Repeat("x", preallocBody+10)
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(large)), app)

	b1, err := c.Body()
	if err != nil || len(b1) != len(large) {
		t.Fatalf("large Body() len=%d err=%v", len(b1), err)
	}
	b2, err := c.Body(true)
	if err != nil || &b2[0] != &b1[0] {
		t.Fatalf("large Body(true) copied non-pooled slice: ptr=%p/%p err=%v", &b2[0], &b1[0], err)
	}

	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", bodyErrorReader{}), app)
	if _, err := c.Body(true); err == nil {
		t.Fatalf("Body(true) on error reader = nil, want error")
	}
}

// 锁定：预热后的池化缓冲在定长小请求中途读错时，Body() 仍返回已读部分字节，
// Body(true) 必须克隆脱离池缓冲不被下个请求覆写；已扩容、独立分配或 413 置空时不做多余拷贝。
func TestBodyCloneDetachesOnPooledReadError(t *testing.T) {
	app := New()
	c := newCtx(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("hello world")), app)

	warm, err := c.Body()
	if err != nil || string(warm) != "hello world" {
		t.Fatalf("warmup Body() = (%q, %v)", warm, err)
	}
	poolPtr := &warm[0]
	poolCap := cap(warm)

	// 1) 复用池缓冲且未扩容，中途读错：Body() 返回池内半截字节，Body(true) 必须克隆脱离。
	req := httptest.NewRequest(http.MethodPost, "/", &errAfterReader{data: []byte("part"), err: io.ErrUnexpectedEOF})
	req.ContentLength = 8
	c.release()
	c.reset(httptest.NewRecorder(), req, app)

	bPool, err := c.Body()
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(bPool) != "part" || &bPool[0] != poolPtr {
		t.Fatalf("Body() on pooled error = (%q, %v) ptr=%p/%p", bPool, err, &bPool[0], poolPtr)
	}

	bCloned, err := c.Body(true)
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(bCloned) != "part" {
		t.Fatalf("Body(true) on pooled error = (%q, %v)", bCloned, err)
	}
	if &bCloned[0] == poolPtr {
		t.Fatalf("Body(true) on pooled error still aliases pooled buffer %p", poolPtr)
	}

	// 同请求再次调 Body(true) 复用已脱离副本，不重复拷贝。
	bCloned2, err := c.Body(true)
	if !errors.Is(err, io.ErrUnexpectedEOF) || &bCloned2[0] != &bCloned[0] {
		t.Fatalf("second Body(true) ptr=%p/%p err=%v", &bCloned2[0], &bCloned[0], err)
	}

	// 下个请求复用池缓冲后，之前克隆的半截字节不被覆写。
	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("next req")), app)
	bNext, err := c.Body()
	if err != nil || string(bNext) != "next req" || &bNext[0] != poolPtr {
		t.Fatalf("next Body() = (%q, %v) ptr=%p/%p", bNext, err, &bNext[0], poolPtr)
	}
	if string(bCloned) != "part" {
		t.Fatalf("cloned partial body corrupted after next request: got %q, want %q", bCloned, "part")
	}

	// 1b) 预热池后首次调用即 Body(true)：同样在复用池缓冲且未扩容时克隆脱离，下个请求不影响。
	reqFirst := httptest.NewRequest(http.MethodPost, "/", &errAfterReader{data: []byte("part"), err: io.ErrUnexpectedEOF})
	reqFirst.ContentLength = 8
	c.release()
	c.reset(httptest.NewRecorder(), reqFirst, app)

	bFirst, err := c.Body(true)
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(bFirst) != "part" {
		t.Fatalf("first Body(true) on pooled error = (%q, %v)", bFirst, err)
	}
	if &bFirst[0] == poolPtr {
		t.Fatalf("first Body(true) on pooled error still aliases pooled buffer %p", poolPtr)
	}

	c.release()
	c.reset(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader("later req")), app)
	bNextFirst, err := c.Body()
	if err != nil || string(bNextFirst) != "later req" || &bNextFirst[0] != poolPtr {
		t.Fatalf("next Body() after first Body(true) = (%q, %v) ptr=%p/%p", bNextFirst, err, &bNextFirst[0], poolPtr)
	}
	if string(bFirst) != "part" {
		t.Fatalf("first Body(true) partial body corrupted after next request: got %q, want %q", bFirst, "part")
	}

	// 2) 复用池缓冲但在读错前已触发 append 扩容：底层数组已脱离，Body(true) 不重复拷贝。
	over := strings.Repeat("a", poolCap+8)
	reqGrow := httptest.NewRequest(http.MethodPost, "/", &errAfterReader{data: []byte(over), err: io.ErrUnexpectedEOF})
	reqGrow.ContentLength = 4
	c.release()
	c.reset(httptest.NewRecorder(), reqGrow, app)

	bGrow1, err := c.Body()
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(bGrow1) != poolCap || cap(bGrow1) <= poolCap {
		t.Fatalf("grown error Body() len=%d cap=%d err=%v, want len=%d cap>%d", len(bGrow1), cap(bGrow1), err, poolCap, poolCap)
	}
	bGrow2, err := c.Body(true)
	if !errors.Is(err, io.ErrUnexpectedEOF) || &bGrow2[0] != &bGrow1[0] {
		t.Fatalf("grown error Body(true) redundantly copied: ptr=%p/%p err=%v", &bGrow2[0], &bGrow1[0], err)
	}

	// 3) 独立分配的新缓冲（need > poolCap）中途读错：Body(true) 不重复拷贝。
	reqFresh := httptest.NewRequest(http.MethodPost, "/", &errAfterReader{data: []byte("fresh"), err: io.ErrUnexpectedEOF})
	reqFresh.ContentLength = int64(poolCap + 32)
	c.release()
	c.reset(httptest.NewRecorder(), reqFresh, app)

	bFresh1, err := c.Body()
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(bFresh1) != "fresh" {
		t.Fatalf("fresh error Body() = (%q, %v)", bFresh1, err)
	}
	bFresh2, err := c.Body(true)
	if !errors.Is(err, io.ErrUnexpectedEOF) || &bFresh2[0] != &bFresh1[0] {
		t.Fatalf("fresh error Body(true) redundantly copied: ptr=%p/%p err=%v", &bFresh2[0], &bFresh1[0], err)
	}

	// 4) 复用池缓冲时命中 MaxBytesError：先调 Body() 验证返回 (nil, 413) 且 pooled 已在 readBody 内复位，
	// 再验证 Body(true) 结果一致。
	reqMax := httptest.NewRequest(http.MethodPost, "/", http.MaxBytesReader(nil, io.NopCloser(strings.NewReader("0123456789")), 4))
	reqMax.ContentLength = 8
	c.release()
	c.reset(httptest.NewRecorder(), reqMax, app)

	bMax, err := c.Body()
	if e, ok := errors.AsType[*Error](err); !ok || e.Status != http.StatusRequestEntityTooLarge || bMax != nil {
		t.Fatalf("MaxBytesError Body() = (%v, %v), want (nil, 413)", bMax, err)
	}
	if c.body.pooled {
		t.Fatalf("c.body.pooled = true after MaxBytesError, want false")
	}
	if bMax2, err2 := c.Body(true); !errors.Is(err2, err) || bMax2 != nil {
		t.Fatalf("MaxBytesError Body(true) = (%v, %v), want (nil, %v)", bMax2, err2, err)
	}
}

// 锁定：显式传 nil 目标时，GET 与空 body 的 POST 也返回 400，而不是静默成功。
func TestBindBodyNilReturns400(t *testing.T) {
	type in struct {
		V string `json:"v"`
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		app := New()
		c := newCtx(httptest.NewRecorder(), httptest.NewRequest(method, "/", nil), app)
		err := c.BindBody[in](nil)
		if e, ok := errors.AsType[*Error](err); !ok || e.Status != http.StatusBadRequest {
			t.Fatalf("%s: BindBody(nil) err = %v, want *Error 400", method, err)
		}
	}
}
