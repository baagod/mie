package limiter_test

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/baagod/mie"
	"github.com/baagod/mie/middleware/limiter"
)

func newTestApp(cfg ...limiter.Config) *mie.App {
	a := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	a.Use(limiter.New(cfg...))
	a.Get("/ping", func(*mie.Ctx, struct{}) error { return nil })
	return a
}

type benchWriter struct {
	header http.Header
	code   int
}

func (w *benchWriter) Header() http.Header         { return w.header }
func (w *benchWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *benchWriter) WriteHeader(statusCode int)  { w.code = statusCode }

func doReq(a *mie.App, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return rec
}

func assertLimiterPanic(t *testing.T, label string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if msg, ok := r.(string); !ok || !strings.HasPrefix(msg, "limiter: ") {
			t.Fatalf("expected limiter panic for %s, got %T(%v)", label, r, r)
		}
	}()
	fn()
}

func TestNewPanics(t *testing.T) {
	t.Parallel()
	const safeMaxBurstAt1s = int(365 * 24 * time.Hour / time.Second)

	cases := []struct {
		name string
		fn   func()
	}{
		{"two_configs", func() { limiter.New(limiter.Config{}, limiter.Config{}) }},
		{"negative_entries", func() { limiter.New(limiter.Config{Entries: -1}) }},
		{"entries_exceeds_max", func() { limiter.New(limiter.Config{Entries: (1 << 26) + 1}) }},
		{"negative_limit", func() { limiter.New(limiter.Config{Limit: -1}) }},
		{"negative_window", func() { limiter.New(limiter.Config{Window: -time.Second}) }},
		{"negative_burst", func() { limiter.New(limiter.Config{Burst: -1}) }},
		{"sub_nanosecond_interval", func() { limiter.New(limiter.Config{Limit: 2, Window: time.Nanosecond}) }},
		{"burst_window_exceeds_365d", func() { limiter.New(limiter.Config{Limit: 1, Window: time.Second, Burst: safeMaxBurstAt1s + 1}) }},
		{"window_365d_plus_1ns", func() { limiter.New(limiter.Config{Limit: 1, Window: 365*24*time.Hour + 1}) }},
		{"extreme_window", func() { limiter.New(limiter.Config{Limit: 1, Window: time.Duration(math.MaxInt64)}) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertLimiterPanic(t, tc.name, tc.fn)
		})
	}
}

func TestBurstBounds(t *testing.T) {
	t.Parallel()
	// 恰好 365 天蓄水上限允许启动
	const safeMaxBurstAt1s = int(365 * 24 * time.Hour / time.Second)
	limiter.New(limiter.Config{Limit: 1, Window: time.Second, Burst: safeMaxBurstAt1s, Entries: 16})

	synctest.Test(t, func(t *testing.T) {
		// Burst < Limit：interval=1s，瞬间仅允许 2 次
		smaller := newTestApp(limiter.Config{Limit: 4, Window: 4 * time.Second, Burst: 2})
		for i := range 2 {
			if rec := doReq(smaller, "198.51.100.51:1000"); rec.Code != http.StatusOK {
				t.Fatalf("smaller burst req %d status = %d, want 200", i+1, rec.Code)
			}
		}
		if rec := doReq(smaller, "198.51.100.51:1000"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("smaller burst 3rd req status = %d, want 429", rec.Code)
		}

		// Burst > Limit 且开启 Headers：interval=1s，瞬间允许 3 次，Policy q 按 Limit、剩余 r 按 Burst 计算
		larger := newTestApp(limiter.Config{Limit: 1, Window: time.Second, Burst: 3, Headers: true})
		for i := range 3 {
			rec := doReq(larger, "198.51.100.52:1000")
			if rec.Code != http.StatusOK {
				t.Fatalf("larger burst req %d status = %d, want 200", i+1, rec.Code)
			}
			if got := rec.Header().Get("RateLimit-Policy"); got != `"default";q=1;w=1` {
				t.Fatalf("larger burst req %d Policy = %q, want %q", i+1, got, `"default";q=1;w=1`)
			}
			if i == 0 {
				if got := rec.Header().Get("RateLimit"); got != `"default";r=2;t=1` {
					t.Fatalf("larger burst 1st RateLimit = %q, want %q", got, `"default";r=2;t=1`)
				}
			}
		}
		if rec := doReq(larger, "198.51.100.52:1000"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("larger burst 4th req status = %d, want 429", rec.Code)
		} else if got := rec.Header().Get("RateLimit"); got != `"default";r=0;t=3` {
			t.Fatalf("larger burst 4th RateLimit = %q, want %q", got, `"default";r=0;t=3`)
		}
	})
}

func TestNewDefaultsWork(t *testing.T) {
	t.Parallel()
	a := newTestApp()
	rec := doReq(a, "203.0.113.1:12345")
	if rec.Code != http.StatusOK {
		t.Fatalf("default New() status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("RateLimit") != "" || rec.Header().Get("RateLimit-Policy") != "" || rec.Header().Get("Retry-After") != "" {
		t.Fatalf("default silent mode leaked headers: %v", rec.Header())
	}
}

func TestRateLimitWithSynctest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(limiter.Config{
			Limit:   2,
			Window:  time.Second,
			Entries: 100, // 验证极小 Entries 向上取整至少 1 桶不除零
		})

		// 同一 IPv4 连续 2 次放行（默认静默不输出配额头）
		for i := range 2 {
			rec := doReq(a, "198.51.100.10:1000")
			if rec.Code != http.StatusOK {
				t.Fatalf("req %d status = %d, want 200", i+1, rec.Code)
			}
		}

		// 第 3 次被拒：429 + Retry-After: 1（500ms 向上取整为 1s），无 RateLimit 头
		rec := doReq(a, "198.51.100.10:1000")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("3rd req status = %d, want 429", rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("Retry-After = %q, want %q", got, "1")
		}
		if rec.Header().Get("RateLimit") != "" || rec.Header().Get("RateLimit-Policy") != "" {
			t.Fatalf("silent mode should not emit RateLimit headers on 429: %v", rec.Header())
		}

		// 推进 499ms 仍被拒，再推进 1ms（满 500ms interval）精准恢复放行
		synctest.Sleep(499 * time.Millisecond)
		if rec := doReq(a, "198.51.100.10:1000"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("at 499ms status = %d, want 429", rec.Code)
		}
		synctest.Sleep(time.Millisecond)
		if rec := doReq(a, "198.51.100.10:1000"); rec.Code != http.StatusOK {
			t.Fatalf("at 500ms status = %d, want 200", rec.Code)
		}

		// IPv4 与 IPv4-mapped IPv6（::ffff:）共享同一配额
		if rec := doReq(a, "198.51.100.42:1111"); rec.Code != http.StatusOK {
			t.Fatalf("v4 1st status = %d, want 200", rec.Code)
		}
		if rec := doReq(a, "[::ffff:198.51.100.42]:2222"); rec.Code != http.StatusOK {
			t.Fatalf("v4-in-v6 2nd status = %d, want 200", rec.Code)
		}
		if rec := doReq(a, "198.51.100.42:3333"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("v4 3rd (shared with v4-in-v6) status = %d, want 429", rec.Code)
		}

		// IPv6 同 /64 共享配额，不同 /64 独立配额
		if rec := doReq(a, "[2001:db8:abcd:1234::1]:1111"); rec.Code != http.StatusOK {
			t.Fatalf("v6a 1st status = %d, want 200", rec.Code)
		}
		if rec := doReq(a, "[2001:db8:abcd:1234::99]:2222"); rec.Code != http.StatusOK {
			t.Fatalf("v6b 2nd (same /64) status = %d, want 200", rec.Code)
		}
		if rec := doReq(a, "[2001:db8:abcd:1234::ff]:3333"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("v6c 3rd (same /64) status = %d, want 429", rec.Code)
		}
		if rec := doReq(a, "[2001:db8:abcd:1235::1]:4444"); rec.Code != http.StatusOK {
			t.Fatalf("v6 different /64 status = %d, want 200", rec.Code)
		}
	})
}

func TestHeadersCanonicalKeys(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(limiter.Config{
			Limit:   3,
			Window:  3 * time.Second, // interval = 1s
			Headers: true,
		})

		wantRL := []string{
			`"default";r=2;t=1`,
			`"default";r=1;t=2`,
			`"default";r=0;t=3`,
		}
		for i, want := range wantRL {
			rec := doReq(a, "198.51.100.20:1000")
			if rec.Code != http.StatusOK {
				t.Fatalf("req %d status = %d, want 200", i+1, rec.Code)
			}
			// 验证大小写不敏感的标准 Header.Get 能读到直接写入的规范化键名
			if got := rec.Header().Get("RateLimit-Policy"); got != `"default";q=3;w=3` {
				t.Fatalf("req %d RateLimit-Policy = %q, want %q", i+1, got, `"default";q=3;w=3`)
			}
			if got := rec.Header().Get("RateLimit"); got != want {
				t.Fatalf("req %d RateLimit = %q, want %q", i+1, got, want)
			}
		}

		// 第 4 次被拒：应同时带 RateLimit-Policy、RateLimit 与 Retry-After
		rec := doReq(a, "198.51.100.20:1000")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("4th req status = %d, want 429", rec.Code)
		}
		if got := rec.Header().Get("RateLimit"); got != `"default";r=0;t=3` {
			t.Fatalf("4th req RateLimit = %q, want %q", got, `"default";r=0;t=3`)
		}
		if got := rec.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("4th req Retry-After = %q, want %q", got, "1")
		}
	})
}

func TestKeyThreeInOneAndRejectCallback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var gotInfo limiter.Reject
		var gotRetryHeader string

		a := newTestApp(limiter.Config{
			Limit:   2,
			Window:  time.Second,
			Headers: true,
			Key: func(c *mie.Ctx) (string, int) {
				switch c.R.Header.Get("X-Mode") {
				case "skip":
					return "", 0
				case "ip-heavy":
					return "", 2
				case "tenant-default":
					return "tenant-a", 0
				case "negative":
					return "tenant-a", -1
				case "over-burst":
					return "tenant-a", 3
				case "ip-negative":
					return "", -1
				default:
					return "", 1
				}
			},
			Reject: func(c *mie.Ctx, info limiter.Reject) error {
				gotInfo = info
				gotRetryHeader = c.W.Header().Get("Retry-After")
				return c.Status(http.StatusTooManyRequests).Send("custom-429")
			},
		})

		doMode := func(ip, mode string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/ping", nil)
			req.RemoteAddr = ip
			req.Header.Set("X-Mode", mode)
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, req)
			return rec
		}

		// 1. ("", 2) 走内置 IP 哈希一次扣满 2 分
		if rec := doMode("198.51.100.30:1000", "ip-heavy"); rec.Code != http.StatusOK {
			t.Fatalf("ip-heavy 1st status = %d, want 200", rec.Code)
		}
		if rec := doMode("198.51.100.30:1000", "default"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("ip after heavy status = %d, want 429", rec.Code)
		}
		if gotInfo.Key != "" || gotInfo.Cost != 1 || gotInfo.RetryAfter != time.Second || gotRetryHeader != "1" {
			t.Fatalf("unexpected Reject/header: info=%+v, Retry-After=%q", gotInfo, gotRetryHeader)
		}

		// 2. ("", 0) 即使该 IP 已满，依然直接跳过限流
		if rec := doMode("198.51.100.30:1000", "skip"); rec.Code != http.StatusOK {
			t.Fatalf("skip mode status = %d, want 200", rec.Code)
		}

		// 3. ("tenant-a", 0) 自动按 cost=1 计费，与 IP 独立
		if rec := doMode("198.51.100.30:1000", "tenant-default"); rec.Code != http.StatusOK {
			t.Fatalf("tenant-default 1st status = %d, want 200", rec.Code)
		}
		if rec := doMode("198.51.100.30:1000", "tenant-default"); rec.Code != http.StatusOK {
			t.Fatalf("tenant-default 2nd status = %d, want 200", rec.Code)
		}
		if rec := doMode("198.51.100.30:1000", "tenant-default"); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("tenant-default 3rd status = %d, want 429", rec.Code)
		}
		if gotInfo.Key != "tenant-a" || gotInfo.Cost != 1 {
			t.Fatalf("tenant Reject = %+v, want Key=tenant-a Cost=1", gotInfo)
		}

		// 4. 负 cost 与超 burst 均 Fail-Closed：不输出 Retry-After 与矛盾配额头，且不受非法 IP 影响
		for _, tc := range []struct {
			ip, mode string
			wantKey  string
			wantCost int
		}{
			{"198.51.100.31:1000", "negative", "tenant-a", -1},
			{"198.51.100.31:1000", "over-burst", "tenant-a", 3},
			{"not-an-ip", "ip-negative", "", -1},
		} {
			gotInfo = limiter.Reject{}
			gotRetryHeader = "sentinel"
			rec := doMode(tc.ip, tc.mode)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("%s status = %d, want 429", tc.mode, rec.Code)
			}
			if gotInfo.Key != tc.wantKey || gotInfo.Cost != tc.wantCost || gotInfo.RetryAfter != 0 || gotRetryHeader != "" {
				t.Fatalf("%s unexpected Reject/header: info=%+v (want Key=%q Cost=%d RetryAfter=0), header=%q",
					tc.mode, gotInfo, tc.wantKey, tc.wantCost, gotRetryHeader)
			}
			if rec.Header().Get("RateLimit") != "" || rec.Header().Get("RateLimit-Policy") != "" {
				t.Fatalf("%s emitted contradictory RateLimit headers: %v", tc.mode, rec.Header())
			}
		}

		// 默认拒绝路径（Reject == nil）在非法 cost 下直接返回 429
		defaultRejectApp := newTestApp(limiter.Config{
			Limit:   2,
			Window:  time.Second,
			Headers: true,
			Key:     func(*mie.Ctx) (string, int) { return "", -1 },
		})
		if rec := doReq(defaultRejectApp, "not-an-ip"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("RateLimit") != "" {
			t.Fatalf("default reject invalid cost = (code=%d, RL=%q), want (429, empty)", rec.Code, rec.Header().Get("RateLimit"))
		}
	})
}

func TestCanceledContextAndInvalidIP(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(limiter.Config{Limit: 1, Window: time.Second})

		// 已取消请求直接退出，不消耗配额
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/ping", nil).WithContext(ctx)
		req.RemoteAddr = "198.51.100.40:1000"
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)

		// 紧接着正常请求应仍能拿到完整配额（200）
		if rec := doReq(a, "198.51.100.40:1000"); rec.Code != http.StatusOK {
			t.Fatalf("request after canceled ctx status = %d, want 200", rec.Code)
		}

		// 非法 IP 解析失败保守放行
		if rec := doReq(a, "not-an-ip"); rec.Code != http.StatusOK {
			t.Fatalf("invalid RemoteAddr status = %d, want 200", rec.Code)
		}
	})
}

func TestHeaderSliceIsolationAndMaxWindowPolicy(t *testing.T) {
	t.Parallel()
	a := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	a.Use(limiter.New(limiter.Config{Limit: 100, Window: time.Minute, Headers: true}))
	a.Get("/mutate", func(c *mie.Ctx, _ struct{}) error {
		wh := c.W.Header()
		origRL := wh[mie.HeaderRateLimit][0]
		wh[mie.HeaderRateLimitPolicy][0] = "poisoned"
		wh[mie.HeaderRateLimitPolicy] = append(wh[mie.HeaderRateLimitPolicy], "extra")
		if wh[mie.HeaderRateLimit][0] != origRL {
			t.Errorf("append to RateLimit-Policy overwrote RateLimit: got %q, want %q", wh[mie.HeaderRateLimit][0], origRL)
		}
		wh[mie.HeaderRateLimit][0] = "poisoned"
		return nil
	})
	a.Get("/clean", func(*mie.Ctx, struct{}) error { return nil })

	req1 := httptest.NewRequest(http.MethodGet, "/mutate", nil)
	req1.RemoteAddr = "198.51.100.60:1000"
	a.ServeHTTP(httptest.NewRecorder(), req1)

	req2 := httptest.NewRequest(http.MethodGet, "/clean", nil)
	req2.RemoteAddr = "198.51.100.60:1000"
	rec2 := httptest.NewRecorder()
	a.ServeHTTP(rec2, req2)
	if got := rec2.Header().Get("RateLimit-Policy"); got != `"default";q=100;w=60` {
		t.Fatalf("RateLimit-Policy polluted = %q, want %q", got, `"default";q=100;w=60`)
	}

	// 验证 429 + Headers: true 下 [3]string 各头切片彼此隔离（append RateLimit 不覆盖 Retry-After）
	rejApp := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	rejApp.Use(limiter.New(limiter.Config{
		Limit:   1,
		Window:  time.Minute,
		Headers: true,
		Reject: func(c *mie.Ctx, _ limiter.Reject) error {
			wh := c.W.Header()
			origRL, origRA := wh[mie.HeaderRateLimit][0], wh[mie.HeaderRetryAfter][0]
			wh[mie.HeaderRateLimitPolicy] = append(wh[mie.HeaderRateLimitPolicy], "extra")
			wh[mie.HeaderRateLimit] = append(wh[mie.HeaderRateLimit], "extra")
			if wh[mie.HeaderRateLimit][0] != origRL || wh[mie.HeaderRetryAfter][0] != origRA {
				t.Errorf("429 header slice leaked: RL=%q/%q RA=%q/%q", wh[mie.HeaderRateLimit][0], origRL, wh[mie.HeaderRetryAfter][0], origRA)
			}
			return limiter.ErrLimited
		},
	}))
	rejApp.Get("/ping", func(*mie.Ctx, struct{}) error { return nil })
	doReq(rejApp, "198.51.100.62:1000")
	if rec := doReq(rejApp, "198.51.100.62:1000"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("429 isolation req status = %d, want 429", rec.Code)
	}

	// 验证大 Window（接近 MaxInt64）下 RateLimit-Policy 的 w 不发生 int64 溢出
	maxWinApp := newTestApp(limiter.Config{
		Limit:   1000,
		Window:  time.Duration(math.MaxInt64),
		Burst:   1,
		Headers: true,
	})
	recMax := doReq(maxWinApp, "198.51.100.61:1000")
	if got := recMax.Header().Get("RateLimit-Policy"); got != `"default";q=1000;w=9223372037` {
		t.Fatalf("max-window RateLimit-Policy = %q, want %q", got, `"default";q=1000;w=9223372037`)
	}
}

func TestMiddlewareHeadersConcurrent(t *testing.T) {
	t.Parallel()
	a := newTestApp(limiter.Config{Limit: 1000, Window: time.Minute, Headers: true})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				rec := doReq(a, "198.51.100.70:1000")
				if rec.Code != http.StatusOK {
					t.Errorf("concurrent status = %d, want 200", rec.Code)
				}
				if got := rec.Header().Get("RateLimit-Policy"); got != `"default";q=1000;w=60` {
					t.Errorf("concurrent RateLimit-Policy = %q", got)
				}
			}
		})
	}
	wg.Wait()
}

func TestCustomKeyAndIPIsolated(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(limiter.Config{
			Limit:  1,
			Window: time.Minute,
			Key: func(c *mie.Ctx) (string, int) {
				if k := c.R.Header.Get("X-Key"); k != "" {
					return k, 1
				}
				return "", 1
			},
		})

		do := func(ip, key string) int {
			req := httptest.NewRequest(http.MethodGet, "/ping", nil)
			req.RemoteAddr = ip
			if key != "" {
				req.Header.Set("X-Key", key)
			}
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, req)
			return rec.Code
		}

		// "demo" ASCII = [100,101,109,111] = IPv4 100.101.109.111，独立种子下互不碰撞
		if code := do("198.51.100.1:1000", "demo"); code != http.StatusOK {
			t.Fatalf("key demo 1st = %d, want 200", code)
		}
		if code := do("100.101.109.111:1000", ""); code != http.StatusOK {
			t.Fatalf("ip 100.101.109.111 1st = %d, want 200 (collided with key demo)", code)
		}
		if code := do("198.51.100.1:1000", "demo"); code != http.StatusTooManyRequests {
			t.Fatalf("key demo 2nd = %d, want 429", code)
		}
		if code := do("100.101.109.111:1000", ""); code != http.StatusTooManyRequests {
			t.Fatalf("ip 100.101.109.111 2nd = %d, want 429", code)
		}

		// "tenant-a" ASCII = 7465:6e61:6e74:2d61 = IPv6 /64 前缀，独立种子下互不碰撞
		if code := do("198.51.100.1:1000", "tenant-a"); code != http.StatusOK {
			t.Fatalf("key tenant-a 1st = %d, want 200", code)
		}
		if code := do("[7465:6e61:6e74:2d61::1]:1000", ""); code != http.StatusOK {
			t.Fatalf("ipv6 7465:6e61:6e74:2d61::1 1st = %d, want 200 (collided with key tenant-a)", code)
		}
		if code := do("198.51.100.1:1000", "tenant-a"); code != http.StatusTooManyRequests {
			t.Fatalf("key tenant-a 2nd = %d, want 429", code)
		}
		if code := do("[7465:6e61:6e74:2d61::1]:1000", ""); code != http.StatusTooManyRequests {
			t.Fatalf("ipv6 7465:6e61:6e74:2d61::1 2nd = %d, want 429", code)
		}
	})
}

func TestMiddlewareConcurrentBurstExact(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := newTestApp(limiter.Config{Limit: 10, Burst: 10, Window: time.Minute})
		var allowed, rejected atomic.Int64
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				for range 4 {
					switch code := doReq(a, "198.51.100.71:1000").Code; code {
					case http.StatusOK:
						allowed.Add(1)
					case http.StatusTooManyRequests:
						rejected.Add(1)
					default:
						t.Errorf("unexpected status = %d", code)
					}
				}
			})
		}
		wg.Wait()
		if gotOK, got429 := allowed.Load(), rejected.Load(); gotOK != 10 || got429 != 54 {
			t.Fatalf("concurrent burst = (200:%d, 429:%d), want (200:10, 429:54)", gotOK, got429)
		}
	})
}

func ExampleNew() {
	app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	app.Use(limiter.New(limiter.Config{
		Limit:   2,
		Window:  time.Minute,
		Headers: true,
	}))
	app.Get("/ping", func(*mie.Ctx, struct{}) error { return nil })

	for range 3 {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.RemoteAddr = "198.51.100.1:12345"
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		fmt.Println(rec.Code, rec.Header().Get("RateLimit"))
	}
	// Output:
	// 200 "default";r=1;t=30
	// 200 "default";r=0;t=60
	// 429 "default";r=0;t=60
}

func BenchmarkMiddlewareSilent(b *testing.B) {
	a := newTestApp(limiter.Config{Limit: 1_000_000_000, Window: time.Second})
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = "198.51.100.99:12345"
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		a.ServeHTTP(w, req)
	}
}

func BenchmarkMiddlewareHeaders(b *testing.B) {
	a := newTestApp(limiter.Config{Limit: 1_000_000_000, Window: time.Second, Headers: true})
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = "198.51.100.99:12345"
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		a.ServeHTTP(w, req)
	}
}

func BenchmarkMiddlewareRejected(b *testing.B) {
	a := newTestApp(limiter.Config{Limit: 1, Window: time.Hour})
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = "198.51.100.99:12345"
	w := &benchWriter{header: make(http.Header, 4)}
	a.ServeHTTP(w, req) // 消耗掉唯一配额，确保后续 100% 走 429 路径

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		a.ServeHTTP(w, req)
	}
}

func BenchmarkMiddlewareCustomKey(b *testing.B) {
	a := newTestApp(limiter.Config{
		Limit:  1_000_000_000,
		Window: time.Second,
		Key:    func(*mie.Ctx) (string, int) { return "tenant-42", 1 },
	})
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = "198.51.100.99:12345"
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		a.ServeHTTP(w, req)
	}
}

func BenchmarkMiddlewareRejectedHeaders(b *testing.B) {
	a := newTestApp(limiter.Config{Limit: 1, Window: time.Hour, Headers: true})
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.RemoteAddr = "198.51.100.99:12345"
	w := &benchWriter{header: make(http.Header, 4)}
	a.ServeHTTP(w, req) // 消耗掉唯一配额，确保后续 100% 走带头 429 路径

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		a.ServeHTTP(w, req)
	}
}

func BenchmarkMiddlewareParallel(b *testing.B) {
	a := newTestApp(limiter.Config{Limit: 1_000_000_000, Window: time.Second})
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.RemoteAddr = "198.51.100.99:12345"
		w := &benchWriter{header: make(http.Header, 4)}
		for pb.Next() {
			clear(w.header)
			a.ServeHTTP(w, req)
		}
	})
}
