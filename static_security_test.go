package mie

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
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
	// 非 ReadSeeker 带斜杠目录经 cachedServer 复用首次打开的 index.html，不触发二次 Open（after: 1 锁死单次打开，消除 TOCTOU 窗口）。
	toctouFS := nonSeekerFS{&permDeniedFS{fsys: docsBase, denied: "docs/index.html", err: fs.ErrNotExist, after: 1}}

	rErr := New()
	rErr.Static("/closed", statOKFS, "")
	rErr.Static("/spa", statOKFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/io-closed", statIOFS, "")
	rErr.Static("/browse", statOKFS, "", StaticConfig{Browse: true})
	rErr.Static("/io-browse", statIOFS, "", StaticConfig{Browse: true})
	rErr.Static("/io-parent", statMissingParentFS, "")
	rErr.Static("/perm-sub", permSubFS, "")
	rErr.Static("/toctou", toctouFS, "")
	statFailFS := statErrFS{FS: staticDirFS, err: errors.New("stat io fail")}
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
}

// 静态文件 404/403/500 错误响应必须清理中间件预置的缓存与编码头（对齐 net/http.serveError），保留无关自定义头与 Vary。
func TestRouterStaticErrorClearsHeaders(t *testing.T) {
	spaFS := staticSPAFS()
	rHdr := New()
	rHdr.Use(func(c *Ctx, _ struct{}) error {
		h := c.W.Header()
		h.Set(HeaderCacheControl, "public, max-age=31536000, immutable")
		h.Set(HeaderContentEncoding, "gzip")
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
	sniffErrCFS := &countFS{fsys: readErrFS{
		fsys: fstest.MapFS{"README": {Data: []byte("hi")}},
		err:  errors.New("stream io"),
	}}
	sniffUEOFCFS := &countFS{fsys: readErrFS{
		fsys: fstest.MapFS{"README": {Data: []byte("hi")}},
		err:  io.ErrUnexpectedEOF,
	}}
	rHdr.Static("/ioerr", &permDeniedFS{fsys: staticDirFS, denied: "withidx/index.html", err: errors.New("disk io")}, "")
	rHdr.Static("/sniff-read-err", sniffErrCFS, "")
	rHdr.Static("/sniff-ueof", sniffUEOFCFS, "")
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
		{"/sniff-read-err/README", "", http.StatusInternalServerError, false},
		{"/sniff-ueof/README", "", http.StatusInternalServerError, false},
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
		for _, k := range []string{HeaderCacheControl, HeaderContentEncoding, HeaderETag, HeaderLastModified} {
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
	if sniffErrCFS.opens != 1 || sniffErrCFS.closes != 1 {
		t.Fatalf("GET /sniff-read-err/README: opens=%d closes=%d, want 1/1", sniffErrCFS.opens, sniffErrCFS.closes)
	}
	if sniffUEOFCFS.opens != 1 || sniffUEOFCFS.closes != 1 {
		t.Fatalf("GET /sniff-ueof/README: opens=%d closes=%d, want 1/1", sniffUEOFCFS.opens, sniffUEOFCFS.closes)
	}
}

type readErrFS struct {
	fsys fs.FS
	err  error
}

type readErrFile struct {
	fs.File
	err error
}

func (f readErrFile) Read([]byte) (int, error) { return 0, f.err }

func (r readErrFS) Open(name string) (fs.File, error) {
	f, err := r.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return readErrFile{File: f, err: r.err}, nil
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
	// mapNotDir 深路径遇到首个前缀 fs.Stat 失败即早停透传原错，避免逐段 Stat 放大。
	deepCFS := &countFS{fsys: &permDeniedFS{fsys: staticDirFS, denied: "a/b/c/d", err: errors.New("disk io")}}
	rCount.Static("/io-deep", deepCFS, "")
	recDeep := httptest.NewRecorder()
	rCount.ServeHTTP(recDeep, httptest.NewRequest(http.MethodGet, "/io-deep/a/b/c/d", nil))
	if recDeep.Code != http.StatusInternalServerError || deepCFS.stats != 1 {
		t.Fatalf("GET /io-deep/a/b/c/d: status=%d stats=%d, want 500 stats=1", recDeep.Code, deepCFS.stats)
	}
	// 不实现 io.ReadSeeker 的自定义 fs.FS 回落 serveCached 时，单文件 /index.html 与 SPA 含 ".." 路径均须跳过 301/400 返回 200 且单次打开即关闭。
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
	// mapNotDir 遇到 syscall.ENOTDIR 必须直接短路返回 404，不得退化进逐段 fs.Stat 循环。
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
		{"/notdir/app.js/sub", "", http.StatusNotFound, "", ""},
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

	// 防御分支：RawPath 实际斜杠数少于前缀 slashes 时，trimPath 必须安全兜底为 "/" 而非越界切片。
	if rel, raw := trimPath(&url.URL{Path: "/p/q/app.js", RawPath: "/p%2Fq"}, "/p/q", 3); rel != "/app.js" || raw != "/" {
		t.Fatalf("trimPath short RawPath: got (%q, %q), want (/app.js, /)", rel, raw)
	}
}

// 并发高频命中 cachedServerPool（Browse 目录列表、非 ReadSeeker 已知扩展名文件与无扩展名预嗅探文件交替复用），
// 配合 -race 锁定池化槽位（含 s.sniff 缓冲与 prefix 切片）重置及跨请求隔离无数据竞争或串响应。
func TestRouterStaticCachedServerConcurrent(t *testing.T) {
	longBody := strings.Repeat("abcdef01", 90) // 720B > 512B sniff buffer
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
						rec.Header().Get(HeaderContentType) != "text/plain; charset=utf-8" ||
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
