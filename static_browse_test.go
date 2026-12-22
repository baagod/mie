package mie

import (
	"errors"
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
