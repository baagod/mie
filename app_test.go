package mie

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCtxReuseResetsState(t *testing.T) {
	r := New()

	requests := 0
	var firstTrace string
	seen := make(map[*Ctx]struct{})
	r.Get("/pool", func(c *Ctx, _ struct{}) error {
		requests++
		seen[c] = struct{}{}
		if requests == 1 {
			firstTrace = c.TraceID()
			c.Set("leak", "x")
			c.Status(http.StatusCreated)
			return c.Send("one")
		}

		if v := c.Get[string]("leak"); v != "" {
			t.Errorf("store leaked into next request: %q", v)
		}
		if c.TraceID() == firstTrace {
			t.Error("trace id reused across requests")
		}
		if got := c.StatusCode(); got != http.StatusOK {
			t.Errorf("status = %d, want 200", got)
		}
		return c.Send("two")
	})

	for i := range 50 {
		want := "two"
		if i == 0 {
			want = "one"
		}
		rec := doGet(r, "/pool")
		if got := rec.Body.String(); got != want {
			t.Fatalf("request %d: body = %q, want %q", i, got, want)
		}
	}

	// sync.Pool 会被 GC 清空，goroutine 也可能在两次请求间换 P，复用次数不稳定；
	// 这里只断言复用路径确实生效：完全不复用时 50 次请求会拿到 50 个不同的 *Ctx。
	if len(seen) == 50 {
		t.Fatalf("50 requests used 50 distinct *Ctx; pooling is not in the request path")
	}
}

// panic 请求也要把上下文清零后归还，不能把半截状态带进下一个请求。
func TestCtxReuseAfterPanic(t *testing.T) {
	r := New(Config{RecoverHandler: func(*Ctx, *Panic) error { return Status500InternalServerError() }})

	r.Get("/panics", func(c *Ctx, _ struct{}) error {
		c.Set("leak", "x")
		c.Status(http.StatusCreated)
		panic("boom")
	})
	r.Get("/clean", func(c *Ctx, _ struct{}) error {
		if v := c.Get[string]("leak"); v != "" {
			t.Errorf("store leaked after panic: %q", v)
		}
		if got := c.StatusCode(); got != http.StatusOK {
			t.Errorf("status after panic = %d, want 200", got)
		}
		return c.Send("ok")
	})

	rec := doGet(r, "/panics")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic request status = %d, want 500", rec.Code)
	}

	rec = doGet(r, "/clean")
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("after panic: status = %d, body = %q", rec.Code, rec.Body.String())
	}
}

// RecoverHandler 正常返回时 Ctx 只能归还一次；重复归还会让并发请求拿到同一个 *Ctx。
// -race 下 sync.Pool.Put 会随机丢弃 25% 归还项，多跑几轮避免单次漏检。
func TestCtxPoolNoDuplicateAfterRecoveredPanic(t *testing.T) {
	for range 16 {
		r := New(Config{RecoverHandler: func(*Ctx, *Panic) error { return Status500InternalServerError() }})
		r.Get("/panic", func(_ *Ctx, _ struct{}) error { panic("boom") })

		entered := make(chan *Ctx, 2)
		release := make(chan struct{})
		r.Get("/hold", func(c *Ctx, _ struct{}) error {
			entered <- c
			<-release
			return nil
		})

		rec := doGet(r, "/panic")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("panic request status = %d, want 500", rec.Code)
		}

		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				doGet(r, "/hold")
			})
		}
		first := <-entered
		var second *Ctx
		timedOut := false
		select {
		case second = <-entered:
		case <-time.After(2 * time.Second):
			timedOut = true
		}
		close(release)
		wg.Wait()
		if timedOut {
			t.Fatal("second request did not reach handler")
		}
		if first == second {
			t.Fatal("same *Ctx returned to two in-flight requests after a recovered panic")
		}
	}
}

func TestCtxReuseAfterAbort(t *testing.T) {
	r := New()

	var seen []*Ctx
	r.Get("/abort", func(c *Ctx, _ struct{}) error {
		seen = append(seen, c)
		panic(http.ErrAbortHandler)
	})

	for range 20 {
		func() {
			defer func() {
				if p := recover(); p != http.ErrAbortHandler {
					t.Fatalf("panic = %v, want http.ErrAbortHandler", p)
				}
			}()
			doGet(r, "/abort")
		}()
	}

	distinct := make(map[*Ctx]struct{}, len(seen))
	for _, c := range seen {
		distinct[c] = struct{}{}
	}
	// 同 TestCtxReuseResetsState：GC 清空池、换 P 都会让复用次数波动，只断言存在复用。
	if len(distinct) == 20 {
		t.Fatalf("20 aborted requests used 20 distinct *Ctx; aborted contexts are not returned to the pool")
	}
}

func TestRouteParam(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/users/{id}", func(c *Ctx, _ struct{}) error {
		_, _ = c.W.WriteString("user:" + c.Param("id"))
		return nil
	})

	rec := doGet(r, "/users/42")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Body.String(); got != "user:42" {
		t.Fatalf("body = %q, want %q", got, "user:42")
	}
}

func TestUnmatchedPathSkipsErrorHandler(t *testing.T) {
	called := false
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error { called = true; return err }})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	rec := doGet(r, "/nope")

	if called {
		t.Fatal("ErrorHandler called for unmatched path; want native 404")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if got := rec.Body.String(); got != "404 page not found\n" {
		t.Fatalf("body = %q, want native 404 body", got)
	}
}

func TestDefaultErrorHandlerWritesResponse(t *testing.T) {
	r := New()
	r.Get("/teapot", func(*Ctx, struct{}) error { return NewError(http.StatusTeapot, "short and stout") })
	r.Get("/boom", func(*Ctx, struct{}) error { return errors.New("db down") })

	for _, tc := range []struct {
		path string
		code int
		body string
	}{
		{"/teapot", http.StatusTeapot, "short and stout"},
		{"/boom", http.StatusInternalServerError, "db down"},
	} {
		rec := doGet(r, tc.path)
		if rec.Code != tc.code || rec.Body.String() != tc.body {
			t.Fatalf("GET %s = (%d, %q), want (%d, %q)", tc.path, rec.Code, rec.Body.String(), tc.code, tc.body)
		}
		if got := rec.Header().Get(HeaderContentType); got != MIMEText {
			t.Fatalf("GET %s Content-Type = %q, want %q", tc.path, got, MIMEText)
		}
		if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
			t.Fatalf("GET %s X-Content-Type-Options = %q, want %q", tc.path, got, MIMEContentTypeNosniff)
		}
	}
}

func TestWriteErrorKeepsWrittenResponse(t *testing.T) {
	r := New()
	r.Get("/partial", func(c *Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusCreated)
		_, _ = c.W.WriteString("created")
		return errors.New("late failure")
	})

	rec := doGet(r, "/partial")

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusCreated)
	}
	if got := rec.Body.String(); got != "created" {
		t.Fatalf("body = %q, want %q（已提交后不再追加错误文本）", got, "created")
	}
}

func TestWriteErrorSkipsBodyForNoContentStatuses(t *testing.T) {
	for _, status := range []int{http.StatusResetContent, http.StatusNoContent, http.StatusNotModified} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := New()
			r.Get("/e", func(*Ctx, struct{}) error { return NewError(status, "no body") })

			rec := doGet(r, "/e")

			if rec.Code != status {
				t.Fatalf("status = %d, want %d", rec.Code, status)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("body = %q, want empty", rec.Body.String())
			}
			if got := rec.Header().Get(HeaderContentType); got != "" {
				t.Fatalf("Content-Type = %q, want empty", got)
			}
			if got := rec.Header().Get(HeaderXContentTypeOptions); got != "" {
				t.Fatalf("X-Content-Type-Options = %q, want empty", got)
			}
		})
	}
}

// 锁定契约：ErrorHandler 返回 nil 表示已自行处理，框架不再写任何响应。
func TestErrorHandlerNilLeavesResponseUntouched(t *testing.T) {
	r := New(Config{ErrorHandler: func(*Ctx, error) error { return nil }})
	r.Get("/handled", func(*Ctx, struct{}) error {
		return errors.New("handled elsewhere")
	})

	rec := doGet(r, "/handled")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
}

// 锁定：取消请求下未提交 499 无体、已提交流式沿用 200 分级、真实错误照常写 503。
func TestCanceledRequestBehavior(t *testing.T) {
	for _, tc := range []struct {
		name     string
		h        func(*Ctx, struct{}) error
		wantCode int
		wantBody string
		wantLogs []string
	}{
		{
			name:     "uncommitted-499",
			h:        func(*Ctx, struct{}) error { return context.Canceled },
			wantCode: Status499ClientClosedRequest,
			wantLogs: []string{"msg=access", "status=499", "level=INFO"},
		},
		{
			name: "committed-keeps-level",
			h: func(c *Ctx, _ struct{}) error {
				c.W.WriteHeader(http.StatusOK)
				_, _ = c.W.WriteString("chunk")
				return context.Canceled
			},
			wantCode: http.StatusOK,
			wantBody: "chunk",
			wantLogs: []string{"level=DEBUG-4", "msg=access", "status=200", `error="context canceled"`},
		},
		{
			name:     "real-error-keeps-status",
			h:        func(*Ctx, struct{}) error { return NewError(http.StatusServiceUnavailable, "db down") },
			wantCode: http.StatusServiceUnavailable,
			wantBody: "db down",
			wantLogs: []string{"status=503", "level=ERROR"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, buf := testLogger()
			r := New(Config{Logger: l})
			r.Get("/x", tc.h)

			rec := doCanceledGet(r, "/x")
			if rec.Code != tc.wantCode || rec.Body.String() != tc.wantBody {
				t.Fatalf("status=%d body=%q, want %d %q", rec.Code, rec.Body.String(), tc.wantCode, tc.wantBody)
			}
			out := buf.String()
			for _, want := range tc.wantLogs {
				if !strings.Contains(out, want) {
					t.Fatalf("日志 = %q，缺少 %q", out, want)
				}
			}
		})
	}
}

// 锁定：取消错误不进入用户 ErrorHandler；普通错误、取消请求上的普通错误照常进入。
func TestCanceledErrorSkipsErrorHandler(t *testing.T) {
	var calls int
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error {
		calls++
		return err
	}})
	r.Get("/canceled", func(*Ctx, struct{}) error {
		return context.Canceled
	})
	r.Get("/failed", func(*Ctx, struct{}) error {
		return errors.New("boom")
	})

	doCanceledGet(r, "/canceled")
	if calls != 0 {
		t.Fatalf("ErrorHandler calls = %d, want 0 for canceled request", calls)
	}

	doGet(r, "/failed")
	if calls != 1 {
		t.Fatalf("ErrorHandler calls = %d, want 1 for failed request", calls)
	}

	// 请求已取消，但处理器返回的不是 context.Canceled：仍应进入 ErrorHandler。
	doCanceledGet(r, "/failed")

	if calls != 2 {
		t.Fatalf("ErrorHandler calls = %d, want 2 for canceled request with non-canceled error", calls)
	}
}

func TestWriteErrorOverridesContentType(t *testing.T) {
	r := New()
	r.Get("/html", func(c *Ctx, _ struct{}) error {
		c.Header(HeaderContentType, MIMEHTML)
		return NewError(http.StatusBadRequest, "<script>alert(1)</script>")
	})

	rec := doGet(r, "/html")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEText {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEText)
	}
	if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, MIMEContentTypeNosniff)
	}
	if got := rec.Body.String(); got != "<script>alert(1)</script>" {
		t.Fatalf("body = %q, want %q", got, "<script>alert(1)</script>")
	}
}

// http.NewRequest 造的空 body 请求是 Body == nil（不是 http.NoBody），
// 直接调 ServeHTTP 时必须归一，否则 c.Body() 会在 io.ReadAll 里空指针 panic。
func TestServeHTTPNormalizesNilRequestBody(t *testing.T) {
	r := New()
	r.Post("/x", func(c *Ctx, _ struct{}) int {
		b, _ := c.Body()
		return len(b)
	})

	req, err := http.NewRequest(http.MethodPost, "/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.Body != nil {
		t.Fatalf("前提错了：http.NewRequest 的 Body 不是 nil")
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "0" {
		t.Fatalf("status/body = %d/%q, want 200/\"0\"", rec.Code, rec.Body.String())
	}
}

// 端口被占用时 Run 必须立刻返回错误，而不是挂住等信号。
func TestRunReturnsListenError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	a := New()

	if err := a.Run(ln.Addr().String()); err == nil {
		t.Fatal("Run returned nil, want bind error")
	}
}

// 只给一个证书文件时必须报错，不能静默降级成 HTTP。
func TestRunRejectsHalfCertPair(t *testing.T) {
	a := New()

	done := make(chan error, 1)
	go func() { done <- a.Run("127.0.0.1:0", "cert.pem") }()

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "cert files") {
			t.Fatalf("Run error = %v, want cert files count error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run blocked instead of rejecting the cert file count")
	}
}

// Run 不传证书时必须真的开始服务，而不是立刻返回。
// 用 RunListen 而非 Run：不传证书时 Run 只是 net.Listen 再调它，
// 直接给 listener 才能在断言后关掉服务，不留常驻 goroutine 和监听端口。
func TestRunServesHTTP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	srvCh := make(chan *http.Server, 1)
	done := make(chan error, 1)
	a := New(Config{Server: func(s *http.Server) { srvCh <- s }})
	a.Get("/", func(c *Ctx, _ struct{}) string { return "ok" })
	go func() { done <- a.RunListen(ln) }()

	s := <-srvCh
	resp, err := http.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("RunListen returned %v, want nil", err)
	}
}

// 证书加载失败时 Run 必须关掉已建好的 listener，否则端口一直被占。
func TestRunClosesListenerWhenTLSFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	a := New()

	if err := a.Run(addr, "nope.pem", "nope.key"); err == nil {
		t.Fatal("Run returned nil, want cert load error")
	}

	again, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listener was not closed after Run failed: %v", err)
	}
	_ = again.Close()
}

// RunListen 在给定 listener 上提供服务，并在开始服务前应用 Config.Server。
func TestRunListenServesAndAppliesConfig(t *testing.T) {
	cfg := make(chan *http.Server, 1)
	a := New(Config{Server: func(s *http.Server) {
		s.ReadHeaderTimeout = 0
		cfg <- s
	}})
	a.Handle(http.MethodGet, "/ping", func(c *Ctx, _ struct{}) error {
		_, _ = c.W.WriteString("pong")
		return nil
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- a.RunListen(ln)
	}()

	select {
	case s := <-cfg:
		if s.ReadHeaderTimeout != 0 {
			t.Fatalf("ReadHeaderTimeout = %v, want 0 set by config", s.ReadHeaderTimeout)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("config callback was not called")
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://" + ln.Addr().String() + "/ping")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	// 关掉 listener 让 Serve 返回，避开信号（Windows 上发不了 SIGTERM）。
	_ = ln.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("RunListen returned nil, want accept error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunListen did not return after listener closed")
	}
}
