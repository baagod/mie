package cors_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/baagod/mie"
	"github.com/baagod/mie/middleware/cors"
	"github.com/baagod/mie/middleware/csrf"
)

func assertPanics(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("%s: expected panic, got nil", name)
		}
	}()
	fn()
}

func newTestApp(mw mie.HandlerFunc[struct{}, error]) *mie.App {
	app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
	app.Use(mw)
	app.Get("/items", func(c *mie.Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusOK)
		return nil
	})
	app.Handle(http.MethodOptions, "/items", func(c *mie.Ctx, _ struct{}) error {
		c.W.Header().Set("X-Options-Handler", "hit")
		c.W.WriteHeader(http.StatusNoContent)
		return nil
	})
	return app
}

func doReq(app *mie.App, method, path string, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for i := 0; i < len(hdrs); i += 2 {
		req.Header.Add(hdrs[i], hdrs[i+1])
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec
}

func TestNewStartupPanics(t *testing.T) {
	cases := []struct {
		name string
		cfg  cors.Config
	}{
		{"empty config", cors.Config{}},
		{"empty origin entry", cors.Config{AllowOrigins: []string{""}}},
		{"null origin", cors.Config{AllowOrigins: []string{"null"}}},
		{"star followed by null", cors.Config{AllowOrigins: []string{"*", "null"}}},
		{"star followed by invalid", cors.Config{AllowOrigins: []string{"*", "https://example.com/"}}},
		{"star combined with exact origin", cors.Config{AllowOrigins: []string{"*", "https://a.com"}}},
		{"exact origin followed by star", cors.Config{AllowOrigins: []string{"https://a.com", "*"}}},
		{"star combined with AllowOriginFunc", cors.Config{AllowOrigins: []string{"*"}, AllowOriginFunc: func(*mie.Ctx, string) bool { return true }}},
		{"invalid exact origin", cors.Config{AllowOrigins: []string{"https://example.com/path"}}},
		{"trailing colon origin", cors.Config{AllowOrigins: []string{"https://example.com:"}}},
		{"invalid wildcard", cors.Config{AllowOrigins: []string{"https://*.*.example.com"}}},
		{"credentials with star origin", cors.Config{AllowOrigins: []string{"*"}, AllowCredentials: true}},
		{"credentials with star method", cors.Config{AllowOrigins: []string{"https://a.com"}, AllowMethods: []string{"*"}, AllowCredentials: true}},
		{"credentials with star allow header", cors.Config{AllowOrigins: []string{"https://a.com"}, AllowHeaders: []string{"*"}, AllowCredentials: true}},
		{"credentials with star expose header", cors.Config{AllowOrigins: []string{"https://a.com"}, ExposeHeaders: []string{"*"}, AllowCredentials: true}},
		{"empty method", cors.Config{AllowOrigins: []string{"*"}, AllowMethods: []string{""}}},
		{"empty allow header", cors.Config{AllowOrigins: []string{"*"}, AllowHeaders: []string{""}}},
		{"empty expose header", cors.Config{AllowOrigins: []string{"*"}, ExposeHeaders: []string{""}}},
	}

	for _, tc := range cases {
		assertPanics(t, tc.name, func() {
			cors.New(tc.cfg)
		})
	}

	// 仅配 AllowOriginFunc + AllowCredentials: true 合法，不应 panic。
	_ = cors.New(cors.Config{
		AllowOriginFunc:  func(*mie.Ctx, string) bool { return true },
		AllowCredentials: true,
	})
}

func TestPreflightMatrix(t *testing.T) {
	t.Run("default 7 methods including QUERY", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowHeaders:     []string{"Content-Type", "X-Token"},
			AllowCredentials: true,
			MaxAge:           600,
		}))

		for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "QUERY"} {
			rec := doReq(app, http.MethodOptions, "/items",
				"Origin", "https://app.example.com",
				"Access-Control-Request-Method", m,
				"Access-Control-Request-Headers", "x-token, Content-Type",
			)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("method %s: status = %d, want 204", m, rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("method %s: unexpected body %q", m, rec.Body.String())
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
				t.Fatalf("method %s: ACAO = %q", m, got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
				t.Fatalf("method %s: ACAC = %q", m, got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Token" {
				t.Fatalf("method %s: ACAH = %q", m, got)
			}
			if got := rec.Header().Get("Access-Control-Max-Age"); got != "600" {
				t.Fatalf("method %s: ACMA = %q", m, got)
			}
			if got := rec.Header().Values("Vary"); len(got) != 0 {
				t.Fatalf("method %s: preflight must not emit Vary, got %v", m, got)
			}
			if rec.Header().Get("X-Options-Handler") != "" {
				t.Fatalf("method %s: preflight must not reach business handler", m)
			}
		}
	})

	t.Run("custom narrowed, deduplicated, and wildcard AllowMethods", func(t *testing.T) {
		appNarrow := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://app.example.com"},
			AllowMethods: []string{"GET", "GET", "POST"},
		}))
		recReject := doReq(appNarrow, http.MethodOptions, "/items",
			"Origin", "https://app.example.com",
			"Access-Control-Request-Method", "DELETE",
		)
		if recReject.Code != http.StatusNoContent || recReject.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("rejected preflight must return silent 204, got code=%d ACAO=%q", recReject.Code, recReject.Header().Get("Access-Control-Allow-Origin"))
		}

		recDedup := doReq(appNarrow, http.MethodOptions, "/items",
			"Origin", "https://app.example.com",
			"Access-Control-Request-Method", "GET",
		)
		if got := recDedup.Header().Get("Access-Control-Allow-Methods"); got != "GET, POST" {
			t.Fatalf("ACAM = %q, want %q", got, "GET, POST")
		}

		appWild := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://app.example.com"},
			AllowMethods: []string{"*"},
		}))
		recWild := doReq(appWild, http.MethodOptions, "/items",
			"Origin", "https://app.example.com",
			"Access-Control-Request-Method", "MKCOL",
		)
		if recWild.Code != http.StatusNoContent || recWild.Header().Get("Access-Control-Allow-Methods") != "*" {
			t.Fatalf("wildcard method: status=%d ACAM=%q", recWild.Code, recWild.Header().Get("Access-Control-Allow-Methods"))
		}
	})

	t.Run("empty AllowHeaders rejects ACRH and uppercase ACRH hits EqualFold", func(t *testing.T) {
		appEmpty := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://app.example.com"},
		}))
		recEmpty := doReq(appEmpty, http.MethodOptions, "/items",
			"Origin", "https://app.example.com",
			"Access-Control-Request-Method", "POST",
			"Access-Control-Request-Headers", "content-type",
		)
		if recEmpty.Code != http.StatusNoContent || recEmpty.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("expected silent 204 rejection, got status=%d ACAO=%q", recEmpty.Code, recEmpty.Header().Get("Access-Control-Allow-Origin"))
		}

		appFold := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://app.example.com"},
			AllowHeaders: []string{"Content-Type", "X-Token", "x-token"},
		}))
		recFold := doReq(appFold, http.MethodOptions, "/items",
			"Origin", "https://app.example.com",
			"Access-Control-Request-Method", http.MethodPost,
			"Access-Control-Request-Headers", "CONTENT-TYPE, X-Token",
		)
		if got := recFold.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type, X-Token" {
			t.Fatalf("ACAH=%q, want %q", got, "Content-Type, X-Token")
		}
	})

	t.Run("wildcard AllowHeaders excludes Authorization unless explicitly listed", func(t *testing.T) {
		appNoAuth := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"*"},
			AllowHeaders: []string{"*"},
		}))

		rec1 := doReq(appNoAuth, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "POST",
			"Access-Control-Request-Headers", "X-Custom",
		)
		if rec1.Header().Get("Access-Control-Allow-Headers") != "*" {
			t.Fatalf("ACAH = %q, want *", rec1.Header().Get("Access-Control-Allow-Headers"))
		}

		for _, acrh := range []string{"Authorization", "authorization", "AUTHORIZATION", "X-Custom, Authorization"} {
			rec := doReq(appNoAuth, http.MethodOptions, "/items",
				"Origin", "https://any.example",
				"Access-Control-Request-Method", "POST",
				"Access-Control-Request-Headers", acrh,
			)
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("wildcard AllowHeaders without Authorization must reject %q", acrh)
			}
		}

		appWithAuth := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"*"},
			AllowHeaders: []string{"*", "Authorization"},
		}))
		rec3 := doReq(appWithAuth, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "POST",
			"Access-Control-Request-Headers", "Authorization",
		)
		if rec3.Header().Get("Access-Control-Allow-Headers") != "*, Authorization" {
			t.Fatalf("ACAH = %q, want '*, Authorization'", rec3.Header().Get("Access-Control-Allow-Headers"))
		}

		appMixedNoAuth := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"*"},
			AllowHeaders: []string{"*", "X-Custom"},
		}))
		rec4 := doReq(appMixedNoAuth, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "POST",
			"Access-Control-Request-Headers", "X-Other",
		)
		if rec4.Header().Get("Access-Control-Allow-Headers") != "*" {
			t.Fatalf("ACAH = %q, want *", rec4.Header().Get("Access-Control-Allow-Headers"))
		}
		rec5 := doReq(appMixedNoAuth, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "POST",
			"Access-Control-Request-Headers", "Authorization",
		)
		if rec5.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("wildcard AllowHeaders with non-Auth extra header must still reject Authorization")
		}
	})

	t.Run("multi-line ACRH and >64 items DoS cap", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"*"},
			AllowHeaders: []string{"X-A", "X-B"},
		}))

		rec := doReq(app, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "GET",
			"Access-Control-Request-Headers", "\tx-b\t",
			"Access-Control-Request-Headers", "  X-A , ",
		)
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("multi-line ACRH with tab OWS should pass")
		}

		rec64 := doReq(app, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "GET",
			"Access-Control-Request-Headers", strings.Repeat("x-a,", 63)+"x-a",
		)
		if rec64.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("exactly 64 ACRH items must pass")
		}

		for _, tc := range []struct {
			name string
			acrh string
		}{
			{"65 items", strings.Repeat("x-a,", 64) + "x-a"},
			{">64 empty comma segments", strings.Repeat(",", 65)},
		} {
			recDoS := doReq(app, http.MethodOptions, "/items",
				"Origin", "https://any.example",
				"Access-Control-Request-Method", "GET",
				"Access-Control-Request-Headers", tc.acrh,
			)
			if recDoS.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("%s must be rejected", tc.name)
			}
		}

		// 跨多行累计超 64 项（33 + 33 = 66）同样必须拒绝
		line33 := strings.Repeat("x-a,", 32) + "x-a"
		recMultiDoS := doReq(app, http.MethodOptions, "/items",
			"Origin", "https://any.example",
			"Access-Control-Request-Method", "GET",
			"Access-Control-Request-Headers", line33,
			"Access-Control-Request-Headers", line33,
		)
		if recMultiDoS.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("multi-line 66 ACRH items must be rejected")
		}
	})

	t.Run("MaxAge three states", func(t *testing.T) {
		for _, tc := range []struct {
			maxAge int
			want   string
		}{
			{0, ""},
			{-1, "0"},
			{300, "300"},
		} {
			app := newTestApp(cors.New(cors.Config{
				AllowOrigins: []string{"*"},
				MaxAge:       tc.maxAge,
			}))
			rec := doReq(app, http.MethodOptions, "/items",
				"Origin", "https://a.com",
				"Access-Control-Request-Method", "GET",
			)
			if got := rec.Header().Get("Access-Control-Max-Age"); got != tc.want {
				t.Errorf("MaxAge=%d: got %q, want %q", tc.maxAge, got, tc.want)
			}
		}
	})

	t.Run("allow null under star and reject empty, multiple, or unlisted origins", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"*"},
		}))

		// Fetch §4.9: non-credential "*" allows Origin: null on preflight consistently with actual requests
		recNullStar := doReq(app, http.MethodOptions, "/items",
			"Origin", "null",
			"Access-Control-Request-Method", "GET",
		)
		if recNullStar.Code != http.StatusNoContent || recNullStar.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("null origin under '*' preflight must return ACAO=*, got code=%d ACAO=%q", recNullStar.Code, recNullStar.Header().Get("Access-Control-Allow-Origin"))
		}

		// empty Origin, duplicate Origin, duplicate ACRM all rejected silently
		for _, tc := range []struct {
			name string
			hdrs []string
		}{
			{"empty origin under '*'", []string{"Origin", "", "Access-Control-Request-Method", "GET"}},
			{"duplicate Origin headers", []string{"Origin", "https://a.com", "Origin", "https://b.com", "Access-Control-Request-Method", "GET"}},
			{"duplicate ACRM headers", []string{"Origin", "https://a.com", "Access-Control-Request-Method", "GET", "Access-Control-Request-Method", "POST"}},
		} {
			rec := doReq(app, http.MethodOptions, "/items", tc.hdrs...)
			if rec.Code != http.StatusNoContent || rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("%s must be rejected", tc.name)
			}
		}

		// non-wildcard strictly rejects null origin without calling AllowOriginFunc
		called := false
		appStrict := newTestApp(cors.New(cors.Config{
			AllowOriginFunc: func(*mie.Ctx, string) bool {
				called = true
				return true
			},
		}))
		recNullStrict := doReq(appStrict, http.MethodOptions, "/items",
			"Origin", "null",
			"Access-Control-Request-Method", "GET",
		)
		if recNullStrict.Code != http.StatusNoContent || recNullStrict.Header().Get("Access-Control-Allow-Origin") != "" || called {
			t.Fatalf("non-wildcard must reject null origin without calling AllowOriginFunc")
		}
		for _, rec := range []*httptest.ResponseRecorder{
			doReq(appStrict, http.MethodOptions, "/items", "Origin", "", "Access-Control-Request-Method", "GET"),
			doReq(appStrict, http.MethodGet, "/items", "Origin", ""),
		} {
			if rec.Header().Get("Access-Control-Allow-Origin") != "" || called {
				t.Fatalf("non-wildcard must reject explicit empty Origin without calling AllowOriginFunc")
			}
		}

		// empty ACRM rejected even under AllowMethods: ["*"]
		appStarMethod := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"*"},
			AllowMethods: []string{"*"},
		}))
		recEmptyACRM := doReq(appStarMethod, http.MethodOptions, "/items",
			"Origin", "https://a.com",
			"Access-Control-Request-Method", "",
		)
		if recEmptyACRM.Code != http.StatusNoContent || recEmptyACRM.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("empty ACRM must be rejected even under wildcard AllowMethods")
		}
	})

	t.Run("non-preflight OPTIONS passes through without Vary: Origin", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://app.example.com"},
		}))

		rec := doReq(app, http.MethodOptions, "/items", "Origin", "https://app.example.com")
		if rec.Header().Get("X-Options-Handler") != "hit" {
			t.Fatalf("non-preflight OPTIONS must reach route handler")
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
			t.Fatalf("ACAO = %q", rec.Header().Get("Access-Control-Allow-Origin"))
		}
		if len(rec.Header().Values("Vary")) != 0 {
			t.Fatalf("non-preflight OPTIONS must not emit Vary, got %v", rec.Header().Values("Vary"))
		}

		// 无 Origin 但带 ACRM 的 OPTIONS 不是预检，必须透传业务路由
		recNoOrigin := doReq(app, http.MethodOptions, "/items", "Access-Control-Request-Method", http.MethodPost)
		if recNoOrigin.Header().Get("X-Options-Handler") != "hit" {
			t.Fatalf("OPTIONS without Origin must reach route handler")
		}
		if recNoOrigin.Header().Get("Access-Control-Allow-Origin") != "" || len(recNoOrigin.Header().Values("Vary")) != 0 {
			t.Fatalf("OPTIONS without Origin must not emit ACAO/Vary: %v", recNoOrigin.Header())
		}
	})
}

func TestActualRequestsAndVary(t *testing.T) {
	t.Run("wildcard emits ACAO:* and ExposeHeaders without Vary", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins:  []string{"*"},
			ExposeHeaders: []string{"X-Request-Id", "x-request-id"},
		}))
		rec := doReq(app, http.MethodGet, "/items", "Origin", "https://any.example")
		if rec.Code != http.StatusOK ||
			rec.Header().Get("Access-Control-Allow-Origin") != "*" ||
			rec.Header().Get("Access-Control-Expose-Headers") != "X-Request-Id" ||
			len(rec.Header().Values("Vary")) != 0 {
			t.Fatalf("unexpected response: status=%d headers=%v", rec.Code, rec.Header())
		}

		appWild := newTestApp(cors.New(cors.Config{
			AllowOrigins:  []string{"*"},
			ExposeHeaders: []string{"*"},
		}))
		recWild := doReq(appWild, http.MethodGet, "/items")
		if recWild.Header().Get("Access-Control-Allow-Origin") != "*" ||
			recWild.Header().Get("Access-Control-Expose-Headers") != "*" {
			t.Fatalf("unexpected headers: ACAO=%q ACEH=%q",
				recWild.Header().Get("Access-Control-Allow-Origin"),
				recWild.Header().Get("Access-Control-Expose-Headers"))
		}

		appDedup := newTestApp(cors.New(cors.Config{
			AllowOrigins:  []string{"*"},
			ExposeHeaders: []string{"X-Total", "x-total", "X-Page"},
		}))
		recDedup := doReq(appDedup, http.MethodGet, "/items")
		if got := recDedup.Header().Get("Access-Control-Expose-Headers"); got != "X-Total, X-Page" {
			t.Fatalf("ACEH=%q, want %q", got, "X-Total, X-Page")
		}

		appPlain := newTestApp(cors.New(cors.Config{AllowOrigins: []string{"*"}}))
		recPlain := doReq(appPlain, http.MethodGet, "/items", "Origin", "https://any.example")
		if recPlain.Header().Get("Access-Control-Allow-Origin") != "*" ||
			recPlain.Header().Get("Access-Control-Expose-Headers") != "" ||
			len(recPlain.Header().Values("Vary")) != 0 {
			t.Fatalf("plain wildcard unexpected headers: %v", recPlain.Header())
		}
	})

	t.Run("non-wildcard always appends Vary: Origin even without Origin or on miss", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://*.example.com"},
		}))

		for _, origin := range []string{"", "https://evil.com", "https://api.example.com"} {
			var hdrs []string
			if origin != "" {
				hdrs = []string{"Origin", origin}
			}
			rec := doReq(app, http.MethodGet, "/items", hdrs...)
			if !slices.Contains(rec.Header().Values("Vary"), "Origin") {
				t.Errorf("origin=%q: missing Vary: Origin, got %v", origin, rec.Header().Values("Vary"))
			}
			wantACAO := ""
			if origin == "https://api.example.com" {
				wantACAO = origin
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != wantACAO {
				t.Errorf("origin=%q: ACAO=%q, want %q", origin, got, wantACAO)
			}
		}

		recDup := doReq(app, http.MethodGet, "/items",
			"Origin", "https://api.example.com",
			"Origin", "https://evil.com",
		)
		if !slices.Contains(recDup.Header().Values("Vary"), "Origin") {
			t.Errorf("duplicate Origin on actual request: missing Vary: Origin")
		}
		if got := recDup.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("duplicate Origin on actual request: ACAO=%q, want empty", got)
		}
	})

	t.Run("incremental Vary preserves existing Vary and deduplicates * or Origin", func(t *testing.T) {
		for _, existing := range []struct {
			initial string
			want    []string
		}{
			{"Accept-Encoding", []string{"Accept-Encoding", "Origin"}},
			{"Accept-Encoding, Origin", []string{"Accept-Encoding, Origin"}},
			{"Accept-Encoding, origin", []string{"Accept-Encoding, origin"}},
			{"*", []string{"*"}},
		} {
			app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
			app.Use(func(c *mie.Ctx, _ struct{}) error {
				c.W.Header().Add("Vary", existing.initial)
				return c.Next()
			})
			app.Use(cors.New(cors.Config{
				AllowOrigins: []string{"https://app.example.com"},
			}))
			app.Get("/items", func(c *mie.Ctx, _ struct{}) error {
				c.W.WriteHeader(http.StatusNoContent)
				return nil
			})

			rec := doReq(app, http.MethodGet, "/items", "Origin", "https://app.example.com")
			if got := rec.Header().Values("Vary"); !slices.Equal(got, existing.want) {
				t.Errorf("initial=%q: Vary=%v, want %v", existing.initial, got, existing.want)
			}
		}
	})

	t.Run("AllowOriginFunc static short-circuit, null skip, and path-aware allow", func(t *testing.T) {
		called := 0
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins: []string{"https://static.example.com"},
			AllowOriginFunc: func(c *mie.Ctx, o string) bool {
				called++
				return c.R.URL.Path == "/items" && o == "https://dynamic.example.com"
			},
		}))

		// static hit and null origin must not invoke callback
		doReq(app, http.MethodGet, "/items", "Origin", "https://static.example.com")
		if called != 0 {
			t.Fatalf("static match must short-circuit callback, called=%d", called)
		}
		doReq(app, http.MethodGet, "/items", "Origin", "null")
		if called != 0 {
			t.Fatalf("null origin must not invoke callback, called=%d", called)
		}

		// dynamic match
		rec3 := doReq(app, http.MethodGet, "/items", "Origin", "https://dynamic.example.com")
		if called != 1 || rec3.Header().Get("Access-Control-Allow-Origin") != "https://dynamic.example.com" {
			t.Fatalf("dynamic match failed: called=%d ACAO=%q", called, rec3.Header().Get("Access-Control-Allow-Origin"))
		}

		// AllowOriginFunc 追加的 Vary（如按租户头判定）不得被覆盖
		appVary := newTestApp(cors.New(cors.Config{
			AllowOriginFunc: func(c *mie.Ctx, o string) bool {
				c.W.Header().Add("Vary", "X-Tenant-ID")
				return o == "https://tenant.example.com"
			},
		}))
		recVary := doReq(appVary, http.MethodGet, "/items", "Origin", "https://tenant.example.com")
		if got := recVary.Header().Values("Vary"); !slices.Equal(got, []string{"X-Tenant-ID", "Origin"}) {
			t.Fatalf("Vary = %v, want [X-Tenant-ID Origin]", got)
		}

		// 预检非法方法或非法请求头必须在纯内存阶段短路，不触发 AllowOriginFunc
		preCalled := 0
		appPre := newTestApp(cors.New(cors.Config{
			AllowMethods: []string{http.MethodGet},
			AllowHeaders: []string{"X-Allowed"},
			AllowOriginFunc: func(c *mie.Ctx, o string) bool {
				preCalled++
				return true
			},
		}))
		doReq(appPre, http.MethodOptions, "/items",
			"Origin", "https://probe.example",
			"Access-Control-Request-Method", http.MethodDelete,
		)
		doReq(appPre, http.MethodOptions, "/items",
			"Origin", "https://probe.example",
			"Access-Control-Request-Method", http.MethodGet,
			"Access-Control-Request-Headers", "X-Forbidden",
		)
		if preCalled != 0 {
			t.Fatalf("preflight disallowed method/header must not invoke AllowOriginFunc, called=%d", preCalled)
		}
	})
}

func TestFrameworkIntegrationAndConcurrency(t *testing.T) {
	t.Run("unregistered OPTIONS preflight returns 204 and 404 keeps CORS headers", func(t *testing.T) {
		app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
		app.Use(cors.New(cors.Config{
			AllowOrigins: []string{"https://app.example.com"},
		}))
		app.Post("/orders", func(c *mie.Ctx, _ struct{}) error {
			c.W.WriteHeader(http.StatusNoContent)
			return nil
		})

		// unregistered OPTIONS preflight -> 204 (not 405)
		recPre := doReq(app, http.MethodOptions, "/orders",
			"Origin", "https://app.example.com",
			"Access-Control-Request-Method", "POST",
		)
		if recPre.Code != http.StatusNoContent || recPre.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
			t.Fatalf("preflight: status=%d ACAO=%q", recPre.Code, recPre.Header().Get("Access-Control-Allow-Origin"))
		}

		// unregistered OPTIONS preflight rejected -> clean 204 without 405 Allow/Content-Type/nosniff residue
		recRej := doReq(app, http.MethodOptions, "/orders",
			"Origin", "https://evil.example",
			"Access-Control-Request-Method", "POST",
		)
		if recRej.Code != http.StatusNoContent ||
			recRej.Header().Get("Access-Control-Allow-Origin") != "" ||
			recRej.Header().Get("Allow") != "" ||
			recRej.Header().Get("Content-Type") != "" ||
			recRej.Header().Get("X-Content-Type-Options") != "" {
			t.Fatalf("rejected preflight: status=%d headers=%v", recRej.Code, recRej.Header())
		}

		// 404 preserves ACAO and Vary
		rec404 := doReq(app, http.MethodGet, "/missing", "Origin", "https://app.example.com")
		if rec404.Code != http.StatusNotFound ||
			rec404.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
			!slices.Contains(rec404.Header().Values("Vary"), "Origin") {
			t.Fatalf("404 response: status=%d headers=%v", rec404.Code, rec404.Header())
		}
	})

	t.Run("CORS outer + CSRF inner preserves ACAO on CSRF 403", func(t *testing.T) {
		app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
		app.Use(cors.New(cors.Config{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowCredentials: true,
		}))
		app.Use(csrf.New())
		app.Post("/submit", func(c *mie.Ctx, _ struct{}) error {
			c.W.WriteHeader(http.StatusNoContent)
			return nil
		})

		rec := doReq(app, http.MethodPost, "/submit",
			"Origin", "https://app.example.com",
			"Sec-Fetch-Site", "cross-site",
		)
		if rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
			t.Fatalf("CSRF 403 response: status=%d ACAO=%q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
		}
	})

	t.Run("concurrent preflight and actual requests under race detector", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowHeaders:     []string{"Content-Type", "X-Token"},
			ExposeHeaders:    []string{"X-Request-Id"},
			AllowCredentials: true,
			MaxAge:           600,
		}))

		var wg sync.WaitGroup
		for range 32 {
			wg.Go(func() {
				for range 50 {
					recPre := doReq(app, http.MethodOptions, "/items",
						"Origin", "https://app.example.com",
						"Access-Control-Request-Method", "POST",
						"Access-Control-Request-Headers", "content-type",
					)
					if recPre.Code != http.StatusNoContent {
						t.Errorf("preflight status=%d", recPre.Code)
					}
					recGet := doReq(app, http.MethodGet, "/items", "Origin", "https://app.example.com")
					if recGet.Code != http.StatusOK {
						t.Errorf("get status=%d", recGet.Code)
					}
				}
			})
		}
		wg.Wait()
	})
}

func TestHeaderSliceIsolation(t *testing.T) {
	t.Run("actual 3-index slices isolate Vary append and ACAO mutation within and across requests", func(t *testing.T) {
		app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
		app.Use(cors.New(cors.Config{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowCredentials: true,
			ExposeHeaders:    []string{"X-Request-Id"},
		}))
		app.Get("/mutate", func(c *mie.Ctx, _ struct{}) error {
			wh := c.W.Header()
			// 对 Vary/ACAO/ACAC 执行 append 均不得覆盖相邻响应头槽（依赖 cap==1）
			wh.Add(mie.HeaderVary, "Accept-Encoding")
			if got := wh.Get(mie.HeaderAccessControlAllowOrigin); got != "https://app.example.com" {
				t.Errorf("ACAO corrupted by Vary append: got %q", got)
			}
			wh.Add(mie.HeaderAccessControlAllowOrigin, "https://extra.invalid")
			wh.Add(mie.HeaderAccessControlAllowCredentials, "extra")
			// 就地改写 ACAO 不得污染同一请求的 ACAC/ACEH 或后续请求
			wh[mie.HeaderAccessControlAllowOrigin][0] = "https://tampered.invalid"
			c.W.WriteHeader(http.StatusOK)
			return nil
		})
		app.Get("/clean", func(c *mie.Ctx, _ struct{}) error {
			c.W.WriteHeader(http.StatusOK)
			return nil
		})

		rec1 := doReq(app, http.MethodGet, "/mutate", "Origin", "https://app.example.com")
		if rec1.Header().Get(mie.HeaderAccessControlAllowCredentials) != "true" ||
			rec1.Header().Get(mie.HeaderAccessControlExposeHeaders) != "X-Request-Id" {
			t.Fatalf("sibling header corrupted: ACAC=%q ACEH=%q",
				rec1.Header().Get(mie.HeaderAccessControlAllowCredentials),
				rec1.Header().Get(mie.HeaderAccessControlExposeHeaders))
		}
		if got := rec1.Header().Values(mie.HeaderVary); len(got) != 2 || got[0] != "Origin" || got[1] != "Accept-Encoding" {
			t.Fatalf("Vary=%v, want [Origin Accept-Encoding]", got)
		}

		rec2 := doReq(app, http.MethodGet, "/clean", "Origin", "https://app.example.com")
		if got := rec2.Header().Get(mie.HeaderAccessControlAllowOrigin); got != "https://app.example.com" {
			t.Fatalf("cross-request leak: ACAO=%q, want https://app.example.com", got)
		}
	})

	t.Run("actual wildcard with ExposeHeaders isolates mutation across requests", func(t *testing.T) {
		app := mie.New(mie.Config{Logger: slog.New(slog.DiscardHandler)})
		app.Use(cors.New(cors.Config{
			AllowOrigins:  []string{"*"},
			ExposeHeaders: []string{"X-Trace"},
		}))
		app.Get("/mutate", func(c *mie.Ctx, _ struct{}) error {
			wh := c.W.Header()
			wh.Add(mie.HeaderAccessControlAllowOrigin, "extra")
			wh[mie.HeaderAccessControlAllowOrigin][0] = "tampered"
			c.W.WriteHeader(http.StatusOK)
			return nil
		})
		app.Get("/clean", func(c *mie.Ctx, _ struct{}) error {
			c.W.WriteHeader(http.StatusOK)
			return nil
		})

		rec1 := doReq(app, http.MethodGet, "/mutate")
		if got := rec1.Header().Get(mie.HeaderAccessControlExposeHeaders); got != "X-Trace" {
			t.Fatalf("ACEH corrupted by ACAO append: %q", got)
		}

		rec2 := doReq(app, http.MethodGet, "/clean")
		if rec2.Header().Get(mie.HeaderAccessControlAllowOrigin) != "*" ||
			rec2.Header().Get(mie.HeaderAccessControlExposeHeaders) != "X-Trace" {
			t.Fatalf("cross-request leak: ACAO=%q ACEH=%q",
				rec2.Header().Get(mie.HeaderAccessControlAllowOrigin),
				rec2.Header().Get(mie.HeaderAccessControlExposeHeaders))
		}
	})

	t.Run("preflight 3-index slices isolate Add and mutation within and across requests", func(t *testing.T) {
		app := newTestApp(cors.New(cors.Config{
			AllowOrigins:     []string{"https://app.example.com"},
			AllowMethods:     []string{"GET", "POST"},
			AllowHeaders:     []string{"X-Token"},
			AllowCredentials: true,
			MaxAge:           600,
		}))

		req := httptest.NewRequest(http.MethodOptions, "/items", nil)
		req.Header.Set("Origin", "https://app.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "X-Token")

		preflightWant := map[string]string{
			"Access-Control-Allow-Origin":      "https://app.example.com",
			"Access-Control-Allow-Credentials": "true",
			"Access-Control-Allow-Methods":     "GET, POST",
			"Access-Control-Allow-Headers":     "X-Token",
			"Access-Control-Max-Age":           "600",
		}

		rec1 := httptest.NewRecorder()
		app.ServeHTTP(rec1, req)
		// 在 Add 前先确定性锁死每个预检头切片 cap==1（避开 map 随机遍历序导致兄弟槽先重分配而漏检）
		for k := range preflightWant {
			if gotCap := cap(rec1.Header()[k]); gotCap != 1 {
				t.Fatalf("preflight header %s cap = %d, want 1", k, gotCap)
			}
		}
		// 对任一预检响应头执行 Add 均不得覆写相邻响应头槽
		for k := range preflightWant {
			rec1.Header().Add(k, "EXTRA")
		}
		for k, want := range preflightWant {
			if got := rec1.Header().Get(k); got != want {
				t.Fatalf("preflight sibling header %s corrupted by Add: got %q, want %q", k, got, want)
			}
			rec1.Header()[k][0] = "MUTATED"
		}
		if got := req.Header.Get("Origin"); got != "https://app.example.com" {
			t.Fatalf("request Origin header mutated: got %q", got)
		}

		rec2 := httptest.NewRecorder()
		app.ServeHTTP(rec2, req)
		for k, want := range preflightWant {
			if got := rec2.Header().Get(k); got != want {
				t.Fatalf("second preflight %s polluted: got %q, want %q", k, got, want)
			}
		}
	})
}

func TestConfigDefensiveCopy(t *testing.T) {
	origins := []string{"https://app.example.com"}
	methods := []string{http.MethodPost}
	headers := []string{"X-Token"}
	expose := []string{"X-Trace"}

	app := newTestApp(cors.New(cors.Config{
		AllowOrigins:  origins,
		AllowMethods:  methods,
		AllowHeaders:  headers,
		ExposeHeaders: expose,
	}))

	// 启动后篡改调用方传入的切片，不得影响中间件行为
	origins[0] = "https://evil.example.com"
	methods[0] = http.MethodDelete
	headers[0] = "X-Evil"
	expose[0] = "X-Evil"

	recPre := doReq(app, http.MethodOptions, "/items",
		"Origin", "https://app.example.com",
		"Access-Control-Request-Method", http.MethodPost,
		"Access-Control-Request-Headers", "x-token",
	)
	if recPre.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		recPre.Header().Get("Access-Control-Allow-Methods") != http.MethodPost ||
		recPre.Header().Get("Access-Control-Allow-Headers") != "X-Token" {
		t.Fatalf("preflight mutated by caller slice edit: %v", recPre.Header())
	}

	recGet := doReq(app, http.MethodGet, "/items", "Origin", "https://app.example.com")
	if recGet.Header().Get("Access-Control-Expose-Headers") != "X-Trace" {
		t.Fatalf("ACEH mutated by caller slice edit: %q", recGet.Header().Get("Access-Control-Expose-Headers"))
	}
}

func FuzzCORS(f *testing.F) {
	f.Add(http.MethodOptions, "https://app.example.com", http.MethodPost, "content-type, x-token", "")
	f.Add(http.MethodOptions, "null", http.MethodPost, "authorization", "Accept-Encoding")
	f.Add(http.MethodGet, "https://a.b.example.com", "", "", "Origin")
	f.Add(http.MethodPost, "", "", "", "*")
	f.Add(http.MethodOptions, "https://evil@app.example.com", "QUERY", "a,b,c,d", "")

	app := newBenchApp(cors.Config{
		AllowOrigins:     []string{"https://app.example.com", "https://**.example.com"},
		AllowHeaders:     []string{"Content-Type", "X-Token"},
		ExposeHeaders:    []string{"X-Request-Id"},
		AllowCredentials: true,
		MaxAge:           600,
	})

	f.Fuzz(func(t *testing.T, method, reqOrigin, acrm, acrh, vary string) {
		if method == "" {
			method = http.MethodGet
		}
		for i := range len(method) {
			if c := method[i]; c < 'A' || c > 'Z' {
				return
			}
		}
		req := httptest.NewRequest(method, "/items", nil)
		if reqOrigin != "" {
			req.Header["Origin"] = []string{reqOrigin}
		}
		if acrm != "" {
			req.Header["Access-Control-Request-Method"] = []string{acrm}
		}
		if acrh != "" {
			req.Header["Access-Control-Request-Headers"] = []string{acrh}
		}
		rec := httptest.NewRecorder()
		if vary != "" {
			rec.Header()["Vary"] = []string{vary}
		}

		app.ServeHTTP(rec, req)

		acao := rec.Header().Get("Access-Control-Allow-Origin")
		acac := rec.Header().Get("Access-Control-Allow-Credentials")

		// 安全不变量 1：携带凭证时 ACAO 绝不能为 "*"
		if acac == "true" && acao == "*" {
			t.Fatalf("credentials with wildcard ACAO: origin=%q", reqOrigin)
		}
		// 安全不变量 2：空或 "null" Origin 绝不能被放行
		if (reqOrigin == "" || reqOrigin == "null") && acao != "" {
			t.Fatalf("empty/null origin allowed: origin=%q ACAO=%q", reqOrigin, acao)
		}
		// 协议不变量 3：预检必返回 204 且响应体为空
		if method == http.MethodOptions && reqOrigin != "" && acrm != "" {
			if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
				t.Fatalf("preflight status=%d bodyLen=%d, want 204 and empty body", rec.Code, rec.Body.Len())
			}
		}
	})
}

func ExampleNew() {
	app := mie.New()
	app.Use(cors.New(cors.Config{
		AllowOrigins:     []string{"https://app.example.com"},
		AllowHeaders:     []string{"Content-Type", "X-Token"},
		AllowCredentials: true,
		MaxAge:           600,
	}))
	app.Get("/ping", func(c *mie.Ctx, _ struct{}) error {
		c.W.WriteHeader(http.StatusOK)
		return nil
	})

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("Origin", "https://app.example.com")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	fmt.Println(rec.Header().Get("Access-Control-Allow-Origin"), rec.Header().Get("Access-Control-Allow-Credentials"))
	// Output:
	// https://app.example.com true
}
