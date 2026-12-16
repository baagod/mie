package mie

import (
	"context"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPanicWritesDefault500(t *testing.T) {
	r := New()
	r.Get("/panic", func(*Ctx, struct{}) error { panic("boom") })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); got != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("body = %q, want %q", got, http.StatusText(http.StatusInternalServerError))
	}
	if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, MIMEContentTypeNosniff)
	}
}

// 1xx 是中间响应，不能当最终错误：错误状态码 <200 在写头前被拒，由 recoverer 转 500。
func TestWriteErrorRejectsInformationalStatus(t *testing.T) {
	r := New()
	r.Get("/hint", func(*Ctx, struct{}) error { return NewError(http.StatusEarlyHints, "hint") })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hint", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); got != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("body = %q, want %q", got, http.StatusText(http.StatusInternalServerError))
	}
}

func TestPanicRecordsRequestContentType(t *testing.T) {
	var got *Panic
	r := New(Config{
		RecoverHandler: func(_ *Ctx, p *Panic) error {
			got = p
			return nil
		},
	})
	r.Post("/panic", func(*Ctx, struct{}) error { panic("boom") })

	req := httptest.NewRequest(http.MethodPost, "/panic", strings.NewReader(`{}`))
	req.Header.Set(HeaderContentType, MIMEJSON)

	r.ServeHTTP(httptest.NewRecorder(), req)

	if got == nil {
		t.Fatal("RecoverHandler 没有被调用")
	}
	if got.ContentType != MIMEJSON {
		t.Fatalf("Panic.ContentType = %q, want %q", got.ContentType, MIMEJSON)
	}
}

// 崩点必须占 Stacks 的第一帧：用户代码崩是处理器帧，框架内部崩也不再被目录过滤吞掉。
func TestPanicStacksStartAtCrash(t *testing.T) {
	t.Run("handler", func(t *testing.T) {
		var got *Panic
		r := New(Config{RecoverHandler: func(_ *Ctx, p *Panic) error { got = p; return nil }})
		for range 3 {
			r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })
		}
		r.Get("/panic", func(*Ctx, struct{}) error { panic("boom") })

		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))

		if got == nil || len(got.Stacks) == 0 {
			t.Fatal("没有抓到崩点")
		}
		if !strings.Contains(got.Stacks[0].Func, "TestPanicStacksStartAtCrash") {
			t.Fatalf("Stacks[0] = %+v，want 处理器现场", got.Stacks[0])
		}
		if len(got.Stacks) != 3 {
			t.Fatalf("Stacks = %d 帧，want 3（崩点 + 2 层调用方）", len(got.Stacks))
		}
		if !strings.Contains(got.Stacks[2].Func, "TestPanicStacksStartAtCrash") {
			t.Fatalf("Stacks[2] = %+v，want 第二层中间件", got.Stacks[2])
		}
	})

	t.Run("framework", func(t *testing.T) {
		var got *Panic
		r := New(Config{
			ErrorHandler:   func(*Ctx, error) error { return (*Error)(nil) },
			RecoverHandler: func(_ *Ctx, p *Panic) error { got = p; return nil },
		})
		r.Get("/boom", func(*Ctx, struct{}) error { return Status500InternalServerError() })

		func() {
			defer func() { _ = recover() }() // 500 头已写出，handlePanic 按 ErrAbortHandler 中止
			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom", nil))
		}()

		if got == nil || len(got.Stacks) == 0 {
			t.Fatal("框架内部 panic 没有崩点")
		}
		if f := got.Stacks[0].File; !strings.HasSuffix(f, "ctx.go") && !strings.HasSuffix(f, "error.go") {
			t.Fatalf("Stacks[0] = %+v，want 框架帧", got.Stacks[0])
		}
	})
}

func TestPanicAfterWriteAbortsResponse(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/half", func(c *Ctx, _ struct{}) error {
		_, _ = c.W.WriteString("half")
		panic("boom")
	})

	s := httptest.NewTestServer(t, r)

	resp, err := s.Client().Get(s.URL + "/half")
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		if _, rerr := io.ReadAll(resp.Body); rerr == nil {
			t.Fatal("response completed; want aborted connection")
		}
	}

	out := buf.String()
	if n := strings.Count(out, "msg=access"); n != 1 {
		t.Fatalf("访问日志条数 = %d, want 1", n)
	}
	for _, want := range []string{
		"level=ERROR", "status=200", "panic: boom",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
	if strings.Contains(out, "panic: "+http.ErrAbortHandler.Error()) {
		t.Fatalf("日志 = %q，不应把中止信号当成原始 panic", out)
	}
}

// 未写出响应就中止（如 ErrAbortHandler）：访问日志记 Error，status 记 0 并带上 panic 原因。
func TestPanicAbortBeforeWriteLogsStatusZeroAndCause(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/abort", func(*Ctx, struct{}) error { panic(http.ErrAbortHandler) })

	func() {
		defer func() {
			if p := recover(); p != http.ErrAbortHandler {
				t.Fatalf("recover = %v，want http.ErrAbortHandler", p)
			}
		}()
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()

	out := buf.String()
	for _, want := range []string{
		"level=ERROR", "msg=access", "status=0",
		"panic: " + http.ErrAbortHandler.Error(),
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
}

// 锁定：RecoverHandler 自己 panic 时，请求仍留一条访问日志，并保留原始 panic。
func TestPanicRecoverHandlerPanicStillLogs(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{
		Logger:         l,
		RecoverHandler: func(*Ctx, *Panic) error { panic("recover handler boom") },
	})
	r.Get("/boom", func(*Ctx, struct{}) error { panic("boom") })

	s := httptest.NewServer(r)
	defer s.Close()

	if resp, err := http.Get(s.URL + "/boom"); err == nil {
		defer func() { _ = resp.Body.Close() }()
		if _, rerr := io.ReadAll(resp.Body); rerr == nil {
			t.Fatal("response completed; want aborted connection")
		}
	}

	out := buf.String()
	for _, want := range []string{
		"level=ERROR", "msg=access", "status=0", "panic: boom",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 RecoverHandler panic 访问日志的 %q", out, want)
		}
	}
	if strings.Contains(out, "panic: recover handler boom") {
		t.Fatalf("日志 = %q，不应把 RecoverHandler 的 panic 当成原始 panic", out)
	}
}

// accessRecordHandler 在收到 msg=access 时把记录送到 channel，供异步路径断言。
type accessRecordHandler struct {
	access chan slog.Record
}

func (h *accessRecordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *accessRecordHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "access" {
		select {
		case h.access <- r:
		default:
		}
	}
	return nil
}

func (h *accessRecordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *accessRecordHandler) WithGroup(string) slog.Handler      { return h }

// 锁定：连接被 Hijack 后框架不再写连接，handler 写的字节原样到达客户端。
func TestWriteErrorAfterHijackLeavesConnectionAlone(t *testing.T) {
	h := &accessRecordHandler{access: make(chan slog.Record, 1)}
	r := New(Config{Logger: slog.New(h)})
	r.Get("/hijack", func(c *Ctx, _ struct{}) error {
		conn, _, err := c.W.Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return err
		}
		defer func() { _ = conn.Close() }()

		if _, err := conn.Write([]byte("hijacked\n")); err != nil {
			t.Errorf("write hijacked connection: %v", err)
		}
		return NewError(http.StatusBadRequest, "late")
	})

	s := httptest.NewTestServer(t, r)
	s.Start()

	conn, err := net.Dial("tcp", s.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := io.WriteString(conn, "GET /hijack HTTP/1.1\r\nHost: test\r\n\r\n"); err != nil {
		t.Fatalf("write request: %v", err)
	}

	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "hijacked\n" {
		t.Fatalf("connection = %q, want %q", got, "hijacked\n")
	}

	select {
	case rec := <-h.access:
		status := int64(-1)
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "status" {
				status = a.Value.Int64()
			}
			return true
		})
		if status != 0 {
			t.Fatalf("access status = %d, want 0（Hijack 后未写状态码）", status)
		}
		if rec.Level != slog.LevelError {
			t.Fatalf("access level = %v, want ERROR", rec.Level)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("没有记录 Hijack 请求的 access 日志")
	}
}

// 非法 UTF-8 不能把整条 JSON 吞掉。
func TestPanicJSONKeepsInvalidUTF8(t *testing.T) {
	p := &Panic{Error: "boom \xff", Path: "/\xff"}

	raw := p.JSON()

	var got struct {
		Path  string `json:"path"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("JSON() = %q, err = %v", raw, err)
	}
	if !strings.Contains(got.Error, "boom") || got.Path == "" {
		t.Fatalf("字段丢了：%+v", got)
	}
}

// 未提交前 panic：清掉表示层/缓存/Cookie/重定向脏头，同时保留前置中间件头。
func TestPanicCleansUncommittedHeadersAndKeepsMiddlewareHeaders(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderAccessControlAllowOrigin, "https://app.example.com")
		c.W.Header().Set(HeaderVary, HeaderOrigin)
		c.W.Header().Set("X-Request-Id", "req-42")
		c.W.Header().Set("Content-Security-Policy", "default-src 'self'")
		return c.Next()
	})
	dirtyHeaders := map[string]string{
		HeaderAge:                "60",
		HeaderETag:               `"v1"`,
		HeaderPragma:             "no-cache",
		HeaderExpires:            "Wed, 21 Oct 2026 07:28:00 GMT",
		HeaderLocation:           "/other",
		HeaderSetCookie:          "sid=secret",
		HeaderLastModified:       "Wed, 21 Oct 2026 07:28:00 GMT",
		HeaderAcceptRanges:       "bytes",
		HeaderContentRange:       "bytes 0-9/100",
		HeaderCacheControl:       "public, max-age=3600",
		HeaderContentLanguage:    "en-US",
		HeaderContentLocation:    "/doc.pdf",
		HeaderContentEncoding:    "gzip",
		HeaderTransferEncoding:   "chunked",
		HeaderContentDisposition: `attachment; filename="a.pdf"`,
	}
	r.Get("/dirty", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusCreated)
		c.W.Header().Set(HeaderContentType, "application/pdf")
		c.W.Header().Set(HeaderContentLength, "9999")
		for k, v := range dirtyHeaders {
			c.W.Header().Set(k, v)
		}
		panic("dirty boom")
	})

	s := httptest.NewTestServer(t, r)
	resp, err := s.Client().Get(s.URL + "/dirty")
	if err != nil {
		t.Fatalf("GET /dirty: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	if string(body) != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("body = %q, want %q", body, http.StatusText(http.StatusInternalServerError))
	}
	for k := range dirtyHeaders {
		if got := resp.Header.Get(k); got != "" {
			t.Fatalf("header %s = %q, want cleared", k, got)
		}
	}
	if len(resp.TransferEncoding) != 0 {
		t.Fatalf("TransferEncoding = %v, want empty", resp.TransferEncoding)
	}
	if got := resp.Header.Get(HeaderContentType); got != MIMEText {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEText)
	}
	for k, want := range map[string]string{
		HeaderAccessControlAllowOrigin: "https://app.example.com",
		HeaderVary:                     HeaderOrigin,
		"X-Request-Id":                 "req-42",
		"Content-Security-Policy":      "default-src 'self'",
	} {
		if got := resp.Header.Get(k); got != want {
			t.Fatalf("middleware header %s = %q, want %q", k, got, want)
		}
	}
}

// 清理发生在 RecoverHandler 之前：自定义 RecoverHandler 写入的头、状态与响应体不被误清。
func TestPanicCleanRunsBeforeCustomRecoverHandler(t *testing.T) {
	r := New(Config{
		RecoverHandler: func(c *Ctx, _ *Panic) error {
			c.W.Header().Set(HeaderCacheControl, "no-store")
			return c.Status(http.StatusServiceUnavailable).Send(map[string]string{"err": "down"})
		},
	})
	r.Get("/custom", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusCreated)
		c.W.Header().Set(HeaderContentType, "application/pdf")
		c.W.Header().Set(HeaderContentLength, "9999")
		c.W.Header().Set(HeaderSetCookie, "sid=secret")
		panic("boom")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/custom", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if got := rec.Header().Get(HeaderContentLength); got != "" {
		t.Fatalf("Content-Length = %q, want cleared", got)
	}
	if got := rec.Header().Get(HeaderSetCookie); got != "" {
		t.Fatalf("Set-Cookie = %q, want cleared", got)
	}
	if got := rec.Header().Get(HeaderCacheControl); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
}

// 普通错误路径：handler 预设 Content-Length 后返回错误（含无体 205），writeError 必须删掉旧 Content-Length。
func TestWriteErrorDeletesStaleContentLength(t *testing.T) {
	r := New()
	r.Get("/bad", func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderContentLength, "9999")
		return Status400BadRequest("bad input")
	})
	r.Get("/reset", func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderContentLength, "9999")
		return Status205ResetContent("ignored")
	})

	s := httptest.NewTestServer(t, r)
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/bad", http.StatusBadRequest, "bad input"},
		{"/reset", http.StatusResetContent, ""},
	} {
		resp, err := s.Client().Get(s.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s body: %v", tc.path, err)
		}
		if resp.StatusCode != tc.status {
			t.Fatalf("%s status = %d, want %d", tc.path, resp.StatusCode, tc.status)
		}
		if string(body) != tc.body {
			t.Fatalf("%s body = %q, want %q", tc.path, body, tc.body)
		}
	}
}

// 普通错误路径：handler 预设的编码、下载与范围头与纯文本错误体冲突，writeError 必须清掉。
func TestWriteErrorClearsStaleRepresentationHeaders(t *testing.T) {
	stale := map[string]string{
		HeaderContentEncoding:    "gzip",
		HeaderContentDisposition: `attachment; filename="a.pdf"`,
		HeaderContentRange:       "bytes 0-9/100",
	}
	r := New()
	r.Get("/bad", func(c *Ctx, _ struct{}) error {
		for k, v := range stale {
			c.W.Header().Set(k, v)
		}
		return Status400BadRequest("bad input")
	})

	t.Run("headers", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/bad", nil))

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
		if got := rec.Body.String(); got != "bad input" {
			t.Fatalf("body = %q, want %q", got, "bad input")
		}
		for k := range stale {
			if got := rec.Header().Get(k); got != "" {
				t.Fatalf("header %s = %q, want cleared", k, got)
			}
		}
	})

	t.Run("gzip-client", func(t *testing.T) {
		// 默认 client 自带 Accept-Encoding: gzip；旧 Content-Encoding 未清时会把纯文本错误体当 gzip 解压。
		s := httptest.NewTestServer(t, r)
		resp, err := s.Client().Get(s.URL + "/bad")
		if err != nil {
			t.Fatalf("GET /bad: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()

		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if string(body) != "bad input" {
			t.Fatalf("body = %q, want %q", body, "bad input")
		}
	})
}

// 清理按头名生效：中间件在 Next 前预设的 Set-Cookie/Cache-Control 在 panic 时也会清掉。
func TestPanicClearsMiddlewareSetCleanedHeaders(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderSetCookie, "sid=secret")
		c.W.Header().Set(HeaderCacheControl, "public, max-age=3600")
		return c.Next()
	})
	r.Get("/boom", func(*Ctx, struct{}) error { panic("boom") })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	for _, k := range []string{HeaderSetCookie, HeaderCacheControl} {
		if got := rec.Header().Get(k); got != "" {
			t.Fatalf("header %s = %q, want cleared", k, got)
		}
	}
}


// 416 Requested Range Not Satisfiable 合法携带 Content-Range: bytes */<总长>，writeError 不得误删。
func TestWriteErrorPreserves416ContentRange(t *testing.T) {
	r := New()
	r.Get("/range", func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderContentRange, "bytes */47022")
		return Status416RequestedRangeNotSatisfiable("bad range")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/range", nil))

	if rec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusRequestedRangeNotSatisfiable)
	}
	if got := rec.Header().Get(HeaderContentRange); got != "bytes */47022" {
		t.Fatalf("Content-Range = %q, want %q", got, "bytes */47022")
	}
}
