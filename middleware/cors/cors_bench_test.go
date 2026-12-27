package cors_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/baagod/mie"
	"github.com/baagod/mie/middleware/cors"
)

type benchWriter struct {
	header http.Header
	code   int
}

func (w *benchWriter) Header() http.Header         { return w.header }
func (w *benchWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *benchWriter) WriteHeader(statusCode int)  { w.code = statusCode }

func newBenchApp(cfg cors.Config) *mie.App {
	app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	app.Use(cors.New(cfg))
	app.Get("/items", func(c *mie.Ctx, _ struct{}) error {
		return nil
	})
	return app
}

func BenchmarkActualWildcard(b *testing.B) {
	app := newBenchApp(cors.Config{AllowOrigins: []string{"*"}})
	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		app.ServeHTTP(w, req)
	}
}

func BenchmarkActualExactOrigin(b *testing.B) {
	app := newBenchApp(cors.Config{
		AllowOrigins:     []string{"https://app.example.com"},
		AllowCredentials: true,
	})
	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		app.ServeHTTP(w, req)
	}
}

func BenchmarkActualSubdomainOrigin(b *testing.B) {
	app := newBenchApp(cors.Config{
		AllowOrigins: []string{"https://**.example.com"},
	})
	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.Header.Set("Origin", "https://a.b.example.com")
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		app.ServeHTTP(w, req)
	}
}

func BenchmarkPreflightHit(b *testing.B) {
	app := newBenchApp(cors.Config{
		AllowOrigins:     []string{"https://app.example.com"},
		AllowHeaders:     []string{"Content-Type", "X-Token", "X-Request-Id"},
		AllowCredentials: true,
		MaxAge:           600,
	})
	req := httptest.NewRequest(http.MethodOptions, "/items", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type, x-token, x-request-id")
	w := &benchWriter{header: make(http.Header, 8)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		app.ServeHTTP(w, req)
	}
}

func BenchmarkPreflightReject(b *testing.B) {
	app := newBenchApp(cors.Config{
		AllowOrigins: []string{"https://app.example.com"},
	})
	req := httptest.NewRequest(http.MethodOptions, "/items", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	w := &benchWriter{header: make(http.Header, 4)}

	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		app.ServeHTTP(w, req)
	}
}
