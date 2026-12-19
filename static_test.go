package mie

import (
	"cmp"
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

func TestRouterStaticDirectory(t *testing.T) {
	fsys := fstest.MapFS{
		"app.js":        {Data: []byte("console.log('mie')")},
		"sub/hello.txt": {Data: []byte("hello")},
	}

	r := New()
	r.Static("/static", fsys, "")
	r.Group("/api").Static("assets", fsys, "")

	for _, tc := range []struct {
		method string
		path   string
		status int
		body   string
	}{
		{http.MethodGet, "/static/app.js", http.StatusOK, "console.log('mie')"},
		{http.MethodHead, "/static/app.js", http.StatusOK, ""},
		{http.MethodGet, "/static/sub/hello.txt", http.StatusOK, "hello"},
		{http.MethodPost, "/static/app.js", http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/static", http.StatusTemporaryRedirect, ""},
		{http.MethodGet, "/api/assets/app.js", http.StatusOK, "console.log('mie')"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s %s: status = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Fatalf("%s %s: body = %q, want %q", tc.method, tc.path, rec.Body.String(), tc.body)
		}
	}
}

func TestRouterStaticRoot(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html": {Data: []byte("<h1>mie</h1>")},
		"app.js":     {Data: []byte("ok")},
	}

	for _, pattern := range []string{"/", ""} {
		r := New()
		r.Static(pattern, fsys, "")

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
			t.Fatalf("pattern=%q GET /app.js: status=%d body=%q", pattern, rec.Code, rec.Body.String())
		}

		recRedir := httptest.NewRecorder()
		r.ServeHTTP(recRedir, httptest.NewRequest(http.MethodGet, "/app.js/", nil))
		if recRedir.Code != http.StatusMovedPermanently {
			t.Fatalf("pattern=%q GET /app.js/: status=%d, want 301", pattern, recRedir.Code)
		}
	}
}

func TestRouterStaticSingleFileAndMiddleware(t *testing.T) {
	fsys := fstest.MapFS{
		"assets/icon.txt": {Data: []byte("icon")},
		"robots.txt":      {Data: []byte("User-agent: *")},
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.W.Header().Set("X-Static", "yes")
		return c.Next()
	})
	r.Static("/favicon.ico", fsys, "assets/icon.txt")
	r.Static("/clamped", fsys, "../robots.txt")
	r.Group("/api").Static("robots.txt", fsys, "robots.txt")

	for _, tc := range []struct {
		path string
		body string
	}{
		{"/favicon.ico", "icon"},
		{"/clamped", "User-agent: *"},
		{"/api/robots.txt", "User-agent: *"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != tc.body {
			t.Fatalf("GET %s: status=%d body=%q, want 200 %q", tc.path, rec.Code, rec.Body.String(), tc.body)
		}
		if got := rec.Header().Get("X-Static"); got != "yes" {
			t.Fatalf("GET %s: X-Static=%q, want yes", tc.path, got)
		}
	}
}

func TestRouterStaticPanics(t *testing.T) {
	fsys := fstest.MapFS{"a.txt": {Data: []byte("a")}}

	mustPanicWith(t, "mie: Static requires a non-nil fs.FS", func() {
		New().Static("/static", nil, "")
	})
	mustPanicWith(t, "mie: Static requires a non-nil fs.FS and at most one StaticConfig", func() {
		New().Static("/static", fsys, "", StaticConfig{}, StaticConfig{Browse: true})
	})
	mustPanicWith(t, "mie: StaticConfig is only supported in directory mode", func() {
		New().Static("/a", fsys, "a.txt", StaticConfig{Browse: true})
	})
	mustPanicWith(t, "mie: StaticConfig is only supported in directory mode", func() {
		New().Static("/a", fsys, "a.txt", StaticConfig{Fallback: "index.html"})
	})
	mustPanicWith(t, "mie: Static directory pattern must not contain wildcards", func() {
		New().Group("/tenants/{id}").Static("/static", fsys, "")
	})
	mustPanicWith(t, "mie: Static directory pattern must not contain wildcards", func() {
		New().Static("/{$}", fsys, "")
	})
}

func TestRouterStaticEdgeCases(t *testing.T) {
	fsys := fstest.MapFS{
		"app.js":          {Data: []byte("js")},
		"assets/icon.txt": {Data: []byte("icon")},
	}

	// 1. 非根 Group 下空 pattern：GET /api/app.js 200，GET /api 307 -> /api/。
	r := New()
	r.Group("/api").Static("", fsys, "")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/app.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Fatalf("GET /api/app.js: status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api", nil))
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/api/" {
		t.Fatalf("GET /api: status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 2. 目录模式下缺失文件返回静态文件的 404，不触发 NoMatchHandler。
	noMatchCalled := false
	r2 := New(Config{NoMatchHandler: func(*Ctx) error {
		noMatchCalled = true
		return nil
	}})
	r2.Static("/static", fsys, "")
	rec = httptest.NewRecorder()
	r2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/missing.js", nil))
	if rec.Code != http.StatusNotFound || noMatchCalled {
		t.Fatalf("GET /static/missing.js: status=%d noMatchCalled=%v", rec.Code, noMatchCalled)
	}

	// 3. 单文件模式方法约束：HEAD 200 空体，POST 405。
	r3 := New()
	r3.Static("/favicon.ico", fsys, "assets/icon.txt")
	rec = httptest.NewRecorder()
	r3.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/favicon.ico", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD /favicon.ico: status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	r3.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/favicon.ico", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /favicon.ico: status=%d, want 405", rec.Code)
	}

	// 4. 同层 r.Use 锁定非 struct{} IN 时 Static 应 panic，派生 Group 后可正常挂载。
	r4 := New()
	r4.Use(func(c *Ctx, _ routerInput) error { return c.Next() })
	mustPanicWith(t, "does not match middleware input", func() {
		r4.Static("/static", fsys, "")
	})
	r4.Group("/pub").Static("/static", fsys, "")
	rec = httptest.NewRecorder()
	r4.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/pub/static/app.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Fatalf("GET /pub/static/app.js: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestRouterStaticIndexHTMLAndEncodedPrefix(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":              {Data: []byte("root")},
		"home.html":               {Data: []byte("<h1>home</h1>")},
		"app.js":                  {Data: []byte("console.log(1)")},
		"sub/index.html":          {Data: []byte("sub")},
		"valid.seg/bad%zz/app.js": {Data: []byte("shadow")},
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		wantPath, wantRaw := c.R.URL.Path, c.R.URL.RawPath
		err := c.Next()
		if c.R.URL.Path != wantPath || c.R.URL.RawPath != wantRaw {
			t.Errorf("Static mutated c.R.URL: got (%q, %q), want (%q, %q)",
				c.R.URL.Path, c.R.URL.RawPath, wantPath, wantRaw)
		}
		return err
	})
	r.Static("/docs/index.html", fsys, "home.html")
	r.Static("/index.html", fsys, "home.html")
	r.Static("/v1.0", fsys, "")
	r.Static("/v2%2E0", fsys, "")
	r.Static("/a%2Fb", fsys, "")
	r.Static("/valid%2Eseg/bad%zz", fsys, "")

	for _, target := range []string{"/docs/index.html", "/index.html"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "<h1>home</h1>" {
			t.Fatalf("GET %s: status=%d body=%q, want 200 <h1>home</h1>", target, rec.Code, rec.Body.String())
		}
	}

	for _, target := range []string{
		"/v1.0/app.js", "/v1%2E0/app.js", "/v2.0/app.js", "/v2%2E0/app.js",
		"/a%2Fb/app.js", "/valid%2Eseg/bad%25zz/app.js", "/valid.seg/bad%25zz/app.js",
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "console.log(1)" {
			t.Fatalf("GET %s: status=%d body=%q, want 200 console.log(1)", target, rec.Code, rec.Body.String())
		}
	}

	for _, target := range []string{"/v1%2E0/", "/v2%2E0/", "/a%2Fb/", "/valid%2Eseg/bad%25zz/"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "root" {
			t.Fatalf("GET %s: status=%d body=%q, want 200 root", target, rec.Code, rec.Body.String())
		}
	}

	for _, target := range []string{"/v1%2E0/sub%2Findex.html", "/a%2Fb/sub%2Findex.html"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: status=%d, want 404", target, rec.Code)
		}
	}
}

type permDeniedFS struct {
	fsys   fs.FS
	denied string
	err    error
	after  int
}

func (p *permDeniedFS) Open(name string) (f fs.File, err error) {
	if name == p.denied {
		if p.after > 0 {
			p.after--
			return p.fsys.Open(name)
		}
		return nil, cmp.Or(p.err, fs.ErrPermission)
	}
	return p.fsys.Open(name)
}

type countFS struct {
	fsys      fs.FS
	opens     int
	closes    int
	stats     int
	fileStats int
}

type countFile struct {
	fs.File
	closes *int
	stats  *int
}

func (f countFile) Close() error {
	*f.closes++
	return f.File.Close()
}

func (f countFile) Stat() (fs.FileInfo, error) {
	*f.stats++
	return f.File.Stat()
}

func (c *countFS) Open(name string) (f fs.File, err error) {
	c.opens++
	if f, err = c.fsys.Open(name); err == nil {
		type readDir interface {
			ReadDir(int) ([]fs.DirEntry, error)
		}
		cf := countFile{File: f, closes: &c.closes, stats: &c.fileStats}
		if rdf, ok := f.(readDir); ok {
			return struct {
				countFile
				readDir
			}{cf, rdf}, nil
		}
		if s, ok := f.(io.Seeker); ok {
			return struct {
				countFile
				io.Seeker
			}{cf, s}, nil
		}
		return cf, nil
	}
	return
}

func (c *countFS) Stat(name string) (fs.FileInfo, error) {
	c.stats++
	return fs.Stat(c.fsys, name)
}

// statOKOpenDeniedFS 模拟 Stat 成功但 Open 返回 ErrPermission 的场景（如 0755 目录下的 000 index.html）。
type statOKOpenDeniedFS struct {
	fsys   fs.FS
	denied string
}

func (s statOKOpenDeniedFS) Stat(name string) (fs.FileInfo, error) { return fs.Stat(s.fsys, name) }
func (s statOKOpenDeniedFS) Open(name string) (fs.File, error) {
	if name == s.denied {
		return nil, fs.ErrPermission
	}
	return s.fsys.Open(name)
}

// nonSeekerFS 遮蔽 io.Seeker，用于验证 serveFile 对非 ReadSeeker 自定义 fs.FS 的回落路径。
type nonSeekerFS struct{ fs.FS }

func (n nonSeekerFS) Open(name string) (fs.File, error) {
	f, err := n.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if rdf, ok := f.(fs.ReadDirFile); ok {
		return struct{ fs.ReadDirFile }{rdf}, nil
	}
	return struct{ fs.File }{f}, nil
}

// statErrFS 模拟 Open 成功但 f.Stat() 返回 IO 错误的场景。
type statErrFS struct {
	fs.FS
	err error
}

type statErrFile struct {
	fs.File
	err error
}

func (f statErrFile) Stat() (fs.FileInfo, error) { return nil, f.err }
func (s statErrFS) Open(name string) (fs.File, error) {
	f, err := s.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return statErrFile{File: f, err: s.err}, nil
}

var staticDirFS = fstest.MapFS{
	"app.js":                      {Data: []byte("js")},
	"sub/hello.txt":               {Data: []byte("hello")},
	"withidx/index.html":          {Data: []byte("<h1>idx</h1>")},
	"diridx/index.html/nested.go": {Data: []byte("x")},
}

func staticSPAFS() fs.FS {
	return &permDeniedFS{
		fsys: fstest.MapFS{
			"index.html":    {Data: []byte("<h1>SPA</h1>")},
			"app.html":      {Data: []byte("<h1>APP</h1>")},
			"assets/app.js": {Data: []byte("bundle")},
			"empty/a.txt":   {Data: []byte("a")},
		},
		denied: "secret.txt",
	}
}

// 默认禁用目录列表：无 index.html 的根目录和子目录均返回 404，有 index.html 的正常返回 200；
// 同名 index.html 目录不泄露目录列表。
func TestRouterStaticDefaultAndBrowse(t *testing.T) {
	r := New()
	r.Static("/closed", staticDirFS, "")
	r.Static("/open", staticDirFS, "", StaticConfig{Browse: true})

	for _, tc := range []struct {
		path     string
		status   int
		contains string
	}{
		{"/closed/", http.StatusNotFound, ""},
		{"/closed/sub/", http.StatusNotFound, ""},
		{"/closed/sub", http.StatusNotFound, ""},
		{"/closed/diridx/", http.StatusNotFound, ""},
		{"/closed/withidx", http.StatusMovedPermanently, ""},
		{"/closed/withidx/", http.StatusOK, "<h1>idx</h1>"},
		{"/closed/app.js", http.StatusOK, "js"},
		{"/open/", http.StatusOK, "app.js"},
		{"/open/sub/", http.StatusOK, "hello.txt"},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("GET %s: status=%d, want %d (body=%q)", tc.path, rec.Code, tc.status, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("GET %s: body=%q, want substring %q", tc.path, rec.Body.String(), tc.contains)
		}
	}

	// 支持 io.ReadSeeker 的文件走 serveOpenFile 快路径，必须支持 Range 断点续传（206 Partial Content）。
	reqRange := httptest.NewRequest(http.MethodGet, "/closed/sub/hello.txt", nil)
	reqRange.Header.Set("Range", "bytes=0-1")
	recRange := httptest.NewRecorder()
	r.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent ||
		recRange.Header().Get("Accept-Ranges") != "bytes" ||
		recRange.Body.String() != "he" {
		t.Fatalf("GET /closed/sub/hello.txt (Range): status=%d accept-ranges=%q body=%q, want 206 bytes \"he\"",
			recRange.Code, recRange.Header().Get("Accept-Ranges"), recRange.Body.String())
	}

	// 301 重定向必须保留原始查询参数。
	recQ := httptest.NewRecorder()
	r.ServeHTTP(recQ, httptest.NewRequest(http.MethodGet, "/closed/withidx?a=1", nil))
	if recQ.Code != http.StatusMovedPermanently || recQ.Header().Get("Location") != "withidx/?a=1" {
		t.Fatalf("GET /closed/withidx?a=1: status=%d location=%q, want 301 withidx/?a=1", recQ.Code, recQ.Header().Get("Location"))
	}

	// 301 重定向必须对特殊字符与首段冒号做 URL 编码（对齐 net/http.localRedirect）。
	specialFS := fstest.MapFS{
		"a#b.txt":        {Data: []byte("hash")},
		"a?b.txt":        {Data: []byte("q")},
		"100%.txt":       {Data: []byte("pct")},
		"a b.txt":        {Data: []byte("sp")},
		"a:b/index.html": {Data: []byte("colon")},
		"中文/index.html":  {Data: []byte("zh")},
	}
	rEsc := New()
	rEsc.Static("/s", specialFS, "")
	for _, tc := range []struct{ target, wantLoc string }{
		{"/s/a%23b.txt/", "../a%23b.txt"},
		{"/s/a%3Fb.txt/?x=1", "../a%3Fb.txt?x=1"},
		{"/s/100%25.txt/", "../100%25.txt"},
		{"/s/a%20b.txt/", "../a%20b.txt"},
		{"/s/a:b?k=v", "./a:b/?k=v"},
		{"/s/%E4%B8%AD%E6%96%87", "%E4%B8%AD%E6%96%87/"},
	} {
		rec := httptest.NewRecorder()
		rEsc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get(HeaderLocation) != tc.wantLoc {
			t.Fatalf("GET %s: status=%d location=%q, want 301 %q", tc.target, rec.Code, rec.Header().Get(HeaderLocation), tc.wantLoc)
		}
	}

	// 异常 fs.FS 将根目录 "." 映射为普通文件时返回 500 而非非法 "../" 重定向。
	rFileRoot := New()
	rFileRoot.Static("/bad", openFuncFS(func(string) (fs.File, error) { return staticDirFS.Open("app.js") }), "")
	recBad := httptest.NewRecorder()
	rFileRoot.ServeHTTP(recBad, httptest.NewRequest(http.MethodGet, "/bad/", nil))
	if recBad.Code != http.StatusInternalServerError {
		t.Fatalf("GET /bad/: status=%d, want 500", recBad.Code)
	}
}

type openFuncFS func(string) (fs.File, error)

func (f openFuncFS) Open(name string) (fs.File, error) { return f(name) }

// SPA Fallback 模式：已有文件原样返回，缺失路径与无 index.html 的子目录回退到 Fallback，
// 缺失的 */index.html 路径不触发 301 重定向，原始 c.R.URL 不被改写，权限错误返回 403 不误回退。
func TestRouterStaticSPAFallback(t *testing.T) {
	spaFS := staticSPAFS()
	rSPA := New()
	rSPA.Use(func(c *Ctx, _ struct{}) error {
		wantPath, wantRaw := c.R.URL.Path, c.R.URL.RawPath
		err := c.Next()
		if err != nil {
			t.Errorf("Static returned non-nil error for %s: %v", c.R.URL.Path, err)
		}
		if c.R.URL.Path != wantPath || c.R.URL.RawPath != wantRaw {
			t.Errorf("Fallback mutated c.R.URL: got (%q, %q), want (%q, %q)",
				c.R.URL.Path, c.R.URL.RawPath, wantPath, wantRaw)
		}
		return err
	})
	rSPA.Static("/app", spaFS, "", StaticConfig{Fallback: "index.html"})
	rSPA.Static("/custom", spaFS, "", StaticConfig{Fallback: "app.html"})
	rSPA.Static("/browse-spa", spaFS, "", StaticConfig{Browse: true, Fallback: "index.html"})
	rSPA.Static("/broken", spaFS, "", StaticConfig{Fallback: "missing.html"})
	rSPA.Static("/dir-fb", spaFS, "", StaticConfig{Fallback: "empty"})
	rSPA.Static("/dot-fb", spaFS, "", StaticConfig{Fallback: "."})
	rSPA.Static("/file-is-dir", spaFS, "empty")

	for _, tc := range []struct {
		method   string
		path     string
		accept   string
		status   int
		contains string
	}{
		{http.MethodGet, "/app/", "", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/assets/app.js", "", http.StatusOK, "bundle"},
		{http.MethodGet, "/app/users/42", "text/html,application/xhtml+xml", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/users/42", "TEXT/HTML", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodHead, "/app/users/42", "text/html", http.StatusOK, ""},
		{http.MethodGet, "/app/api/typo", "application/json", http.StatusNotFound, ""},
		{http.MethodGet, "/app/assets/missing.js", "", http.StatusNotFound, ""},
		{http.MethodGet, "/app/empty", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/empty/", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/missing/index.html", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/app/secret.txt", "text/html", http.StatusForbidden, ""},
		{http.MethodGet, "/custom/dashboard", "text/html", http.StatusOK, "<h1>APP</h1>"},
		{http.MethodGet, "/browse-spa/empty/", "", http.StatusOK, "a.txt"},
		{http.MethodGet, "/browse-spa/users/42", "text/html", http.StatusOK, "<h1>SPA</h1>"},
		{http.MethodGet, "/broken/users/42", "text/html", http.StatusNotFound, ""},
		{http.MethodGet, "/dir-fb/users/42", "text/html", http.StatusNotFound, ""},
		{http.MethodGet, "/dot-fb/users/42", "text/html", http.StatusNotFound, ""},
		{http.MethodGet, "/file-is-dir", "", http.StatusNotFound, ""},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		rSPA.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("%s %s: status=%d, want %d (body=%q)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("%s %s: body=%q, want substring %q", tc.method, tc.path, rec.Body.String(), tc.contains)
		}
		if tc.method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s: expected empty body, got %q", tc.path, rec.Body.String())
		}
	}

	// SPA 回退分支必须带 Vary: Accept（无论 200 还是 404），且支持多行 Accept；已存在静态资源不加 Vary。
	for _, tc := range []struct {
		path     string
		accepts  []string
		status   int
		wantVary string
	}{
		{"/app/assets/app.js", nil, http.StatusOK, ""},
		{"/app/users/42", []string{"application/xhtml+xml", "text/html"}, http.StatusOK, HeaderAccept},
		{"/app/api/typo", []string{"application/json"}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{`application/json; profile="text/html"`}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{"application/vnd.text/html+json"}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{`application/json;foo="x, text/html;q=0.5"`}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{`application/json;foo="a\", text/html;q=1"`}, http.StatusNotFound, HeaderAccept},
		{"/app/users/42", []string{`application/json;foo="a\"b", text/html`}, http.StatusOK, HeaderAccept},
		{"/app/users/42", []string{`application/json;foo="x, y", text/html`}, http.StatusOK, HeaderAccept},
		{"/app/users/42", []string{`application/json;foo="a\\", text/html`}, http.StatusOK, HeaderAccept},
		{"/app/users/42", []string{"text/html;q=0"}, http.StatusOK, HeaderAccept},
		{"/app/users/42", []string{"text/html; charset=utf-8"}, http.StatusOK, HeaderAccept},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		for _, a := range tc.accepts {
			req.Header.Add(HeaderAccept, a)
		}
		rSPA.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Header().Get(HeaderVary) != tc.wantVary {
			t.Fatalf("GET %s accepts=%q: status=%d Vary=%q, want %d %q", tc.path, tc.accepts, rec.Code, rec.Header().Get(HeaderVary), tc.status, tc.wantVary)
		}
	}
}

// index.html 不可读时不回退目录列表，Stat 权限/IO 错误按 403/500 透传而非伪装 404 或 SPA。
func TestRouterStaticErrorPropagation(t *testing.T) {
	docsBase := fstest.MapFS{
		"index.html":      {Data: []byte("<h1>SPA</h1>")},
		"docs/index.html": {Data: []byte("<h1>docs</h1>")},
		"docs/secret.txt": {Data: []byte("secret")},
	}
	statOKFS := statOKOpenDeniedFS{fsys: docsBase, denied: "docs/index.html"}
	statPermFS := &permDeniedFS{fsys: docsBase, denied: "docs/index.html"}
	statIOFS := &permDeniedFS{fsys: docsBase, denied: "docs/index.html", err: errors.New("disk io")}
	statMissingParentFS := &permDeniedFS{fsys: docsBase, denied: "missing/sub", err: errors.New("disk io")}
	permSubFS := &permDeniedFS{fsys: docsBase, denied: "index.html/sub"}
	// 非 ReadSeeker 带斜杠目录经 cachedServer 复用首次打开的 index.html，不触发二次 Open（after: 1 锁死单次打开，消除 TOCTOU 窗口）。
	toctouFS := nonSeekerFS{&permDeniedFS{fsys: docsBase, denied: "docs/index.html", err: fs.ErrNotExist, after: 1}}

	rErr := New()
	rErr.Static("/closed", statOKFS, "")
	rErr.Static("/spa", statOKFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/perm-closed", statPermFS, "")
	rErr.Static("/perm-spa", statPermFS, "", StaticConfig{Fallback: "index.html"})
	rErr.Static("/io-closed", statIOFS, "")
	rErr.Static("/browse", statOKFS, "", StaticConfig{Browse: true})
	rErr.Static("/perm-browse", statPermFS, "", StaticConfig{Browse: true})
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
		{"/perm-closed/docs/", "", http.StatusForbidden},
		{"/perm-spa/docs/", "text/html", http.StatusForbidden},
		{"/perm-spa/docs/", "application/json", http.StatusForbidden},
		{"/io-closed/docs/", "", http.StatusInternalServerError},
		{"/browse/docs/", "", http.StatusForbidden},
		{"/perm-browse/docs/", "", http.StatusForbidden},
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
	rCount.Static("/open-ns", nsCFS, "", StaticConfig{Browse: true})
	rCount.Static("/spa-ns", nsCFS, "", StaticConfig{Fallback: "withidx/index.html"})
	rCount.Static("/browse-spa-ns", nsCFS, "", StaticConfig{Browse: true, Fallback: "withidx/index.html"})
	rCount.Static("/one-ns", nsCFS, "app.js")
	// 覆盖全部 5 种模式（Seek / 非 Seek）普通文件、带首页目录、列目录、SPA 回退与 301 重定向，零二次 Open/Stat。
	for _, tc := range []struct {
		fs                              *countFS
		target, accept                  string
		status, opens, closes, fileStat int
	}{
		{cfs, "/closed/app.js", "", http.StatusOK, 1, 1, 1},
		{cfs, "/open/app.js", "", http.StatusOK, 1, 1, 1},
		{cfs, "/spa/app.js", "", http.StatusOK, 1, 1, 1},
		{cfs, "/browse-spa/app.js", "", http.StatusOK, 1, 1, 1},
		{cfs, "/one", "", http.StatusOK, 1, 1, 1},
		{cfs, "/closed/withidx/", "", http.StatusOK, 2, 2, 2},
		{cfs, "/open/withidx/", "", http.StatusOK, 2, 2, 2},
		{cfs, "/spa/withidx/", "", http.StatusOK, 2, 2, 2},
		{cfs, "/browse-spa/withidx/", "", http.StatusOK, 2, 2, 2},
		{cfs, "/open/sub/", "", http.StatusOK, 2, 1, 1},
		{cfs, "/browse-spa/sub/", "", http.StatusOK, 2, 1, 1},
		{cfs, "/closed/app.js/", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/spa/app.js/", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/browse-spa/app.js/", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/browse-spa/sub", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/closed/withidx", "", http.StatusMovedPermanently, 2, 2, 2},
		{cfs, "/spa/withidx", "", http.StatusMovedPermanently, 2, 2, 2},
		{cfs, "/closed/withidx/index.html", "", http.StatusMovedPermanently, 1, 1, 1},
		{cfs, "/open/missing/index.html", "", http.StatusMovedPermanently, 0, 0, 0},
		{cfs, "/closed/sub/", "", http.StatusNotFound, 2, 1, 1},
		{cfs, "/closed/diridx/", "", http.StatusNotFound, 2, 2, 2},
		{nsCFS, "/closed-ns/app.js", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/open-ns/app.js", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/spa-ns/app.js", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/browse-spa-ns/app.js", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/one-ns", "", http.StatusOK, 1, 1, 1},
		{nsCFS, "/closed-ns/withidx/", "", http.StatusOK, 2, 2, 2},
		{nsCFS, "/open-ns/withidx/", "", http.StatusOK, 2, 2, 2},
		{nsCFS, "/spa-ns/withidx/", "", http.StatusOK, 2, 2, 2},
		{nsCFS, "/browse-spa-ns/withidx/", "", http.StatusOK, 2, 2, 2},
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
	for _, tc := range []struct{ path, loc string }{
		{"/spa/app.js/", "../app.js"},
		{"/spa/withidx", "withidx/"},
	} {
		cfs.opens, cfs.closes, cfs.stats = 0, 0, 0
		rec := httptest.NewRecorder()
		rCount.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != tc.loc {
			t.Fatalf("GET %s: status=%d location=%q, want 301 %s", tc.path, rec.Code, rec.Header().Get("Location"), tc.loc)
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
		{"/browse/foo%00bar", "", http.StatusNotFound, "", ""},
		{"/spa/foo%00bar", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/spa/foo%00bar", "application/json", http.StatusNotFound, "", HeaderAccept},
		{"/browse-spa/foo%00bar", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/closed/foo*bar", "", http.StatusNotFound, "", ""},
		{"/browse/foo%01bar", "", http.StatusNotFound, "", ""},
		{"/spa/foo*bar", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{"/spa/foo%01bar", "text/html", http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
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
		{"/a%2Fb/app.js", "", http.StatusOK, "JS"},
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

// 并发高频命中 cachedServerPool（Browse 目录列表与非 ReadSeeker 普通文件交替复用），
// 配合 -race 锁定池化槽位重置与跨请求隔离无数据竞争或串响应。
func TestRouterStaticCachedServerConcurrent(t *testing.T) {
	r := New()
	r.Static("/open", staticDirFS, "", StaticConfig{Browse: true})
	r.Static("/closed-ns", nonSeekerFS{staticDirFS}, "")

	const workers = 16
	const iters = 50
	var wg sync.WaitGroup
	wg.Add(workers)
	for id := range workers {
		go func() {
			defer wg.Done()
			for i := range iters {
				rec := httptest.NewRecorder()
				if (id+i)%2 == 0 {
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/sub/", nil))
					if rec.Code != http.StatusOK ||
						!strings.Contains(rec.Header().Get(HeaderContentType), "text/html") ||
						!strings.Contains(rec.Body.String(), "hello.txt") {
						t.Errorf("GET /open/sub/: status=%d ct=%q body=%q",
							rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
						return
					}
				} else {
					r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/closed-ns/app.js", nil))
					if rec.Code != http.StatusOK ||
						!strings.Contains(rec.Header().Get(HeaderContentType), "javascript") ||
						rec.Body.String() != "js" {
						t.Errorf("GET /closed-ns/app.js: status=%d ct=%q body=%q",
							rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String())
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
