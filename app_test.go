package mie

import (
	"context"
	"errors"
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
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/pool", nil))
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

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panics", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic request status = %d, want 500", rec.Code)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/clean", nil))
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("panic request status = %d, want 500", rec.Code)
		}

		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/hold", nil))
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
			r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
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

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/users/42", nil))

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

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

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
	r.Get("/teapot", func(*Ctx, struct{}) error {
		return NewError(http.StatusTeapot, "short and stout")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/teapot", nil))

	if rec.Code != http.StatusTeapot {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTeapot)
	}
	if got := rec.Body.String(); got != "short and stout" {
		t.Fatalf("body = %q, want %q", got, "short and stout")
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEText {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEText)
	}
	if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, MIMEContentTypeNosniff)
	}
}

func TestDefaultErrorHandlerUnknownError(t *testing.T) {
	r := New()
	r.Get("/boom", func(*Ctx, struct{}) error {
		return errors.New("db down")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/boom", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); got != "db down" {
		t.Fatalf("body = %q, want %q", got, "db down")
	}
}

func TestWriteErrorKeepsWrittenResponse(t *testing.T) {
	r := New()
	r.Get("/partial", func(c *Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusCreated)
		_, _ = c.W.WriteString("created")
		return errors.New("late failure")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/partial", nil))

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

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/e", nil))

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

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/handled", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
}

// 锁定：取消引起的错误不写响应体，状态记 499，访问日志仍记一条。
func TestCanceledRequestWritesNoBody(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/canceled", func(*Ctx, struct{}) error {
		return context.Canceled
	})

	req := httptest.NewRequest(http.MethodGet, "/canceled", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != Status499ClientClosedRequest {
		t.Fatalf("status = %d, want %d", rec.Code, Status499ClientClosedRequest)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
	out := buf.String()
	for _, want := range []string{"msg=access", "status=499", "level=INFO"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
}

// 锁定：已提交的 200 流式响应遇到客户端取消时，访问日志沿用 200 的原分级，不升成 Error。
func TestCanceledAfterCommittedResponseKeepsLevel(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/stream", func(c *Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusOK)
		_, _ = c.W.WriteString("chunk")
		return context.Canceled
	})

	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req.WithContext(ctx))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Body.String(); got != "chunk" {
		t.Fatalf("body = %q, want %q", got, "chunk")
	}
	out := buf.String()
	for _, want := range []string{"level=DEBUG-4", "msg=access", "status=200", `error="context canceled"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
}

// 锁定：取消时 handler 报的真实错误照常写，状态码保留给日志与指标。
func TestCanceledRealErrorKeepsStatus(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/failed", func(*Ctx, struct{}) error {
		return NewError(http.StatusServiceUnavailable, "db down")
	})

	req := httptest.NewRequest(http.MethodGet, "/failed", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req.WithContext(ctx))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if !strings.Contains(rec.Body.String(), "db down") {
		t.Fatalf("body = %q，want 错误文本", rec.Body.String())
	}
	if out := buf.String(); !strings.Contains(out, "status=503") || !strings.Contains(out, "level=ERROR") {
		t.Fatalf("日志 = %q，want status=503、level=ERROR", out)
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

	req := httptest.NewRequest(http.MethodGet, "/canceled", nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	r.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))

	if calls != 0 {
		t.Fatalf("ErrorHandler calls = %d, want 0 for canceled request", calls)
	}

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/failed", nil))

	if calls != 1 {
		t.Fatalf("ErrorHandler calls = %d, want 1 for failed request", calls)
	}

	// 请求已取消，但处理器返回的不是 context.Canceled：仍应进入 ErrorHandler。
	req = httptest.NewRequest(http.MethodGet, "/failed", nil)
	ctx, cancel = context.WithCancel(req.Context())
	cancel()
	r.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))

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

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/html", nil))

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
