package mie

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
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
	mustPanicWith(t, "mie: Static directory pattern must not contain wildcards", func() {
		New().Static("/a{b", fsys, "")
	})
	mustPanicWith(t, "mie: Static directory pattern must not contain wildcards", func() {
		New().Static("/a}b", fsys, "")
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

	// 4. 同层 Group.Use 锁定非 struct{} IN 时 Static 应 panic，派生子 Group 后可正常挂载。
	r4 := New()
	g4 := r4.Group("/g")
	g4.Use(func(c *Ctx, _ routerInput) error { return c.Next() })
	mustPanicWith(t, "does not match middleware input", func() {
		g4.Static("/static", fsys, "")
	})
	g4.Group("/pub").Static("/static", fsys, "")
	rec = httptest.NewRecorder()
	r4.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/g/pub/static/app.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "js" {
		t.Fatalf("GET /g/pub/static/app.js: status=%d body=%q", rec.Code, rec.Body.String())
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
			if e, ok := errors.AsType[*Error](err); !ok || e.Status < http.StatusBadRequest {
				t.Errorf("Static returned unexpected error for %s: %v", c.R.URL.Path, err)
			}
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

	// SPA 回退分支必须带 Vary: Accept（无论 200 还是 404），且支持多行 Accept；已存在静态资源与错误不加 Vary。
	for _, tc := range []struct {
		method   string
		path     string
		accepts  []string
		status   int
		contains string
		wantVary string
	}{
		{http.MethodGet, "/app/", nil, http.StatusOK, "<h1>SPA</h1>", ""},
		{http.MethodGet, "/app/assets/app.js", nil, http.StatusOK, "bundle", ""},
		{http.MethodGet, "/app/users/42", []string{"text/html,application/xhtml+xml"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/app/users/42", []string{"TEXT/HTML"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/app/users/42", []string{"application/xhtml+xml", "text/html"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodHead, "/app/users/42", []string{"text/html"}, http.StatusOK, "", HeaderAccept},
		{http.MethodGet, "/app/api/typo", []string{"application/json"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/app/users/42", []string{"*/*"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/app/users/42", []string{"text/*"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/app/assets/missing.js", nil, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/app/empty", []string{"text/html"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/app/empty/", []string{"text/html"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/app/missing/index.html", []string{"text/html"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/app/secret.txt", []string{"text/html"}, http.StatusForbidden, "", ""},
		{http.MethodGet, "/custom/dashboard", []string{"text/html"}, http.StatusOK, "<h1>APP</h1>", HeaderAccept},
		{http.MethodGet, "/browse-spa/empty/", nil, http.StatusOK, "a.txt", ""},
		{http.MethodGet, "/browse-spa/users/42", []string{"text/html"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/browse-spa/missing/index.html", []string{"text/html"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/browse-spa/missing/index.html", []string{"application/json"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/broken/users/42", []string{"text/html"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/dir-fb/users/42", []string{"text/html"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/dot-fb/users/42", []string{"text/html"}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/file-is-dir", nil, http.StatusNotFound, "", ""},
		{http.MethodGet, "/app/users/42", []string{`application/json;foo="x, text/html;q=0.5"`}, http.StatusNotFound, "", HeaderAccept},
		{http.MethodGet, "/app/users/42", []string{`application/json;foo="a\\", text/html`}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
		{http.MethodGet, "/app/users/42", []string{"text/html;q=0"}, http.StatusOK, "<h1>SPA</h1>", HeaderAccept},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, nil)
		for _, a := range tc.accepts {
			req.Header.Add(HeaderAccept, a)
		}
		rSPA.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Header().Get(HeaderVary) != tc.wantVary {
			t.Fatalf("%s %s accepts=%q: status=%d Vary=%q, want %d %q (body=%q)",
				tc.method, tc.path, tc.accepts, rec.Code, rec.Header().Get(HeaderVary), tc.status, tc.wantVary, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("%s %s: body=%q, want substring %q", tc.method, tc.path, rec.Body.String(), tc.contains)
		}
		if tc.method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatalf("HEAD %s: expected empty body, got %q", tc.path, rec.Body.String())
		}
	}
}

func TestRouterStaticTrailingDotOrSpace(t *testing.T) {
	// 即使 MapFS 中字面存在尾随点/空格路径，也必须在进 statFS 前拒掉。
	fsys := fstest.MapFS{
		"index.html":      {Data: []byte("<h1>ROOT</h1>")},
		"file.":           {Data: []byte("dot")},
		"file ":           {Data: []byte("space")},
		"dir./a.txt":      {Data: []byte("dir-dot")},
		"dir /a.txt":      {Data: []byte("dir-space")},
		"dir./index.html": {Data: []byte("dir-dot-idx")},
		"dir /index.html": {Data: []byte("dir-space-idx")},
		"a../b.txt":       {Data: []byte("double-dot")},
		"a . /b.txt":      {Data: []byte("mix")},
		"a.b.js":          {Data: []byte("ab")},
		"a..b":            {Data: []byte("a..b")},
		".env":            {Data: []byte("dotfile")},
		"..hidden":        {Data: []byte("dotdotfile")},
		"my file.txt":     {Data: []byte("midspace")},
		" lead/ok.txt":    {Data: []byte("leadspace")},
	}

	r := New()
	r.Static("/static", fsys, "")
	r.Static("/spa", fsys, "", StaticConfig{Fallback: "index.html"})

	rRoot := New()
	rRoot.Static("/", fsys, "")

	for _, tc := range []struct {
		app    *App
		target string
		accept string
		status int
		body   string
		vary   string
	}{
		// 尾随点/空格（字面与百分号编码）一律按不存在拦截，不暴露存在性
		{r, "/static/file.", "", http.StatusNotFound, "", ""},
		{r, "/static/file%20", "", http.StatusNotFound, "", ""},
		{r, "/static/dir./a.txt", "", http.StatusNotFound, "", ""},
		{r, "/static/dir%20/a.txt", "", http.StatusNotFound, "", ""},
		{r, "/static/dir./", "", http.StatusNotFound, "", ""},
		{r, "/static/dir%20/", "", http.StatusNotFound, "", ""},
		{r, "/static/file%2E", "", http.StatusNotFound, "", ""},
		{r, "/static/dir%2E/a.txt", "", http.StatusNotFound, "", ""},
		{r, "/static/a../b.txt", "", http.StatusNotFound, "", ""},
		{r, "/static/a%20.%20/b.txt", "", http.StatusNotFound, "", ""},
		{rRoot, "/file.", "", http.StatusNotFound, "", ""},
		{rRoot, "/dir./a.txt", "", http.StatusNotFound, "", ""},

		// 合法路径（含根、前导点/空格、段内点/空格）不得误杀
		{r, "/static/", "", http.StatusOK, "<h1>ROOT</h1>", ""},
		{r, "/static/a.b.js", "", http.StatusOK, "ab", ""},
		{r, "/static/a..b", "", http.StatusOK, "a..b", ""},
		{r, "/static/.env", "", http.StatusOK, "dotfile", ""},
		{r, "/static/..hidden", "", http.StatusOK, "dotdotfile", ""},
		{r, "/static/my%20file.txt", "", http.StatusOK, "midspace", ""},
		{r, "/static/%20lead/ok.txt", "", http.StatusOK, "leadspace", ""},
		{rRoot, "/", "", http.StatusOK, "<h1>ROOT</h1>", ""},
		{rRoot, "/a.b.js", "", http.StatusOK, "ab", ""},

		// SPA 模式下视作 fs.ErrNotExist：text/html 回退 200，非 HTML 404，均带 Vary: Accept
		{r, "/spa/dir./a.txt", "text/html", http.StatusOK, "<h1>ROOT</h1>", HeaderAccept},
		{r, "/spa/dir./a.txt", "application/json", http.StatusNotFound, "", HeaderAccept},
		{r, "/spa/file.", "text/html", http.StatusOK, "<h1>ROOT</h1>", HeaderAccept},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if tc.accept != "" {
			req.Header.Set(HeaderAccept, tc.accept)
		}
		tc.app.ServeHTTP(rec, req)
		if rec.Code != tc.status || rec.Header().Get(HeaderVary) != tc.vary {
			t.Fatalf("GET %s accept=%q: status=%d Vary=%q, want %d %q",
				tc.target, tc.accept, rec.Code, rec.Header().Get(HeaderVary), tc.status, tc.vary)
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Fatalf("GET %s: body=%q, want %q", tc.target, rec.Body.String(), tc.body)
		}
	}
}
