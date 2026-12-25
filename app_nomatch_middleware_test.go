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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))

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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/health", nil))

		if entryStatus != http.StatusOK || entryAllow != "" || entryCT != "" || entryNosniff != "" {
			t.Fatalf("entry state dirty: status=%d allow=%q ct=%q nosniff=%q",
				entryStatus, entryAllow, entryCT, entryNosniff)
		}
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 204 empty", rec.Code, rec.Body.String())
		}
		for _, k := range []string{HeaderAllow, HeaderContentType, HeaderXContentTypeOptions} {
			if got := rec.Header().Get(k); got != "" {
				t.Fatalf("leaked header %s = %q", k, got)
			}
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
			t.Fatalf("ACAO = %q, want https://app.example", got)
		}
	})

	t.Run("implicit200Send", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			return c.Send(map[string]string{"ok": "yes"})
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !strings.HasPrefix(rec.Header().Get(HeaderContentType), MIMEJSON) {
			t.Fatalf("Content-Type = %q, want application/json", rec.Header().Get(HeaderContentType))
		}
		for _, k := range []string{HeaderAllow, HeaderXContentTypeOptions} {
			if got := rec.Header().Get(k); got != "" {
				t.Fatalf("leaked header %s = %q", k, got)
			}
		}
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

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

	t.Run("hookNestedUncomparableErrorSkipsErrorHandler", func(t *testing.T) {
		errHandlerCalls := 0
		r := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				errHandlerCalls++
				return err
			},
			NoMatchHandler: func(c *Ctx) error {
				return noMatchBoxErr{err: noMatchSliceErr{"x"}}
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

		if errHandlerCalls != 0 {
			t.Fatalf("ErrorHandler calls = %d, want 0", errHandlerCalls)
		}
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
	})

	t.Run("hookErrorSkipsErrorHandler", func(t *testing.T) {
		errHandlerCalls := 0
		r := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				errHandlerCalls++
				return err
			},
			NoMatchHandler: func(c *Ctx) error {
				return NewError(http.StatusNotFound, "from-hook")
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

		if errHandlerCalls != 0 {
			t.Fatalf("ErrorHandler calls = %d, want 0", errHandlerCalls)
		}
		if rec.Code != http.StatusNotFound || rec.Body.String() != "from-hook" {
			t.Fatalf("status=%d body=%q, want 404 from-hook", rec.Code, rec.Body.String())
		}
	})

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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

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

	t.Run("middlewareIgnoringNextDoesNotSwallowHookError", func(t *testing.T) {
		errHandlerCalls := 0
		r := New(Config{
			ErrorHandler: func(c *Ctx, err error) error {
				errHandlerCalls++
				return err
			},
			NoMatchHandler: func(c *Ctx) error {
				return NewError(http.StatusNotFound, "from-hook")
			},
		})
		r.Use(func(c *Ctx, _ struct{}) error {
			_ = c.Next()
			return nil
		})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))

		if errHandlerCalls != 0 {
			t.Fatalf("ErrorHandler calls = %d, want 0", errHandlerCalls)
		}
		if rec.Code != http.StatusNotFound || rec.Body.String() != "from-hook" {
			t.Fatalf("status=%d body=%q, want 404 from-hook", rec.Code, rec.Body.String())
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

		req := httptest.NewRequest(http.MethodGet, "/nope", nil)
		ctx, cancel := context.WithCancel(req.Context())
		cancel()

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(ctx))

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
	for _, withHook := range []bool{false, true} {
		name := "noHook"
		if withHook {
			name = "withHook"
		}
		t.Run(name, func(t *testing.T) {
			hookCalls := 0
			var cfg []Config
			if withHook {
				cfg = append(cfg, Config{NoMatchHandler: func(c *Ctx) error {
					hookCalls++
					return nil
				}})
			}
			r := New(cfg...)
			r.Use(func(c *Ctx, _ struct{}) error {
				c.W.WriteHeader(http.StatusOK)
				_, _ = c.W.WriteString("committed")
				return c.Next()
			})
			r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

			for _, req := range []*http.Request{
				httptest.NewRequest(http.MethodGet, "/nope", nil),
				httptest.NewRequest(http.MethodPost, "/health", nil),
			} {
				rec := httptest.NewRecorder()
				r.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK || rec.Body.String() != "committed" {
					t.Fatalf("%s %s status=%d body=%q, want 200 committed", req.Method, req.URL.Path, rec.Code, rec.Body.String())
				}
				if got := rec.Header().Get(HeaderAllow); got != "" {
					t.Fatalf("%s %s leaked Allow = %q", req.Method, req.URL.Path, got)
				}
			}
			if hookCalls != 0 {
				t.Fatalf("hookCalls = %d, want 0", hookCalls)
			}
		})
	}

	t.Run("hijacked", func(t *testing.T) {
		for _, withHook := range []bool{false, true} {
			hookCalls := 0
			var cfg []Config
			if withHook {
				cfg = append(cfg, Config{NoMatchHandler: func(c *Ctx) error {
					hookCalls++
					return nil
				}})
			}
			r := New(cfg...)
			r.Use(func(c *Ctx, _ struct{}) error {
				if _, _, err := c.W.Hijack(); err != nil {
					return err
				}
				return c.Next()
			})
			r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

			for _, req := range []*http.Request{
				httptest.NewRequest(http.MethodGet, "/nope", nil),
				httptest.NewRequest(http.MethodPost, "/health", nil),
			} {
				cw := &capabilityWriter{ResponseRecorder: httptest.NewRecorder()}
				r.ServeHTTP(cw, req)
				if !cw.hijacked {
					t.Fatalf("%s %s was not hijacked", req.Method, req.URL.Path)
				}
				if cw.Body.Len() != 0 || cw.Header().Get(HeaderAllow) != "" {
					t.Fatalf("%s %s wrote after hijack: body=%q allow=%q", req.Method, req.URL.Path, cw.Body.String(), cw.Header().Get(HeaderAllow))
				}
			}
			if hookCalls != 0 {
				t.Fatalf("withHook=%v hookCalls = %d, want 0", withHook, hookCalls)
			}
		}
	})
}

func TestNoMatchMiddlewarePanicBeforeNext(t *testing.T) {
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		panic("boom")
	})
	r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))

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
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/early", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /early status = %d, want 200", rec.Code)
		}

		rec = httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET /missing status = %d, want 404", rec.Code)
		}
		if !slices.Equal(hits, []string{"/missing"}) {
			t.Fatalf("late root middleware hits = %v, want [/missing]", hits)
		}
	})

	t.Run("statusOnlyShortCircuit", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			c.Status(http.StatusNoContent)
			return nil
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/health", nil))
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 204 empty", rec.Code, rec.Body.String())
		}
		for _, k := range []string{HeaderAllow, HeaderContentType, HeaderXContentTypeOptions} {
			if got := rec.Header().Get(k); got != "" {
				t.Fatalf("leaked header %s = %q", k, got)
			}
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))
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
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 50 {
					rec := httptest.NewRecorder()
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))
					if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get(HeaderAllow) != "GET, HEAD" {
						t.Errorf("405 mismatch: code=%d allow=%q", rec.Code, rec.Header().Get(HeaderAllow))
						return
					}

					rec = httptest.NewRecorder()
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
					if rec.Code != http.StatusNotFound || rec.Header().Get(HeaderAllow) != "" {
						t.Errorf("404 mismatch: code=%d allow=%q", rec.Code, rec.Header().Get(HeaderAllow))
						return
					}

					rec = httptest.NewRecorder()
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
					if rec.Code != http.StatusOK || rec.Header().Get(HeaderAllow) != "" {
						t.Errorf("200 mismatch: code=%d allow=%q", rec.Code, rec.Header().Get(HeaderAllow))
						return
					}
				}
			}()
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing", nil))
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
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, "/missing", nil)
		req2.Header.Set("X-Test-Nosniff", "custom")
		r.ServeHTTP(rec2, req2)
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/health", nil))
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
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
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

type noopBenchWriter struct {
	h http.Header
}

func (w *noopBenchWriter) Header() http.Header         { return w.h }
func (w *noopBenchWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *noopBenchWriter) WriteHeader(int)             {}

func BenchmarkNoMatchMiddleware(b *testing.B) {
	b.Run("baseline_404", func(b *testing.B) {
		r := New(Config{Logger: slog.New(slog.DiscardHandler)})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		w := &noopBenchWriter{h: make(http.Header, 4)}
		req := httptest.NewRequest(http.MethodGet, "/nope", nil)

		b.ReportAllocs()
		for b.Loop() {
			clear(w.h)
			r.ServeHTTP(w, req)
		}
	})

	b.Run("baseline_405", func(b *testing.B) {
		r := New(Config{Logger: slog.New(slog.DiscardHandler)})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		w := &noopBenchWriter{h: make(http.Header, 4)}
		req := httptest.NewRequest(http.MethodPost, "/health", nil)

		b.ReportAllocs()
		for b.Loop() {
			clear(w.h)
			r.ServeHTTP(w, req)
		}
	})

	b.Run("early_204_preflight", func(b *testing.B) {
		r := New(Config{Logger: slog.New(slog.DiscardHandler)})
		r.Use(func(c *Ctx, _ struct{}) error {
			if c.R.Method == http.MethodOptions {
				c.W.WriteHeader(http.StatusNoContent)
				return nil
			}
			return c.Next()
		})
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		w := &noopBenchWriter{h: make(http.Header, 4)}
		req := httptest.NewRequest(http.MethodOptions, "/health", nil)

		b.ReportAllocs()
		for b.Loop() {
			clear(w.h)
			r.ServeHTTP(w, req)
		}
	})

	b.Run("passthrough_404", func(b *testing.B) {
		r := New(Config{Logger: slog.New(slog.DiscardHandler)})
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		w := &noopBenchWriter{h: make(http.Header, 4)}
		req := httptest.NewRequest(http.MethodGet, "/nope", nil)

		b.ReportAllocs()
		for b.Loop() {
			clear(w.h)
			r.ServeHTTP(w, req)
		}
	})

	b.Run("passthrough_405", func(b *testing.B) {
		r := New(Config{Logger: slog.New(slog.DiscardHandler)})
		r.Use(func(c *Ctx, _ struct{}) error { return c.Next() })
		r.Get("/health", func(*Ctx, struct{}) string { return "ok" })

		w := &noopBenchWriter{h: make(http.Header, 4)}
		req := httptest.NewRequest(http.MethodPost, "/health", nil)

		b.ReportAllocs()
		for b.Loop() {
			clear(w.h)
			r.ServeHTTP(w, req)
		}
	})
}

type noMatchSliceErr []string

func (e noMatchSliceErr) Error() string { return "slice err" }

type noMatchBoxErr struct{ err error }

func (e noMatchBoxErr) Error() string { return e.err.Error() }
