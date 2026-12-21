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

	// 不支持 io.ReadSeeker 的 fs.FS 剥离 Range 并清除响应 Accept-Ranges，返回完整 200（避免 416、截断 206 或误导续传），且不改写原请求头。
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

	// 无扩展名或未知扩展名的非 io.ReadSeeker 文件（含 0 字节与长正文）不触发倒带嗅探，默认回落 application/octet-stream 并完整输出，不报 500。
	longText := strings.Repeat("abcdef01", 90)
	sniffFS := nonSeekerFS{fstest.MapFS{
		"README":          {Data: []byte("hello readme")},
		"data.unknownext": {Data: []byte(longText)},
		"empty":           {Data: nil},
	}}
	r.Static("/sniff-ns", sniffFS, "")
	for _, tc := range []struct{ path, wantBody, wantCT string }{
		{"/sniff-ns/README", "hello readme", "application/octet-stream"},
		{"/sniff-ns/data.unknownext", longText, "application/octet-stream"},
		{"/sniff-ns/empty", "", "application/octet-stream"},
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
		if recC.Code != http.StatusPreconditionFailed || recC.Header().Get(HeaderContentType) != "" || recC.Body.Len() != 0 {
			t.Fatalf("nonSeekerFS 412 (%s): status=%d ct=%q bodyLen=%d, want 412 \"\" 0",
				tc.name, recC.Code, recC.Header().Get(HeaderContentType), recC.Body.Len())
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
		"a#b.txt":         {Data: []byte("hash")},
		"a?b.txt":         {Data: []byte("q")},
		"100%.txt":        {Data: []byte("pct")},
		"a b.txt":         {Data: []byte("sp")},
		"a:b/index.html":  {Data: []byte("colon")},
		"中文/index.html": {Data: []byte("zh")},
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

type nonReadDirFS struct{ fs.FS }

func (f nonReadDirFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return struct{ fs.File }{file}, nil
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

type readDirErrFS struct {
	fs.FS
	err      error
	readDirs int
}

func (f *readDirErrFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return readDirErrFile{File: file, err: f.err, readDirs: &f.readDirs}, nil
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
	ioDirFS := &readDirErrFS{FS: ioCountFS, err: ioErr}

	var gotErr error
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error {
		gotErr = err
		return err
	}})
	r.Use(func(c *Ctx, _ struct{}) error {
		h := c.W.Header()
		h.Set(HeaderCacheControl, "public, max-age=31536000, immutable")
		h.Set(HeaderContentEncoding, "gzip")
		h.Set(HeaderContentDisposition, `attachment; filename="a.pdf"`)
		h.Set(HeaderETag, `"v1"`)
		h.Set(HeaderLastModified, modTime.Format(http.TimeFormat))
		return c.Next()
	})
	r.Static("/non-readdir", nonReadDirFS{baseFS}, "", StaticConfig{Browse: true})
	r.Static("/io-err", ioDirFS, "", StaticConfig{Browse: true})

	for _, tc := range []struct {
		path    string
		wantErr error
	}{
		{"/non-readdir/sub/", fs.ErrInvalid},
		{"/io-err/sub/", ioErr},
	} {
		gotErr = nil
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s: status=%d body=%q, want 500", tc.path, rec.Code, rec.Body.String())
		}
		if !errors.Is(gotErr, tc.wantErr) {
			t.Fatalf("GET %s: ErrorHandler err=%v, want %v", tc.path, gotErr, tc.wantErr)
		}
		if strings.Contains(rec.Body.String(), "Error reading directory") {
			t.Fatalf("GET %s bypassed fsFinish: body=%q", tc.path, rec.Body.String())
		}
		for _, k := range []string{HeaderCacheControl, HeaderContentEncoding, HeaderContentDisposition, HeaderETag, HeaderLastModified} {
			if v := rec.Header().Get(k); v != "" {
				t.Fatalf("GET %s leaked header %s=%q", tc.path, k, v)
			}
		}
	}
	// statFS 打开 sub 与 sub/index.html（不存在无需关闭），失败退出时须关闭 sub 句柄。
	if ioCountFS.opens != 2 || ioCountFS.closes != 1 || ioDirFS.readDirs != 1 {
		t.Fatalf("ioDirFS opens=%d closes=%d readDirs=%d, want 2/1/1", ioCountFS.opens, ioCountFS.closes, ioDirFS.readDirs)
	}

	// If-Modified-Since 命中 304 时跳过 ReadDir(-1)，避免多余目录读取。
	ioDirFS.readDirs = 0
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/io-err/sub/", nil)
	req304.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
	r.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || ioDirFS.readDirs != 0 {
		t.Fatalf("GET /io-err/sub/ IMS: status=%d readDirs=%d, want 304 readDirs=0", rec304.Code, ioDirFS.readDirs)
	}

	// 未实现 fs.ReadDirFile 的目录即使携带匹配 If-Modified-Since 也必须返回 500，不能误判 304。
	gotErr = nil
	recNoReadDirIMS := httptest.NewRecorder()
	reqNoReadDirIMS := httptest.NewRequest(http.MethodGet, "/non-readdir/sub/", nil)
	reqNoReadDirIMS.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
	r.ServeHTTP(recNoReadDirIMS, reqNoReadDirIMS)
	if recNoReadDirIMS.Code != http.StatusInternalServerError || !errors.Is(gotErr, fs.ErrInvalid) {
		t.Fatalf("GET /non-readdir/sub/ IMS: status=%d err=%v, want 500 fs.ErrInvalid", recNoReadDirIMS.Code, gotErr)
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
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/s/sub/", nil)
		req.Header.Set(HeaderIfModifiedSince, tc.ims)
		rMiss.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "a.txt") {
			t.Fatalf("GET /s/sub/ (%s): status=%d body=%q, want 200 containing a.txt", tc.name, rec.Code, rec.Body.String())
		}
	}
}

// Browse 目录列表与非 ReadSeeker 响应不走字节分段，必须清除中间件预置的 Accept-Ranges 与 Content-Range。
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

	// 1) Browse 目录 200
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/dir/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "a.txt") {
		t.Fatalf("GET /open/dir/: status=%d body=%q, want 200 listing", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(HeaderAcceptRanges); got != "" {
		t.Fatalf("GET /open/dir/: Accept-Ranges=%q, want cleared", got)
	}
	if got := rec.Header().Get(HeaderContentRange); got != "" {
		t.Fatalf("GET /open/dir/: Content-Range=%q, want cleared", got)
	}

	// 2) 非 ReadSeeker 带 Range 返回 200 完整正文
	rec200 := httptest.NewRecorder()
	req200 := httptest.NewRequest(http.MethodGet, "/ns/a.txt", nil)
	req200.Header.Set(HeaderRange, "bytes=1-2")
	r.ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK || rec200.Body.String() != "hello" {
		t.Fatalf("GET /ns/a.txt 200: status=%d body=%q, want 200 hello", rec200.Code, rec200.Body.String())
	}
	if got := rec200.Header().Get(HeaderAcceptRanges); got != "" {
		t.Fatalf("GET /ns/a.txt 200: Accept-Ranges=%q, want cleared", got)
	}
	if got := rec200.Header().Get(HeaderContentRange); got != "" {
		t.Fatalf("GET /ns/a.txt 200: Content-Range=%q, want cleared", got)
	}

	// 3) 非 ReadSeeker 命中 304
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/ns/a.txt", nil)
	req304.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
	r.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("GET /ns/a.txt 304: status=%d, want 304", rec304.Code)
	}
	if got := rec304.Header().Get(HeaderAcceptRanges); got != "" {
		t.Fatalf("GET /ns/a.txt 304: Accept-Ranges=%q, want cleared", got)
	}
	if got := rec304.Header().Get(HeaderContentRange); got != "" {
		t.Fatalf("GET /ns/a.txt 304: Content-Range=%q, want cleared", got)
	}

	// 4) 目录补斜杠 301 重定向同样不得保留 Accept-Ranges 与 Content-Range
	rec301 := httptest.NewRecorder()
	r.ServeHTTP(rec301, httptest.NewRequest(http.MethodGet, "/open/dir", nil))
	if rec301.Code != http.StatusMovedPermanently || rec301.Header().Get(HeaderLocation) != "dir/" {
		t.Fatalf("GET /open/dir 301: status=%d location=%q, want 301 dir/", rec301.Code, rec301.Header().Get(HeaderLocation))
	}
	if got := rec301.Header().Get(HeaderAcceptRanges); got != "" {
		t.Fatalf("GET /open/dir 301: Accept-Ranges=%q, want cleared", got)
	}
	if got := rec301.Header().Get(HeaderContentRange); got != "" {
		t.Fatalf("GET /open/dir 301: Content-Range=%q, want cleared", got)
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

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/dir/", nil))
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

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/dir/", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("modTime=%v status=%d, want 200", mt, rec.Code)
			}
			if got := rec.Header().Get(HeaderLastModified); got != "" {
				t.Fatalf("modTime=%v kept Last-Modified=%q, want empty", mt, got)
			}
		}
	})

	t.Run("携带If-None-Match时忽略If-Modified-Since不返回304", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header().Set("ETag", `"v2"`)
			return c.Next()
		})
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		req := httptest.NewRequest(http.MethodGet, "/open/dir/", nil)
		req.Header.Set(HeaderIfNoneMatch, `"v1"`)
		req.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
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
		r.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header().Set(HeaderContentType, MIMEText)
			return c.Next()
		})
		r.Static("/open", reverseDirFS{base}, "", StaticConfig{Browse: true})

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/open/dir/", nil))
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
		rNilCT.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header()[HeaderContentType] = nil
			return c.Next()
		})
		rNilCT.Static("/open", base, "", StaticConfig{Browse: true})

		recNil := httptest.NewRecorder()
		rNilCT.ServeHTTP(recNil, httptest.NewRequest(http.MethodGet, "/open/dir/", nil))
		if recNil.Code != http.StatusOK || recNil.Header().Get(HeaderContentType) != "" {
			t.Fatalf("nil CT suppression: status=%d ct=%q, want 200 empty", recNil.Code, recNil.Header().Get(HeaderContentType))
		}
	})

	t.Run("304命中时清理表示头与ETag对应的Last-Modified", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			h := c.W.Header()
			h.Set("ETag", `"v1"`)
			h.Set(HeaderLastModified, modTime.Format(http.TimeFormat))
			h.Set(HeaderContentType, MIMEText)
			h.Set(HeaderContentLength, "99")
			h.Set(HeaderContentEncoding, "gzip")
			return c.Next()
		})
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		req := httptest.NewRequest(http.MethodGet, "/open/dir/", nil)
		req.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("status=%d body=%q, want 304 empty", rec.Code, rec.Body.String())
		}
		for _, k := range []string{HeaderContentType, HeaderContentLength, HeaderContentEncoding, HeaderLastModified} {
			if got := rec.Header().Get(k); got != "" {
				t.Fatalf("304 kept header %s=%q", k, got)
			}
		}

		// 无 ETag 且命中 304 时以目录修改时间覆盖中间件预置的 Last-Modified。
		rNoETag := New()
		rNoETag.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header().Set(HeaderLastModified, modTime.Add(-time.Hour).Format(http.TimeFormat))
			return c.Next()
		})
		rNoETag.Static("/open", fsys, "", StaticConfig{Browse: true})
		rec2 := httptest.NewRecorder()
		rNoETag.ServeHTTP(rec2, req)
		if rec2.Code != http.StatusNotModified || rec2.Header().Get(HeaderLastModified) != modTime.Format(http.TimeFormat) {
			t.Fatalf("no-ETag 304 status=%d Last-Modified=%q, want 304 %q", rec2.Code, rec2.Header().Get(HeaderLastModified), modTime.Format(http.TimeFormat))
		}
	})

	t.Run("无ETag且未预置Last-Modified时304仍发目录Last-Modified", func(t *testing.T) {
		r := New()
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		req := httptest.NewRequest(http.MethodGet, "/open/dir/", nil)
		req.Header.Set(HeaderIfModifiedSince, modTime.Format(http.TimeFormat))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		wantLM := modTime.UTC().Format(http.TimeFormat)
		if rec.Code != http.StatusNotModified || rec.Header().Get(HeaderLastModified) != wantLM {
			t.Fatalf("304 status=%d Last-Modified=%q, want 304 %q", rec.Code, rec.Header().Get(HeaderLastModified), wantLM)
		}
	})

	t.Run("200目录GET与HEAD清除中间件预置Content-Length", func(t *testing.T) {
		r := New()
		r.Use(func(c *Ctx, _ struct{}) error {
			c.W.Header().Set(HeaderContentLength, "9999")
			return c.Next()
		})
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		srv := httptest.NewServer(r)
		defer srv.Close()

		resp, err := srv.Client().Get(srv.URL + "/open/dir/")
		if err != nil {
			t.Fatalf("GET /open/dir/: %v", err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil || resp.StatusCode != http.StatusOK || len(body) == 0 || resp.Header.Get(HeaderContentLength) == "9999" {
			t.Fatalf("GET status=%d cl=%q bodyLen=%d err=%v", resp.StatusCode, resp.Header.Get(HeaderContentLength), len(body), readErr)
		}

		recHead := httptest.NewRecorder()
		r.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, "/open/dir/", nil))
		if recHead.Code != http.StatusOK || recHead.Header().Get(HeaderContentLength) != "" {
			t.Fatalf("HEAD status=%d cl=%q, want 200 empty", recHead.Code, recHead.Header().Get(HeaderContentLength))
		}
	})

	t.Run("真实http.Server下HEAD目录不触发ErrBodyNotAllowed误报500", func(t *testing.T) {
		var seenErr error
		r := New(Config{
			ErrorHandler: func(_ *Ctx, err error) error {
				seenErr = err
				return err
			},
		})
		r.Static("/open", fsys, "", StaticConfig{Browse: true})

		srv := httptest.NewServer(r)
		defer srv.Close()

		resp, err := srv.Client().Head(srv.URL + "/open/dir/")
		if err != nil {
			t.Fatalf("HEAD: %v", err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusOK || len(body) != 0 {
			t.Fatalf("status=%d bodyLen=%d, want 200 empty", resp.StatusCode, len(body))
		}
		if seenErr != nil {
			t.Fatalf("unexpected ErrorHandler err on HEAD dir: %v", seenErr)
		}

		// 同时用 ResponseRecorder 验证 HEAD 早退确实跳过目录 HTML 写出。
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/open/dir/", nil))
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("recorder HEAD status=%d bodyLen=%d, want 200 0", rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get(HeaderLastModified); got != modTime.UTC().Format(http.TimeFormat) {
			t.Fatalf("recorder HEAD Last-Modified=%q, want %q", got, modTime.UTC().Format(http.TimeFormat))
		}
	})
}

// reverseDirFS 将 ReadDir 返回的条目倒序，用于验证 serveDir 自身排序不依赖底层 FS 已有顺序。
type reverseDirFS struct{ fs.FS }

func (r reverseDirFS) Open(name string) (fs.File, error) {
	f, err := r.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if d, ok := f.(fs.ReadDirFile); ok {
		return reverseReadDirFile{d}, nil
	}
	return f, nil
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
		wh.Set(HeaderAge, "60")
		wh.Set(HeaderETag, `"v1"`)
		wh.Set(HeaderExpires, "Wed, 21 Oct 2026 07:28:00 GMT")
		wh.Set(HeaderContentType, MIMEJSON)
		wh.Set(HeaderLastModified, "Wed, 21 Oct 2026 07:28:00 GMT")
		wh.Set(HeaderAcceptRanges, "bytes")
		wh.Set(HeaderContentRange, "bytes 0-9/100")
		wh.Set(HeaderCacheControl, "public, max-age=3600")
		wh.Set(HeaderContentLength, "9999")
		wh.Set(HeaderContentLanguage, "en")
		wh.Set(HeaderContentLocation, "/alt")
		wh.Set(HeaderContentEncoding, "gzip")
		wh.Set(HeaderContentDisposition, `attachment; filename="a.bin"`)
		wh.Set(HeaderVary, HeaderOrigin)
		wh.Set(HeaderSetCookie, "sid=1")
		wh.Set("X-Trace", "ok")
		return c.Next()
	})
	r.Static("/s", fsys, "")

	srv := httptest.NewServer(r)
	defer srv.Close()

	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	cases := []struct {
		path    string
		wantLoc string
	}{
		{"/s/docs", "docs/"},
		{"/s/docs/index.html", "./"},
		{"/s/app.js/", "../app.js"},
	}

	cleared := []string{
		HeaderAge, HeaderETag, HeaderExpires,
		HeaderContentType, HeaderLastModified, HeaderAcceptRanges,
		HeaderContentRange, HeaderCacheControl,
		HeaderContentLanguage, HeaderContentLocation, HeaderContentEncoding,
		HeaderContentDisposition,
	}

	for _, tc := range cases {
		resp, err := client.Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			t.Fatalf("GET %s ReadAll: %v", tc.path, readErr)
		}
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get(HeaderLocation) != tc.wantLoc || len(body) != 0 {
			t.Fatalf("GET %s: status=%d location=%q body=%q, want 301 %q empty", tc.path, resp.StatusCode, resp.Header.Get(HeaderLocation), body, tc.wantLoc)
		}
		if resp.ContentLength > 0 {
			t.Fatalf("GET %s: ContentLength=%d, want 0 or -1", tc.path, resp.ContentLength)
		}
		for _, k := range cleared {
			if got := resp.Header.Get(k); got != "" {
				t.Fatalf("GET %s: %s=%q, want cleared", tc.path, k, got)
			}
		}
		if resp.Header.Get(HeaderVary) != HeaderOrigin || resp.Header.Get(HeaderSetCookie) != "sid=1" || resp.Header.Get("X-Trace") != "ok" {
			t.Fatalf("GET %s: preserved headers mismatch: Vary=%q Set-Cookie=%q X-Trace=%q",
				tc.path, resp.Header.Get(HeaderVary), resp.Header.Get(HeaderSetCookie), resp.Header.Get("X-Trace"))
		}
	}
}

type headReadDirSpyFS struct {
	fsys   fs.FS
	calls  *[]int
	failAt int // 第几次 ReadDir 调用返回 err（1 起计数，0 表示不失败）
	err    error
	nilEOF bool // 模拟违约 FS：EOF 时返回 (nil, nil)
}

func (s headReadDirSpyFS) Open(name string) (fs.File, error) {
	f, err := s.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	if d, ok := f.(fs.ReadDirFile); ok {
		return &headReadDirSpyFile{ReadDirFile: d, calls: s.calls, failAt: s.failAt, err: s.err, nilEOF: s.nilEOF}, nil
	}
	return f, nil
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
	fsys := fstest.MapFS{
		"empty": {Mode: fs.ModeDir},
		"a.txt": {Data: []byte("a")},
	}

	var calls []int
	r := New()
	r.Static("/b", headReadDirSpyFS{fsys: fsys, calls: &calls}, "", StaticConfig{Browse: true})

	// 1) 非空目录 HEAD -> 200，分批 ReadDir(64) 读到 io.EOF
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/b/", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get(HeaderContentType) != MIMEHTML {
		t.Fatalf("HEAD /b/: status=%d bodyLen=%d ct=%q", rec.Code, rec.Body.Len(), rec.Header().Get(HeaderContentType))
	}
	if len(calls) != 2 || calls[0] != 64 || calls[1] != 64 {
		t.Fatalf("HEAD /b/ ReadDir calls=%v, want [64 64]", calls)
	}

	// 2) 空目录 HEAD -> 首次 ReadDir(64) 即 io.EOF 返回 200
	calls = nil
	recEmpty := httptest.NewRecorder()
	r.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodHead, "/b/empty/", nil))
	if recEmpty.Code != http.StatusOK || recEmpty.Body.Len() != 0 || recEmpty.Header().Get(HeaderContentType) != MIMEHTML {
		t.Fatalf("HEAD /b/empty/: status=%d bodyLen=%d ct=%q", recEmpty.Code, recEmpty.Body.Len(), recEmpty.Header().Get(HeaderContentType))
	}
	if len(calls) != 1 || calls[0] != 64 {
		t.Fatalf("HEAD /b/empty/ ReadDir calls=%v, want [64]", calls)
	}

	// 3) 首批成功、第二批返回权限错误 -> HEAD 透传 403 且 fsFinish 清理 Content-Type 回 text/plain
	calls = nil
	rErr := New()
	rErr.Static("/b", headReadDirSpyFS{fsys: fsys, calls: &calls, failAt: 2, err: fs.ErrPermission}, "", StaticConfig{Browse: true})
	recErr := httptest.NewRecorder()
	rErr.ServeHTTP(recErr, httptest.NewRequest(http.MethodHead, "/b/", nil))
	if recErr.Code != http.StatusForbidden || recErr.Header().Get(HeaderContentType) != MIMEText {
		t.Fatalf("HEAD /b/ mid-err: status=%d ct=%q, want 403 %s", recErr.Code, recErr.Header().Get(HeaderContentType), MIMEText)
	}
	if len(calls) != 2 || calls[0] != 64 || calls[1] != 64 {
		t.Fatalf("HEAD /b/ mid-err ReadDir calls=%v, want [64 64]", calls)
	}

	// 4) 违约 FS 在 EOF 返回 (nil, nil) -> 正常退出返回 200，不死循环
	calls = nil
	rNilEOF := New()
	rNilEOF.Static("/b", headReadDirSpyFS{fsys: fsys, calls: &calls, nilEOF: true}, "", StaticConfig{Browse: true})
	recNilEOF := httptest.NewRecorder()
	rNilEOF.ServeHTTP(recNilEOF, httptest.NewRequest(http.MethodHead, "/b/", nil))
	if recNilEOF.Code != http.StatusOK || len(calls) != 2 {
		t.Fatalf("HEAD /b/ nilEOF: status=%d calls=%v, want 200 [64 64]", recNilEOF.Code, calls)
	}
}

// 前置中间件通过 c.Status 预设非 200 状态码（如 202/204）时，Browse 目录列表 GET 须显式写出 200，
// 与 HEAD、普通文件及重定向路径一致，不得继承 204 导致真实连接写出正文触发 ErrBodyNotAllowed。
func TestRouterStaticServeDirIgnoresPresetStatus(t *testing.T) {
	fsys := fstest.MapFS{
		"dir/a.txt": {Data: []byte("hello")},
	}

	for _, preset := range []int{http.StatusAccepted, http.StatusNoContent} {
		t.Run(http.StatusText(preset), func(t *testing.T) {
			var errCount int
			r := New(Config{
				ErrorHandler: func(c *Ctx, err error) error {
					errCount++
					return err
				},
			})
			r.Use(func(c *Ctx, _ struct{}) error {
				c.Status(preset)
				return c.Next()
			})
			r.Static("/open", fsys, "", StaticConfig{Browse: true})

			srv := httptest.NewServer(r)
			defer srv.Close()

			resp, err := http.Get(srv.URL + "/open/dir/")
			if err != nil {
				t.Fatalf("GET /open/dir/: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if resp.StatusCode != http.StatusOK || errCount != 0 {
				t.Fatalf("GET /open/dir/ (preset=%d): status=%d errCount=%d, want 200 0 (body=%q)", preset, resp.StatusCode, errCount, string(body))
			}
			if !strings.Contains(string(body), `href="a.txt"`) {
				t.Fatalf("GET /open/dir/: body=%q, want a.txt link", string(body))
			}
		})
	}
}
