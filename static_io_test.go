package mie

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

type readerFromRecorder struct {
	*httptest.ResponseRecorder
	calls int
}

func (r *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.calls++
	return io.Copy(r.ResponseRecorder, src)
}

func TestCachedServerReadFrom(t *testing.T) {
	r := New()
	r.Static("/ns", nonSeekerFS{fstest.MapFS{"hello.txt": {Data: []byte("hello")}}}, "")
	rec := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ns/hello.txt", nil))
	if rec.Code != http.StatusOK || rec.calls != 1 || rec.Body.String() != "hello" {
		t.Fatalf("GET /ns/hello.txt: status=%d readFromCalls=%d body=%q, want 200 1 \"hello\"",
			rec.Code, rec.calls, rec.Body.String())
	}
}

type partialErrFile struct {
	fs.File
	payload []byte
	readErr error
}

func (f *partialErrFile) Read(p []byte) (int, error) {
	n := copy(p, f.payload)
	return n, f.readErr
}

// serveOpenFile 归还 serveWriter 到对象池前必须清空 ResponseWriter、nsf、ioErr 与 err，覆盖成功与读错出口。
func TestServeWriterClearsPoolSlot(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))

	checkClean := func(t *testing.T, label string, s *serveWriter) {
		t.Helper()
		if *s != (serveWriter{}) {
			sfWriterPool.Put(s)
			t.Fatalf("%s: pooled serveWriter retained state: %+v", label, *s)
		}
	}

	// 1) 成功路径：无扩展名非 ReadSeeker 文件归还后全部槽位均为零，并确认观测到池槽复用。
	fsys := nonSeekerFS{fstest.MapFS{"README": {Data: []byte("TOPSECRET-CACHE-BUFFER-0123456789")}}}
	seen := make(map[*serveWriter]bool)
	reused := false
	for range 32 {
		f, fi, _, err := statFS(fsys, "README", false, false, false)
		if err != nil {
			t.Fatalf("statFS: %v", err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/README", nil)
		if err := serveOpenFile(rec, req, f, fi); err != nil {
			t.Fatalf("serveOpenFile: %v", err)
		}
		s := sfWriterPool.Get().(*serveWriter)
		checkClean(t, "success", s)
		if seen[s] {
			reused = true
		}
		seen[s] = true
		sfWriterPool.Put(s)
	}
	if !reused {
		t.Fatal("expected sfWriterPool to reuse at least one slot across 32 iterations")
	}

	// 2) 读错路径：Read 返回错误后归还池槽同样必须清零 nsf 与 ioErr 等全部字段。
	sentinel := errors.New("boom during read")
	baseFS := fstest.MapFS{"SECRET": {Data: []byte("ignored")}}
	for range 32 {
		f, fi, _, err := statFS(baseFS, "SECRET", false, false, false)
		if err != nil {
			t.Fatalf("statFS: %v", err)
		}
		f = &partialErrFile{File: f, payload: []byte("TOPSECRET-PARTIAL-READ-9876543210"), readErr: sentinel}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/SECRET", nil)
		if err := serveOpenFile(rec, req, f, fi); !errors.Is(err, sentinel) {
			t.Fatalf("serveOpenFile err=%v, want %v", err, sentinel)
		}
		s := sfWriterPool.Get().(*serveWriter)
		checkClean(t, "read error", s)
		sfWriterPool.Put(s)
	}
}

// 非 ReadSeeker 未知扩展名文件不触发 512B 嗅探：304/412/HEAD 均不触发 Read，GET 读错由 ReadFrom 透传给 ErrorHandler 与 ERROR 日志。
func TestRouterStaticNonSeekerPreconditionsAndHeadSkipRead(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	sentinel := errors.New("injected read error")
	baseFS := fstest.MapFS{"README": {Data: []byte("<html>ok</html>"), ModTime: modTime}}

	var seenErr error
	r := New(Config{
		ErrorHandler: func(_ *Ctx, err error) error {
			seenErr = err
			return err
		},
	})
	r.Static("/s", partialErrFS{fsys: baseFS, payload: []byte("<html>ok</html>"), readErr: sentinel}, "")

	// 1) If-None-Match: * 命中 304，不触发 Read 也不携带 Content-Type。
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/s/README", nil)
	req304.Header.Set("If-None-Match", "*")
	r.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Header().Get(HeaderContentType) != "" {
		t.Fatalf("304 status=%d ct=%q, want 304 empty ct", rec304.Code, rec304.Header().Get(HeaderContentType))
	}

	// 2) If-Match 不匹配命中 412，不触发 Read 也不携带 Content-Type。
	rec412 := httptest.NewRecorder()
	req412 := httptest.NewRequest(http.MethodGet, "/s/README", nil)
	req412.Header.Set("If-Match", `"no-match"`)
	r.ServeHTTP(rec412, req412)
	if rec412.Code != http.StatusPreconditionFailed || rec412.Header().Get(HeaderContentType) != "" {
		t.Fatalf("412 status=%d ct=%q, want 412 empty ct", rec412.Code, rec412.Header().Get(HeaderContentType))
	}

	// 3) HEAD 不发送正文，直接返回 application/octet-stream，不触发 Read。
	recHead := httptest.NewRecorder()
	r.ServeHTTP(recHead, httptest.NewRequest(http.MethodHead, "/s/README", nil))
	if recHead.Code != http.StatusOK || recHead.Header().Get(HeaderContentType) != "application/octet-stream" || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d ct=%q bodyLen=%d, want 200 application/octet-stream 0", recHead.Code, recHead.Header().Get(HeaderContentType), recHead.Body.Len())
	}
	if seenErr != nil {
		t.Fatalf("HEAD/304/412 unexpectedly triggered ErrorHandler: %v", seenErr)
	}

	// 4) GET 遇到真实 Read 错误时经 ReadFrom 透传给 ErrorHandler（归为 500 保留根因）。
	recGet := httptest.NewRecorder()
	r.ServeHTTP(recGet, httptest.NewRequest(http.MethodGet, "/s/README", nil))
	if !errors.Is(seenErr, sentinel) {
		t.Fatalf("GET ErrorHandler err=%v, want errors.Is(%v)", seenErr, sentinel)
	}
	if e, ok := errors.AsType[*Error](seenErr); !ok || e.Status != http.StatusInternalServerError {
		t.Fatalf("GET ErrorHandler err=%v, want *Error status 500", seenErr)
	}
}

type partialErrFS struct {
	fsys    fs.FS
	payload []byte
	readErr error
}

func (p partialErrFS) Open(name string) (fs.File, error) {
	f, err := p.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return &partialErrFile{File: f, payload: p.payload, readErr: p.readErr}, nil
}

// 非 ReadSeeker 文件嗅探完成后、正文流式读取阶段出错时，不得静默吞错：
// 错误须透传给 ErrorHandler（已提交后统一归为 500，不再映射 404/403）并在访问日志以 ERROR 级别记录 cause，
// 且不向已提交的半截正文追加错误文本。
func TestRouterStaticNonSeekerLateReadErrorLogged(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	data := bytes.Repeat([]byte("a"), 4096)
	baseFS := fstest.MapFS{"README": {Data: data, ModTime: modTime}}

	for _, tc := range []struct {
		name    string
		readErr error
	}{
		{"io", errors.New("late disk error")},
		{"not-exist", fs.ErrNotExist},
		{"permission", fs.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			var seenErr error
			r := New(Config{
				Logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})),
				ErrorHandler: func(_ *Ctx, err error) error {
					seenErr = err
					return err
				},
			})
			r.Static("/s", lateReadErrFS{fsys: baseFS, okBytes: 512, readErr: tc.readErr}, "")

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/s/README", nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200 (committed before late read error)", rec.Code)
			}
			if rec.Body.Len() != 512 || strings.Contains(rec.Body.String(), "Internal Server Error") {
				t.Fatalf("body len=%d contains error text? %v", rec.Body.Len(), strings.Contains(rec.Body.String(), "Internal Server Error"))
			}
			if !errors.Is(seenErr, tc.readErr) {
				t.Fatalf("ErrorHandler err=%v, want errors.Is(%v)", seenErr, tc.readErr)
			}
			if e, ok := errors.AsType[*Error](seenErr); !ok || e.Status != http.StatusInternalServerError {
				t.Fatalf("ErrorHandler err=%v, want *Error status 500", seenErr)
			}
			logOut := logBuf.String()
			if !strings.Contains(logOut, "level=ERROR") || !strings.Contains(logOut, "cause=") || !strings.Contains(logOut, tc.readErr.Error()) {
				t.Fatalf("access log=%q, want level=ERROR and cause containing %q", logOut, tc.readErr.Error())
			}
		})
	}
}

type lateReadErrFS struct {
	fsys    fs.FS
	okBytes int
	readErr error
}

func (l lateReadErrFS) Open(name string) (fs.File, error) {
	f, err := l.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return &lateReadErrFile{File: f, rem: l.okBytes, err: l.readErr}, nil
}

type lateReadErrFile struct {
	fs.File
	rem int
	err error
}

func (f *lateReadErrFile) Read(p []byte) (int, error) {
	if f.rem <= 0 {
		return 0, f.err
	}
	p = p[:min(len(p), f.rem)]
	n, err := f.File.Read(p)
	f.rem -= n
	return n, err
}

// ReadSeeker 文件正文中途读错时，须经 ReadFrom 捕获并透传给 ErrorHandler 与 ERROR 访问日志。
func TestRouterStaticSeekerLateReadErrorLogged(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	lateErr := errors.New("seeker disk read error")
	baseFS := fstest.MapFS{"app.js": {Data: bytes.Repeat([]byte("a"), 4096), ModTime: modTime}}

	var logBuf bytes.Buffer
	var seenErr error
	r := New(Config{
		Logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})),
		ErrorHandler: func(_ *Ctx, err error) error {
			seenErr = err
			return err
		},
	})
	r.Static("/s", lateReadErrSeekerFS{fsys: baseFS, okBytes: 512, readErr: lateErr}, "")

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/s/app.js", nil))

	if rec.Code != http.StatusOK || rec.Body.Len() != 512 {
		t.Fatalf("status=%d bodyLen=%d, want 200 and 512", rec.Code, rec.Body.Len())
	}
	if !errors.Is(seenErr, lateErr) {
		t.Fatalf("ErrorHandler err=%v, want errors.Is(%v)", seenErr, lateErr)
	}
	if e, ok := errors.AsType[*Error](seenErr); !ok || e.Status != http.StatusInternalServerError {
		t.Fatalf("ErrorHandler err=%v, want *Error status 500", seenErr)
	}
	logOut := logBuf.String()
	if !strings.Contains(logOut, "level=ERROR") || !strings.Contains(logOut, `cause="seeker disk read error"`) {
		t.Fatalf("access log=%q, want level=ERROR and cause=%q", logOut, lateErr.Error())
	}
}

// Static 在 ReadSeeker 文件、非 ReadSeeker 文件与 Browse 列目录下遇到底层 ResponseWriter 写错时，
// 均须透传给 ErrorHandler 并在访问日志以 ERROR 级别记录 cause。
func TestRouterStaticWriteErrorLogged(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	writeErr := errors.New("client write broken pipe")
	baseFS := fstest.MapFS{
		"app.js":    {Data: bytes.Repeat([]byte("a"), 4096), ModTime: modTime},
		"dir/a.txt": {Data: []byte("hi"), ModTime: modTime},
		"dir/b.txt": {Data: []byte("hi"), ModTime: modTime},
	}

	for _, tc := range []struct {
		name  string
		fsys  fs.FS
		path  string
		limit int
	}{
		{"seeker", baseFS, "/s/app.js", 512},
		{"non-seeker", nonSeekerFS{baseFS}, "/s/app.js", 512},
		{"browse", baseFS, "/s/dir/", 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			var seenErr error
			r := New(Config{
				Logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})),
				ErrorHandler: func(_ *Ctx, err error) error {
					seenErr = err
					return err
				},
			})
			r.Static("/s", tc.fsys, "", StaticConfig{Browse: true})

			w := &failAfterWriter{ResponseRecorder: httptest.NewRecorder(), rem: tc.limit, err: writeErr}
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))

			if w.Code != http.StatusOK {
				t.Fatalf("status=%d, want 200", w.Code)
			}
			if !errors.Is(seenErr, writeErr) {
				t.Fatalf("ErrorHandler err=%v, want errors.Is(%v)", seenErr, writeErr)
			}
			if e, ok := errors.AsType[*Error](seenErr); !ok || e.Status != http.StatusInternalServerError {
				t.Fatalf("ErrorHandler err=%v, want *Error status 500", seenErr)
			}
			logOut := logBuf.String()
			if !strings.Contains(logOut, "level=ERROR") || !strings.Contains(logOut, `cause="client write broken pipe"`) {
				t.Fatalf("access log=%q, want level=ERROR and cause=%q", logOut, writeErr.Error())
			}
		})
	}
}

type lateReadErrSeekerFS struct {
	fsys    fs.FS
	okBytes int
	readErr error
}

func (l lateReadErrSeekerFS) Open(name string) (fs.File, error) {
	f, err := l.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return &lateReadErrSeekerFile{lateReadErrFile: lateReadErrFile{File: f, rem: l.okBytes, err: l.readErr}, rs: f.(io.ReadSeeker)}, nil
}

type lateReadErrSeekerFile struct {
	lateReadErrFile
	rs io.ReadSeeker
}

func (f *lateReadErrSeekerFile) Seek(offset int64, whence int) (int64, error) {
	return f.rs.Seek(offset, whence)
}

type failAfterWriter struct {
	*httptest.ResponseRecorder
	rem int
	err error
}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	if w.rem <= 0 {
		return 0, w.err
	}
	if len(p) > w.rem {
		n, _ := w.ResponseRecorder.Write(p[:w.rem])
		w.rem = 0
		return n, w.err
	}
	n, err := w.ResponseRecorder.Write(p)
	w.rem -= n
	return n, err
}

// 静态文件比 Stat().Size() 更早返回 io.EOF（如文件被并发截断）时，
// ReadSeeker 与非 ReadSeeker 路径均须经 ReadFrom 捕获 io.ErrUnexpectedEOF 并记录 ERROR 访问日志。
func TestRouterStaticShortReadEOFLogged(t *testing.T) {
	modTime := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	baseFS := fstest.MapFS{"app.js": {Data: bytes.Repeat([]byte("a"), 4096), ModTime: modTime}}

	for _, tc := range []struct {
		name string
		fsys fs.FS
	}{
		{"seeker", lateReadErrSeekerFS{fsys: baseFS, okBytes: 512, readErr: io.EOF}},
		{"non-seeker", lateReadErrFS{fsys: baseFS, okBytes: 512, readErr: io.EOF}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			var seenErr error
			r := New(Config{
				Logger: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo})),
				ErrorHandler: func(_ *Ctx, err error) error {
					seenErr = err
					return err
				},
			})
			r.Static("/s", tc.fsys, "")

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/s/app.js", nil))

			if rec.Code != http.StatusOK || rec.Body.Len() != 512 {
				t.Fatalf("status=%d bodyLen=%d, want 200 and 512", rec.Code, rec.Body.Len())
			}
			if !errors.Is(seenErr, io.ErrUnexpectedEOF) {
				t.Fatalf("ErrorHandler err=%v, want io.ErrUnexpectedEOF", seenErr)
			}
			if e, ok := errors.AsType[*Error](seenErr); !ok || e.Status != http.StatusInternalServerError {
				t.Fatalf("ErrorHandler err=%v, want *Error status 500", seenErr)
			}
			logOut := logBuf.String()
			if !strings.Contains(logOut, "level=ERROR") || !strings.Contains(logOut, `cause="unexpected EOF"`) {
				t.Fatalf("access log=%q, want level=ERROR and cause=%q", logOut, io.ErrUnexpectedEOF.Error())
			}
		})
	}
}

// noSeekFile 仅在首次 Read 前允许 (0, SeekEnd)/(0, SeekStart)，非零偏移及 Read 后任意 Seek 一律拒绝。
func TestNoSeekFileSeekGuard(t *testing.T) {
	f, err := (fstest.MapFS{"a.bin": {Data: []byte("hello")}}).Open("a.bin")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer f.Close()

	nsf := &noSeekFile{File: f, size: 5}
	if n, err := nsf.Seek(0, io.SeekEnd); err != nil || n != 5 {
		t.Fatalf("SeekEnd=(%d, %v), want (5, nil)", n, err)
	}
	if n, err := nsf.Seek(0, io.SeekStart); err != nil || n != 0 {
		t.Fatalf("SeekStart=(%d, %v), want (0, nil)", n, err)
	}
	if _, err := nsf.Seek(1, io.SeekStart); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("non-zero Seek err=%v, want fs.ErrInvalid", err)
	}
	if _, err := nsf.Seek(0, io.SeekCurrent); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("SeekCurrent err=%v, want fs.ErrInvalid", err)
	}

	var buf [2]byte
	if n, err := nsf.Read(buf[:]); err != nil || n != 2 {
		t.Fatalf("Read=(%d, %v), want (2, nil)", n, err)
	}
	for _, whence := range []int{io.SeekStart, io.SeekCurrent, io.SeekEnd} {
		if _, err := nsf.Seek(0, whence); !errors.Is(err, fs.ErrInvalid) {
			t.Fatalf("Seek after Read (whence=%d) err=%v, want fs.ErrInvalid", whence, err)
		}
	}
}
