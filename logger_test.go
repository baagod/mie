package mie

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer 允许请求 goroutine 写日志的同时，测试 goroutine 读取快照。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testLogger 返回写入内存的 Logger 及其缓冲区，便于断言日志内容。
func testLogger() (*slog.Logger, *syncBuffer) {
	var buf syncBuffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: LevelTrace})), &buf
}

func TestAccessLogWritesRecord(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		path    string
		handler HandlerFunc[struct{}, error]
		want    []string
		notWant []string
	}{
		{
			name:    "handler error",
			pattern: "/teapot",
			path:    "/teapot",
			handler: func(*Ctx, struct{}) error {
				return NewError(http.StatusTeapot, "short and stout")
			},
			want: []string{
				"level=WARN", "msg=access", "status=418", "path=/teapot", "pattern=/teapot",
				`error="short and stout"`, "latency=", "traceid=trace-1", "ip=192.0.2.1",
			},
			notWant: []string{"latency=2562047h"},
		},
		{
			name:    "uncommitted 400 error",
			pattern: "/bad-request",
			path:    "/bad-request",
			handler: func(*Ctx, struct{}) error {
				return NewError(http.StatusBadRequest, "bad input")
			},
			want:    []string{"level=WARN", "msg=access", "status=400", `error="bad input"`},
			notWant: []string{"level=ERROR"},
		},
		{
			name:    "error after commit",
			pattern: "/late",
			path:    "/late",
			handler: func(c *Ctx, _ struct{}) error {
				c.W.WriteHeader(http.StatusCreated)
				_, _ = c.W.WriteString("created")
				return errors.New("late failure")
			},
			want: []string{"level=ERROR", "msg=access", "status=201", `error="late failure"`, "traceid=trace-1"},
		},
		{
			name:    "error after committed 404",
			pattern: "/late404",
			path:    "/late404",
			handler: func(c *Ctx, _ struct{}) error {
				c.W.WriteHeader(http.StatusNotFound)
				_, _ = c.W.WriteString("missing")
				return errors.New("late failure")
			},
			want: []string{"level=ERROR", "msg=access", "status=404", `error="late failure"`, "traceid=trace-1"},
		},
		{
			name:    "uncommitted 204 error",
			pattern: "/no-content-error",
			path:    "/no-content-error",
			handler: func(*Ctx, struct{}) error {
				return NewError(http.StatusNoContent, "no body")
			},
			want: []string{"level=ERROR", "msg=access", "status=204", `error="no body"`},
		},
		{
			name:    "uncommitted redirect error",
			pattern: "/redirect-error",
			path:    "/redirect-error",
			handler: func(*Ctx, struct{}) error {
				return NewError(http.StatusFound, "redirect failed")
			},
			want: []string{"level=ERROR", "msg=access", "status=302", `error="redirect failed"`},
		},
		{
			// 未命中路由时不经过中间件，traceid 只能由框架生成。
			// 这一档记在 LevelTrace，Info 下静默，见 TestAccessLogSilentOnRouteMiss。
			name: "unmatched",
			path: "/missing",
			want: []string{"level=DEBUG-4", "msg=access", "status=404", "path=/missing", "latency=", "traceid=", "ip=192.0.2.1"},
		},
		{
			// 路由命中、处理器自己返回 404：不算「调用方拿到默认错误体」，仍记在 Info。
			name:    "business 404",
			pattern: "/user/{id}",
			path:    "/user/42",
			handler: func(c *Ctx, _ struct{}) error {
				c.Status(http.StatusNotFound)
				return nil
			},
			want: []string{"level=INFO", "msg=access", "status=404", "pattern=/user/{id}", "traceid=trace-1"},
		},
		{
			name:    "panic",
			pattern: "/panic",
			path:    "/panic",
			handler: func(*Ctx, struct{}) error { panic("boom") },
			want: []string{
				"level=ERROR", "msg=access", "status=500", "latency=", "traceid=trace-1", "ip=192.0.2.1",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l, buf := testLogger()
			r := New(Config{Logger: l})
			r.Use(func(c *Ctx, _ struct{}) error {
				c.SetTraceID("trace-1")
				return c.Next()
			})
			if tc.pattern != "" {
				r.Get(tc.pattern, tc.handler)
			}

			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			r.ServeHTTP(httptest.NewRecorder(), req)

			out := buf.String()
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("日志 = %q，缺少 %q", out, want)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(out, notWant) {
					t.Fatalf("日志 = %q，不应包含 %q", out, notWant)
				}
			}
		})
	}
}

// 锁定：路由没命中（404）与方法不对（405）不算需要留痕的请求，Info 下不写访问日志。
func TestAccessLogSilentOnRouteMiss(t *testing.T) {
	var buf syncBuffer
	l := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	r := New(Config{Logger: l})
	r.Get("/only-get", func(*Ctx, struct{}) error { return nil })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/missing", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/only-get", nil))

	if out := buf.String(); out != "" {
		t.Fatalf("404/405 不应写访问日志，实际 = %q", out)
	}
}

// 锁定：latency 记录的是真实耗时，不是常量。
func TestAccessLogMeasuresLatency(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/slow", func(*Ctx, struct{}) error {
		time.Sleep(2 * time.Millisecond)
		return nil
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/slow", nil))

	out := buf.String()
	const marker = "latency="
	_, after, ok := strings.Cut(out, marker)
	if !ok {
		t.Fatalf("日志 = %q，缺少 latency", out)
	}
	field := after
	if j := strings.IndexByte(field, ' '); j >= 0 {
		field = field[:j]
	}
	d, err := time.ParseDuration(field)
	if err != nil {
		t.Fatalf("latency = %q，无法解析: %v（buf=%q）", field, err, out)
	}
	if d < time.Millisecond {
		t.Fatalf("latency = %v，sleep 2ms 后应 ≥ 1ms（buf=%q）", d, out)
	}
}

// enrichHandler 验证自定义 Handler 能通过 ctx 取回 *Ctx。
type enrichHandler struct{ slog.Handler }

func (h enrichHandler) Handle(ctx context.Context, r slog.Record) error {
	if c, ok := ctx.(*Ctx); ok {
		r.AddAttrs(slog.String("route", c.Param("id")))
	}
	return h.Handler.Handle(ctx, r)
}

func (h enrichHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return enrichHandler{h.Handler.WithAttrs(as)}
}

func (h enrichHandler) WithGroup(name string) slog.Handler {
	return enrichHandler{h.Handler.WithGroup(name)}
}

func TestHandlerCanReadCtx(t *testing.T) {
	var buf bytes.Buffer
	r := New(Config{Logger: slog.New(enrichHandler{slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: LevelTrace})})})
	r.Get("/users/{id}", func(*Ctx, struct{}) error { return nil })

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/users/42", nil))

	if out := buf.String(); !strings.Contains(out, "route=42") {
		t.Fatalf("日志 = %q，缺少自定义 Handler 添加的 route=42", out)
	}
}

func TestNewDefaultsLogger(t *testing.T) {
	r := New()
	if r.config.Logger == nil {
		t.Fatal("New 应填入默认 Logger")
	}
	if !r.config.Logger.Enabled(context.Background(), LevelTrace) {
		t.Fatal("默认 Logger 应开在 LevelTrace")
	}

	l, _ := testLogger()
	r = New(Config{Logger: l})
	if r.config.Logger != l {
		t.Fatal("New 不应覆盖用户传入的 Logger")
	}
}

func TestLoggerOverridesDefault(t *testing.T) {
	l, buf := testLogger()

	r := New(Config{Logger: l})
	r.Get("/teapot", func(*Ctx, struct{}) error {
		return NewError(http.StatusTeapot, "short and stout")
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/teapot", nil))

	out := buf.String()
	for _, want := range []string{"level=WARN", "msg=access", "status=418", `error="short and stout"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
}

// 锁定：ServeMux 的规范化重定向不经过路由闭包，但访问日志仍要记一条。
func TestAccessLogCoversCanonicalRedirect(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/x/", func(*Ctx, struct{}) error { return nil })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusTemporaryRedirect)
	}
	if n := strings.Count(buf.String(), "msg=access"); n != 1 {
		t.Fatalf("access 日志条数 = %d, want 1（buf=%q）", n, buf.String())
	}
	if out := buf.String(); !strings.Contains(out, "level=DEBUG-4") {
		t.Fatalf("日志 = %q，want level=DEBUG-4", out)
	}
}

func TestLoggerReceivesFrameworkLogs(t *testing.T) {
	l, buf := testLogger()

	r := New(Config{Logger: l})
	r.Get("/panic", func(*Ctx, struct{}) error { panic("boom") })
	r.Get("/late", func(c *Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusCreated)
		_, _ = c.W.WriteString("created")
		return errors.New("late failure")
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/late", nil))

	out := buf.String()
	for _, want := range []string{"PANIC RECOVERED", "msg=access", "status=201", `error="late failure"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
}

func TestLogHelpers(t *testing.T) {
	l, buf := testLogger()
	r := New(Config{Logger: l})
	r.Get("/", func(c *Ctx, _ struct{}) error {
		c.LogInfo("hello", "k", "v")
		c.LogWarnf("warn-%d", 7)
		c.LogErrorf("error-%s", "x")
		c.LogInfof("infof-%s", "y")
		return nil
	})

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	out := buf.String()
	for _, want := range []string{
		"level=INFO msg=hello k=v",
		"level=WARN msg=warn-7",
		"level=ERROR msg=error-x",
		"level=INFO msg=infof-y",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志 = %q，缺少 %q", out, want)
		}
	}
}

// 锁定：Config.Logger 为 DiscardHandler 时跳过请求计时与访问日志，且对象池复用与 panic 收尾均正常。
func TestDiscardHandlerSkipsTiming(t *testing.T) {
	r := New(Config{Logger: slog.New(slog.DiscardHandler)})
	r.Get("/ok", func(c *Ctx, _ struct{}) string {
		if !c.start.IsZero() {
			t.Errorf("DiscardHandler 下 c.start 应为零值，实际 = %v", c.start)
		}
		return "ok"
	})
	r.Get("/panic", func(*Ctx, struct{}) error { panic("boom") })

	for range 2 {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ok", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("status = %d, body = %q, want 200 \"ok\"", rec.Code, rec.Body.String())
		}
	}

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500", rec.Code)
	}
}

type countStringer struct{ calls int }

func (s *countStringer) String() string {
	s.calls++
	return "evaluated"
}

func TestCtxLogSourceAndDebug(t *testing.T) {
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		Level:     slog.LevelDebug,
		AddSource: true,
	}))
	app := New(Config{Logger: logger})
	app.Get("/log", func(c *Ctx, _ struct{}) error {
		c.Log(slog.LevelDebug, "raw", "k", "v")
		c.LogDebug("dbg", "k", 1)
		c.LogInfo("inf", "k", 2)
		c.LogWarn("wrn", "k", 3)
		c.LogError("err", "k", 4)
		c.LogDebugf("dbgf %d", 1)
		c.LogInfof("inff %d", 2)
		c.LogWarnf("wrnf %d", 3)
		c.LogErrorf("errf %d", 4)
		return nil
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/log", nil))

	out := buf.String()
	for _, want := range []string{
		"level=DEBUG", "msg=raw", "msg=dbg", `msg="dbgf 1"`,
		"msg=inf", `msg="inff 2"`, "msg=wrn", `msg="wrnf 3"`, "msg=err", `msg="errf 4"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log output missing %q:\n%s", want, out)
		}
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if strings.Contains(line, "msg=access") {
			continue
		}
		if !strings.Contains(line, "logger_test.go:") {
			t.Errorf("source should point to logger_test.go, got: %s", line)
		}
	}
}

func TestCtxLogfSkipsSprintfWhenDisabled(t *testing.T) {
	var buf syncBuffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		Level: slog.LevelError,
	}))
	app := New(Config{Logger: logger})

	var s countStringer
	app.Get("/skip", func(c *Ctx, _ struct{}) error {
		c.LogDebugf("debug %s", &s)
		c.LogInfof("info %s", &s)
		c.LogWarnf("warn %s", &s)
		return nil
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/skip", nil))

	if s.calls != 0 {
		t.Fatalf("disabled Log*f evaluated fmt.Sprintf %d times, want 0", s.calls)
	}
}
