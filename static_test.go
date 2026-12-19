package mie

import (
	"cmp"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"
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

	// 不支持 io.ReadSeeker 的 fs.FS 剥离 Range/If-Range 并清除响应 Accept-Ranges，返回完整 200（避免 416、截断 206 或误导续传），且不改写原请求头。
	r.Static("/closed-ns", nonSeekerFS{staticDirFS}, "")
	for _, tc := range []struct{ rng, ifRng string }{
		{"", ""},
		{"bytes=0-1", ""},
		{"bytes=0-1, 3-4", ""},
		{"bytes=0-1", "Wed, 21 Oct 2015 07:28:00 GMT"},
	} {
		reqNS := httptest.NewRequest(http.MethodGet, "/closed-ns/sub/hello.txt", nil)
		if tc.rng != "" {
			reqNS.Header.Set(HeaderRange, tc.rng)
		}
		if tc.ifRng != "" {
			reqNS.Header.Set(HeaderIfRange, tc.ifRng)
		}
		recNS := httptest.NewRecorder()
		r.ServeHTTP(recNS, reqNS)
		if recNS.Code != http.StatusOK ||
			recNS.Body.String() != "hello" ||
			recNS.Header().Get(HeaderContentLength) != "5" ||
			recNS.Header().Get(HeaderAcceptRanges) != "" ||
			recNS.Header().Get(HeaderContentRange) != "" {
			t.Fatalf("GET /closed-ns/sub/hello.txt (Range=%q): status=%d len=%q ar=%q cr=%q body=%q, want 200 len=5 no Accept-Ranges/Content-Range",
				tc.rng, recNS.Code, recNS.Header().Get(HeaderContentLength), recNS.Header().Get(HeaderAcceptRanges), recNS.Header().Get(HeaderContentRange), recNS.Body.String())
		}
		if reqNS.Header.Get(HeaderRange) != tc.rng || reqNS.Header.Get(HeaderIfRange) != tc.ifRng {
			t.Fatalf("nonSeekerFS mutated request headers: Range=%q If-Range=%q", reqNS.Header.Get(HeaderRange), reqNS.Header.Get(HeaderIfRange))
		}
	}

	// 无扩展名或未知扩展名的非 io.ReadSeeker 文件（含 0 字节与超过 512 字节正文）必须完成内容嗅探并完整输出，不报 500。
	longText := strings.Repeat("abcdef01", 90) // 720B > 512B sniff buffer
	sniffFS := nonSeekerFS{fstest.MapFS{
		"README":          {Data: []byte("hello readme")},
		"data.unknownext": {Data: []byte(longText)},
		"empty":           {Data: nil},
	}}
	r.Static("/sniff-ns", sniffFS, "")
	for _, tc := range []struct{ path, wantBody, wantCT string }{
		{"/sniff-ns/README", "hello readme", "text/plain; charset=utf-8"},
		{"/sniff-ns/data.unknownext", longText, "text/plain; charset=utf-8"},
		{"/sniff-ns/empty", "", "text/plain; charset=utf-8"},
	} {
		recSniff := httptest.NewRecorder()
		r.ServeHTTP(recSniff, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if recSniff.Code != http.StatusOK ||
			recSniff.Header().Get(HeaderContentType) != tc.wantCT ||
			recSniff.Header().Get(HeaderAcceptRanges) != "" ||
			recSniff.Body.String() != tc.wantBody {
			t.Fatalf("GET %s (nonSeekerFS sniff): status=%d ct=%q ar=%q bodyLen=%d, want 200 %q ar=\"\" len=%d",
				tc.path, recSniff.Code, recSniff.Header().Get(HeaderContentType), recSniff.Header().Get(HeaderAcceptRanges), recSniff.Body.Len(), tc.wantCT, len(tc.wantBody))
		}
	}

	// 中间件预置 Content-Type（含显式 nil 抑制嗅探）时，非 io.ReadSeeker 无扩展名文件不得被预嗅探覆盖。
	htmlBody := "<html><body>hi</body></html>"
	presetFS := nonSeekerFS{fstest.MapFS{"README": {Data: []byte(htmlBody)}}}
	for _, tc := range []struct {
		name   string
		setCT  func(http.Header)
		wantCT string
	}{
		{"preset", func(h http.Header) { h.Set(HeaderContentType, "application/octet-stream") }, "application/octet-stream"},
		{"suppress-nil", func(h http.Header) { h[HeaderContentType] = nil }, ""},
	} {
		rPreset := New()
		rPreset.Use(func(c *Ctx, _ struct{}) error {
			tc.setCT(c.W.Header())
			return c.Next()
		})
		rPreset.Static("/p", presetFS, "")
		recP := httptest.NewRecorder()
		rPreset.ServeHTTP(recP, httptest.NewRequest(http.MethodGet, "/p/README", nil))
		if recP.Code != http.StatusOK || recP.Header().Get(HeaderContentType) != tc.wantCT || recP.Body.String() != htmlBody {
			t.Fatalf("nonSeekerFS %s Content-Type: status=%d ct=%q body=%q, want 200 %q %q",
				tc.name, recP.Code, recP.Header().Get(HeaderContentType), recP.Body.String(), tc.wantCT, htmlBody)
		}
	}

	// 非 io.ReadSeeker 无扩展名文件命中 412 Precondition Failed 时，必须清理预嗅探写入的 Content-Type，且不误删中间件预置头。
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	condFS := nonSeekerFS{fstest.MapFS{
		"README": {Data: []byte("hello"), ModTime: modTime},
		"empty":  {Data: nil, ModTime: modTime},
	}}
	for _, tc := range []struct {
		name   string
		path   string
		preset string
	}{
		{"sniffed", "/cond/README", ""},
		{"sniffed-empty", "/cond/empty", ""},
		{"preset", "/cond/README", "application/octet-stream"},
	} {
		rCond := New()
		if tc.preset != "" {
			rCond.Use(func(c *Ctx, _ struct{}) error {
				c.W.Header().Set(HeaderContentType, tc.preset)
				return c.Next()
			})
		}
		rCond.Static("/cond", condFS, "")
		recC := httptest.NewRecorder()
		reqC := httptest.NewRequest(http.MethodGet, tc.path, nil)
		reqC.Header.Set("If-Unmodified-Since", modTime.Add(-time.Hour).Format(http.TimeFormat))
		rCond.ServeHTTP(recC, reqC)
		if recC.Code != http.StatusPreconditionFailed || recC.Header().Get(HeaderContentType) != tc.preset || recC.Body.Len() != 0 {
			t.Fatalf("nonSeekerFS 412 (%s): status=%d ct=%q bodyLen=%d, want 412 %q 0",
				tc.name, recC.Code, recC.Header().Get(HeaderContentType), recC.Body.Len(), tc.preset)
		}
	}

	// 非 io.ReadSeeker 无扩展名文件命中 304 Not Modified 时，响应不得携带 Content-Type 或 Accept-Ranges。
	rCond304 := New()
	rCond304.Static("/cond", condFS, "")
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/cond/README", nil)
	req304.Header.Set("If-Modified-Since", modTime.Add(time.Hour).Format(http.TimeFormat))
	rCond304.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Header().Get(HeaderContentType) != "" || rec304.Header().Get(HeaderAcceptRanges) != "" || rec304.Body.Len() != 0 {
		t.Fatalf("nonSeekerFS 304: status=%d ct=%q ar=%q bodyLen=%d, want 304 \"\" \"\" 0",
			rec304.Code, rec304.Header().Get(HeaderContentType), rec304.Header().Get(HeaderAcceptRanges), rec304.Body.Len())
	}

	// 301 重定向必须保留原始查询参数。
	recQ := httptest.NewRecorder()
	r.ServeHTTP(recQ, httptest.NewRequest(http.MethodGet, "/closed/withidx?a=1", nil))
	if recQ.Code != http.StatusMovedPermanently || recQ.Header().Get("Location") != "withidx/?a=1" {
		t.Fatalf("GET /closed/withidx?a=1: status=%d location=%q, want 301 withidx/?a=1", recQ.Code, recQ.Header().Get("Location"))
	}

	// 名为 index.html 的子目录在 Browse 与 Browse+Fallback 下无斜杠访问均必须重定向到 index.html/ 而非 ./（锁定 direct && 守卫）。
	r.Static("/browse-spa", staticDirFS, "", StaticConfig{Browse: true, Fallback: "index.html"})
	for _, target := range []string{"/open/diridx/index.html", "/browse-spa/diridx/index.html"} {
		recDirIdx := httptest.NewRecorder()
		r.ServeHTTP(recDirIdx, httptest.NewRequest(http.MethodGet, target, nil))
		if recDirIdx.Code != http.StatusMovedPermanently || recDirIdx.Header().Get(HeaderLocation) != "index.html/" {
			t.Fatalf("GET %s: status=%d location=%q, want 301 index.html/", target, recDirIdx.Code, recDirIdx.Header().Get(HeaderLocation))
		}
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

func TestCachedFileReadSmallBuffer(t *testing.T) {
	f, err := fstest.MapFS{"f": {Data: []byte("world")}}.Open("f")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	cf := &cachedFile{File: f, prefix: []byte("hello ")}
	var buf [2]byte
	var got strings.Builder
	for {
		n, err := cf.Read(buf[:])
		got.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("cachedFile.Read: %v", err)
		}
	}
	if got.String() != "hello world" {
		t.Fatalf("cachedFile.Read small buffer: got %q, want %q", got.String(), "hello world")
	}
}
