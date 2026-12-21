package mie

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

// index.html 不可读时不回退目录列表，Stat 权限/IO 错误按 403/500 透传而非伪装 404 或 SPA。
func TestRouterStaticErrorPropagation(t *testing.T) {
	docsBase := fstest.MapFS{
		"index.html":      {Data: []byte("<h1>SPA</h1>")},
		"docs/index.html": {Data: []byte("<h1>docs</h1>")},
		"docs/secret.txt": {Data: []byte("secret")},
	}
	statOKFS := statOKOpenDeniedFS{fsys: docsBase, denied: "docs/index.html"}
	statIOFS := &permDeniedFS{fsys: docsBase, denied: "docs/index.html", err: errors.New("disk io")}
	statMissingParentFS := &permDeniedFS{fsys: docsBase, denied: "missing/sub", err: errors.New("disk io")}
	permSubFS := &permDeniedFS{fsys: docsBase, denied: "index.html/sub"}
	permInvalidFS := &permDeniedFS{fsys: docsBase, denied: "foo\x00bar"}
	// 非 ReadSeeker 带斜杠目录复用首次打开的 index.html，不触发二次 Open（after: 1 锁死单次打开，消除 TOCTOU 窗口）。
	toctouFS := nonSeekerFS{&permDeniedFS{fsys: docsBase, denied: "docs/index.html", err: fs.ErrNotExist, after: 1}}

	rErr := New()
	rErr.Static("/closed", statOKFS, "")
	rErr.Static("/spa", statOKFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/io-closed", statIOFS, "")
	rErr.Static("/browse", statOKFS, "", StaticConfig{Browse: true})
	rErr.Static("/io-browse", statIOFS, "", StaticConfig{Browse: true})
	rErr.Static("/io-parent", statMissingParentFS, "")
	rErr.Static("/perm-sub", permSubFS, "")
	rErr.Static("/perm-invalid-spa", permInvalidFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/toctou", toctouFS, "")
	statFailCountFS := &countFS{fsys: staticDirFS}
	statFailFS := statErrFS{FS: statFailCountFS, err: errors.New("stat io fail")}
	rErr.Static("/stat-err-closed", statFailFS, "")
	rErr.Static("/stat-err-spa", statFailFS, "", StaticConfig{Fallback: "index.html"})

	for _, tc := range []struct {
		path   string
		accept string
		status int
	}{
		{"/closed/docs/", "", http.StatusForbidden},
		{"/closed/docs", "", http.StatusForbidden},
		{"/spa/docs/", "text/html", http.StatusForbidden},
		{"/io-closed/docs/", "", http.StatusInternalServerError},
		{"/browse/docs/", "", http.StatusForbidden},
		{"/io-browse/docs/", "", http.StatusInternalServerError},
		{"/io-parent/missing/sub", "", http.StatusInternalServerError},
		{"/perm-sub/index.html/sub", "", http.StatusForbidden},
		{"/perm-invalid-spa/foo%00bar", "text/html", http.StatusForbidden},
		{"/toctou/docs/", "", http.StatusOK},
		{"/stat-err-closed/app.js", "", http.StatusInternalServerError},
		{"/stat-err-spa/app.js", "text/html", http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		rErr.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("GET %s accept=%q: status=%d, want %d (body=%q)", tc.path, tc.accept, rec.Code, tc.status, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "secret.txt") || strings.Contains(rec.Body.String(), "<h1>SPA</h1>") {
			t.Fatalf("GET %s leaked listing or SPA fallback: %q", tc.path, rec.Body.String())
		}
	}
	if statFailCountFS.opens != 2 || statFailCountFS.closes != statFailCountFS.opens {
		t.Fatalf("statErrFS opens=%d closes=%d, want 2/2", statFailCountFS.opens, statFailCountFS.closes)
	}
}

// 静态文件 404/403/500 错误响应必须清理中间件预置的缓存与编码头（对齐 net/http.serveError），保留无关自定义头与 Vary。
func TestRouterStaticErrorClearsHeaders(t *testing.T) {
	spaFS := staticSPAFS()
	rHdr := New()
	rHdr.Use(func(c *Ctx, _ struct{}) error {
		h := c.W.Header()
		h.Set(HeaderCacheControl, "public, max-age=31536000, immutable")
		h.Set(HeaderContentEncoding, "gzip")
		h.Set(HeaderContentDisposition, `attachment; filename="a.pdf"`)
		h.Set(HeaderContentRange, "bytes 0-9/100")
		h.Set(HeaderETag, `"v1"`)
		h.Set(HeaderLastModified, "Wed, 21 Oct 2026 07:28:00 GMT")
		h.Set(HeaderVary, "Origin")
		h.Set("X-Keep", "1")
		return c.Next()
	})
	rHdr.Static("/closed", staticDirFS, "")
	rHdr.Static("/open", staticDirFS, "", StaticConfig{Browse: true})
	rHdr.Static("/spa", spaFS, "", StaticConfig{Fallback: "index.html"})
	rHdr.Static("/perm", &permDeniedFS{fsys: staticDirFS, denied: "withidx/index.html"}, "")
	rHdr.Static("/ioerr", &permDeniedFS{fsys: staticDirFS, denied: "withidx/index.html", err: errors.New("disk io")}, "")
	rHdr.Static("/one-missing", staticDirFS, "missing.js")

	for _, tc := range []struct {
		target   string
		accept   string
		status   int
		wantVary bool
	}{
		{"/closed/missing.js", "", http.StatusNotFound, false},
		{"/open/%2e", "", http.StatusNotFound, false},
		{"/spa/missing.js", "application/json", http.StatusNotFound, true},
		{"/perm/withidx/", "", http.StatusForbidden, false},
		{"/ioerr/withidx/", "", http.StatusInternalServerError, false},
		{"/one-missing", "", http.StatusNotFound, false},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		rHdr.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("GET %s: status=%d, want %d", tc.target, rec.Code, tc.status)
		}
		for _, k := range []string{HeaderCacheControl, HeaderContentEncoding, HeaderContentDisposition, HeaderContentRange, HeaderETag, HeaderLastModified} {
			if got := rec.Header().Get(k); got != "" {
				t.Fatalf("GET %s: header %s leaked=%q, want empty", tc.target, k, got)
			}
		}
		if got := rec.Header().Get("X-Keep"); got != "1" {
			t.Fatalf("GET %s: X-Keep=%q, want 1", tc.target, got)
		}
		wantVary := []string{"Origin"}
		if tc.wantVary {
			wantVary = append(wantVary, HeaderAccept)
		}
		if got := rec.Header().Values(HeaderVary); !slices.Equal(got, wantVary) {
			t.Fatalf("GET %s: Vary=%v, want %v", tc.target, got, wantVary)
		}
	}
}

// 默认目录模式、SPA 回退模式与单文件模式命中普通文件均只做 1 次 Open、1 次 f.Stat()、0 次额外 fs.Stat。
func TestRouterStaticOpenStatCounts(t *testing.T) {
	spaFS := staticSPAFS()
	cfs := &countFS{fsys: staticDirFS}
	rCount := New()
	rCount.Static("/closed", cfs, "")
	rCount.Static("/open", cfs, "", StaticConfig{Browse: true})
	rCount.Static("/spa", cfs, "", StaticConfig{Fallback: "index.html"})
	rCount.Static("/browse-spa", cfs, "", StaticConfig{Browse: true, Fallback: "index.html"})
	rCount.Static("/one", cfs, "app.js")
	nsCFS := &countFS{fsys: nonSeekerFS{staticDirFS}}
	rCount.Static("/closed-ns", nsCFS, "")
	rCount.Static("/spa-ns", nsCFS, "", StaticConfig{Fallback: "withidx/index.html"})
	rCount.Static("/one-ns", nsCFS, "app.js")
	// 覆盖 Seek / 非 Seek 路径的普通文件、带首页目录、列目录、SPA 回退与 301 重定向，零二次 Open/Stat。
	for _, tc := range []struct {
		fs                              *countFS
		target, accept                  string
		status, opens, closes, fileStat int
	}{
		{cfs, "/closed/app.js", "", http.StatusOK, 1, 1, 1},
		{cfs, "/open/app.js", "", http.StatusOK, 1, 1, 1},
		{cfs, "/one", "", http.StatusOK, 1, 1, 1},
		{cfs, "/closed/withidx/", "", http.StatusOK, 2, 2, 2},
		{cfs, "/spa/withidx/", "", http.StatusOK, 2, 2, 2},
		{cfs, "/open/sub/", "", http.StatusOK, 2, 1, 1},
		{cfs, "/browse-spa/sub/", "", http.StatusOK, 2, 1, 1},
		{cfs, "/closed/app.js/", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/spa/app.js/", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/browse-spa/sub", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/closed/withidx", "", http.StatusMovedPermanently, 2, 2, 2},
		{cfs, "/spa/withidx", "", http.StatusMovedPermanently, 2, 2, 2},
		{cfs, "/closed/withidx/index.html", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/open/missing/index.html", "", http.StatusNotFound, 1, 0, 0},
		{cfs, "/closed/sub/", "", http.StatusNotFound, 2, 1, 1},
		{cfs, "/closed/diridx/", "", http.StatusNotFound, 2, 2, 2},
		{nsCFS, "/closed-ns/app.js", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/one-ns", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/closed-ns/withidx/", "", http.StatusOK, 2, 2, 2},
		{nsCFS, "/spa-ns/users/42", "text/html", http.StatusOK, 2, 1, 1},
	} {
		tc.fs.opens, tc.fs.closes, tc.fs.stats, tc.fs.fileStats = 0, 0, 0, 0
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		rec := httptest.NewRecorder()
		rCount.ServeHTTP(rec, req)
		if rec.Code != tc.status || tc.fs.opens != tc.opens || tc.fs.closes != tc.closes || tc.fs.stats != 0 || tc.fs.fileStats != tc.fileStat {
			t.Fatalf("GET %s: status=%d opens=%d closes=%d stats=%d fileStats=%d, want %d opens=%d closes=%d stats=0 fileStats=%d",
				tc.target, rec.Code, tc.fs.opens, tc.fs.closes, tc.fs.stats, tc.fs.fileStats, tc.status, tc.opens, tc.closes, tc.fileStat)
		}
		if tc.target == "/closed-ns/withidx/" && (rec.Body.String() != "<h1>idx</h1>" || !strings.HasPrefix(rec.Header().Get(HeaderContentType), "text/html")) {
			t.Fatalf("GET %s: ct=%q body=%q, want text/html <h1>idx</h1>", tc.target, rec.Header().Get(HeaderContentType), rec.Body.String())
		}
	}
	spaRootCFS := &countFS{fsys: spaFS}
	rRootCount := New()
	rRootCount.Static("/", spaRootCFS, "", StaticConfig{Fallback: "index.html"})
	recRoot := httptest.NewRecorder()
	rRootCount.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || spaRootCFS.opens != 2 || spaRootCFS.closes != 2 || spaRootCFS.stats != 0 || spaRootCFS.fileStats != 2 {
		t.Fatalf("GET /: status=%d opens=%d closes=%d stats=%d fileStats=%d, want 200 opens=2 closes=2 stats=0 fileStats=2", recRoot.Code, spaRootCFS.opens, spaRootCFS.closes, spaRootCFS.stats, spaRootCFS.fileStats)
	}
	// SPA 未命中回退 index.html 仅做 1 次 fallback Open + 1 次 fallback f.Stat()（加上未命中路径的 1 次 Open = 2 Open、1 fileStat）。
	spaRootCFS.opens, spaRootCFS.closes, spaRootCFS.stats, spaRootCFS.fileStats = 0, 0, 0, 0
	reqFB := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	reqFB.Header.Set(HeaderAccept, "text/html")
	recFB := httptest.NewRecorder()
	rRootCount.ServeHTTP(recFB, reqFB)
	if recFB.Code != http.StatusOK || spaRootCFS.opens != 2 || spaRootCFS.closes != 1 || spaRootCFS.fileStats != 1 {
		t.Fatalf("GET /users/42 fallback: status=%d opens=%d closes=%d fileStats=%d, want 200 opens=2 closes=1 fileStats=1", recFB.Code, spaRootCFS.opens, spaRootCFS.closes, spaRootCFS.fileStats)
	}
	// statFS 遇到未知 Open 错误直接透传 500，不再逐段调用 fs.Stat 探测。
	deepCFS := &countFS{fsys: &permDeniedFS{fsys: staticDirFS, denied: "a/b/c/d", err: errors.New("disk io")}}
	rCount.Static("/io-deep", deepCFS, "")
	recDeep := httptest.NewRecorder()
	rCount.ServeHTTP(recDeep, httptest.NewRequest(http.MethodGet, "/io-deep/a/b/c/d", nil))
	if recDeep.Code != http.StatusInternalServerError || deepCFS.stats != 0 {
		t.Fatalf("GET /io-deep/a/b/c/d: status=%d stats=%d, want 500 stats=0", recDeep.Code, deepCFS.stats)
	}
	// 不实现 io.ReadSeeker 的自定义 fs.FS 经 serveOpenFile 发送时，单文件 /index.html 与 SPA 含 ".." 路径均须跳过 301/400 返回 200 且单次打开即关闭。
	noSeekCFS := &countFS{fsys: nonSeekerFS{spaFS}}
	rNoSeek := New()
	rNoSeek.Static("/docs/index.html", noSeekCFS, "index.html")
	rNoSeek.Static("/spa", noSeekCFS, "", StaticConfig{Fallback: "index.html"})
	for _, tc := range []struct{ target, accept string }{
		{"/docs/index.html", ""},
		{"/spa/sub/%2E%2E/x", "text/html"},
	} {
		noSeekCFS.opens, noSeekCFS.closes, noSeekCFS.stats, noSeekCFS.fileStats = 0, 0, 0, 0
		recNS := httptest.NewRecorder()
		reqNS := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.accept != "" {
			reqNS.Header.Set(HeaderAccept, tc.accept)
		}
		rNoSeek.ServeHTTP(recNS, reqNS)
		if recNS.Code != http.StatusOK || recNS.Body.String() != "<h1>SPA</h1>" || noSeekCFS.opens != 1 || noSeekCFS.closes != 1 || noSeekCFS.stats != 0 || noSeekCFS.fileStats != 1 {
			t.Fatalf("GET %s (nonSeekerFS): status=%d body=%q opens=%d closes=%d stats=%d fileStats=%d, want 200 <h1>SPA</h1> opens=1 closes=1 stats=0 fileStats=1",
				tc.target, recNS.Code, recNS.Body.String(), noSeekCFS.opens, noSeekCFS.closes, noSeekCFS.stats, noSeekCFS.fileStats)
		}
	}
	// Fallback 命中已存在的 */index.html 触发 301 重定向时仍须关闭预检句柄防泄漏。
	cfs.opens, cfs.closes, cfs.stats = 0, 0, 0
	rec := httptest.NewRecorder()
	rCount.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/spa/withidx/index.html", nil))
	if rec.Code != http.StatusMovedPermanently || cfs.opens != 1 || cfs.closes != 1 || cfs.stats != 0 {
		t.Fatalf("GET /spa/withidx/index.html: status=%d opens=%d closes=%d stats=%d, want 301 opens=1 closes=1 stats=0", rec.Code, cfs.opens, cfs.closes, cfs.stats)
	}
	// Fallback 命中权限错误时直接返回 403，不得二次 Open。
	errCountFS := &countFS{fsys: &permDeniedFS{fsys: staticDirFS, denied: "secret.txt"}}
	rCount.Static("/spa-err", errCountFS, "", StaticConfig{Fallback: "index.html"})
	rec = httptest.NewRecorder()
	rCount.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/spa-err/secret.txt", nil))
	if rec.Code != http.StatusForbidden || errCountFS.opens != 1 || errCountFS.closes != 0 || errCountFS.stats != 0 {
		t.Fatalf("GET /spa-err/secret.txt: status=%d opens=%d closes=%d stats=%d, want 403 opens=1 closes=0 stats=0", rec.Code, errCountFS.opens, errCountFS.closes, errCountFS.stats)
	}
	// statFS 遇到 syscall.ENOTDIR 必须直接短路返回 404，不得退化进逐段 fs.Stat 循环。
	enotdirCountFS := &countFS{fsys: &permDeniedFS{fsys: staticDirFS, denied: "app.js/sub", err: syscall.ENOTDIR}}
	rCount.Static("/enotdir", enotdirCountFS, "")
	rec = httptest.NewRecorder()
	rCount.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/enotdir/app.js/sub", nil))
	if rec.Code != http.StatusNotFound || enotdirCountFS.opens != 1 || enotdirCountFS.closes != 0 || enotdirCountFS.stats != 0 {
		t.Fatalf("GET /enotdir/app.js/sub: status=%d opens=%d closes=%d stats=%d, want 404 opens=1 closes=0 stats=0", rec.Code, enotdirCountFS.opens, enotdirCountFS.closes, enotdirCountFS.stats)
	}
}

// 真实 os.Root.FS 下把普通文件当目录继续拼路径（ENOTDIR）须归一为 404 或 SPA 回退，不得透出 500。
func TestRouterStaticOSRootFS(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "index.html"), []byte("<h1>SPA</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "assets", "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(tmp)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	rRoot := New()
	rRoot.Static("/closed", root.FS(), "")
	rRoot.Static("/browse", root.FS(), "", StaticConfig{Browse: true})
	rRoot.Static("/spa", root.FS(), "", StaticConfig{Fallback: "index.html"})
	rRoot.Static("/browse-spa", root.FS(), "", StaticConfig{Browse: true, Fallback: "index.html"})
	rRoot.Static("/spa-clamped", root.FS(), "", StaticConfig{Fallback: "../index.html"})
	rRoot.Static("/inv", &permDeniedFS{fsys: staticDirFS, denied: "bad", err: fs.ErrInvalid}, "")
	rRoot.Static("/notdir", &permDeniedFS{fsys: staticDirFS, denied: "app.js/sub", err: errors.New("not dir")}, "")
	for _, tc := range []struct {
		path     string
		accept   string
		status   int
		contains string
		wantVary string
	}{
		{"/closed/assets/app.js/foo", "", http.StatusNotFound, "", ""},
		{"/spa/assets/app.js/foo", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/spa/assets/app.js/foo", "application/json", http.StatusNotFound, "", HeaderAccept},
		{"/browse-spa/assets/app.js/foo", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		// 真实 os.Root.FS 的目录 *os.File 实现了 io.ReadSeeker，Browse+Fallback 访问无斜杠目录仍须 301 而不是误走 ServeContent。
		{"/browse-spa/assets", "", http.StatusMovedPermanently, "", ""},
		{"/closed/foo%00bar", "", http.StatusNotFound, "", ""},
		{"/spa/foo%00bar", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/spa/foo%00bar", "application/json", http.StatusNotFound, "", HeaderAccept},
		{"/browse/foo%01bar", "", http.StatusNotFound, "", ""},
		{"/spa/foo*bar", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/closed/" + strings.Repeat("a", 300), "", http.StatusNotFound, "", ""},
		{"/spa/" + strings.Repeat("a", 300), "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/spa-clamped/missing", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/inv/bad", "", http.StatusNotFound, "", ""},
		{"/notdir/app.js/sub", "", http.StatusInternalServerError, "", ""},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		rRoot.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Header().Get(HeaderVary) != tc.wantVary {
			t.Fatalf("GET %s accept=%q: status=%d Vary=%q, want %d %q (body=%q)", tc.path, tc.accept, rec.Code, rec.Header().Get(HeaderVary), tc.status, tc.wantVary, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("GET %s: body=%q, want %q", tc.path, rec.Body.String(), tc.contains)
		}
	}

	// os.Root 拒绝越界 symlink/junction 时返回未导出 errPathEscapes，须按不存在归一为 404 或 SPA 回退，不得返回 500。
	t.Run("escaping link", func(t *testing.T) {
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o644); err != nil {
			t.Fatal(err)
		}
		escapeLink := filepath.Join(tmp, "assets", "escape")
		if err := os.Symlink(outside, escapeLink); err != nil {
			if runtime.GOOS != "windows" || exec.Command("cmd", "/c", "mklink", "/J", escapeLink, outside).Run() != nil {
				t.Skipf("symlink/junction unavailable: %v", err)
			}
		}
		defer os.Remove(escapeLink)

		rSingle := New()
		rSingle.Static("/single-escape", root.FS(), "assets/escape/secret.txt")

		for _, tc := range []struct {
			app      *App
			path     string
			accept   string
			status   int
			contains string
			wantVary string
		}{
			{rRoot, "/closed/assets/escape/secret.txt", "", http.StatusNotFound, "", ""},
			{rRoot, "/spa/assets/escape/secret.txt", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
			{rRoot, "/spa/assets/escape/secret.txt", "application/json", http.StatusNotFound, "", HeaderAccept},
			{rSingle, "/single-escape", "", http.StatusNotFound, "", ""},
		} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			if tc.accept != "" {
				req.Header.Set(HeaderAccept, tc.accept)
			}
			tc.app.ServeHTTP(rec, req)
			if rec.Code != tc.status || rec.Header().Get(HeaderVary) != tc.wantVary {
				t.Fatalf("GET %s accept=%q: status=%d Vary=%q, want %d %q (body=%q)", tc.path, tc.accept, rec.Code, rec.Header().Get(HeaderVary), tc.status, tc.wantVary, rec.Body.String())
			}
			if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
				t.Fatalf("GET %s: body=%q, want %q", tc.path, rec.Body.String(), tc.contains)
			}
		}
	})
}

func TestRouterStaticUnsafeRawPath(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":       {Data: []byte("SPA")},
		"100%.txt":         {Data: []byte("PCT")},
		"app.js":           {Data: []byte("JS")},
		"admin/secret.txt": {Data: []byte("SECRET")},
		"sub/app.js":       {Data: []byte("SUB")},
	}

	r := New()
	r.Static("/", fsys, "", StaticConfig{Fallback: "index.html"})
	r.Static("/assets", fsys, "")
	r.Static("/browse", fsys, "", StaticConfig{Browse: true})
	r.Static("/a%2Fb", fsys, "")
	r.Group("/admin").Use(func(c *Ctx, _ struct{}) error {
		return NewError(http.StatusForbidden, "forbidden")
	}).Get("/{rest...}", func(c *Ctx, _ struct{}) error {
		return nil
	})

	for _, tc := range []struct {
		target string
		accept string
		status int
		body   string
	}{
		{"/admin/secret.txt", "text/html", http.StatusForbidden, "forbidden"},
		{"/admin%2Fsecret.txt", "text/html", http.StatusOK, "SPA"},
		{"/admin%2fsecret.txt", "application/json", http.StatusNotFound, ""},
		{"/sub/%2E%2E/admin/secret.txt", "text/html", http.StatusOK, "SPA"},
		{"/sub/%2e%2e/admin/secret.txt", "application/json", http.StatusNotFound, ""},
		{"/%2E", "application/json", http.StatusNotFound, ""},
		{"/%2E/", "text/html", http.StatusOK, "SPA"},
		{"/search/a%2Fb", "text/html", http.StatusOK, "SPA"},
		{"/assets/sub%2Fapp.js", "", http.StatusNotFound, ""},
		{"/browse/sub%2Fapp.js", "", http.StatusNotFound, ""},
		{"/assets/sub/%2E%2E/app.js", "", http.StatusNotFound, ""},
		{"/a%2Fb/sub/%2E%2E/app.js", "", http.StatusNotFound, ""},
		{"/100%25.txt", "", http.StatusOK, "PCT"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		r.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("GET %s: status=%d, want %d (body=%q)", tc.target, rec.Code, tc.status, rec.Body.String())
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Fatalf("GET %s: body=%q, want %q", tc.target, rec.Body.String(), tc.body)
		}
	}
}

// 并发高频交替请求 Browse 目录列表（serveDir）与非 ReadSeeker 文件（命中 sfWriterPool），
// 配合 -race 锁定池化槽位重置及跨请求隔离无数据竞争或串响应。
func TestRouterStaticServeWriterConcurrent(t *testing.T) {
	longBody := strings.Repeat("abcdef01", 90)
	r := New()
	r.Static("/open", staticDirFS, "", StaticConfig{Browse: true})
	r.Static("/closed-ns", nonSeekerFS{staticDirFS}, "")
	r.Static("/sniff-ns", nonSeekerFS{fstest.MapFS{"README": {Data: []byte(longBody)}}}, "")

	const workers = 16
	const iters = 50
	var wg sync.WaitGroup
	wg.Add(workers)
	for id := range workers {
		go func() {
			defer wg.Done()
			for i := range iters {
				rec := httptest.NewRecorder()
				switch (id + i) % 3 {
				case 0:
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/sub/", nil))
					if rec.Code != http.StatusOK ||
						!strings.Contains(rec.Header().Get(HeaderContentType), "text/html") ||
						!strings.Contains(rec.Body.String(), "hello.txt") {
						t.Errorf("GET /open/sub/: status=%d ct=%q body=%q",
							rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
						return
					}
				case 1:
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/closed-ns/app.js", nil))
					if rec.Code != http.StatusOK ||
						!strings.Contains(rec.Header().Get(HeaderContentType), "javascript") ||
						rec.Body.String() != "js" {
						t.Errorf("GET /closed-ns/app.js: status=%d ct=%q body=%q",
							rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
						return
					}
				default:
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sniff-ns/README", nil))
					if rec.Code != http.StatusOK ||
						rec.Header().Get(HeaderContentType) != "application/octet-stream" ||
						rec.Body.String() != longBody {
						t.Errorf("GET /sniff-ns/README: status=%d ct=%q bodyLen=%d",
							rec.Code, rec.Header().Get(HeaderContentType), rec.Body.Len())
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}

// 静态文件错误须经 ErrorHandler 与 finish 统一出口：可穿透底层根因、500 落 Error 级 access 日志；
// 静态缓存头在 ErrorHandler 之前清理（自定义 JSON ErrorHandler 不漏清，ErrorHandler 自设 no-store 不被 writeError 误删），
// 且不影响 304 Not Modified 的缓存头保留。
func TestRouterStaticErrorFlowAndAccessLog(t *testing.T) {
	var buf bytes.Buffer
	var seenErr error
	diskErr := errors.New("disk io boom")

	r := New(Config{
		Logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})),
		ErrorHandler: func(_ *Ctx, err error) error {
			seenErr = err
			return err
		},
	})
	r.Static("/ioerr", &permDeniedFS{fsys: staticDirFS, denied: "withidx/index.html", err: diskErr}, "")
	r.Static("/perm", &permDeniedFS{fsys: staticDirFS, denied: "withidx/index.html"}, "")
	r.Static("/closed", staticDirFS, "")
	r.Get("/not-modified", func(c *Ctx, _ struct{}) error {
		h := c.W.Header()
		h.Set(HeaderCacheControl, "public, max-age=60")
		h.Set(HeaderETag, `"v1"`)
		h.Set(HeaderLastModified, "Wed, 21 Oct 2026 07:28:00 GMT")
		return Status304NotModified()
	})

	for _, tc := range []struct {
		target string
		status int
		wantIs error
	}{
		{"/closed/missing.js", http.StatusNotFound, fs.ErrNotExist},
		{"/perm/withidx/", http.StatusForbidden, fs.ErrPermission},
		{"/ioerr/withidx/", http.StatusInternalServerError, diskErr},
	} {
		seenErr = nil
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if rec.Code != tc.status {
			t.Fatalf("GET %s: status=%d, want %d", tc.target, rec.Code, tc.status)
		}
		if !errors.Is(seenErr, tc.wantIs) {
			t.Fatalf("GET %s: ErrorHandler err=%v, want errors.Is(%v)", tc.target, seenErr, tc.wantIs)
		}
		if rec.Body.String() != http.StatusText(tc.status) {
			t.Fatalf("GET %s: body=%q, want %q", tc.target, rec.Body.String(), http.StatusText(tc.status))
		}
	}

	logOut := buf.String()
	if !strings.Contains(logOut, "level=ERROR") || !strings.Contains(logOut, `cause="disk io boom"`) {
		t.Fatalf("access log missing static 500 cause: %s", logOut)
	}

	rec304 := httptest.NewRecorder()
	r.ServeHTTP(rec304, httptest.NewRequest(http.MethodGet, "/not-modified", nil))
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("GET /not-modified: status=%d, want 304", rec304.Code)
	}
	for _, k := range []string{HeaderCacheControl, HeaderETag, HeaderLastModified} {
		if got := rec304.Header().Get(k); got == "" {
			t.Fatalf("GET /not-modified: header %s cleared, want preserved", k)
		}
	}

	// 自定义 ErrorHandler 自己写 JSON 返回 nil 时，中间件预置的静态缓存、表示层与长度头须已在 fsFinish 阶段清理。
	rJSON := New(Config{
		ErrorHandler: func(c *Ctx, _ error) error {
			return c.Status(http.StatusNotFound).Send(map[string]string{"err": "missing"})
		},
	})
	rJSON.Use(func(c *Ctx, _ struct{}) error {
		h := c.W.Header()
		h.Set(HeaderAge, "60")
		h.Set(HeaderETag, `"v1"`)
		h.Set(HeaderExpires, "Wed, 21 Oct 2026 07:28:00 GMT")
		h.Set(HeaderContentType, "application/wasm")
		h.Set(HeaderLastModified, "Wed, 21 Oct 2026 07:28:00 GMT")
		h.Set(HeaderAcceptRanges, "bytes")
		h.Set(HeaderContentRange, "bytes 0-9/100")
		h.Set(HeaderCacheControl, "public, max-age=31536000, immutable")
		h.Set(HeaderContentLength, "9999")
		h.Set(HeaderContentLanguage, "en-US")
		h.Set(HeaderContentLocation, "/s/nope.wasm")
		h.Set(HeaderContentEncoding, "gzip")
		h.Set(HeaderTransferEncoding, "chunked")
		h.Set(HeaderContentDisposition, `attachment; filename="a.pdf"`)
		h.Set(HeaderSetCookie, "sid=keep")
		return c.Next()
	})
	rJSON.Static("/s", staticDirFS, "")

	recJSON := httptest.NewRecorder()
	rJSON.ServeHTTP(recJSON, httptest.NewRequest(http.MethodGet, "/s/nope.js", nil))
	if recJSON.Code != http.StatusNotFound || recJSON.Header().Get(HeaderContentType) != MIMEJSON {
		t.Fatalf("custom JSON ErrorHandler status=%d ct=%q body=%q, want 404 %s", recJSON.Code, recJSON.Header().Get(HeaderContentType), recJSON.Body.String(), MIMEJSON)
	}
	for _, k := range []string{
		HeaderAge, HeaderETag, HeaderExpires,
		HeaderLastModified, HeaderAcceptRanges, HeaderContentRange,
		HeaderCacheControl, HeaderContentLength, HeaderContentLanguage,
		HeaderContentLocation, HeaderContentEncoding, HeaderTransferEncoding,
		HeaderContentDisposition,
	} {
		if got := recJSON.Header().Get(k); got != "" {
			t.Fatalf("custom JSON ErrorHandler leaked %s=%q, want cleared", k, got)
		}
	}
	if got := recJSON.Header().Get(HeaderSetCookie); got != "sid=keep" {
		t.Fatalf("custom JSON ErrorHandler Set-Cookie=%q, want sid=keep", got)
	}

	// ErrorHandler 主动设置 Cache-Control: no-store 再返回 err 交由 writeError 写出时，不得被 writeError 误删。
	rNoStore := New(Config{
		ErrorHandler: func(c *Ctx, err error) error {
			c.W.Header().Set(HeaderCacheControl, "no-store")
			return err
		},
	})
	rNoStore.Use(func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderCacheControl, "public, max-age=31536000, immutable")
		return c.Next()
	})
	rNoStore.Static("/s", staticDirFS, "")

	recNoStore := httptest.NewRecorder()
	rNoStore.ServeHTTP(recNoStore, httptest.NewRequest(http.MethodGet, "/s/nope.js", nil))
	if recNoStore.Code != http.StatusNotFound {
		t.Fatalf("ErrorHandler no-store status=%d, want 404", recNoStore.Code)
	}
	if got := recNoStore.Header().Get(HeaderCacheControl); got != "no-store" {
		t.Fatalf("ErrorHandler Cache-Control=%q, want no-store", got)
	}
}

// seekErrFS 返回实现了 io.ReadSeeker 但 Seek 报错的文件，用于验证 http.ServeContent 500 走框架 ErrorHandler。
type seekErrFS struct{ fs.FS }

type seekErrFile struct{ fs.File }

func (f seekErrFile) Seek(int64, int) (int64, error) { return 0, errors.New("seek io fail") }

// rangeSeekErrFS 仅在 Seek(ra.start, io.SeekStart) 非零偏移定位时失败，触发标准库 416 且不写 Content-Range。
type rangeSeekErrFS struct{ fs.FS }

type rangeSeekErrFile struct {
	io.ReadSeeker
	fs.File
}

func (f rangeSeekErrFile) Read(p []byte) (int, error) { return f.File.Read(p) }
func (f rangeSeekErrFile) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekStart && offset > 0 {
		return 0, errors.New("range seek fail")
	}
	return f.ReadSeeker.Seek(offset, whence)
}

func (s rangeSeekErrFS) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return rangeSeekErrFile{f.(io.ReadSeeker), f}, nil
}

func (s seekErrFS) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return seekErrFile{f}, nil
}

// http.ServeContent 自行生成的 412、416 与 Seek 500 必须走统一 14 头清理，416 仅保留标准库 bytes */<总长> Content-Range，500 交回 ErrorHandler。
func TestRouterStaticServeContentErrors(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	baseFS := fstest.MapFS{"a.txt": {Data: []byte("hello"), ModTime: modTime}}

	setDirty := func(h http.Header) {
		h.Set(HeaderAge, "60")
		h.Set(HeaderETag, `"v1"`)
		h.Set(HeaderExpires, "Wed, 21 Oct 2026 07:28:00 GMT")
		h.Set(HeaderContentType, "application/wasm")
		h.Set(HeaderLastModified, "Wed, 21 Oct 2026 07:28:00 GMT")
		h.Set(HeaderAcceptRanges, "bytes")
		h.Set(HeaderContentRange, "bytes */999")
		h.Set(HeaderCacheControl, "public, max-age=31536000, immutable")
		h.Set(HeaderContentLength, "9999")
		h.Set(HeaderContentLanguage, "en-US")
		h.Set(HeaderContentLocation, "/wrong.wasm")
		h.Set(HeaderContentEncoding, "gzip")
		h.Set(HeaderTransferEncoding, "chunked")
		h.Set(HeaderContentDisposition, `attachment; filename="wrong.pdf"`)
		h.Set(HeaderSetCookie, "sid=keep")
	}

	dirtyNoCR := []string{
		HeaderAge, HeaderETag, HeaderExpires,
		HeaderLastModified, HeaderAcceptRanges,
		HeaderCacheControl, HeaderContentLength, HeaderContentLanguage,
		HeaderContentLocation, HeaderContentEncoding, HeaderTransferEncoding,
		HeaderContentDisposition,
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		setDirty(c.W.Header())
		return c.Next()
	})
	r.Static("/s", baseFS, "")

	// 1) 越界 Range 触发 416：清理全部预置脏头，仅保留标准库写入的 bytes */5 Content-Range 与 text/plain。
	rec416 := httptest.NewRecorder()
	req416 := httptest.NewRequest(http.MethodGet, "/s/a.txt", nil)
	req416.Header.Set(HeaderRange, "bytes=999-1000")
	r.ServeHTTP(rec416, req416)
	if rec416.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("416 overlap status=%d, want 416", rec416.Code)
	}
	if got := rec416.Header().Get(HeaderContentRange); got != "bytes */5" {
		t.Fatalf("416 overlap Content-Range=%q, want bytes */5", got)
	}
	if got := rec416.Header().Get(HeaderContentType); got != MIMEText {
		t.Fatalf("416 overlap Content-Type=%q, want %s", got, MIMEText)
	}
	for _, k := range dirtyNoCR {
		if got := rec416.Header().Get(k); got != "" {
			t.Fatalf("416 overlap leaked %s=%q", k, got)
		}
	}

	// 2) 非法 Range 语法触发 416：不得保留中间件预置的旧 Content-Range。
	rec416Bad := httptest.NewRecorder()
	req416Bad := httptest.NewRequest(http.MethodGet, "/s/a.txt", nil)
	req416Bad.Header.Set(HeaderRange, "bytes=abc")
	r.ServeHTTP(rec416Bad, req416Bad)
	if rec416Bad.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("416 invalid status=%d, want 416", rec416Bad.Code)
	}
	if got, ok := rec416Bad.Header()[HeaderContentRange]; ok {
		t.Fatalf("416 invalid leaked stale Content-Range=%q", got)
	}

	// 2b) Range Seek 失败触发 416：同样不得保留中间件预置的 bytes */999 Content-Range。
	rRangeSeek := New()
	rRangeSeek.Use(func(c *Ctx, _ struct{}) error {
		setDirty(c.W.Header())
		return c.Next()
	})
	rRangeSeek.Static("/rs", rangeSeekErrFS{baseFS}, "")
	rec416Seek := httptest.NewRecorder()
	req416Seek := httptest.NewRequest(http.MethodGet, "/rs/a.txt", nil)
	req416Seek.Header.Set(HeaderRange, "bytes=1-3")
	rRangeSeek.ServeHTTP(rec416Seek, req416Seek)
	if rec416Seek.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("416 range seek status=%d, want 416", rec416Seek.Code)
	}
	if got, ok := rec416Seek.Header()[HeaderContentRange]; ok {
		t.Fatalf("416 range seek leaked stale Content-Range=%q", got)
	}

	// 3) If-Unmodified-Since 失败触发 412：清理全部 14 个预置脏头（含 Content-Type 与 Content-Range），保留 Set-Cookie。
	rec412 := httptest.NewRecorder()
	req412 := httptest.NewRequest(http.MethodGet, "/s/a.txt", nil)
	req412.Header.Set(HeaderIfUnmodifiedSince, modTime.Add(-time.Hour).Format(http.TimeFormat))
	r.ServeHTTP(rec412, req412)
	if rec412.Code != http.StatusPreconditionFailed || rec412.Body.Len() != 0 {
		t.Fatalf("412 status=%d bodyLen=%d, want 412 0", rec412.Code, rec412.Body.Len())
	}
	for _, k := range append(dirtyNoCR, HeaderContentType, HeaderContentRange) {
		if got := rec412.Header().Get(k); got != "" {
			t.Fatalf("412 leaked %s=%q", k, got)
		}
	}
	if got := rec412.Header().Get(HeaderSetCookie); got != "sid=keep" {
		t.Fatalf("412 Set-Cookie=%q, want sid=keep", got)
	}

	// 4) Seek 失败触发 500：走 fsFinish 清理 14 头并交回自定义 ErrorHandler。
	var seenErr error
	r500 := New(Config{
		ErrorHandler: func(c *Ctx, err error) error {
			seenErr = err
			return c.Status(http.StatusInternalServerError).Send(map[string]string{"err": "seek"})
		},
	})
	r500.Use(func(c *Ctx, _ struct{}) error {
		setDirty(c.W.Header())
		return c.Next()
	})
	r500.Static("/seek", seekErrFS{baseFS}, "")

	rec500 := httptest.NewRecorder()
	r500.ServeHTTP(rec500, httptest.NewRequest(http.MethodGet, "/seek/a.txt", nil))
	if rec500.Code != http.StatusInternalServerError || rec500.Header().Get(HeaderContentType) != MIMEJSON {
		t.Fatalf("seek 500 status=%d ct=%q body=%q, want 500 %s", rec500.Code, rec500.Header().Get(HeaderContentType), rec500.Body.String(), MIMEJSON)
	}
	var me *Error
	if !errors.As(seenErr, &me) || me.Status != http.StatusInternalServerError || me.Unwrap() == nil || !strings.Contains(me.Unwrap().Error(), "seeker can't seek") {
		t.Fatalf("seek 500 ErrorHandler err=%#v, want *Error 500 wrapping seeker can't seek", seenErr)
	}
	if got := rec500.Header().Get(HeaderContentRange); got != "" {
		t.Fatalf("seek 500 leaked Content-Range=%q", got)
	}
	for _, k := range dirtyNoCR {
		if got := rec500.Header().Get(k); got != "" {
			t.Fatalf("seek 500 leaked %s=%q", k, got)
		}
	}

	// 5) Seek 失败在默认 ErrorHandler 下：返回通用 500 且访问日志记录 cause。
	var buf bytes.Buffer
	r500Def := New(Config{
		Logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})),
	})
	r500Def.Use(func(c *Ctx, _ struct{}) error {
		setDirty(c.W.Header())
		return c.Next()
	})
	r500Def.Static("/seek", seekErrFS{baseFS}, "")

	rec500Def := httptest.NewRecorder()
	r500Def.ServeHTTP(rec500Def, httptest.NewRequest(http.MethodGet, "/seek/a.txt", nil))
	if rec500Def.Code != http.StatusInternalServerError {
		t.Fatalf("seek default 500 status=%d, want 500", rec500Def.Code)
	}
	if !strings.Contains(buf.String(), `level=ERROR`) || !strings.Contains(buf.String(), `cause="seeker can't seek"`) {
		t.Fatalf("seek default 500 access log missing cause: %s", buf.String())
	}
}
