package mie

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestNoMatchHandler(t *testing.T) {
	cases := []struct {
		name        string
		hook        func(c *Ctx) error
		method      string
		path        string
		wantSeen    int
		wantCode    int
		wantBody    string
		wantAllow   string
		forbidAllow bool
		checkCT     bool
		checkMatch  bool
	}{
		{
			name: "custom response on 405 and matched route bypasses hook",
			hook: func(c *Ctx) error {
				c.W.WriteHeader(http.StatusNotFound)
				_, _ = c.W.WriteString("hooked")
				return nil
			},
			method:     http.MethodPost,
			path:       "/health",
			wantSeen:   http.StatusMethodNotAllowed,
			wantCode:   http.StatusNotFound,
			wantBody:   "hooked",
			checkMatch: true,
		},
		{
			name: "custom response on 404",
			hook: func(c *Ctx) error {
				c.W.WriteHeader(http.StatusNotFound)
				_, _ = c.W.WriteString("hooked")
				return nil
			},
			method:   http.MethodGet,
			path:     "/nope",
			wantSeen: http.StatusNotFound,
			wantCode: http.StatusNotFound,
			wantBody: "hooked",
		},
		{
			name: "write body without status keeps 405 and headers",
			hook: func(c *Ctx) error {
				_, _ = c.W.WriteString("hooked")
				return nil
			},
			method:    http.MethodPost,
			path:      "/health",
			wantSeen:  http.StatusMethodNotAllowed,
			wantCode:  http.StatusMethodNotAllowed,
			wantBody:  "hooked",
			wantAllow: "GET, HEAD",
			checkCT:   true,
		},
		{
			name: "write body without status keeps 404",
			hook: func(c *Ctx) error {
				_, _ = c.W.WriteString("hooked")
				return nil
			},
			method:   http.MethodGet,
			path:     "/nope",
			wantSeen: http.StatusNotFound,
			wantCode: http.StatusNotFound,
			wantBody: "hooked",
		},
		{
			name: "rewrite 405 status to 200",
			hook: func(c *Ctx) error {
				c.W.WriteHeader(http.StatusOK)
				_, _ = c.W.WriteString("ok")
				return nil
			},
			method:   http.MethodPost,
			path:     "/health",
			wantSeen: http.StatusMethodNotAllowed,
			wantCode: http.StatusOK,
			wantBody: "ok",
		},
		{
			name:      "writes nothing 405 keeps Allow and headers",
			hook:      func(*Ctx) error { return nil },
			method:    http.MethodPost,
			path:      "/health",
			wantSeen:  http.StatusMethodNotAllowed,
			wantCode:  http.StatusMethodNotAllowed,
			wantAllow: "GET, HEAD",
			checkCT:   true,
		},
		{
			name:        "writes nothing 404 has empty body and no Allow",
			hook:        func(*Ctx) error { return nil },
			method:      http.MethodGet,
			path:        "/nope",
			wantSeen:    http.StatusNotFound,
			wantCode:    http.StatusNotFound,
			forbidAllow: true,
		},
		{
			name: "status only commits preset status",
			hook: func(c *Ctx) error {
				c.Status(http.StatusNoContent)
				return nil
			},
			method:   http.MethodPost,
			path:     "/health",
			wantSeen: http.StatusMethodNotAllowed,
			wantCode: http.StatusNoContent,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, served, seenStatus := 0, 0, 0
			r := New(Config{NoMatchHandler: func(c *Ctx) error {
				calls++
				seenStatus = c.StatusCode()
				return tc.hook(c)
			}})
			r.Get("/health", func(*Ctx, struct{}) error { served++; return nil })

			rec := doReq(r, tc.method, tc.path, nil)
			if rec.Code != tc.wantCode || rec.Body.String() != tc.wantBody {
				t.Fatalf("%s %s = (%d, %q), want (%d, %q)", tc.method, tc.path, rec.Code, rec.Body.String(), tc.wantCode, tc.wantBody)
			}
			if calls != 1 || seenStatus != tc.wantSeen {
				t.Fatalf("calls=%d seenStatus=%d, want 1 %d", calls, seenStatus, tc.wantSeen)
			}
			if got := rec.Result().Header.Get("Allow"); tc.wantAllow != "" && got != tc.wantAllow {
				t.Fatalf("Allow = %q, want %q", got, tc.wantAllow)
			} else if tc.forbidAllow && got != "" {
				t.Fatalf("Allow = %q, want empty", got)
			}
			if tc.checkCT {
				if got := rec.Result().Header.Get(HeaderContentType); got != MIMEText {
					t.Fatalf("Content-Type = %q, want %q", got, MIMEText)
				}
				if got := rec.Result().Header.Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
					t.Fatalf("X-Content-Type-Options = %q, want %q", got, MIMEContentTypeNosniff)
				}
			}
			if tc.checkMatch {
				rec2 := doGet(r, "/health")
				if rec2.Code != http.StatusOK || calls != 1 || served != 1 {
					t.Fatalf("matched GET /health: code=%d calls=%d served=%d, want 200/1/1", rec2.Code, calls, served)
				}
			}
		})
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
		doReq(r, tc.method, tc.path, nil)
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

func TestNoMatchHandlerPanicWrites500AndLogsOnce(t *testing.T) {
	lg, buf := testLogger()
	r := New(Config{
		NoMatchHandler: func(*Ctx) error { panic("hook boom") },
		Logger:         lg,
	})
	r.Get("/health", func(*Ctx, struct{}) error { return nil })

	rec := doReq(r, http.MethodPost, "/health", nil)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); body != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("body = %q, want %q", body, http.StatusText(http.StatusInternalServerError))
	}
	if n := strings.Count(buf.String(), "msg=access"); n != 1 {
		t.Fatalf("access 日志条数 = %d, want 1\n%s", n, buf.String())
	}
}

// 锁定：RecoverHandler 写出的响应真的到达客户端，连接不被 ErrAbortHandler 中止。
func TestRecoverHandlerWritesAfterNoMatchOnWire(t *testing.T) {
	r := New(Config{
		NoMatchHandler: func(*Ctx) error { return NewError(http.StatusEarlyHints, "hint") },
		RecoverHandler: func(c *Ctx, _ *Panic) error {
			c.Type(MIMEJSON)
			return c.Send(map[string]string{"error": "recovered"})
		},
	})

	resp, body := doServerReq(t, r, http.MethodGet, "/missing")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "recovered") {
		t.Fatalf("status=%d body=%q, want 404 + RecoverHandler JSON", resp.StatusCode, body)
	}
}

func TestNoMatchHandlerErrorIsNotInterceptedTwice(t *testing.T) {
	calls := 0
	r := New(Config{NoMatchHandler: func(*Ctx) error {
		calls++
		return NewError(http.StatusNotFound, "gone")
	}})

	rec := doGet(r, "/nope")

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

func TestNoMatchHandlerIgnoresMatched404And405(t *testing.T) {
	calls := 0
	r := New(Config{NoMatchHandler: func(*Ctx) error {
		calls++
		return nil
	}})
	r.Get("/missing", func(*Ctx, struct{}) error {
		return NewError(http.StatusNotFound, "account gone")
	})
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
		{"/missing", http.StatusNotFound, "account gone"},
		{"/manual", http.StatusNotFound, "manual 404"},
		{"/teapot", http.StatusMethodNotAllowed, "nope\n"},
	} {
		rec := doGet(r, tc.path)
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Fatalf("%s status=%d body=%q, want %d %q", tc.path, rec.Code, rec.Body.String(), tc.status, tc.body)
		}
	}

	if calls != 0 {
		t.Fatalf("hook calls = %d, want 0（业务 404/405 不应被接管）", calls)
	}
}

func TestNoMatchRootMiddlewareOrderAndGroupIsolation(t *testing.T) {
	var trace []string
	var postStatus int
	var postAllow, gotPattern string
	groupHits := 0

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		gotPattern = c.Pattern()
		trace = append(trace, "m1-pre")
		err := c.Next()
		trace = append(trace, "m1-post")
		postStatus = c.StatusCode()
		postAllow = c.W.Header().Get(HeaderAllow)
		return err
	})
	r.Use(func(c *Ctx, _ struct{}) error {
		trace = append(trace, "m2-pre")
		err := c.Next()
		trace = append(trace, "m2-post")
		return err
	})

	api := r.Group("/api")
	api.Use(func(c *Ctx, _ struct{}) error {
		groupHits++
		return c.Next()
	})
	api.Get("/items", func(*Ctx, struct{}) string { return "ok" })

	wantTrace := []string{"m1-pre", "m2-pre", "m2-post", "m1-post"}

	for _, tc := range []struct {
		method    string
		path      string
		wantCode  int
		wantBody  string
		wantAllow string
	}{
		{http.MethodGet, "/nope", http.StatusNotFound, "404 page not found\n", ""},
		{http.MethodPost, "/api/items", http.StatusMethodNotAllowed, "Method Not Allowed\n", "GET, HEAD"},
		{http.MethodOptions, "/api/items", http.StatusMethodNotAllowed, "Method Not Allowed\n", "GET, HEAD"},
		// 405 之后再打 404，锁定池化 Ctx 复用不残留 Allow。
		{http.MethodGet, "/still-nope", http.StatusNotFound, "404 page not found\n", ""},
	} {
		trace = trace[:0]
		postStatus = 0
		postAllow = ""
		gotPattern = "dirty"

		rec := doReq(r, tc.method, tc.path, nil)

		if !slices.Equal(trace, wantTrace) {
			t.Fatalf("%s %s trace = %v, want %v", tc.method, tc.path, trace, wantTrace)
		}
		if rec.Code != tc.wantCode {
			t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, rec.Code, tc.wantCode)
		}
		if rec.Body.String() != tc.wantBody {
			t.Fatalf("%s %s body = %q, want %q", tc.method, tc.path, rec.Body.String(), tc.wantBody)
		}
		if got := rec.Header().Get(HeaderAllow); got != tc.wantAllow {
			t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.path, got, tc.wantAllow)
		}
		if got := rec.Header().Get(HeaderContentType); got != MIMEText {
			t.Fatalf("%s %s Content-Type = %q, want %q", tc.method, tc.path, got, MIMEText)
		}
		if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
			t.Fatalf("%s %s X-Content-Type-Options = %q, want %q", tc.method, tc.path, got, MIMEContentTypeNosniff)
		}
		if postStatus != tc.wantCode {
			t.Fatalf("%s %s post-Next StatusCode = %d, want %d", tc.method, tc.path, postStatus, tc.wantCode)
		}
		if postAllow != tc.wantAllow {
			t.Fatalf("%s %s post-Next Allow = %q, want %q", tc.method, tc.path, postAllow, tc.wantAllow)
		}
		if gotPattern != "" {
			t.Fatalf("%s %s Pattern() = %q, want empty", tc.method, tc.path, gotPattern)
		}
	}

	if groupHits != 0 {
		t.Fatalf("group middleware hits = %d, want 0", groupHits)
	}
}

func TestNoMatchMiddlewareCleanEntryAndEarlyIntercept(t *testing.T) {
	t.Run("preflight204", func(t *testing.T) {
		var entryStatus int
		var entryAllow, entryCT, entryNosniff string

		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			wh := c.W.Header()
			entryStatus = c.StatusCode()
			entryAllow = wh.Get(HeaderAllow)
			entryCT = wh.Get(HeaderContentType)
			entryNosniff = wh.Get(HeaderXContentTypeOptions)

			if c.R.Method == http.MethodOptions {
				wh.Set("Access-Control-Allow-Origin", "https://app.example")
				c.W.WriteHeader(http.StatusNoContent)
				return nil
			}
			return c.Next()
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := doReq(r, http.MethodOptions, "/health", nil)

		if entryStatus != http.StatusOK || entryAllow != "" || entryCT != "" || entryNosniff != "" {
			t.Fatalf("entry state dirty: status=%d allow=%q ct=%q nosniff=%q",
				entryStatus, entryAllow, entryCT, entryNosniff)
		}
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 204 empty", rec.Code, rec.Body.String())
		}
		assertHeadersCleared(t, "preflight204", rec.Header(), HeaderAllow, HeaderContentType, HeaderXContentTypeOptions)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
			t.Fatalf("ACAO = %q, want https://app.example", got)
		}
	})

	t.Run("statusOnlyShortCircuit", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error { c.Status(http.StatusNoContent); return nil })
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := doReq(r, http.MethodOptions, "/health", nil)
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 204 empty", rec.Code, rec.Body.String())
		}
		assertHeadersCleared(t, "statusOnly", rec.Header(), HeaderAllow, HeaderContentType, HeaderXContentTypeOptions)
	})

	t.Run("implicit200Send", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			return c.Send(map[string]string{"ok": "yes"})
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := doReq(r, http.MethodPost, "/health", nil)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.HasPrefix(rec.Header().Get(HeaderContentType), MIMEJSON) {
			t.Fatalf("Content-Type = %q, want application/json", rec.Header().Get(HeaderContentType))
		}
		assertHeadersCleared(t, "implicit200Send", rec.Header(), HeaderAllow, HeaderXContentTypeOptions)
	})

	t.Run("earlyError403", func(t *testing.T) {
		errHandlerCalls := 0
		r := New(Config{ErrorHandler: func(c *Ctx, err error) error {
			errHandlerCalls++
			return err
		}})
		r.Use(func(c *Ctx, _ struct{}) error {
			return Status403Forbidden()
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := doReq(r, http.MethodPost, "/health", nil)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", rec.Code)
		}
		if errHandlerCalls != 1 {
			t.Fatalf("ErrorHandler calls = %d, want 1", errHandlerCalls)
		}
		if got := rec.Header().Get(HeaderAllow); got != "" {
			t.Fatalf("leaked Allow = %q on 403", got)
		}
	})
}

func TestNoMatchMiddlewareWithNoMatchHandlerAndErrors(t *testing.T) {
	t.Run("passthroughAndHookHeaders", func(t *testing.T) {
		var hookStatus int
		var hookAllow, hookCT, hookNosniff string
		var postStatus int

		r := New(Config{NoMatchHandler: func(c *Ctx) error {
			wh := c.W.Header()
			hookStatus = c.StatusCode()
			hookAllow = wh.Get(HeaderAllow)
			hookCT = wh.Get(HeaderContentType)
			hookNosniff = wh.Get(HeaderXContentTypeOptions)
			_, _ = c.W.WriteString("custom-nomatch")
			return nil
		}})
		r.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header().Set("X-Global", "1")
			err := c.Next()
			postStatus = c.StatusCode()
			return err
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := doReq(r, http.MethodPost, "/health", nil)

		if hookStatus != http.StatusMethodNotAllowed || hookAllow != "GET, HEAD" || hookCT != MIMEText || hookNosniff != MIMEContentTypeNosniff {
			t.Fatalf("hook saw status=%d allow=%q ct=%q nosniff=%q", hookStatus, hookAllow, hookCT, hookNosniff)
		}
		if postStatus != http.StatusMethodNotAllowed {
			t.Fatalf("postStatus = %d, want 405", postStatus)
		}
		if rec.Code != http.StatusMethodNotAllowed || rec.Body.String() != "custom-nomatch" {
			t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Global") != "1" {
			t.Fatalf("X-Global missing")
		}
	})

	for _, tc := range []struct {
		name     string
		hookErr  error
		ignore   bool
		wantCode int
		wantBody string
	}{
		{"hookNestedUncomparableErrorSkipsErrorHandler", noMatchBoxErr{err: noMatchSliceErr{"x"}}, false, http.StatusInternalServerError, ""},
		{"hookErrorSkipsErrorHandler", NewError(http.StatusNotFound, "from-hook"), false, http.StatusNotFound, "from-hook"},
		{"middlewareIgnoringNextDoesNotSwallowHookError", NewError(http.StatusNotFound, "from-hook"), true, http.StatusNotFound, "from-hook"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errHandlerCalls := 0
			r := New(Config{
				ErrorHandler:   func(_ *Ctx, err error) error { errHandlerCalls++; return err },
				NoMatchHandler: func(*Ctx) error { return tc.hookErr },
			})
			r.Use(func(c *Ctx, _ struct{}) error {
				err := c.Next()
				if tc.ignore {
					return nil
				}
				return err
			})

			rec := doGet(r, "/nope")
			if errHandlerCalls != 0 {
				t.Fatalf("ErrorHandler calls = %d, want 0", errHandlerCalls)
			}
			if rec.Code != tc.wantCode || (tc.wantBody != "" && rec.Body.String() != tc.wantBody) {
				t.Fatalf("status=%d body=%q, want %d %q", rec.Code, rec.Body.String(), tc.wantCode, tc.wantBody)
			}
		})
	}

	t.Run("middlewareErrorAfterNextCallsErrorHandler", func(t *testing.T) {
		errHandlerCalls := 0
		r := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				errHandlerCalls++
				return NewError(http.StatusTeapot, "wrapped:"+err.Error())
			},
			NoMatchHandler: func(c *Ctx) error {
				return nil
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error {
			if err := c.Next(); err != nil {
				return err
			}
			return errors.New("post-err")
		})

		rec := doGet(r, "/nope")

		if errHandlerCalls != 1 {
			t.Fatalf("ErrorHandler calls = %d, want 1", errHandlerCalls)
		}
		if rec.Code != http.StatusTeapot || rec.Body.String() != "wrapped:post-err" {
			t.Fatalf("status=%d body=%q, want 418 wrapped:post-err", rec.Code, rec.Body.String())
		}
	})

	t.Run("middlewareDoesNotSeeHookErrorAndPostErrorOverrides", func(t *testing.T) {
		hookErr := NewError(http.StatusNotFound, "from-hook")
		postErr := NewError(http.StatusServiceUnavailable, "mw-post")
		errHandlerCalls, nextSawErr, errHandlerSawPost := 0, false, false
		r := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				errHandlerCalls++
				errHandlerSawPost = errors.Is(err, postErr) && !errors.Is(err, hookErr)
				return err
			},
			NoMatchHandler: func(c *Ctx) error {
				return hookErr
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error {
			if err := c.Next(); err != nil {
				nextSawErr = true
			}
			return postErr
		})

		rec := doGet(r, "/nope")

		if nextSawErr {
			t.Fatal("root middleware c.Next() saw NoMatchHandler error, want nil")
		}
		if errHandlerCalls != 1 || !errHandlerSawPost {
			t.Fatalf("errHandlerCalls=%d errHandlerSawPost=%v, want 1 true", errHandlerCalls, errHandlerSawPost)
		}
		if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != "mw-post" {
			t.Fatalf("status=%d body=%q, want 503 mw-post", rec.Code, rec.Body.String())
		}
	})

	t.Run("clientCanceledSkipsErrorHandlerAndLogs499", func(t *testing.T) {
		l, buf := testLogger()
		errHandlerCalls := 0
		r := New(Config{
			Logger: l,
			ErrorHandler: func(c *Ctx, err error) error {
				errHandlerCalls++
				return err
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error { return context.Canceled })

		rec := doCanceledGet(r, "/nope")

		if errHandlerCalls != 0 {
			t.Fatalf("ErrorHandler calls = %d, want 0", errHandlerCalls)
		}
		if rec.Code != Status499ClientClosedRequest || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 499 empty", rec.Code, rec.Body.String())
		}
		if out := buf.String(); !strings.Contains(out, "status=499") {
			t.Fatalf("access log = %q, want status=499", out)
		}
	})
}

func TestNoMatchMiddlewareCommitsBeforeNext(t *testing.T) {
	reqs := [][2]string{{http.MethodGet, "/nope"}, {http.MethodPost, "/health"}}
	for _, tc := range []struct {
		name     string
		hijack   bool
		withHook bool
	}{
		{"written/noHook", false, false},
		{"written/withHook", false, true},
		{"hijacked/noHook", true, false},
		{"hijacked/withHook", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hookCalls := 0
			var cfg []Config
			if tc.withHook {
				cfg = append(cfg, Config{NoMatchHandler: func(*Ctx) error { hookCalls++; return nil }})
			}
			r := New(cfg...)
			r.Use(func(c *Ctx, _ struct{}) error {
				if tc.hijack {
					if _, _, err := c.W.Hijack(); err != nil {
						return err
					}
				} else {
					c.W.WriteHeader(http.StatusOK)
					_, _ = c.W.WriteString("committed")
				}
				return c.Next()
			})
			r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

			for _, mp := range reqs {
				cw := &capabilityWriter{ResponseRecorder: httptest.NewRecorder()}
				r.ServeHTTP(cw, httptest.NewRequest(mp[0], mp[1], nil))
				if tc.hijack {
					if !cw.hijacked || cw.Body.Len() != 0 || cw.Header().Get(HeaderAllow) != "" {
						t.Fatalf("%s %s hijack mismatch: hijacked=%v body=%q allow=%q", mp[0], mp[1], cw.hijacked, cw.Body.String(), cw.Header().Get(HeaderAllow))
					}
				} else if cw.Code != http.StatusOK || cw.Body.String() != "committed" || cw.Header().Get(HeaderAllow) != "" {
					t.Fatalf("%s %s status=%d body=%q allow=%q, want 200 committed empty", mp[0], mp[1], cw.Code, cw.Body.String(), cw.Header().Get(HeaderAllow))
				}
			}
			if hookCalls != 0 {
				t.Fatalf("hookCalls = %d, want 0", hookCalls)
			}
		})
	}
}

func TestNoMatchMiddlewarePanicBeforeNext(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		panic("boom")
	})
	r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

	rec := doReq(r, http.MethodPost, "/health", nil)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get(HeaderAllow); got != "" {
		t.Fatalf("leaked Allow = %q on 500 panic", got)
	}
}

func TestNoMatchMiddlewareBoundaries(t *testing.T) {
	t.Run("canonical307BypassesRootMiddleware", func(t *testing.T) {
		mwHits := 0
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			mwHits++
			return c.Next()
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		for _, path := range []string{"/api/../health", "//health"} {
			rec := doGet(r, path)
			if rec.Code != http.StatusTemporaryRedirect && rec.Code != http.StatusMovedPermanently {
				t.Fatalf("GET %s status = %d, want 301/307 redirect", path, rec.Code)
			}
		}
		if mwHits != 0 {
			t.Fatalf("root middleware hits on canonical redirect = %d, want 0", mwHits)
		}
	})

	t.Run("emptyGroupAndTypedRouterIsolated", func(t *testing.T) {
		type groupIn struct {
			Token string `header:"X-Token"`
		}
		type appCtx struct {
			*Ctx
		}

		emptyGroupHits, typedHits := 0, 0
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })

		g := r.Group("")
		g.Use(func(c *Ctx, _ groupIn) error {
			emptyGroupHits++
			return c.Next()
		})
		g.Get("/g", func(*Ctx, groupIn) string { return "g" })

		tr := r.WithContext(func(c *Ctx) *appCtx { return &appCtx{Ctx: c} })
		tr.Use(func(c *appCtx, _ groupIn) error {
			typedHits++
			return c.Next()
		})
		tr.Get("/t", func(*appCtx, groupIn) string { return "t" })

		for _, req := range []*http.Request{
			httptest.NewRequest(http.MethodGet, "/missing", nil),
			httptest.NewRequest(http.MethodPost, "/g", nil),
			httptest.NewRequest(http.MethodPost, "/t", nil),
		} {
			r.ServeHTTP(httptest.NewRecorder(), req)
		}
		if emptyGroupHits != 0 || typedHits != 0 {
			t.Fatalf("emptyGroupHits=%d typedHits=%d, want 0", emptyGroupHits, typedHits)
		}
	})

	t.Run("lateRootUseAppliesToNoMatchOnly", func(t *testing.T) {
		var hits []string
		r := New()
		r.Get("/early", func(*Ctx, struct{}) string { return "early" })
		r.Use(func(c *Ctx, _ struct{}) error {
			hits = append(hits, c.Path())
			return c.Next()
		})

		if rec := doGet(r, "/early"); rec.Code != http.StatusOK {
			t.Fatalf("GET /early status = %d, want 200", rec.Code)
		}
		if rec := doGet(r, "/missing"); rec.Code != http.StatusNotFound {
			t.Fatalf("GET /missing status = %d, want 404", rec.Code)
		}
		if !slices.Equal(hits, []string{"/missing"}) {
			t.Fatalf("late root middleware hits = %v, want [/missing]", hits)
		}
	})

	t.Run("hookPanicPreservesRootMiddlewareHeaders", func(t *testing.T) {
		r := New(Config{
			Logger: slog.New(slog.DiscardHandler),
			NoMatchHandler: func(*Ctx) error {
				panic("hook boom")
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error {
			c.Header("Access-Control-Allow-Origin", "https://app.example")
			return c.Next()
		})

		rec := doGet(r, "/missing")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
			t.Fatalf("ACAO = %q, want https://app.example", got)
		}
	})

	t.Run("concurrentReuseNoAllowLeak", func(t *testing.T) {
		r := New(Config{Logger: slog.New(slog.DiscardHandler)})
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				for range 50 {
					if rec := doReq(r, http.MethodPost, "/health", nil); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get(HeaderAllow) != "GET, HEAD" {
						t.Errorf("405 mismatch: code=%d allow=%q", rec.Code, rec.Header().Get(HeaderAllow))
						return
					}
					if rec := doGet(r, "/nope"); rec.Code != http.StatusNotFound || rec.Header().Get(HeaderAllow) != "" {
						t.Errorf("404 mismatch: code=%d allow=%q", rec.Code, rec.Header().Get(HeaderAllow))
						return
					}
					if rec := doGet(r, "/health"); rec.Code != http.StatusOK || rec.Header().Get(HeaderAllow) != "" {
						t.Errorf("200 mismatch: code=%d allow=%q", rec.Code, rec.Header().Get(HeaderAllow))
						return
					}
				}
			})
		}
		wg.Wait()
	})

	t.Run("outerPresetAllowDoesNotTurn404Into405", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := httptest.NewRecorder()
		rec.Header().Set(HeaderAllow, http.MethodGet)
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (outer Allow must not trigger 405)", rec.Code)
		}
		if got := rec.Header().Get(HeaderAllow); got != http.MethodGet {
			t.Fatalf("outer Allow = %q, want GET preserved", got)
		}
	})

	t.Run("rootMiddlewarePresetHeadersPreservedForNoMatchHandler", func(t *testing.T) {
		var hookCT, hookNosniff string
		r := New(Config{
			NoMatchHandler: func(c *Ctx) error {
				hookCT = c.W.Header().Get(HeaderContentType)
				hookNosniff = c.W.Header().Get(HeaderXContentTypeOptions)
				return c.Send(map[string]string{"error": "missing"})
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error {
			c.Type(MIMEJSON)
			if v := c.R.Header.Get("X-Test-Nosniff"); v != "" {
				c.W.Header().Set(HeaderXContentTypeOptions, v)
			}
			return c.Next()
		})

		rec := doGet(r, "/missing")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		if hookCT != MIMEJSON || hookNosniff != MIMEContentTypeNosniff {
			t.Fatalf("hook headers = (ct=%q, nosniff=%q), want (%q, %q)", hookCT, hookNosniff, MIMEJSON, MIMEContentTypeNosniff)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"missing"}` {
			t.Fatalf("body = %q, want JSON", got)
		}

		// 根中间件预设自定义 X-Content-Type-Options 时同样不得被 noMatchTail 覆盖
		rec2 := doGet(r, "/missing", "X-Test-Nosniff", "custom")
		if rec2.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec2.Code)
		}
		if hookCT != MIMEJSON || hookNosniff != "custom" {
			t.Fatalf("hook headers = (ct=%q, nosniff=%q), want (%q, %q)", hookCT, hookNosniff, MIMEJSON, "custom")
		}
	})

	t.Run("rootMiddlewarePresetAllowPreservedOn405", func(t *testing.T) {
		const customAllow = "GET, HEAD, OPTIONS"

		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header().Set(HeaderAllow, customAllow)
			return c.Next()
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := doReq(r, http.MethodPost, "/health", nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		if got := rec.Header().Get(HeaderAllow); got != customAllow {
			t.Fatalf("Allow = %q, want %q", got, customAllow)
		}
	})

	t.Run("rootMiddlewarePresetHeadersResetOnNativeFallback", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			wh := c.W.Header()
			wh.Set(HeaderContentLength, "9999")
			wh.Set(HeaderContentType, MIMEJSON)
			wh.Set(HeaderXContentTypeOptions, "custom")
			return c.Next()
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		for _, tc := range []struct {
			method, path string
			wantStatus   int
			wantBody     string
		}{
			{http.MethodGet, "/missing", http.StatusNotFound, "404 page not found\n"},
			{http.MethodPost, "/health", http.StatusMethodNotAllowed, "Method Not Allowed\n"},
		} {
			rec := doReq(r, tc.method, tc.path, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, rec.Code, tc.wantStatus)
			}
			if _, ok := rec.Header()[HeaderContentLength]; ok {
				t.Fatalf("%s %s Content-Length = %q, want deleted", tc.method, tc.path, rec.Header().Get(HeaderContentLength))
			}
			if got := rec.Header().Get(HeaderContentType); got != MIMEText {
				t.Fatalf("%s %s Content-Type = %q, want %q", tc.method, tc.path, got, MIMEText)
			}
			if got := rec.Header().Get(HeaderXContentTypeOptions); got != MIMEContentTypeNosniff {
				t.Fatalf("%s %s X-Content-Type-Options = %q, want %q", tc.method, tc.path, got, MIMEContentTypeNosniff)
			}
			if got := rec.Body.String(); got != tc.wantBody {
				t.Fatalf("%s %s body = %q, want %q", tc.method, tc.path, got, tc.wantBody)
			}
		}
	})
}

func BenchmarkNoMatchMiddleware(b *testing.B) {
	passthrough := func(c *Ctx, _ struct{}) error { return c.Next() }
	preflight := func(c *Ctx, _ struct{}) error {
		if c.R.Method == http.MethodOptions {
			c.W.WriteHeader(http.StatusNoContent)
			return nil
		}
		return c.Next()
	}

	for _, bc := range []struct {
		name, method, path string
		mw                 func(*Ctx, struct{}) error
	}{
		{"baseline_404", http.MethodGet, "/nope", nil},
		{"baseline_405", http.MethodPost, "/health", nil},
		{"early_204_preflight", http.MethodOptions, "/health", preflight},
		{"passthrough_404", http.MethodGet, "/nope", passthrough},
		{"passthrough_405", http.MethodPost, "/health", passthrough},
	} {
		b.Run(bc.name, func(b *testing.B) {
			r := New(Config{Logger: slog.New(slog.DiscardHandler)})
			if bc.mw != nil {
				r.Use(bc.mw)
			}
			r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

			w := &discardRW{h: make(http.Header, 4)}
			req := httptest.NewRequest(bc.method, bc.path, nil)
			b.ReportAllocs()
			for b.Loop() {
				clear(w.h)
				r.ServeHTTP(w, req)
			}
		})
	}
}

type noMatchSliceErr []string

func (e noMatchSliceErr) Error() string { return "slice err" }

type noMatchBoxErr struct{ err error }

func (e noMatchBoxErr) Error() string { return e.err.Error() }
