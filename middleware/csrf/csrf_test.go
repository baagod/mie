package csrf_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/baagod/mie"
	"github.com/baagod/mie/middleware/csrf"
)

func newApp(t *testing.T, cfg mie.Config, csrfCfg ...csrf.Config) *mie.App {
	t.Helper()
	a := mie.New(cfg)
	a.Use(csrf.New(csrfCfg...))
	a.Get("/items", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	a.Handle(http.MethodOptions, "/items", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	a.Query("/items", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	a.Post("/items", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	a.Post("/webhooks/stripe", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	a.Post("/webhooks/{provider}", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	a.Post("/admin", func(c *mie.Ctx, _ struct{}) error { return c.Send("admin") })
	return a
}

func do(a *mie.App, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return rec
}

// TestDefaultAllow 验证默认放行策略且热路径不触发 Config.Allow。
func TestDefaultAllow(t *testing.T) {
	var allowCalls atomic.Int64
	a := newApp(t, mie.Config{}, csrf.Config{
		Allow: func(*mie.Ctx) bool { allowCalls.Add(1); return false },
	})

	cases := []struct {
		name    string
		method  string
		headers map[string]string
	}{
		{"cross-site GET", http.MethodGet, map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{"cross-site HEAD", http.MethodHead, map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{"cross-site OPTIONS", http.MethodOptions, map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{"cross-site QUERY", "QUERY", map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{"same-origin POST", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}},
		{"sec-fetch-site none POST", http.MethodPost, map[string]string{"Sec-Fetch-Site": "none"}},
		{"non-browser POST", http.MethodPost, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(a, tc.method, "/items", tc.headers)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
		})
	}
	if got := allowCalls.Load(); got != 0 {
		t.Fatalf("allowCalls = %d, want 0", got)
	}
}

// TestRejectAndErrorContract 验证跨源拦截状态码、固定文案与内部根因保留。
func TestRejectAndErrorContract(t *testing.T) {
	var captured error
	a := newApp(t, mie.Config{
		ErrorHandler: func(_ *mie.Ctx, err error) error {
			captured = err
			return err
		},
	})

	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"cross-site POST", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}},
		{"same-site POST", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://sub.example.com"}},
		{"old-browser cross-origin POST", map[string]string{"Origin": "https://evil.example"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			captured = nil
			rec := do(a, http.MethodPost, "/items", tc.headers)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rec.Code)
			}
			if body := strings.TrimSpace(rec.Body.String()); body != "cross-origin request rejected" {
				t.Fatalf("body = %q, want fixed message", body)
			}
			if !errors.Is(captured, csrf.Err) {
				t.Fatalf("errors.Is(%v, csrf.Err) = false", captured)
			}
			if errors.Unwrap(captured) == nil {
				t.Fatalf("errors.Unwrap(%v) = nil, want stdlib root cause", captured)
			}
		})
	}
}

// TestTrustedOriginsAndWildcards 验证精确来源、单级与多级通配、旧浏览器回退及注入拦截。
func TestTrustedOriginsAndWildcards(t *testing.T) {
	var allowCalls atomic.Int64
	a := newApp(t, mie.Config{}, csrf.Config{
		TrustedOrigins: []string{
			"https://[::1]:8443",
			"tauri://localhost",
			"https://*.myshop.com",
			"https://*.myshop.com", // 重复通配规则
			"https://**.example.org",
			"http://*.local.test:3000",
		},
		Allow: func(*mie.Ctx) bool { allowCalls.Add(1); return false },
	})

	cases := []struct {
		origin string
		allow  bool
	}{
		{"https://[::1]:8443", true},
		{"tauri://localhost", true},
		{"https://shop.myshop.com", true},
		{"https://app-1.myshop.com", true},
		{"https://z09.myshop.com", true}, // 覆盖字符集边界 'z'、'0'、'9'
		{"https://a.b.myshop.com", false},
		{"https://myshop.com", false},
		{"http://shop.myshop.com", false},
		{"https://shop.myshop.com:8443", false},
		{"https://a.example.org", true},
		{"https://a.b.c.example.org", true},
		{"https://example.org", false},
		{"http://dev.local.test:3000", true},
		{"http://dev.local.test:3001", false},
		{"http://dev.local.test", false},
		// 注入与非法子域字符拦截
		{"https://evil.com@shop.myshop.com", false},
		{"https://evil.com/x.myshop.com", false},
		{"https://evil.com?x.myshop.com", false},
		{"https://evil.com#x.myshop.com", false},
		{"https://evil:80.myshop.com", false},
		{"https://Shop.myshop.com", false},
		{"https://bad_sub.myshop.com", false},
		{"https://bad`sub.myshop.com", false},
		{"https://bad{sub.myshop.com", false},
		{"https://.myshop.com", false},
		{"https://.a.example.org", false},   // 多级通配前导点（sub[0] == '.'）
		{"https://a..b.example.org", false}, // 多级通配连续点
		{"https://a..example.org", false},   // 多级通配尾点（sub[len(sub)-1] == '.'）
		{"https://a..myshop.com", false},
	}

	for _, tc := range cases {
		t.Run(tc.origin, func(t *testing.T) {
			before := allowCalls.Load()
			rec := do(a, http.MethodPost, "/items", map[string]string{
				"Sec-Fetch-Site": "cross-site",
				"Origin":         tc.origin,
			})
			want := http.StatusForbidden
			if tc.allow {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Fatalf("origin %q: status = %d, want %d", tc.origin, rec.Code, want)
			}
			if tc.allow && allowCalls.Load() != before {
				t.Fatalf("origin %q: Allow called on trusted origin hit", tc.origin)
			}
		})
	}

	// 旧浏览器无 Sec-Fetch-Site 头时的 Origin 回退路径
	oldBrowserCases := []struct {
		origin string
		allow  bool
	}{
		{"http://example.com", true}, // Origin 匹配 httptest.NewRequest 默认 Host
		{"https://[::1]:8443", true},
		{"https://shop.myshop.com", true},
		{"https://evil.example", false},
	}

	for _, tc := range oldBrowserCases {
		t.Run("no-sfs/"+tc.origin, func(t *testing.T) {
			before := allowCalls.Load()
			rec := do(a, http.MethodPost, "/items", map[string]string{"Origin": tc.origin})
			want := http.StatusForbidden
			if tc.allow {
				want = http.StatusOK
			}
			if rec.Code != want {
				t.Fatalf("no-sfs origin %q: status = %d, want %d", tc.origin, rec.Code, want)
			}
			if tc.allow && allowCalls.Load() != before {
				t.Fatalf("no-sfs origin %q: Allow called on trusted origin hit", tc.origin)
			}
		})
	}
}

// TestInvalidConfigPanics 验证所有非法配置都在初始化期 fail-fast panic。
func TestInvalidConfigPanics(t *testing.T) {
	t.Run("multiple configs", func(t *testing.T) {
		defer func() {
			r := recover()
			msg, ok := r.(string)
			if !ok || !strings.HasPrefix(msg, "csrf: ") {
				t.Fatalf("expected csrf panic for multiple configs, got %T(%v)", r, r)
			}
		}()
		csrf.New(csrf.Config{}, csrf.Config{})
	})

	badOrigins := []string{
		"*",
		"*://example.com",
		"https://example.com:*",
		"https://***.example.com",
		"https://*.*.example.com",
		"https://*.example.*",
		"https://*example.com",
		"wss://*.example.com",
		"tauri://*.localhost",
		"https://*.",
		"https://*.:8443",
		"https://*.example.com:abc", // 覆盖 url.Parse 返回 err != nil 分支
		"https://*.example.com/api",
		"https://*.example.com?a=1",
		"https://*.example.com#top",
		"https://*.evil.com@example.com",
		"not-a-valid-origin",
	}

	for _, origin := range badOrigins {
		t.Run(origin, func(t *testing.T) {
			defer func() {
				r := recover()
				msg, ok := r.(string)
				if !ok || !strings.HasPrefix(msg, "csrf: ") {
					t.Fatalf("expected csrf panic for origin %q, got %T(%v)", origin, r, r)
				}
			}()
			csrf.New(csrf.Config{TrustedOrigins: []string{origin}})
		})
	}
}

// TestAllowLazyAndPathTraversal 验证 Allow 懒调用、动态增删、旧浏览器回退与路径穿越防护。
func TestAllowLazyAndPathTraversal(t *testing.T) {
	var mu sync.RWMutex
	allowed := map[string]bool{"/webhooks/stripe": true, "/webhooks/{provider}": true}
	var allowCalls atomic.Int64

	a := newApp(t, mie.Config{}, csrf.Config{
		Allow: func(c *mie.Ctx) bool {
			allowCalls.Add(1)
			mu.RLock()
			ok := allowed[c.Pattern()]
			mu.RUnlock()
			return ok
		},
	})

	if rec := do(a, http.MethodPost, "/webhooks/stripe", map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusOK {
		t.Fatalf("static webhook status = %d, want 200", rec.Code)
	}
	if rec := do(a, http.MethodPost, "/webhooks/paypal", map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusOK {
		t.Fatalf("pattern webhook status = %d, want 200", rec.Code)
	}
	if rec := do(a, http.MethodPost, "/webhooks/paypal", map[string]string{"Origin": "https://evil.example"}); rec.Code != http.StatusOK {
		t.Fatalf("old-browser webhook status = %d, want 200", rec.Code)
	}

	mu.Lock()
	delete(allowed, "/webhooks/stripe")
	mu.Unlock()
	if rec := do(a, http.MethodPost, "/webhooks/stripe", map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
		t.Fatalf("removed webhook status = %d, want 403", rec.Code)
	}

	// ServeMux 在中间件前已将含 .. 的路径重定向（307），不会误放行且不会触发 Allow
	allowCalls.Store(0)
	rec := do(a, http.MethodPost, "/webhooks/../admin", map[string]string{"Sec-Fetch-Site": "cross-site"})
	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("path traversal status = %d, want 307", rec.Code)
	}
	if got := allowCalls.Load(); got != 0 {
		t.Fatalf("path traversal allowCalls = %d, want 0", got)
	}
}

// TestRootUnmatchedBlockedAndEmptyPattern 验证 csrf 挂在根 App.Use 时跨站未匹配 404/405 会被拦截且 Pattern 为空。
func TestRootUnmatchedBlockedAndEmptyPattern(t *testing.T) {
	var patterns []string
	a := mie.New()
	a.Use(csrf.New(csrf.Config{
		Allow: func(c *mie.Ctx) bool {
			patterns = append(patterns, c.Pattern())
			return false
		},
	}))
	a.Get("/only-get", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })

	for _, target := range []string{"/missing", "/only-get"} {
		rec := do(a, http.MethodPost, target, map[string]string{
			"Sec-Fetch-Site": "cross-site",
			"Origin":         "https://evil.example",
		})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST %s status = %d, want 403", target, rec.Code)
		}
	}
	if len(patterns) != 2 || patterns[0] != "" || patterns[1] != "" {
		t.Fatalf("Allow patterns = %q, want two empty strings", patterns)
	}
}

// TestConcurrencyAndServer 验证 -race 并发安全与真实 httptest.Server 端到端链路。
func TestConcurrencyAndServer(t *testing.T) {
	a := mie.New()
	a.Use(csrf.New(csrf.Config{
		TrustedOrigins: []string{"https://exact.example.com", "https://**.myshop.com"},
		Allow:          func(c *mie.Ctx) bool { return c.Pattern() == "/webhooks/stripe" },
	}))
	g := a.Group("/api")
	g.Post("/save", func(c *mie.Ctx, _ struct{}) error { return c.Send("saved") })
	a.Post("/webhooks/stripe", func(c *mie.Ctx, _ struct{}) error { return c.Send("hooked") })

	srv := httptest.NewServer(a)
	defer srv.Close()

	jobs := []struct {
		path   string
		sfs    string
		origin string
		want   int
	}{
		{"/api/save", "same-origin", srv.URL, http.StatusOK},
		{"/api/save", "cross-site", "https://exact.example.com", http.StatusOK},
		{"/api/save", "cross-site", "https://a.b.myshop.com", http.StatusOK},
		{"/webhooks/stripe", "cross-site", "https://stripe.com", http.StatusOK},
		{"/api/save", "cross-site", "https://evil.example", http.StatusForbidden},
	}

	var wg sync.WaitGroup
	for range 20 {
		for _, job := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, err := http.NewRequest(http.MethodPost, srv.URL+job.path, nil)
				if err != nil {
					t.Errorf("NewRequest error: %v", err)
					return
				}
				req.Header.Set("Sec-Fetch-Site", job.sfs)
				req.Header.Set("Origin", job.origin)
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Errorf("Do error: %v", err)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != job.want {
					t.Errorf("%s (%s): status = %d, want %d", job.path, job.origin, resp.StatusCode, job.want)
				}
			}()
		}
	}
	wg.Wait()
}

// benchWriter 可完整重置状态码与响应头，避免 httptest.ResponseRecorder 在首轮后跳过 WriteHeader。
type benchWriter struct {
	header http.Header
	status int
}

func (w *benchWriter) Header() http.Header         { return w.header }
func (w *benchWriter) WriteHeader(code int)        { w.status = code }
func (w *benchWriter) Write(p []byte) (int, error) { return len(p), nil }

func (w *benchWriter) reset() {
	clear(w.header)
	w.status = 0
}

// BenchmarkSameOriginGET 测量同源 GET 热路径性能（含 mie 路由与响应写出开销）。
func BenchmarkSameOriginGET(b *testing.B) {
	a := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	a.Use(csrf.New())
	a.Get("/items", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	b.ReportAllocs()
	w := &benchWriter{header: make(http.Header)}
	for b.Loop() {
		w.reset()
		a.ServeHTTP(w, req)
	}
}

// BenchmarkWildcardPOST 测量子域通配匹配热路径性能（含 mie 路由与响应写出开销）。
func BenchmarkWildcardPOST(b *testing.B) {
	a := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	a.Use(csrf.New(csrf.Config{TrustedOrigins: []string{"https://*.myshop.com"}}))
	a.Post("/items", func(c *mie.Ctx, _ struct{}) error { return c.Send("ok") })
	req := httptest.NewRequest(http.MethodPost, "/items", nil)
	req.Header.Set("Sec-Fetch-Site", "same-site")
	req.Header.Set("Origin", "https://shop.myshop.com")
	b.ReportAllocs()
	w := &benchWriter{header: make(http.Header)}
	for b.Loop() {
		w.reset()
		a.ServeHTTP(w, req)
	}
}
