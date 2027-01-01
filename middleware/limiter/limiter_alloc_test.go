//go:build !race

package limiter_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/baagod/mie"
	"github.com/baagod/mie/middleware/limiter"
)

// 依赖 testing.AllocsPerRun 穿过 sync.Pool，-race 下池会随机丢弃放回对象导致抖动，故仅在非 race 模式运行。
func TestMiddlewareAllocBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("skip alloc guard in short mode")
	}

	cases := []struct {
		name      string
		cfg       limiter.Config
		maxAllocs float64
	}{
		{
			name:      "silent",
			cfg:       limiter.Config{Limit: 1_000_000_000, Window: time.Second},
			maxAllocs: 0,
		},
		{
			name:      "headers",
			cfg:       limiter.Config{Limit: 1_000_000_000, Window: time.Second, Headers: true},
			maxAllocs: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newTestApp(tc.cfg)
			req := httptest.NewRequest(http.MethodGet, "/ping", nil)
			req.RemoteAddr = "198.51.100.99:12345"
			w := &benchWriter{header: make(http.Header, 4)}

			allocs := testing.AllocsPerRun(200, func() {
				clear(w.header)
				app.ServeHTTP(w, req)
			})
			if allocs > tc.maxAllocs {
				t.Fatalf("allocs/op = %.1f, want <= %.1f", allocs, tc.maxAllocs)
			}
			if tc.cfg.Headers {
				for _, key := range []string{mie.HeaderRateLimitPolicy, mie.HeaderRateLimit} {
					if got := w.header[key]; len(got) != 1 || cap(got) != 1 {
						t.Fatalf("%s slice len=%d cap=%d, want len=1 cap=1", key, len(got), cap(got))
					}
				}
			}
		})
	}
}
