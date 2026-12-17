package mie

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestErrorOnlyHandler(t *testing.T) {
	type in struct {
		ID int `path:"id"`
	}

	r := New()
	r.Delete("/he/{id}", func(c *Ctx, v in) error {
		if v.ID == 0 {
			return NewError(http.StatusBadRequest, "bad id")
		}
		return nil
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/he/0", nil))
	if rec.Code != http.StatusBadRequest || rec.Body.String() != "bad id" {
		t.Fatalf("status=%d body=%q, want 400 bad id", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/he/5", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("status=%d body=%q, want 200 空 body", rec.Code, rec.Body.String())
	}
}

func TestDataOnlyHandler(t *testing.T) {
	type in struct {
		ID int `path:"id"`
	}

	r := New()
	r.Get("/ho/{id}", func(c *Ctx, v in) int {
		return v.ID * 2
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ho/7", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "14" {
		t.Fatalf("status=%d body=%q, want 200 14", rec.Code, rec.Body.String())
	}
}

func TestOUTRules(t *testing.T) {
	r := New()
	r.Get("/zero", func(c *Ctx, _ struct{}) int { return 0 })
	r.Get("/nil", func(c *Ctx, _ struct{}) *int { return nil })
	r.Get("/none", func(c *Ctx, _ struct{}) struct{} { return struct{}{} })
	r.Get("/bad", func(c *Ctx, _ struct{}) chan int { return make(chan int) })

	cases := []struct {
		path   string
		status int
		body   string
		ctype  string
	}{
		{"/zero", http.StatusOK, "0", MIMEJSON},
		{"/nil", http.StatusOK, "null", MIMEJSON},
		{"/none", http.StatusOK, "{}", MIMEJSON},
		{"/bad", http.StatusInternalServerError, "", MIMEText},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s status = %d, want %d", tc.path, rec.Code, tc.status)
		}
		if tc.path == "/bad" {
			if rec.Body.Len() == 0 {
				t.Fatalf("%s body 为空，want 编码错误文本", tc.path)
			}
		} else if got := rec.Body.String(); got != tc.body {
			t.Fatalf("%s body = %q, want %q", tc.path, got, tc.body)
		}
		if got := rec.Header().Get(HeaderContentType); got != tc.ctype {
			t.Fatalf("%s Content-Type = %q, want %q", tc.path, got, tc.ctype)
		}
	}
}

func TestMiddlewareRunsAroundHandler(t *testing.T) {
	var steps []string
	r := New()
	r.Use(func(c *Ctx, _ struct{}) error {
		steps = append(steps, "before")
		err := c.Next()
		steps = append(steps, "after")
		return err
	})
	r.Get("/m", func(c *Ctx, _ struct{}) error {
		steps = append(steps, "handler")
		return nil
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/m", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if want := []string{"before", "handler", "after"}; !slices.Equal(steps, want) {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
	if got := rec.Body.String(); got != "" {
		t.Fatalf("body = %q, want 空（OUT=error 不写 body）", got)
	}
}

func TestNoInputHandlerWritesNoBody(t *testing.T) {
	r := New()
	r.Get("/health", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusNoContent)
		return nil
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want 空", rec.Body.String())
	}
}

func TestErrorBeatsNoBodyStatus(t *testing.T) {
	r := New()
	r.Get("/x", func(c *Ctx, _ struct{}) error {
		c.Status(http.StatusNoContent)
		return Status500InternalServerError()
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "Internal Server Error" {
		t.Fatalf("status=%d body=%q, want 500 Internal Server Error", rec.Code, rec.Body.String())
	}
}

// Result 里的 error 也必须先于 204/304 判定，否则 data 与 err 一起被静默丢弃。
func TestResultErrorBeatsNoBodyStatus(t *testing.T) {
	r := New()
	r.Get("/x", func(c *Ctx, _ struct{}) (res Result[string]) {
		c.Status(http.StatusNoContent)
		return *res.With("dropped", Status500InternalServerError())
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

	if rec.Code != http.StatusInternalServerError || rec.Body.String() != "Internal Server Error" {
		t.Fatalf("status=%d body=%q, want 500 Internal Server Error", rec.Code, rec.Body.String())
	}
}

// 显式媒体也服从 204/304：跳过编码，否则编码写 body 会撞上 ErrBodyNotAllowed，错误文本被追加进 body。
func TestDeclaredMediaSkipsBodyForNoBodyStatus(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			r := New()
			r.Get("/x", func(c *Ctx, _ struct{}) (res *JSON[map[string]string]) {
				c.Status(status)
				return res.With(map[string]string{"name": "bob"})
			})

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))

			if rec.Code != status || rec.Body.Len() != 0 {
				t.Fatalf("status/body = %d/%q, want %d with empty body", rec.Code, rec.Body.String(), status)
			}
		})
	}
}

func TestRegisterRejectsUnbindableInput(t *testing.T) {
	type bad struct {
		Items map[string]int `form:"items"`
	}

	// 字段类型非法是服务端声明错误：注册时 panic，避免每个请求都拿到 400。
	t.Run("value", func(t *testing.T) {
		mustPanicWith(t, "unsupported binding type map[string]int", func() {
			New().Get("/lazy", func(c *Ctx, v bad) error { return nil })
		})
	})

	t.Run("pointer", func(t *testing.T) {
		mustPanicWith(t, "unsupported binding type map[string]int", func() {
			New().Get("/lazy", func(c *Ctx, v *bad) error { return nil })
		})
	})
}

func TestResultCarriesDataAndError(t *testing.T) {
	r := New()
	r.Get("/data", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.With("ok")
	})
	r.Get("/err", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.Error(NewError(http.StatusTeapot, "nope"))
	})
	r.Get("/both", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.With("ignored", NewError(http.StatusBadRequest, "bad"))
	})
	r.Get("/ptr", func(c *Ctx, _ struct{}) (res *Result[string]) {
		return res.With("ptr", nil)
	})
	r.Get("/nil", func(c *Ctx, _ struct{}) (res *Result[string]) {
		return res
	})

	cases := []struct {
		path   string
		status int
		body   string
	}{
		{"/data", http.StatusOK, "ok"},
		{"/err", http.StatusTeapot, "nope"},
		{"/both", http.StatusBadRequest, "bad"},
		{"/ptr", http.StatusOK, "ptr"},
		// nil 载体不写 body，与 nil 接口同一语义。
		{"/nil", http.StatusOK, ""},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status || rec.Body.String() != tc.body {
			t.Fatalf("%s: status=%d body=%q, want %d %q", tc.path, rec.Code, rec.Body.String(), tc.status, tc.body)
		}
	}
}

// 类型化 nil 指针装箱后不是 nil 接口，必须在 handler 返回时归零，否则自定义 ErrorHandler 里调 Error() 会解引用 nil。
func TestTypedNilErrorIsNoError(t *testing.T) {
	logger, buf := testLogger()
	handler, got := errorHandlerProbe()
	r := New(Config{Logger: logger, ErrorHandler: handler})
	r.Get("/framework", func(c *Ctx, _ struct{}) error { return (*Error)(nil) })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/framework", nil))
	if err := got(); err != nil {
		t.Fatalf("ErrorHandler got %#v, want nil", err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "" {
		t.Fatalf("status=%d body=%q, want 200 empty", rec.Code, rec.Body.String())
	}
	if strings.Contains(buf.String(), "level=ERROR") {
		t.Fatalf("typed nil error logged at ERROR: %s", buf.String())
	}
}

// Result 里带 typed nil 错误时数据必须保留：错误不存在，就不该截断数据。
func TestResultTypedNilErrorKeepsData(t *testing.T) {
	r := New()
	r.Get("/data", func(c *Ctx, _ struct{}) (res Result[string]) {
		return *res.With("data", (*Error)(nil))
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/data", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "data" {
		t.Fatalf("status=%d body=%q, want 200 \"data\"", rec.Code, rec.Body.String())
	}
}

type nilPtrErr struct{}

func (*nilPtrErr) Error() string { return "nil pointer" }

// 非 *Error 的指针型 typed nil 由 reflect 分支兜底，不能让它变成错误响应。
func TestCustomTypedNilErrorKeepsData(t *testing.T) {
	r := New()
	r.Get("/custom", func(c *Ctx, _ struct{}) (res Result[string]) {
		var err *nilPtrErr
		return *res.With("kept", err)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/custom", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "kept" {
		t.Fatalf("status=%d body=%q, want 200 \"kept\"", rec.Code, rec.Body.String())
	}
}

// 中间件拿到错误后再调 Next，链必须已关闭：否则后面的元素会重跑并覆盖错误响应。
func TestNextRejectsAfterElementError(t *testing.T) {
	r := New()
	ran := 0
	r.Use(func(c *Ctx, _ struct{}) error {
		first := c.Next()
		second := c.Next()
		if second == nil {
			t.Fatalf("second Next after element error returned nil")
		}
		if !strings.Contains(second.Error(), "after the end of the chain") {
			t.Fatalf("second Next error=%q, want chain-end rejection", second)
		}
		return first
	})
	r.Use(func(c *Ctx, _ struct{}) error {
		return Status400BadRequest()
	})
	r.Get("/x", func(c *Ctx, _ struct{}) string {
		ran++
		return "handler-ran"
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if ran != 0 {
		t.Fatalf("handler ran %d times after error, want 0", ran)
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "handler-ran") {
		t.Fatalf("body=%q, error response overwritten", rec.Body.String())
	}
}

// panic 恢复窗口里链必须已关闭：RecoverHandler 调 Next 不能把后面的元素跑起来。
func TestNextRejectedInsideRecoverHandler(t *testing.T) {
	ran := false
	var nextErr error
	r := New(Config{RecoverHandler: func(c *Ctx, _ *Panic) error {
		nextErr = c.Next()
		return nil
	}})
	r.Use(func(c *Ctx, _ struct{}) error { panic("boom") })
	r.Get("/x", func(c *Ctx, _ struct{}) string {
		ran = true
		return "ran"
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if nextErr == nil {
		t.Fatal("Next inside RecoverHandler returned nil, chain resumed")
	}
	if ran {
		t.Fatal("handler ran after panic")
	}
}

// 包装过的 typed nil 是一条真实错误链：包装动作本身就说明调用方认为它存在，
// 不能吞成 200，否则错误信息会静默消失。
func TestWrappedTypedNilErrorIsAnError(t *testing.T) {
	r := New()
	r.Get("/wrapped", func(c *Ctx, _ struct{}) error {
		return fmt.Errorf("ctx: %w", (*Error)(nil))
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wrapped", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ctx:") {
		t.Fatalf("body=%q, want wrapped message kept", rec.Body.String())
	}
}

// errorHandlerProbe 返回一个会记录并触碰 err 的 ErrorHandler，以及读取记录值的函数。
func errorHandlerProbe() (func(*Ctx, error) error, func() error) {
	var got error
	return func(c *Ctx, err error) error {
		got = err
		_ = err.Error()
		return err
	}, func() error { return got }
}

// 中间件经 ctxHandler() 包装，同样走错误通道分流：typed nil 也不能漏到 ErrorHandler。
func TestTypedNilMiddlewareErrorNeverReachesErrorHandler(t *testing.T) {
	handler, got := errorHandlerProbe()
	r := New(Config{ErrorHandler: handler})
	r.Use(func(c *Ctx, _ struct{}) error { return (*Error)(nil) })
	r.Get("/mw", func(c *Ctx, _ struct{}) string { return "ran" })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mw", nil))
	if err := got(); err != nil {
		t.Fatalf("ErrorHandler got %#v, want nil", err)
	}
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("status=%d body=%q, want 200 empty", rec.Code, rec.Body.String())
	}
}

type customErrData struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

func (e customErrData) Error() string { return e.Msg }

type customAppErrInterface interface {
	error
	ErrCode() int
}

type customAppErrImpl struct {
	code int
	msg  string
}

func (e *customAppErrImpl) Error() string { return e.msg }
func (e *customAppErrImpl) ErrCode() int  { return e.code }

type definedErrorInterface error

type customAppErrAlias = customAppErrInterface

type singleErrInterface interface {
	Error() string
}

type singleErrImpl struct {
	msg string
}

func (e *singleErrImpl) Error() string { return e.msg }

func TestConcreteErrorTypeIsData(t *testing.T) {
	r := New()
	r.Get("/val", func(c *Ctx, _ struct{}) customErrData {
		return customErrData{Code: 4001, Msg: "data-val"}
	})
	r.Get("/ptr", func(c *Ctx, _ struct{}) *customErrData {
		return &customErrData{Code: 4002, Msg: "data-ptr"}
	})

	for _, tc := range []struct {
		path string
		code int
		msg  string
	}{
		{"/val", 4001, "data-val"},
		{"/ptr", 4002, "data-ptr"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != http.StatusOK || w.Header().Get(HeaderContentType) != MIMEJSON {
			t.Fatalf("%s: status=%d content-type=%q, want 200 %s", tc.path, w.Code, w.Header().Get(HeaderContentType), MIMEJSON)
		}
		var got customErrData
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: decode body %q: %v", tc.path, w.Body.String(), err)
		}
		if got.Code != tc.code || got.Msg != tc.msg {
			t.Fatalf("%s: got %+v, want {%d %s}", tc.path, got, tc.code, tc.msg)
		}
	}
}

func TestErrorChannelOUTTypes(t *testing.T) {
	var caught error
	r := New(Config{
		Logger: slog.New(slog.DiscardHandler),
		ErrorHandler: func(_ *Ctx, err error) error {
			caught = err
			return err
		},
	})

	r.Get("/fw-err", func(c *Ctx, _ struct{}) *Error { return Status400BadRequest("bad input") })
	r.Get("/fw-nil", func(c *Ctx, _ struct{}) *Error { return nil })
	r.Get("/iface-err", func(c *Ctx, _ struct{}) customAppErrInterface { return &customAppErrImpl{code: 42, msg: "app fail"} })
	r.Get("/iface-nil", func(c *Ctx, _ struct{}) customAppErrInterface { return nil })
	r.Get("/iface-typed-nil", func(c *Ctx, _ struct{}) customAppErrInterface { return (*customAppErrImpl)(nil) })
	r.Get("/def-err", func(c *Ctx, _ struct{}) definedErrorInterface { return Status403Forbidden("denied") })
	r.Get("/def-typed-nil", func(c *Ctx, _ struct{}) definedErrorInterface { return (*Error)(nil) })
	r.Get("/alias-err", func(c *Ctx, _ struct{}) customAppErrAlias { return &customAppErrImpl{code: 43, msg: "alias fail"} })
	r.Get("/single-err", func(c *Ctx, _ struct{}) singleErrInterface { return &singleErrImpl{msg: "single fail"} })
	r.Get("/single-typed-nil", func(c *Ctx, _ struct{}) singleErrInterface { return (*singleErrImpl)(nil) })

	for _, tc := range []struct {
		path       string
		wantCode   int
		wantBody   string
		wantCaught bool
	}{
		{"/fw-err", http.StatusBadRequest, "bad input", true},
		{"/fw-nil", http.StatusOK, "", false},
		{"/iface-err", http.StatusInternalServerError, "app fail", true},
		{"/iface-nil", http.StatusOK, "", false},
		{"/iface-typed-nil", http.StatusOK, "", false},
		{"/def-err", http.StatusForbidden, "denied", true},
		{"/def-typed-nil", http.StatusOK, "", false},
		{"/alias-err", http.StatusInternalServerError, "alias fail", true},
		{"/single-err", http.StatusInternalServerError, "single fail", true},
		{"/single-typed-nil", http.StatusOK, "", false},
	} {
		caught = nil
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if (caught != nil) != tc.wantCaught {
			t.Fatalf("%s: caught=%#v, wantCaught=%v", tc.path, caught, tc.wantCaught)
		}
		if w.Code != tc.wantCode || strings.TrimSpace(w.Body.String()) != tc.wantBody {
			t.Fatalf("%s: status=%d body=%q, want %d %q", tc.path, w.Code, w.Body.String(), tc.wantCode, tc.wantBody)
		}
	}
}

func TestStarErrorMiddlewareNilContinues(t *testing.T) {
	r := New(Config{Logger: slog.New(slog.DiscardHandler)})
	r.Use(func(c *Ctx, _ struct{}) *Error {
		_ = c.Next()
		return nil
	})
	r.Get("/mw-star-nil", func(c *Ctx, _ struct{}) string { return "ran" })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mw-star-nil", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ran" {
		t.Fatalf("status=%d body=%q, want 200 ran", rec.Code, rec.Body.String())
	}
}

func TestErrorValueIsDataWhenOUTIsAny(t *testing.T) {
	var caught bool
	r := New(Config{ErrorHandler: func(_ *Ctx, err error) error {
		caught = true
		return err
	}})
	r.Get("/any-error", func(c *Ctx, _ struct{}) any { return Status400BadRequest("bad input") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/any-error", nil))
	if caught {
		t.Fatal("ErrorHandler was called for an OUT=any error value")
	}
	if w.Code != http.StatusOK || w.Header().Get(HeaderContentType) != MIMEJSON {
		t.Fatalf("status=%d content-type=%q body=%q, want 200 %s", w.Code, w.Header().Get(HeaderContentType), w.Body.String(), MIMEJSON)
	}
	var got Error
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode body %q: %v", w.Body.String(), err)
	}
	if got.Status != http.StatusBadRequest || got.Text != "bad input" {
		t.Fatalf("got %+v, want Status=400 Text=%q", got, "bad input")
	}
}

func TestTypedRouterCustomErrorInterface(t *testing.T) {
	var caught error
	r := New(Config{
		Logger: slog.New(slog.DiscardHandler),
		ErrorHandler: func(_ *Ctx, err error) error {
			caught = err
			return err
		},
	})
	app := r.WithContext(func(c *Ctx) *typedApp { return &typedApp{Ctx: c} })
	app.Get("/typed-iface", func(a *typedApp, _ struct{}) customAppErrInterface {
		return &customAppErrImpl{code: 9, msg: "typed fail"}
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/typed-iface", nil))
	if caught == nil || caught.Error() != "typed fail" {
		t.Fatalf("ErrorHandler got %#v, want typed fail", caught)
	}
	if w.Code != http.StatusInternalServerError || w.Body.String() != "typed fail" {
		t.Fatalf("status=%d body=%q, want 500 typed fail", w.Code, w.Body.String())
	}
}

// 锁定：ctxHandler 的裸 string 出口零装箱分配（仅 Vary + Content-Type 两条独立响应头切片共 2 次分配）。
func TestCtxHandlerRawStringTwoAllocs(t *testing.T) {
	app := New(Config{Logger: slog.New(slog.DiscardHandler)})
	req := httptest.NewRequest(http.MethodGet, "/raw", nil)
	rw := &discardRW{h: make(http.Header, 4)}
	c := &Ctx{W: new(ResponseWriter)}
	payload := strings.Repeat("x", 5)
	h := ctxHandler(func(_ *Ctx, _ struct{}) string { return payload })

	if allocs := testing.AllocsPerRun(100, func() {
		clear(rw.h)
		c.reset(rw, req, app)
		if err := h(c); err != nil {
			t.Fatal(err)
		}
		c.release()
	}); allocs > 2 {
		t.Fatalf("ctxHandler[string] allocs = %v, want <= 2", allocs)
	}
}

// 锁定：值结构体 IN 池化复用时，嵌套切片/指针不串台，且绑定失败后清零归还不留脏字段。
func TestCtxHandlerPoolIsolationAndResetOnError(t *testing.T) {
	type sub struct {
		V string `json:"v"`
	}
	type in struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
		Sub  *sub     `json:"sub"`
		Page int      `form:"page"`
	}

	var saved in
	app := New()
	app.Post("/item", func(_ *Ctx, v in) string {
		if saved.Name == "" {
			saved = v
		}
		return v.Name
	})

	// 1. 首次请求带嵌套切片与指针
	r1 := httptest.NewRequest(http.MethodPost, "/item?page=1", strings.NewReader(`{"name":"first","tags":["a","b"],"sub":{"v":"s1"}}`))
	r1.Header.Set(HeaderContentType, MIMEJSON)
	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("r1 status = %d", rec1.Code)
	}

	// 2. 绑定失败（body 已写入 Name，但 form page 非法）
	r2 := httptest.NewRequest(http.MethodPost, "/item?page=bad", strings.NewReader(`{"name":"dirty"}`))
	r2.Header.Set(HeaderContentType, MIMEJSON)
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("r2 status = %d, want 400", rec2.Code)
	}

	// 3. 再次请求（不带 name 字段），不应读到上次失败残留的 "dirty"，且 saved 不被覆写
	r3 := httptest.NewRequest(http.MethodPost, "/item?page=2", strings.NewReader(`{}`))
	r3.Header.Set(HeaderContentType, MIMEJSON)
	rec3 := httptest.NewRecorder()
	app.ServeHTTP(rec3, r3)
	if rec3.Code != http.StatusOK || rec3.Body.String() != "" {
		t.Fatalf("r3 = (%d, %q), want (200, %q)", rec3.Code, rec3.Body.String(), "")
	}
	if saved.Name != "first" || len(saved.Tags) != 2 || saved.Tags[0] != "a" || saved.Sub == nil || saved.Sub.V != "s1" {
		t.Fatalf("saved corrupted: %+v", saved)
	}
}

type panicAfterDirtyUnmarshal struct {
	Name string `json:"name"`
	Boom bool   `json:"boom"`
}

func (p *panicAfterDirtyUnmarshal) UnmarshalJSON(b []byte) error {
	type alias panicAfterDirtyUnmarshal
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*p = panicAfterDirtyUnmarshal(a)
	if p.Boom {
		panic("boom during bind")
	}
	return nil
}

// 锁定：值结构体 IN 池化复用时，Bind 阶段 panic 不会把已部分写入的脏对象归还进池。
func TestCtxHandlerPoolDropsDirtyOnBindPanic(t *testing.T) {
	app := New(Config{Logger: slog.New(slog.DiscardHandler)})
	app.Post("/panic-bind", func(_ *Ctx, v panicAfterDirtyUnmarshal) string {
		return v.Name
	})

	// 1. 触发 UnmarshalJSON 写入 Name="leaked" 后 panic（由 recoverer 转 500）
	r1 := httptest.NewRequest(http.MethodPost, "/panic-bind", strings.NewReader(`{"name":"leaked","boom":true}`))
	r1.Header.Set(HeaderContentType, MIMEJSON)
	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("r1 status = %d, want 500", rec1.Code)
	}

	// 2. 随后空 JSON 请求不应读到上次 panic 残留的 "leaked"
	for range 16 {
		r2 := httptest.NewRequest(http.MethodPost, "/panic-bind", strings.NewReader(`{}`))
		r2.Header.Set(HeaderContentType, MIMEJSON)
		rec2 := httptest.NewRecorder()
		app.ServeHTTP(rec2, r2)
		if rec2.Code != http.StatusOK || rec2.Body.String() != "" {
			t.Fatalf("r2 = (%d, %q), want (200, %q)", rec2.Code, rec2.Body.String(), "")
		}
	}
}
