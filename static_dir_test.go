package mie

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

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
		rec := doGet(r, tc.path)
		if rec.Code != tc.status {
			t.Fatalf("GET %s: status=%d, want %d (body=%q)", tc.path, rec.Code, tc.status, rec.Body.String())
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("GET %s: body=%q, want substring %q", tc.path, rec.Body.String(), tc.contains)
		}
	}

	// 支持 io.ReadSeeker 的文件走 serveOpenFile 快路径，必须支持 Range 断点续传（206 Partial Content）。
	if rec := doGet(r, "/closed/sub/hello.txt", HeaderRange, "bytes=0-1"); rec.Code != http.StatusPartialContent ||
		rec.Header().Get(HeaderAcceptRanges) != "bytes" || rec.Body.String() != "he" {
		t.Fatalf("GET /closed/sub/hello.txt (Range): status=%d accept-ranges=%q body=%q, want 206 bytes \"he\"",
			rec.Code, rec.Header().Get(HeaderAcceptRanges), rec.Body.String())
	}

	// 不支持 io.ReadSeeker 的 fs.FS 剥离 Range 并清除响应 Accept-Ranges，返回完整 200，且不改写原请求头。
	r.Static("/closed-ns", nonSeekerFS{staticDirFS}, "")
	for _, tc := range []struct{ rng, ifRng string }{
		{"", ""},
		{"bytes=0-1", ""},
		{"bytes=0-1, 3-4", ""},
		{"bytes=0-1", "Wed, 21 Oct 2015 07:28:00 GMT"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/closed-ns/sub/hello.txt", nil)
		if tc.rng != "" {
			req.Header.Set(HeaderRange, tc.rng)
		}
		if tc.ifRng != "" {
			req.Header.Set(HeaderIfRange, tc.ifRng)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "hello" ||
			rec.Header().Get(HeaderContentLength) != "5" ||
			rec.Header().Get(HeaderAcceptRanges) != "" ||
			rec.Header().Get(HeaderContentRange) != "" {
			t.Fatalf("GET /closed-ns/sub/hello.txt (Range=%q): status=%d len=%q ar=%q cr=%q body=%q",
				tc.rng, rec.Code, rec.Header().Get(HeaderContentLength), rec.Header().Get(HeaderAcceptRanges), rec.Header().Get(HeaderContentRange), rec.Body.String())
		}
		if req.Header.Get(HeaderRange) != tc.rng || req.Header.Get(HeaderIfRange) != tc.ifRng {
			t.Fatalf("nonSeekerFS mutated request headers: Range=%q If-Range=%q", req.Header.Get(HeaderRange), req.Header.Get(HeaderIfRange))
		}
	}

	// 无扩展名或未知扩展名的非 io.ReadSeeker 文件（含 0 字节与长正文）不触发倒带嗅探，默认回落 application/octet-stream。
	longText := strings.Repeat("abcdef01", 90)
	r.Static("/sniff-ns", nonSeekerFS{fstest.MapFS{
		"README":          {Data: []byte("hello readme")},
		"data.unknownext": {Data: []byte(longText)},
		"empty":           {Data: nil},
	}}, "")
	for _, tc := range []struct{ path, wantBody string }{
		{"/sniff-ns/README", "hello readme"},
		{"/sniff-ns/data.unknownext", longText},
		{"/sniff-ns/empty", ""},
	} {
		rec := doGet(r, tc.path)
		if rec.Code != http.StatusOK || rec.Header().Get(HeaderContentType) != "application/octet-stream" ||
			rec.Header().Get(HeaderAcceptRanges) != "" || rec.Body.String() != tc.wantBody {
			t.Fatalf("GET %s (nonSeekerFS sniff): status=%d ct=%q ar=%q bodyLen=%d",
				tc.path, rec.Code, rec.Header().Get(HeaderContentType), rec.Header().Get(HeaderAcceptRanges), rec.Body.Len())
		}
	}

	// 中间件预置 Content-Type（含显式 nil 抑制嗅探）时，非 io.ReadSeeker 无扩展名文件不得被覆盖。
	htmlBody := "<html><body>hi</body></html>"
	presetFS := nonSeekerFS{fstest.MapFS{"README": {Data: []byte(htmlBody)}}}
	for _, tc := range []struct {
		name   string
		setCT  func(http.Header)
		wantCT string
	}{
		{"preset", func(wh http.Header) { wh.Set(HeaderContentType, "application/octet-stream") }, "application/octet-stream"},
		{"suppress-nil", func(wh http.Header) { wh[HeaderContentType] = nil }, ""},
	} {
		rPreset := New()
		rPreset.Use(func(c *Ctx, _ struct{}) error { tc.setCT(c.W.Header()); return c.Next() })
		rPreset.Static("/p", presetFS, "")
		if rec := doGet(rPreset, "/p/README"); rec.Code != http.StatusOK || rec.Header().Get(HeaderContentType) != tc.wantCT || rec.Body.String() != htmlBody {
			t.Fatalf("nonSeekerFS %s Content-Type: status=%d ct=%q body=%q, want 200 %q %q",
				tc.name, rec.Code, rec.Header().Get(HeaderContentType), rec.Body.String(), tc.wantCT, htmlBody)
		}
	}

	// 非 io.ReadSeeker 无扩展名文件命中 412 Precondition Failed 时，必须清理 Content-Type（含中间件预置头）。
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	condFS := nonSeekerFS{fstest.MapFS{
		"README": {Data: []byte("hello"), ModTime: modTime},
		"empty":  {Data: nil, ModTime: modTime},
	}}
	for _, tc := range []struct{ name, path, preset string }{
		{"sniffed", "/cond/README", ""},
		{"sniffed-empty", "/cond/empty", ""},
		{"preset", "/cond/README", "application/octet-stream"},
	} {
		rCond := New()
		if tc.preset != "" {
			rCond.Use(func(c *Ctx, _ struct{}) error { c.W.Header().Set(HeaderContentType, tc.preset); return c.Next() })
		}
		rCond.Static("/cond", condFS, "")
		rec := doGet(rCond, tc.path, HeaderIfUnmodifiedSince, modTime.Add(-time.Hour).Format(http.TimeFormat))
		if rec.Code != http.StatusPreconditionFailed || rec.Header().Get(HeaderContentType) != "" || rec.Body.Len() != 0 {
			t.Fatalf("nonSeekerFS 412 (%s): status=%d ct=%q bodyLen=%d, want 412 \"\" 0",
				tc.name, rec.Code, rec.Header().Get(HeaderContentType), rec.Body.Len())
		}
	}

	// 非 io.ReadSeeker 无扩展名文件命中 304 Not Modified 时，响应不得携带 Content-Type 或 Accept-Ranges。
	rCond304 := New()
	rCond304.Static("/cond", condFS, "")
	if rec := doGet(rCond304, "/cond/README", HeaderIfModifiedSince, modTime.Add(time.Hour).Format(http.TimeFormat)); rec.Code != http.StatusNotModified ||
		rec.Header().Get(HeaderContentType) != "" || rec.Header().Get(HeaderAcceptRanges) != "" || rec.Body.Len() != 0 {
		t.Fatalf("nonSeekerFS 304: status=%d ct=%q ar=%q bodyLen=%d, want 304 \"\" \"\" 0",
			rec.Code, rec.Header().Get(HeaderContentType), rec.Header().Get(HeaderAcceptRanges), rec.Body.Len())
	}

	// 301 重定向必须保留查询参数、正确处理名为 index.html 的子目录，并对特殊字符与首段冒号做 URL 编码。
	r.Static("/browse-spa", staticDirFS, "", StaticConfig{Browse: true, Fallback: "index.html"})
	rEsc := New()
	rEsc.Static("/s", fstest.MapFS{
		"a#b.txt":        {Data: []byte("hash")},
		"a?b.txt":        {Data: []byte("q")},
		"100%.txt":       {Data: []byte("pct")},
		"a b.txt":        {Data: []byte("sp")},
		"a:b/index.html": {Data: []byte("colon")},
		"中文/index.html":  {Data: []byte("zh")},
	}, "")
	for _, tc := range []struct {
		app     *App
		target  string
		wantLoc string
	}{
		{r, "/closed/withidx?a=1", "withidx/?a=1"},
		{r, "/open/diridx/index.html", "index.html/"},
		{r, "/browse-spa/diridx/index.html", "index.html/"},
		{rEsc, "/s/a%23b.txt/", "../a%23b.txt"},
		{rEsc, "/s/a%3Fb.txt/?x=1", "../a%3Fb.txt?x=1"},
		{rEsc, "/s/100%25.txt/", "../100%25.txt"},
		{rEsc, "/s/a%20b.txt/", "../a%20b.txt"},
		{rEsc, "/s/a:b?k=v", "./a:b/?k=v"},
		{rEsc, "/s/%E4%B8%AD%E6%96%87", "%E4%B8%AD%E6%96%87/"},
	} {
		if rec := doGet(tc.app, tc.target); rec.Code != http.StatusMovedPermanently || rec.Header().Get(HeaderLocation) != tc.wantLoc {
			t.Fatalf("GET %s: status=%d location=%q, want 301 %q", tc.target, rec.Code, rec.Header().Get(HeaderLocation), tc.wantLoc)
		}
	}

	// 异常 fs.FS 将根目录 "." 映射为普通文件时返回 500 而非非法 "../" 重定向。
	rFileRoot := New()
	rFileRoot.Static("/bad", openFuncFS(func(string) (fs.File, error) { return staticDirFS.Open("app.js") }), "")
	if rec := doGet(rFileRoot, "/bad/"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET /bad/: status=%d, want 500", rec.Code)
	}
}

type readDirErrFile struct {
	fs.File
	err      error
	readDirs *int
}

func (f readDirErrFile) ReadDir(int) ([]fs.DirEntry, error) {
	if f.readDirs != nil {
		*f.readDirs++
	}
	return nil, f.err
}

// Browse 模式下目录未实现 fs.ReadDirFile 或 ReadDir 返回错误时，须走 fsFinish 统一清头、进 ErrorHandler 并关闭句柄；
// 命中 If-Modified-Since 304 时不得触发 ReadDir(-1)。
func TestRouterStaticBrowseNonReadDirFile(t *testing.T) {
	modTime := time.Date(2026, 10, 21, 7, 28, 0, 500_000_000, time.UTC)
	baseFS := fstest.MapFS{
		"sub":       {Mode: fs.ModeDir | 0o755, ModTime: modTime},
		"sub/a.txt": {Data: []byte("a"), ModTime: modTime},
	}
	ioErr := errors.New("readdir io fail")
	ioCountFS := &countFS{fsys: baseFS}
	var readDirs int
	ioDirFS := wrapOpenFS(ioCountFS, func(f fs.File) fs.File {
		return readDirErrFile{File: f, err: ioErr, readDirs: &readDirs}
	})

	var gotErr error
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error { gotErr = err; return err }})
	r.Use(func(c *Ctx, _ struct{}) error {
		setStaticDirtyHeaders(c.W.Header(), false)
		return c.Next()
	})
	r.Static("/non-readdir", wrapOpenFS(baseFS, func(f fs.File) fs.File { return struct{ fs.File }{f} }), "", StaticConfig{Browse: true})
	r.Static("/io-err", ioDirFS, "", StaticConfig{Browse: true})

	for _, tc := range []struct {
		path    string
		wantErr error
	}{
		{"/non-readdir/sub/", fs.ErrInvalid},
		{"/io-err/sub/", ioErr},
	} {
		gotErr = nil
		rec := doGet(r, tc.path)
		if rec.Code != http.StatusInternalServerError || !errors.Is(gotErr, tc.wantErr) {
			t.Fatalf("GET %s: status=%d err=%v, want 500 %v", tc.path, rec.Code, gotErr, tc.wantErr)
		}
		if strings.Contains(rec.Body.String(), "Error reading directory") {
			t.Fatalf("GET %s bypassed fsFinish: body=%q", tc.path, rec.Body.String())
		}
		assertHeadersCleared(t, "GET "+tc.path, rec.Header(), HeaderCacheControl, HeaderContentEncoding, HeaderContentDisposition, HeaderETag, HeaderLastModified)
	}
	// statFS 打开 sub 与 sub/index.html（不存在无需关闭），失败退出时须关闭 sub 句柄。
	if ioCountFS.opens != 2 || ioCountFS.closes != 1 || readDirs != 1 {
		t.Fatalf("ioDirFS opens=%d closes=%d readDirs=%d, want 2/1/1", ioCountFS.opens, ioCountFS.closes, readDirs)
	}

	// If-Modified-Since 命中 304 时跳过 ReadDir(-1)，避免多余目录读取。
	readDirs = 0
	if rec := doGet(r, "/io-err/sub/", HeaderIfModifiedSince, modTime.Format(http.TimeFormat)); rec.Code != http.StatusNotModified || readDirs != 0 {
		t.Fatalf("GET /io-err/sub/ IMS: status=%d readDirs=%d, want 304 readDirs=0", rec.Code, readDirs)
	}

	// 未实现 fs.ReadDirFile 的目录即使携带匹配 If-Modified-Since 也必须返回 500，不能误判 304。
	gotErr = nil
	if rec := doGet(r, "/non-readdir/sub/", HeaderIfModifiedSince, modTime.Format(http.TimeFormat)); rec.Code != http.StatusInternalServerError || !errors.Is(gotErr, fs.ErrInvalid) {
		t.Fatalf("GET /non-readdir/sub/ IMS: status=%d err=%v, want 500 fs.ErrInvalid", rec.Code, gotErr)
	}

	// If-Modified-Since 未命中 304（旧时间、非法格式，或目录 ModTime 为零值 / Unix(0,0)）时须执行 ReadDir 并输出目录项。
	imsStr := modTime.Format(http.TimeFormat)
	for _, tc := range []struct {
		name string
		mod  time.Time
		ims  string
	}{
		{"older_ims", modTime, modTime.Add(-time.Second).Format(http.TimeFormat)},
		{"zero_mod", time.Time{}, imsStr},
		{"epoch_mod", time.Unix(0, 0).UTC(), imsStr},
		{"invalid_ims", modTime, "not-a-date"},
		{"subsec_year1", time.Date(1, 1, 1, 0, 0, 0, 500_000_000, time.UTC), "not-a-date"},
	} {
		rMiss := New()
		rMiss.Static("/s", fstest.MapFS{
			"sub":       {Mode: fs.ModeDir | 0o755, ModTime: tc.mod},
			"sub/a.txt": {Data: []byte("a"), ModTime: tc.mod},
		}, "", StaticConfig{Browse: true})
		if rec := doGet(rMiss, "/s/sub/", HeaderIfModifiedSince, tc.ims); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "a.txt") {
			t.Fatalf("GET /s/sub/ (%s): status=%d body=%q, want 200 containing a.txt", tc.name, rec.Code, rec.Body.String())
		}
	}
}

// Browse 目录列表、非 ReadSeeker 与 301 重定向响应不走字节分段，必须清除中间件预置的 Accept-Ranges 与 Content-Range。
func TestRouterStaticBrowseClearsAcceptRanges(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		c.W.Header().Set(HeaderAcceptRanges, "bytes")
		c.W.Header().Set(HeaderContentRange, "bytes */999")
		return c.Next()
	})
	r.Static("/open", fstest.MapFS{"dir/a.txt": {Data: []byte("a"), ModTime: modTime}}, "", StaticConfig{Browse: true})
	r.Static("/ns", nonSeekerFS{fstest.MapFS{"a.txt": {Data: []byte("hello"), ModTime: modTime}}}, "")

	for _, tc := range []struct {
		name     string
		target   string
		hdrs     []string
		status   int
		contains string
		wantLoc  string
	}{
		{"browse-200", "/open/dir/", nil, http.StatusOK, "a.txt", ""},
		{"ns-200", "/ns/a.txt", []string{HeaderRange, "bytes=1-2"}, http.StatusOK, "hello", ""},
		{"ns-304", "/ns/a.txt", []string{HeaderIfModifiedSince, modTime.Format(http.TimeFormat)}, http.StatusNotModified, "", ""},
		{"dir-301", "/open/dir", nil, http.StatusMovedPermanently, "", "dir/"},
	} {
		rec := doGet(r, tc.target, tc.hdrs...)
		if rec.Code != tc.status {
			t.Fatalf("%s: status=%d, want %d", tc.name, rec.Code, tc.status)
		}
		if tc.contains != "" && !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("%s: body=%q, want substring %q", tc.name, rec.Body.String(), tc.contains)
		}
		if tc.wantLoc != "" && rec.Header().Get(HeaderLocation) != tc.wantLoc {
			t.Fatalf("%s: Location=%q, want %q", tc.name, rec.Header().Get(HeaderLocation), tc.wantLoc)
		}
		assertHeadersCleared(t, tc.name, rec.Header(), HeaderAcceptRanges, HeaderContentRange)
	}
}

// serveDir 必须正确转义 HTML XSS、href 特殊字符与首段冒号协议，处理 304 + 规范化 ETag 对应的 Last-Modified 清理，
// 并在真实 http.Server 的 HEAD 请求下不触发 http.ErrBodyNotAllowed 误记 500。
func TestRouterStaticServeDirSecurityAndHead(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	fsys := fstest.MapFS{
		"dir":                            {Mode: fs.ModeDir | 0o755, ModTime: modTime},
		"dir/<img onerror=alert(1)>.txt": {Data: []byte("x"), ModTime: modTime},
		"dir/javascript:alert(1)":        {Data: []byte("y"), ModTime: modTime},
		"dir/a?b#c.txt":                  {Data: []byte("z"), ModTime: modTime},
		"dir/a&copy=1.txt":               {Data: []byte("a"), ModTime: modTime},
		"dir/sub/f.txt":                  {Data: []byte("s"), ModTime: modTime},
	}

	t.Run("XSS与href协议转义及升序排列", func(t *testing.T) {
		r := New()
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		rec := doGet(r, "/open/dir/")
		if rec.Code != http.StatusOK || rec.Header().Get(HeaderContentType) != MIMEHTML {
			t.Fatalf("status=%d ct=%q, want 200 %q", rec.Code, rec.Header().Get(HeaderContentType), MIMEHTML)
		}
		if got := rec.Header().Get(HeaderLastModified); got != modTime.UTC().Format(http.TimeFormat) {
			t.Fatalf("Last-Modified=%q, want %q", got, modTime.UTC().Format(http.TimeFormat))
		}
		body := rec.Body.String()
		if strings.Contains(body, "<img ") {
			t.Fatalf("body contains unescaped html tag: %q", body)
		}
		for _, want := range []string{
			`<a href="%3Cimg%20onerror=alert%281%29%3E.txt">&lt;img onerror=alert(1)&gt;.txt</a>`,
			`<a href="./javascript:alert%281%29">javascript:alert(1)</a>`,
			`<a href="a%3Fb%23c.txt">a?b#c.txt</a>`,
			`<a href="a&amp;copy=1.txt">a&amp;copy=1.txt</a>`,
			`<a href="sub/">sub/</a>`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("body=%q missing %q", body, want)
			}
		}
		if strings.Index(body, "a%3Fb%23c.txt") > strings.Index(body, "sub/") {
			t.Fatalf("entries not sorted ascending: %q", body)
		}
	})

	t.Run("零值与UnixEpoch修改时间省略Last-Modified", func(t *testing.T) {
		for _, mt := range []time.Time{{}, time.Unix(0, 0)} {
			r := New()
			r.Static("/open", fstest.MapFS{
				"dir":       {Mode: fs.ModeDir | 0o755, ModTime: mt},
				"dir/a.txt": {Data: []byte("a"), ModTime: mt},
			}, "", StaticConfig{Browse: true})

			rec := doGet(r, "/open/dir/")
			if rec.Code != http.StatusOK || rec.Header().Get(HeaderLastModified) != "" {
				t.Fatalf("modTime=%v status=%d Last-Modified=%q, want 200 empty", mt, rec.Code, rec.Header().Get(HeaderLastModified))
			}
		}
	})

	t.Run("携带If-None-Match时忽略If-Modified-Since不返回304", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error { c.W.Header().Set("ETag", `"v2"`); return c.Next() })
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		if rec := doGet(r, "/open/dir/", HeaderIfNoneMatch, `"v1"`, HeaderIfModifiedSince, modTime.Format(http.TimeFormat)); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("status=%d bodyLen=%d, want 200 non-empty", rec.Code, rec.Body.Len())
		}

		// 空值 If-None-Match 视同未提供，仍可命中 If-Modified-Since 返回 304。
		reqBlank := httptest.NewRequest(http.MethodGet, "/open/dir/", nil)
		reqBlank.Header.Set(HeaderIfNoneMatch, "")
		reqBlank.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
		recBlank := httptest.NewRecorder()
		r.ServeHTTP(recBlank, reqBlank)
		if recBlank.Code != http.StatusNotModified {
			t.Fatalf("blank If-None-Match status=%d, want 304", recBlank.Code)
		}
	})

	t.Run("乱序ReadDir条目升序排列且尊重预置Content-Type", func(t *testing.T) {
		base := fstest.MapFS{
			"dir":       {Mode: fs.ModeDir | 0o755, ModTime: modTime},
			"dir/z.txt": {Data: []byte("z"), ModTime: modTime},
			"dir/a.txt": {Data: []byte("a"), ModTime: modTime},
			"dir/m.txt": {Data: []byte("m"), ModTime: modTime},
		}
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error { c.W.Header().Set(HeaderContentType, MIMEText); return c.Next() })
		r.Static("/open", wrapOpenFS(base, func(f fs.File) fs.File {
			if d, ok := f.(fs.ReadDirFile); ok {
				return reverseReadDirFile{d}
			}
			return f
		}), "", StaticConfig{Browse: true})

		rec := doGet(r, "/open/dir/")
		if rec.Code != http.StatusOK || rec.Header().Get(HeaderContentType) != MIMEText {
			t.Fatalf("status=%d ct=%q, want 200 %q", rec.Code, rec.Header().Get(HeaderContentType), MIMEText)
		}
		body := rec.Body.String()
		ia, im, iz := strings.Index(body, "a.txt"), strings.Index(body, "m.txt"), strings.Index(body, "z.txt")
		if ia < 0 || im < 0 || iz < 0 || !(ia < im && im < iz) {
			t.Fatalf("entries not sorted ascending: %q", body)
		}

		// 显式 nil 抑制 Content-Type 时，serveDir 不得回写默认 MIMEHTML。
		rNilCT := New()
		rNilCT.Use(func(c *Ctx, _ struct{}) error { c.W.Header()[HeaderContentType] = nil; return c.Next() })
		rNilCT.Static("/open", base, "", StaticConfig{Browse: true})
		if recNil := doGet(rNilCT, "/open/dir/"); recNil.Code != http.StatusOK || recNil.Header().Get(HeaderContentType) != "" {
			t.Fatalf("nil CT suppression: status=%d ct=%q, want 200 empty", recNil.Code, recNil.Header().Get(HeaderContentType))
		}
	})

	t.Run("304命中时清理表示头与ETag对应的Last-Modified", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			wh := c.W.Header()
			wh.Set("ETag", `"v1"`)
			wh.Set(HeaderLastModified, modTime.Format(http.TimeFormat))
			wh.Set(HeaderContentType, MIMEText)
			wh.Set(HeaderContentLength, "99")
			wh.Set(HeaderContentEncoding, "gzip")
			return c.Next()
		})
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		ims := modTime.Format(http.TimeFormat)
		rec := doGet(r, "/open/dir/", HeaderIfModifiedSince, ims)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 304 empty", rec.Code, rec.Body.String())
		}
		assertHeadersCleared(t, "304", rec.Header(), HeaderContentType, HeaderContentLength, HeaderContentEncoding, HeaderLastModified)

		// 无 ETag 且命中 304 时以目录修改时间覆盖（或补齐）Last-Modified。
		for _, presetLM := range []string{modTime.Add(-time.Hour).Format(http.TimeFormat), ""} {
			rNoETag := New()
			if presetLM != "" {
				rNoETag.Use(func(c *Ctx, _ struct{}) error { c.W.Header().Set(HeaderLastModified, presetLM); return c.Next() })
			}
			rNoETag.Static("/open", fsys, "", StaticConfig{Browse: true})
			if rec2 := doGet(rNoETag, "/open/dir/", HeaderIfModifiedSince, ims); rec2.Code != http.StatusNotModified || rec2.Header().Get(HeaderLastModified) != ims {
				t.Fatalf("no-ETag 304 (preset=%q) status=%d Last-Modified=%q, want 304 %q", presetLM, rec2.Code, rec2.Header().Get(HeaderLastModified), ims)
			}
		}
	})

	t.Run("200目录GET与HEAD清除中间件预置Content-Length", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error { c.W.Header().Set(HeaderContentLength, "9999"); return c.Next() })
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		resp, body := doServerReq(t, r, http.MethodGet, "/open/dir/")
		if resp.StatusCode != http.StatusOK || len(body) == 0 || resp.Header.Get(HeaderContentLength) == "9999" {
			t.Fatalf("GET status=%d cl=%q bodyLen=%d", resp.StatusCode, resp.Header.Get(HeaderContentLength), len(body))
		}
		if recHead := doReq(r, http.MethodHead, "/open/dir/", nil); recHead.Code != http.StatusOK || recHead.Header().Get(HeaderContentLength) != "" {
			t.Fatalf("HEAD status=%d cl=%q, want 200 empty", recHead.Code, recHead.Header().Get(HeaderContentLength))
		}
	})

	t.Run("真实http.Server下HEAD目录不触发ErrBodyNotAllowed误报500", func(t *testing.T) {
		var seenErr error
		r := New(Config{ErrorHandler: func(_ *Ctx, err error) error { seenErr = err; return err }})
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		resp, body := doServerReq(t, r, http.MethodHead, "/open/dir/")
		if resp.StatusCode != http.StatusOK || len(body) != 0 || seenErr != nil {
			t.Fatalf("status=%d bodyLen=%d err=%v, want 200 0 nil", resp.StatusCode, len(body), seenErr)
		}

		// 同时用 ResponseRecorder 验证 HEAD 早退确实跳过目录 HTML 写出。
		rec := doReq(r, http.MethodHead, "/open/dir/", nil)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get(HeaderLastModified) != modTime.UTC().Format(http.TimeFormat) {
			t.Fatalf("recorder HEAD status=%d bodyLen=%d Last-Modified=%q", rec.Code, rec.Body.Len(), rec.Header().Get(HeaderLastModified))
		}
	})
}

type reverseReadDirFile struct{ fs.ReadDirFile }

func (r reverseReadDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	entries, err := r.ReadDirFile.ReadDir(n)
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	return entries, err
}

// 中间件预置陈旧表示/缓存/分片/传输头时，301 空体重定向（目录补斜杠、/index.html 归一、文件去斜杠）
// 在真实连接上必须清干净且客户端 ReadAll 不触发 unexpected EOF，同时保留非陈旧头（Vary、Set-Cookie、自定义头）。
func TestRouterStaticLocalRedirectClearsStaleHeaders(t *testing.T) {
	fsys := fstest.MapFS{
		"docs/index.html": {Data: []byte("<h1>docs</h1>")},
		"app.js":          {Data: []byte("console.log(1)")},
	}

	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		wh := c.W.Header()
		setStaticDirtyHeaders(wh, false)
		wh.Set(HeaderVary, HeaderOrigin)
		wh.Set("X-Trace", "ok")
		return c.Next()
	})
	r.Static("/s", fsys, "")

	srv := httptest.NewServer(r)
	defer srv.Close()

	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	cleared := []string{
		HeaderAge, HeaderETag, HeaderExpires,
		HeaderContentType, HeaderLastModified, HeaderAcceptRanges,
		HeaderContentRange, HeaderCacheControl,
		HeaderContentLanguage, HeaderContentLocation, HeaderContentEncoding,
		HeaderContentDisposition,
	}

	for _, tc := range []struct{ path, wantLoc string }{
		{"/s/docs", "docs/"},
		{"/s/docs/index.html", "./"},
		{"/s/app.js/", "../app.js"},
	} {
		resp, err := client.Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			t.Fatalf("GET %s ReadAll: %v", tc.path, readErr)
		}
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get(HeaderLocation) != tc.wantLoc || len(body) != 0 || resp.ContentLength > 0 {
			t.Fatalf("GET %s: status=%d location=%q body=%q cl=%d", tc.path, resp.StatusCode, resp.Header.Get(HeaderLocation), body, resp.ContentLength)
		}
		assertHeadersCleared(t, "GET "+tc.path, resp.Header, cleared...)
		if resp.Header.Get(HeaderVary) != HeaderOrigin || resp.Header.Get(HeaderSetCookie) != "sid=keep" || resp.Header.Get("X-Trace") != "ok" {
			t.Fatalf("GET %s: preserved headers mismatch: Vary=%q Set-Cookie=%q X-Trace=%q",
				tc.path, resp.Header.Get(HeaderVary), resp.Header.Get(HeaderSetCookie), resp.Header.Get("X-Trace"))
		}
	}
}

type headReadDirSpyFile struct {
	fs.ReadDirFile
	calls  *[]int
	failAt int
	err    error
	nilEOF bool
}

func (f *headReadDirSpyFile) ReadDir(n int) ([]fs.DirEntry, error) {
	*f.calls = append(*f.calls, n)
	if f.failAt > 0 && len(*f.calls) == f.failAt {
		return nil, f.err
	}
	entries, err := f.ReadDirFile.ReadDir(n)
	if f.nilEOF && errors.Is(err, io.EOF) {
		return nil, nil
	}
	return entries, err
}

// Browse 目录下 HEAD 分批调用 ReadDir(64) 直到 EOF：既避免全量切片分配，又与 GET 一致捕获中途枚举错误并防御 (nil, nil) 死循环。
func TestRouterStaticServeDirHeadBatchesReadDir(t *testing.T) {
	spyFS := func(fsys fs.FS, calls *[]int, failAt int, err error, nilEOF bool) fs.FS {
		return wrapOpenFS(fsys, func(f fs.File) fs.File {
			if d, ok := f.(fs.ReadDirFile); ok {
				return &headReadDirSpyFile{ReadDirFile: d, calls: calls, failAt: failAt, err: err, nilEOF: nilEOF}
			}
			return f
		})
	}
	fsys := fstest.MapFS{
		"empty": {Mode: fs.ModeDir},
		"a.txt": {Data: []byte("a")},
	}

	for _, tc := range []struct {
		name      string
		target    string
		failAt    int
		err       error
		nilEOF    bool
		wantCode  int
		wantCT    string
		wantCalls int
	}{
		{"non-empty", "/b/", 0, nil, false, http.StatusOK, MIMEHTML, 2},
		{"empty", "/b/empty/", 0, nil, false, http.StatusOK, MIMEHTML, 1},
		{"mid-err", "/b/", 2, fs.ErrPermission, false, http.StatusForbidden, MIMEText, 2},
		{"nil-eof", "/b/", 0, nil, true, http.StatusOK, MIMEHTML, 2},
	} {
		var calls []int
		r := New()
		r.Static("/b", spyFS(fsys, &calls, tc.failAt, tc.err, tc.nilEOF), "", StaticConfig{Browse: true})
		rec := doReq(r, http.MethodHead, tc.target, nil)
		if rec.Code != tc.wantCode || (tc.wantCode == http.StatusOK && rec.Body.Len() != 0) || rec.Header().Get(HeaderContentType) != tc.wantCT {
			t.Fatalf("%s: status=%d bodyLen=%d ct=%q, want %d 0 %q", tc.name, rec.Code, rec.Body.Len(), rec.Header().Get(HeaderContentType), tc.wantCode, tc.wantCT)
		}
		if len(calls) != tc.wantCalls {
			t.Fatalf("%s: ReadDir calls=%v, want len %d", tc.name, calls, tc.wantCalls)
		}
		for _, n := range calls {
			if n != 64 {
				t.Fatalf("%s: ReadDir batch=%v, want all 64", tc.name, calls)
			}
		}
	}
}

// 前置中间件通过 c.Status 预设非 200 状态码（如 202/204）时，Browse 目录列表 GET 须显式写出 200，
// 与 HEAD、普通文件及重定向路径一致，不得继承 204 导致真实连接写出正文触发 ErrBodyNotAllowed。
func TestRouterStaticServeDirIgnoresPresetStatus(t *testing.T) {
	fsys := fstest.MapFS{"dir/a.txt": {Data: []byte("hello")}}

	for _, preset := range []int{http.StatusAccepted, http.StatusNoContent} {
		t.Run(http.StatusText(preset), func(t *testing.T) {
			var errCount int
			r := New(Config{ErrorHandler: func(_ *Ctx, err error) error { errCount++; return err }})
			r.Use(func(c *Ctx, _ struct{}) error { c.Status(preset); return c.Next() })
			r.Static("/open", fsys, "", StaticConfig{Browse: true})

			resp, body := doServerReq(t, r, http.MethodGet, "/open/dir/")
			if resp.StatusCode != http.StatusOK || errCount != 0 || !strings.Contains(string(body), `href="a.txt"`) {
				t.Fatalf("GET /open/dir/ (preset=%d): status=%d errCount=%d body=%q", preset, resp.StatusCode, errCount, string(body))
			}
		})
	}
}
