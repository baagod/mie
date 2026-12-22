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
		// 将 ReadDir 条目倒序，验证 serveDir 自身排序不依赖底层 FS 已有顺序。
		r.Static("/open", openFuncFS(func(name string) (fs.File, error) {
			f, err := base.Open(name)
			if err != nil {
				return nil, err
			}
			if d, ok := f.(fs.ReadDirFile); ok {
				return reverseReadDirFile{d}, nil
			}
			return f, nil
		}), "", StaticConfig{Browse: true})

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
		return openFuncFS(func(name string) (fs.File, error) {
			f, e := fsys.Open(name)
			if e != nil {
				return nil, e
			}
			if d, ok := f.(fs.ReadDirFile); ok {
				return &headReadDirSpyFile{ReadDirFile: d, calls: calls, failAt: failAt, err: err, nilEOF: nilEOF}, nil
			}
			return f, nil
		})
	}
	fsys := fstest.MapFS{
		"empty": {Mode: fs.ModeDir},
		"a.txt": {Data: []byte("a")},
	}

	var calls []int
	r := New()
	r.Static("/b", spyFS(fsys, &calls, 0, nil, false), "", StaticConfig{Browse: true})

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
	rErr.Static("/b", spyFS(fsys, &calls, 2, fs.ErrPermission, false), "", StaticConfig{Browse: true})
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
	rNilEOF.Static("/b", spyFS(fsys, &calls, 0, nil, true), "", StaticConfig{Browse: true})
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
