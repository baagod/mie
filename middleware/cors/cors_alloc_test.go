//go:build !race

package cors_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/baagod/mie/middleware/cors"
)

// 依赖 testing.AllocsPerRun 穿过 sync.Pool，-race 下池会随机丢弃放回对象导致抖动，故仅在非 race 模式运行。
func TestActualRequestAllocBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("skip alloc guard in short mode")
	}
	cases := []struct {
		name string
		cfg  cors.Config
	}{
		{"wildcard", cors.Config{AllowOrigins: []string{"*"}}},
		{"wildcard+expose", cors.Config{AllowOrigins: []string{"*"}, ExposeHeaders: []string{"X-Trace"}}},
		{"exact+creds+expose", cors.Config{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowCredentials: true,
			ExposeHeaders:    []string{"X-Trace"},
		}},
		{"subdomain+creds", cors.Config{
			AllowOrigins:     []string{"https://**.example.com"},
			AllowCredentials: true,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := newBenchApp(tc.cfg)
			req := httptest.NewRequest(http.MethodGet, "/items", nil)
			req.Header.Set("Origin", "https://app.example.com")
			w := &benchWriter{header: make(http.Header, 8)}

			allocs := testing.AllocsPerRun(200, func() {
				clear(w.header)
				app.ServeHTTP(w, req)
			})
			if allocs > 1 {
				t.Fatalf("allocs/op = %.1f, want <= 1", allocs)
			}
		})
	}
}
