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

func TestNoMatchHandlerPanicLogsOnce(t *testing.T) {
	logger, buf := testLogger()
	r := New(Config{
		Logger: logger,
		NoMatchHandler: func(*Ctx) error {
			panic("boom")
		},
	})

	func() {
		defer func() { _ = recover() }()
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/missing", nil))
	}()

	var n int
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if strings.Contains(line, "msg=access") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("access 日志条数 = %d, want 1\n%s", n, buf.String())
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
