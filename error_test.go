package mie

import (
	"context"
	"encoding/json/v2"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type customWrapErr struct {
	code string
}

func (e *customWrapErr) Error() string { return "custom:" + e.code }

type sliceErr []string

func (e sliceErr) Error() string { return strings.Join(e, ",") }

type nilUnwrapErr struct{}

func (nilUnwrapErr) Error() string { return "nil-unwrap" }
func (nilUnwrapErr) Unwrap() error { return nil }

func TestErrorUnwrapAndAsType(t *testing.T) {
	inner := &customWrapErr{code: "E42"}
	wrapped := Status503ServiceUnavailable("服务繁忙").Wrap(inner)

	got, ok := errors.AsType[*customWrapErr](wrapped)
	if !ok || got != inner {
		t.Fatalf("errors.AsType direct Wrap: got=(%v, %v), want=(%v, true)", got, ok, inner)
	}

	outer := fmt.Errorf("rpc call: %w", wrapped)
	got, ok = errors.AsType[*customWrapErr](outer)
	if !ok || got != inner {
		t.Fatalf("errors.AsType fmt.Errorf outer: got=(%v, %v), want=(%v, true)", got, ok, inner)
	}
}

func TestErrorIs(t *testing.T) {
	rootA := errors.New("db connection refused")
	rootB := errors.New("redis timeout")
	sentinel := Status503ServiceUnavailable("服务繁忙")
	wrappedA := sentinel.Wrap(rootA)

	cases := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{
			name:   "match sentinel without cause",
			err:    wrappedA,
			target: Status503ServiceUnavailable("服务繁忙"),
			want:   true,
		},
		{
			name:   "unwrap to inner root cause",
			err:    wrappedA,
			target: rootA,
			want:   true,
		},
		{
			name:   "same text same root cause",
			err:    wrappedA,
			target: Status503ServiceUnavailable("服务繁忙").Wrap(rootA),
			want:   true,
		},
		{
			name:   "same text wrapped root cause matches via errors.Is",
			err:    Status503ServiceUnavailable("服务繁忙").Wrap(fmt.Errorf("rpc: %w", rootA)),
			target: Status503ServiceUnavailable("服务繁忙").Wrap(rootA),
			want:   true,
		},
		{
			name:   "same text different root cause",
			err:    wrappedA,
			target: Status503ServiceUnavailable("服务繁忙").Wrap(rootB),
			want:   false,
		},
		{
			name:   "no cause against wrapped target",
			err:    sentinel,
			target: wrappedA,
			want:   false,
		},
		{
			name:   "different status same text",
			err:    wrappedA,
			target: Status500InternalServerError("服务繁忙"),
			want:   false,
		},
		{
			name:   "same status different text",
			err:    wrappedA,
			target: Status503ServiceUnavailable("其他文案"),
			want:   false,
		},
		{
			name:   "nil receiver against non-nil target",
			err:    (*Error)(nil),
			target: sentinel,
			want:   false,
		},
		{
			name:   "non-nil receiver against nil target",
			err:    wrappedA,
			target: (*Error)(nil),
			want:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := errors.Is(tc.err, tc.target); got != tc.want {
				t.Fatalf("errors.Is(%v, %v) = %v, want %v", tc.err, tc.target, got, tc.want)
			}
		})
	}
}

func TestErrorWrapEdgeCasesAndConcurrency(t *testing.T) {
	var nilE *Error
	if nilE.Unwrap() != nil {
		t.Fatal("nil *Error.Unwrap must return nil")
	}
	if nilE.Is(Status500InternalServerError("x")) {
		t.Fatal("nil *Error.Is must return false")
	}
	if nilE.Wrap(io.EOF) != nil {
		t.Fatal("nil *Error.Wrap must return nil")
	}

	base := Status503ServiceUnavailable("服务繁忙")
	if got := base.Wrap(nil); got != base {
		t.Fatal("Wrap(nil) should return receiver")
	}
	var typedNil *customWrapErr
	if got := base.Wrap(typedNil); got != base {
		t.Fatal("Wrap(typedNil) should return receiver")
	}
	if got := base.Wrap(base); got != base {
		t.Fatal("Wrap(self) should return receiver")
	}

	// 不可比较 error（切片类型）不应在 err == e 或 unwrapCause 时 panic。
	uncomp := sliceErr{"a", "b"}
	wrappedUncomp := base.Wrap(uncomp)
	if wrappedUncomp.Unwrap() == nil || wrappedUncomp.Unwrap().Error() != "a,b" {
		t.Fatalf("Wrap(sliceErr) failed: %v", wrappedUncomp.Unwrap())
	}

	// 重复 Wrap 替换旧根因且不修改原实例。
	first := base.Wrap(io.EOF)
	second := first.Wrap(io.ErrUnexpectedEOF)
	if base.Unwrap() != nil {
		t.Fatal("base sentinel was mutated")
	}
	if !errors.Is(first, io.EOF) || errors.Is(first, io.ErrUnexpectedEOF) {
		t.Fatal("first wrapped error was mutated")
	}
	if !errors.Is(second, io.ErrUnexpectedEOF) || errors.Is(second, io.EOF) {
		t.Fatal("second Wrap did not replace old cause")
	}

	// 32 goroutines 并发 Wrap 同一包级哨兵，通过 -race。
	const workers = 32
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(id int) {
			defer wg.Done()
			cause := fmt.Errorf("worker-%d", id)
			e := base.Wrap(cause)
			if e.Status != http.StatusServiceUnavailable || e.Text != "服务繁忙" {
				t.Errorf("unexpected error fields: %+v", e)
			}
			if !errors.Is(e, cause) || !errors.Is(e, base) {
				t.Errorf("errors.Is mismatch for worker %d", id)
			}
		}(i)
	}
	wg.Wait()
	if base.Unwrap() != nil {
		t.Fatal("concurrent Wrap mutated shared sentinel")
	}
}

func TestErrorDoesNotLeakCauseInResponseOrCodecs(t *testing.T) {
	const secret = "pq: password authentication failed for user secret_db"
	wrapped := Status503ServiceUnavailable("服务繁忙").Wrap(errors.New(secret))

	// 1. writeError 响应体不包含 e.err
	logger, _ := testLogger()
	app := New(Config{Logger: logger})
	app.Get("/err", func(*Ctx, struct{}) error {
		return wrapped
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/err", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if body := rec.Body.String(); body != "服务繁忙" || strings.Contains(body, secret) {
		t.Fatalf("response body leaked or mismatched: %q", body)
	}

	// 1b. 外层 fmt.Errorf 包装 *Error 时外层前缀照写，但内部 e.err 仍不泄露
	app.Get("/err-fmt", func(*Ctx, struct{}) error {
		return fmt.Errorf("gateway: %w", wrapped)
	})
	recFmt := httptest.NewRecorder()
	app.ServeHTTP(recFmt, httptest.NewRequest(http.MethodGet, "/err-fmt", nil))
	if recFmt.Code != http.StatusServiceUnavailable {
		t.Fatalf("fmt status = %d, want 503", recFmt.Code)
	}
	if body := recFmt.Body.String(); body != "gateway: 服务繁忙" || strings.Contains(body, secret) {
		t.Fatalf("fmt response body leaked or mismatched: %q", body)
	}

	// 2. 内置 JSON 编码不包含 e.err
	jb, err := json.Marshal(wrapped)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	if strings.Contains(string(jb), secret) {
		t.Fatalf("json output leaked cause: %s", jb)
	}

	// 3. 标准库 XML 编码不包含 e.err
	xb, err := xml.Marshal(wrapped)
	if err != nil {
		t.Fatalf("xml.Marshal failed: %v", err)
	}
	if strings.Contains(string(xb), secret) {
		t.Fatalf("xml output leaked cause: %s", xb)
	}
}

func TestAccessLogCauseUnwrapping(t *testing.T) {
	rootErr := errors.New("dial tcp 10.0.0.1:5432: connection refused")
	siblingErr := errors.New("redis: i/o timeout")

	cases := []struct {
		name    string
		err     error
		want    []string
		notWant []string
	}{
		{
			name:    "plain error without mie.Error",
			err:     rootErr,
			want:    []string{"msg=access", "status=500", `error="dial tcp 10.0.0.1:5432: connection refused"`},
			notWant: []string{"cause="},
		},
		{
			name:    "wrapper returning nil from Unwrap",
			err:     nilUnwrapErr{},
			want:    []string{"msg=access", "status=500", "error=nil-unwrap"},
			notWant: []string{"cause="},
		},
		{
			name:    "mie.Error without cause",
			err:     Status401Unauthorized("请先登录"),
			want:    []string{"msg=access", "status=401", `error=请先登录`},
			notWant: []string{"cause="},
		},
		{
			name: "single Wrap",
			err:  Status503ServiceUnavailable("服务繁忙").Wrap(rootErr),
			want: []string{"msg=access", "status=503", `error=服务繁忙`, `cause="dial tcp 10.0.0.1:5432: connection refused"`},
		},
		{
			name: "outer fmt.Errorf wrapping mie.Error",
			err:  fmt.Errorf("gateway: %w", Status503ServiceUnavailable("服务繁忙").Wrap(rootErr)),
			want: []string{"msg=access", "status=503", `error="gateway: 服务繁忙"`, `cause="dial tcp 10.0.0.1:5432: connection refused"`},
		},
		{
			name: "plain fmt.Errorf inside Wrap preserves prefix",
			err:  Status500InternalServerError("系统异常").Wrap(fmt.Errorf("rpc: %w", rootErr)),
			want: []string{"msg=access", "status=500", `error=系统异常`, `cause="rpc: dial tcp 10.0.0.1:5432: connection refused"`},
		},
		{
			name: "direct nested mie.Error",
			err:  Status500InternalServerError("系统异常").Wrap(Status503ServiceUnavailable("服务繁忙").Wrap(rootErr)),
			want: []string{"msg=access", "status=500", `error=系统异常`, `cause="dial tcp 10.0.0.1:5432: connection refused"`},
		},
		{
			name: "nested mie.Error separated by fmt.Errorf",
			err:  Status500InternalServerError("系统异常").Wrap(fmt.Errorf("rpc: %w", Status503ServiceUnavailable("服务繁忙").Wrap(rootErr))),
			want: []string{"msg=access", "status=500", `error=系统异常`, `cause="dial tcp 10.0.0.1:5432: connection refused"`},
		},
		{
			name:    "errors.Join mixing wrapped mie.Error and sibling error",
			err:     Status500InternalServerError("系统异常").Wrap(errors.Join(Status503ServiceUnavailable("下游忙").Wrap(rootErr), siblingErr)),
			want:    []string{"msg=access", "status=500", `error=系统异常`, `cause="dial tcp 10.0.0.1:5432: connection refused\nredis: i/o timeout"`},
			notWant: []string{"下游忙"},
		},
		{
			name:    "uncomparable sliceErr inside errors.Join",
			err:     Status500InternalServerError("系统异常").Wrap(errors.Join(Status503ServiceUnavailable("下游忙").Wrap(sliceErr{"x", "y"}), siblingErr)),
			want:    []string{"msg=access", "status=500", `error=系统异常`, `cause="x,y\nredis: i/o timeout"`},
			notWant: []string{"下游忙"},
		},
		{
			name: "errors.Join without inner mie.Error inside Wrap",
			err:  Status500InternalServerError("系统异常").Wrap(errors.Join(rootErr, siblingErr)),
			want: []string{"msg=access", "status=500", `error=系统异常`, `cause="dial tcp 10.0.0.1:5432: connection refused\nredis: i/o timeout"`},
		},
		{
			name:    "top-level plain errors.Join without mie.Error",
			err:     errors.Join(rootErr, siblingErr),
			want:    []string{"msg=access", "status=500", `error="dial tcp 10.0.0.1:5432: connection refused\nredis: i/o timeout"`},
			notWant: []string{"cause="},
		},
		{
			name: "top-level errors.Join containing wrapped mie.Error",
			err:  errors.Join(Status503ServiceUnavailable("下游忙").Wrap(rootErr), siblingErr),
			want: []string{"msg=access", "status=503", `error="下游忙\nredis: i/o timeout"`, `cause="dial tcp 10.0.0.1:5432: connection refused\nredis: i/o timeout"`},
		},
		{
			name:    "errors.Join with multiple wrapped mie.Errors",
			err:     Status500InternalServerError("系统异常").Wrap(errors.Join(Status503ServiceUnavailable("下游1").Wrap(rootErr), Status502BadGateway("下游2").Wrap(siblingErr))),
			want:    []string{"msg=access", "status=500", `error=系统异常`, `cause="dial tcp 10.0.0.1:5432: connection refused\nredis: i/o timeout"`},
			notWant: []string{"下游1", "下游2"},
		},
		{
			name:    "errors.Join with plain sibling before wrapped mie.Error",
			err:     Status500InternalServerError("系统异常").Wrap(errors.Join(siblingErr, Status503ServiceUnavailable("下游忙").Wrap(rootErr))),
			want:    []string{"msg=access", "status=500", `error=系统异常`, `cause="redis: i/o timeout\ndial tcp 10.0.0.1:5432: connection refused"`},
			notWant: []string{"下游忙"},
		},
		{
			name: "inner mie.Error without cause keeps inner text",
			err:  Status500InternalServerError("系统异常").Wrap(Status503ServiceUnavailable("下游无详情")),
			want: []string{"msg=access", "status=500", `error=系统异常`, `cause=下游无详情`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logger, buf := testLogger()
			app := New(Config{Logger: logger})
			app.Get("/test", func(*Ctx, struct{}) error {
				return tc.err
			})

			rec := httptest.NewRecorder()
			app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/test", nil))

			got := buf.String()
			if lines := strings.Count(got, "msg=access"); lines != 1 {
				t.Fatalf("expected 1 access log line, got %d:\n%s", lines, got)
			}
			for _, sub := range tc.want {
				if !strings.Contains(got, sub) {
					t.Errorf("access log missing %q:\n%s", sub, got)
				}
			}
			for _, sub := range tc.notWant {
				if strings.Contains(got, sub) {
					t.Errorf("access log should not contain %q:\n%s", sub, got)
				}
			}
		})
	}
}

func TestWrapContextCanceled499Behavior(t *testing.T) {
	t.Run("client canceled with wrapped context.Canceled records 499", func(t *testing.T) {
		logger, buf := testLogger()
		app := New(Config{Logger: logger})
		app.Get("/cancel", func(*Ctx, struct{}) error {
			return Status503ServiceUnavailable("服务繁忙").Wrap(context.Canceled)
		})

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/cancel", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)

		got := buf.String()
		if !strings.Contains(got, "status=499") {
			t.Fatalf("expected status=499 when client canceled, got:\n%s", got)
		}
		if !strings.Contains(got, `cause="context canceled"`) {
			t.Fatalf("expected cause in 499 access log, got:\n%s", got)
		}
	})

	t.Run("server internal cancel without client disconnect does not record 499", func(t *testing.T) {
		logger, buf := testLogger()
		app := New(Config{Logger: logger})
		app.Get("/internal-cancel", func(*Ctx, struct{}) error {
			return Status503ServiceUnavailable("服务繁忙").Wrap(context.Canceled)
		})

		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/internal-cancel", nil))

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		got := buf.String()
		if strings.Contains(got, "status=499") || !strings.Contains(got, "status=503") {
			t.Fatalf("expected status=503 (not 499) for internal cancel, got:\n%s", got)
		}
	})
}

func TestErrorHandlerPenetration(t *testing.T) {
	rootErr := errors.New("db: deadlock detected")
	sentinel := Status503ServiceUnavailable("服务繁忙")

	var gotStatus int
	var gotText string
	var matchedRoot bool
	var matchedSentinel bool

	logger, _ := testLogger()
	app := New(Config{
		Logger: logger,
		ErrorHandler: func(_ *Ctx, err error) error {
			if e, ok := errors.AsType[*Error](err); ok {
				gotStatus, gotText = e.Status, e.Text
			}
			matchedRoot = errors.Is(err, rootErr)
			matchedSentinel = errors.Is(err, sentinel)
			return err
		},
	})
	app.Get("/penetration", func(*Ctx, struct{}) error {
		return sentinel.Wrap(rootErr)
	})

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/penetration", nil))

	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "服务繁忙" {
		t.Fatalf("response = (%d, %q), want (503, 服务繁忙)", rec.Code, rec.Body.String())
	}
	if gotStatus != http.StatusServiceUnavailable || gotText != "服务繁忙" {
		t.Fatalf("ErrorHandler AsType = (%d, %q), want (503, 服务繁忙)", gotStatus, gotText)
	}
	if !matchedRoot || !matchedSentinel {
		t.Fatalf("ErrorHandler Is: root=%v sentinel=%v, want both true", matchedRoot, matchedSentinel)
	}
}
