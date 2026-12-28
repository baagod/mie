package mie

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func doReq(h http.Handler, method, target string, body io.Reader, hdrs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for i := 0; i+1 < len(hdrs); i += 2 {
		if hdrs[i+1] != "" {
			req.Header.Add(hdrs[i], hdrs[i+1])
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func doGet(h http.Handler, target string, hdrs ...string) *httptest.ResponseRecorder {
	return doReq(h, http.MethodGet, target, nil, hdrs...)
}

func doCanceledGet(h http.Handler, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	ctx, cancel := context.WithCancel(req.Context())
	cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func doJSON(h http.Handler, method, target, body string, hdrs ...string) *httptest.ResponseRecorder {
	return doReq(h, method, target, strings.NewReader(body), append([]string{HeaderContentType, MIMEJSON}, hdrs...)...)
}

func doServerReq(t *testing.T, h http.Handler, method, path string) (*http.Response, []byte) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("ReadAll %s %s: %v", method, path, err)
	}
	return resp, body
}

// testApp 只给不走路由的单元写/上下文测试提供默认 Logger 与配置。
var testApp = New()

func newTestCtx(w http.ResponseWriter, req *http.Request) *Ctx {
	return newCtx(w, req, testApp)
}

func mustPanicWith(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		v := recover()
		if v == nil {
			if want == "" {
				t.Fatal("expected panic")
			}
			t.Fatalf("want panic containing %q", want)
		}
		if want == "" {
			return
		}
		if got, ok := v.(string); !ok || !strings.Contains(got, want) {
			t.Fatalf("panic = %v, want containing %q", v, want)
		}
	}()
	f()
}

// syncBuffer 允许请求 goroutine 写日志的同时，测试 goroutine 读取快照。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testLogger 返回写入内存的 Logger 及其缓冲区，便于断言日志内容。
func testLogger() (*slog.Logger, *syncBuffer) {
	var buf syncBuffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: LevelTrace})), &buf
}

type discardRW struct{ h http.Header }

func (d *discardRW) Header() http.Header               { return d.h }
func (d *discardRW) Write(p []byte) (int, error)       { return len(p), nil }
func (d *discardRW) WriteString(s string) (int, error) { return len(s), nil }
func (d *discardRW) WriteHeader(int)                   {}

// spyWriter 记录 WriteHeader 状态码序列并支持按需检查写头时的响应头快照。
type spyWriter struct {
	h       http.Header
	codes   []int
	onWrite func(code int, h http.Header)
}

func (s *spyWriter) Header() http.Header         { return s.h }
func (s *spyWriter) Write(p []byte) (int, error) { return len(p), nil }
func (s *spyWriter) WriteHeader(code int) {
	s.codes = append(s.codes, code)
	if s.onWrite != nil {
		s.onWrite(code, s.h)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// multipartFileRequest 构造含一个文件 part 的请求。
func multipartFileRequest(t *testing.T, field, name, content string) *http.Request {
	t.Helper()

	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, err := w.CreateFormFile(field, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/", &b)
	req.Header.Set(HeaderContentType, w.FormDataContentType())
	return req
}

// multipartValueRequest 构造含一个普通字段 part 的请求。
func multipartValueRequest(t *testing.T, field, value string) *http.Request {
	t.Helper()

	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	if err := w.WriteField(field, value); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/", &b)
	req.Header.Set(HeaderContentType, w.FormDataContentType())
	return req
}

var staticDirtyHeaders = []string{
	HeaderAge, HeaderETag, HeaderExpires,
	HeaderContentType, HeaderLastModified, HeaderAcceptRanges,
	HeaderContentRange, HeaderCacheControl, HeaderContentLength,
	HeaderContentLanguage, HeaderContentLocation, HeaderContentEncoding,
	HeaderTransferEncoding, HeaderContentDisposition,
}

func setStaticDirtyHeaders(wh http.Header, withTE bool) {
	wh.Set(HeaderAge, "60")
	wh.Set(HeaderETag, `"v1"`)
	wh.Set(HeaderExpires, "Wed, 21 Oct 2026 07:28:00 GMT")
	wh.Set(HeaderContentType, "application/wasm")
	wh.Set(HeaderLastModified, "Wed, 21 Oct 2026 07:28:00 GMT")
	wh.Set(HeaderAcceptRanges, "bytes")
	wh.Set(HeaderContentRange, "bytes */999")
	wh.Set(HeaderCacheControl, "public, max-age=31536000, immutable")
	wh.Set(HeaderContentLength, "9999")
	wh.Set(HeaderContentLanguage, "en-US")
	wh.Set(HeaderContentLocation, "/wrong.wasm")
	wh.Set(HeaderContentEncoding, "gzip")
	if withTE {
		wh.Set(HeaderTransferEncoding, "chunked")
	}
	wh.Set(HeaderContentDisposition, `attachment; filename="wrong.pdf"`)
	wh.Set(HeaderSetCookie, "sid=keep")
}

func assertHeadersCleared(t *testing.T, label string, h http.Header, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if got := h.Get(k); got != "" {
			t.Fatalf("%s: leaked %s=%q, want cleared", label, k, got)
		}
	}
}

func newStaticLogApp() (*App, *bytes.Buffer, *error) {
	var buf bytes.Buffer
	var seenErr error
	r := New(Config{
		Logger: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})),
		ErrorHandler: func(_ *Ctx, err error) error {
			seenErr = err
			return err
		},
	})
	return r, &buf, &seenErr
}

func assertStatic500CauseLog(t *testing.T, seenErr, wantIs error, logOut, wantCause string) {
	t.Helper()
	if !errors.Is(seenErr, wantIs) {
		t.Fatalf("ErrorHandler err=%v, want errors.Is(%v)", seenErr, wantIs)
	}
	if e, ok := errors.AsType[*Error](seenErr); !ok || e.Status != http.StatusInternalServerError {
		t.Fatalf("ErrorHandler err=%v, want *Error status 500", seenErr)
	}
	if !strings.Contains(logOut, "level=ERROR") || !strings.Contains(logOut, "cause=") || !strings.Contains(logOut, wantCause) {
		t.Fatalf("access log=%q, want level=ERROR and cause containing %q", logOut, wantCause)
	}
}
