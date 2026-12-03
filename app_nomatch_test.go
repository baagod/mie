package mie

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNoMatchHandler(t *testing.T) {
	calls := 0
	served := 0
	r := New(Config{NoMatchHandler: func(c *Ctx) error {
		calls++
		c.W.WriteHeader(http.StatusNotFound)
		_, _ = c.W.WriteString("hooked")
		return nil
	}})
	r.Get("/health", func(*Ctx, struct{}) error { served++; return nil })

	for _, target := range []struct{ method, path string }{
		{http.MethodPost, "/health"},
		{http.MethodGet, "/nope"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(target.method, target.path, nil))
		if rec.Code != http.StatusNotFound || rec.Body.String() != "hooked" {
			t.Fatalf("%s %s response status=%d body=%q, want hook-written 404",
				target.method, target.path, rec.Code, rec.Body.String())
		}
	}
	if calls != 2 {
		t.Fatalf("hook calls = %d, want 2", calls)
	}

	// 配了 hook 时，命中路由仍应正常派发，不经过 hook。
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /health status = %d, want %d", rec.Code, http.StatusOK)
	}
	if calls != 2 {
		t.Fatalf("hook calls after matched route = %d, want 2", calls)
	}
	if served != 1 {
		t.Fatalf("handler served %d times, want 1", served)
	}
}

func TestNoMatchHandlerReturnsError(t *testing.T) {
	r := New(Config{NoMatchHandler: func(*Ctx) error {
		return NewError(http.StatusNotFound, "gone")
	}})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if got := rec.Body.String(); got != "gone" {
		t.Fatalf("body = %q, want %q", got, "gone")
	}
}

func TestNoMatchHandlerWritesNothing(t *testing.T) {
	r := New(Config{NoMatchHandler: func(*Ctx) error { return nil }})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	// 405：保留 Allow，body 为空。
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("body = %q, want empty（默认 405 文本已被丢弃）", got)
	}
	if got := rec.Result().Header.Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", got, "GET, HEAD")
	}
	if got := rec.Result().Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want %q", got, "text/plain; charset=utf-8")
	}
	if got := rec.Result().Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}

	// 404：body 为空，无 Allow。
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("body = %q, want empty", got)
	}
	if got := rec.Result().Header.Get("Allow"); got != "" {
		t.Fatalf("Allow = %q, want empty", got)
	}
}

// 钩子只设置状态、不写 body：按设置的状态提交。
func TestNoMatchHandlerStatusOnly(t *testing.T) {
	r := New(Config{NoMatchHandler: func(c *Ctx) error {
		c.Status(http.StatusNoContent)
		return nil
	}})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("body = %q, want empty", got)
	}
}

func TestNoMatchHandlerAccessLog(t *testing.T) {
	lg, buf := testLogger()
	r := New(Config{
		NoMatchHandler: func(*Ctx) error { return nil },
		Logger:         lg,
	})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/health"},
		{http.MethodGet, "/nope"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
	}

	logs := buf.String()
	if n := strings.Count(logs, "msg=access"); n != 2 {
		t.Fatalf("access logs = %d, want 2\n%s", n, logs)
	}
	// 钩子接管后的 404/405 与框架自己的 404/405 同档：Trace 下可见，Info 下静默。
	for _, want := range []string{"level=DEBUG-4", "status=405", "status=404"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("logs missing %q:\n%s", want, logs)
		}
	}
}

func TestNoMatchHandlerPanicWrites500(t *testing.T) {
	lg, _ := testLogger()
	r := New(Config{
		NoMatchHandler: func(*Ctx) error { panic("hook boom") },
		Logger:         lg,
	})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); body != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("body = %q, want %q", body, http.StatusText(http.StatusInternalServerError))
	}
}

// 锁定：钩子接管 404 后 discard 复位，RecoverHandler 仍能写出响应体。
func TestRecoverHandlerWritesAfterNoMatchDiscard(t *testing.T) {
	r := New(Config{
		NoMatchHandler: func(*Ctx) error { return NewError(http.StatusEarlyHints, "hint") },
		RecoverHandler: func(c *Ctx, _ *Panic) error {
			c.Type(MIMEJSON) // 接管后响应头归钩子；http.Error 留下的 text/plain 会被当成编码目标
			c.Send(map[string]string{"error": "recovered"})
			return nil
		},
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "recovered") {
		t.Fatalf("body = %q, want RecoverHandler 写出的 JSON", body)
	}
}

// 锁定：RecoverHandler 写出的响应真的到达客户端，连接不被 ErrAbortHandler 中止。
func TestRecoverHandlerWritesAfterNoMatchOnWire(t *testing.T) {
	r := New(Config{
		NoMatchHandler: func(*Ctx) error { return NewError(http.StatusEarlyHints, "hint") },
		RecoverHandler: func(c *Ctx, _ *Panic) error {
			c.Type(MIMEJSON)
			c.Send(map[string]string{"error": "recovered"})
			return nil
		},
	})

	s := httptest.NewTestServer(t, r)

	resp, err := s.Client().Get(s.URL + "/missing")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "recovered") {
		t.Fatalf("status=%d body=%q, want 404 + RecoverHandler JSON", resp.StatusCode, body)
	}
}

func TestNoMatchHandlerMayRewriteStatus(t *testing.T) {
	r := New(Config{NoMatchHandler: func(c *Ctx) error {
		c.W.WriteHeader(http.StatusOK)
		_, _ = c.W.WriteString("ok")
		return nil
	}})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("status=%d body=%q, want 200 ok", rec.Code, rec.Body.String())
	}
}

func TestNoMatchHandlerErrorIsNotInterceptedTwice(t *testing.T) {
	calls := 0
	r := New(Config{NoMatchHandler: func(*Ctx) error {
		calls++
		return NewError(http.StatusNotFound, "gone")
	}})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if got := rec.Body.String(); got != "gone" {
		t.Fatalf("body = %q, want %q", got, "gone")
	}
	if calls != 1 {
		t.Fatalf("NoMatchHandler calls = %d, want 1", calls)
	}
}

func TestNoMatchHandlerSeesStatus(t *testing.T) {
	var statuses []int
	r := New(Config{NoMatchHandler: func(c *Ctx) error {
		statuses = append(statuses, c.StatusCode())
		_, _ = c.W.WriteString("hooked")
		return nil
	}})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	// 路径存在、方法不对：405，Allow 头保留。
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))
	if got := rec.Result().Header.Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", got, "GET, HEAD")
	}
	if got := rec.Result().Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want %q", got, "text/plain; charset=utf-8")
	}
	if got := rec.Result().Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}
	if got := rec.Body.String(); got != "hooked" {
		t.Fatalf("body = %q, want hook-written body without native 405 text", got)
	}

	// 路径不存在：404。
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if got := rec.Body.String(); got != "hooked" {
		t.Fatalf("body = %q, want hook-written body without native 404 text", got)
	}

	if len(statuses) != 2 || statuses[0] != http.StatusMethodNotAllowed || statuses[1] != http.StatusNotFound {
		t.Fatalf("hook statuses = %v, want [405 404]", statuses)
	}
}

func TestNoMatchHandlerIgnoresBusiness404(t *testing.T) {
	calls := 0
	r := New(Config{NoMatchHandler: func(*Ctx) error {
		calls++
		return nil
	}})
	r.Get("/missing", func(*Ctx, struct{}) error {
		return NewError(http.StatusNotFound, "account gone")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))

	if calls != 0 {
		t.Fatalf("hook calls = %d, want 0（业务 404 不是未命中）", calls)
	}
	if rec.Code != http.StatusNotFound || rec.Body.String() != "account gone" {
		t.Fatalf("status=%d body=%q, want business 404", rec.Code, rec.Body.String())
	}
}

func TestNoMatchHandlerIgnoresManual404(t *testing.T) {
	calls := 0
	r := New(Config{NoMatchHandler: func(*Ctx) error {
		calls++
		return nil
	}})
	r.Handle(http.MethodGet, "/manual", func(c *Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusNotFound)
		_, _ = c.W.WriteString("manual 404")
		return nil
	})
	r.Handle(http.MethodGet, "/teapot", func(c *Ctx, _ struct{}) error {
		http.Error(c.W, "nope", http.StatusMethodNotAllowed)
		return nil
	})

	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/manual", http.StatusNotFound, "manual 404"},
		{"/teapot", http.StatusMethodNotAllowed, "nope\n"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Fatalf("%s status=%d body=%q, want %d %q", tc.path, rec.Code, rec.Body.String(), tc.status, tc.body)
		}
	}

	if calls != 0 {
		t.Fatalf("hook calls = %d, want 0（业务自己写的 404/405 不应被接管）", calls)
	}
}
