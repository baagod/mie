package mie

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 没有东西可写时不写 body：nil 接口与 nil 载体（*Result、*F 等）同一语义。
func TestSendNothingWritesNoBody(t *testing.T) {
	tests := []struct {
		name string
		set  func(r *App)
		path string
	}{
		{"nil interface", func(r *App) {
			r.Handle(http.MethodGet, "/empty", func(c *Ctx, _ struct{}) error {
				return c.Send(nil)
			})
		}, "/empty"},
		{"nil carrier pointer", func(r *App) {
			r.Handle(http.MethodGet, "/page", func(*Ctx, struct{}) *Result[int] {
				return nil
			})
		}, "/page"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := New()
			tt.set(r)

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("Code = %d，want 200", rec.Code)
			}
			if rec.Body.Len() != 0 {
				t.Fatalf("body = %q，want 空", rec.Body.String())
			}
		})
	}
}

// 包外类型即使有同名方法也不算载体：Split、Split+Media 都靠未导出的 sealed() 封口，format 本身就是未导出方法，都按普通值编码。
type foreignSplit struct{ A int }

func (foreignSplit) Split() (any, error) { return "carrier", nil }

type foreignSplitMedia struct{ A int }

func (foreignSplitMedia) Split() (any, error) { return "carrier", nil }

func (foreignSplitMedia) Media() string { return MIMEJSON }

type foreignFormat struct{ A int }

func (foreignFormat) Format() (string, any) {
	return MIMEJSON, map[string]string{"carrier": "yes"}
}

func TestForeignCarrierMethodsAreIgnored(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/split", func(*Ctx, struct{}) foreignSplit { return foreignSplit{A: 1} })
	r.Handle(http.MethodGet, "/split-media", func(*Ctx, struct{}) foreignSplitMedia { return foreignSplitMedia{A: 1} })
	r.Handle(http.MethodGet, "/format", func(*Ctx, struct{}) foreignFormat { return foreignFormat{A: 1} })

	for path, want := range map[string]string{
		"/split":       `{"A":1}`,
		"/split-media": `{"A":1}`,
		"/format":      `{"A":1}`,
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d，want 200", path, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Fatalf("%s: body = %q，want %q", path, got, want)
		}
	}
}

// Split 返回 nil 数据时同样不写 body：这是 Send 里 out == nil 的分支，不是编码 null。
func TestResultNilDataWritesNoBody(t *testing.T) {
	r := New()
	r.Handle(http.MethodGet, "/nil-data", func(*Ctx, struct{}) Result[any] {
		res := &Result[any]{}
		return *res.With(nil, nil)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nil-data", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("Code = %d，want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q，want 空", rec.Body.String())
	}
}

// nil 接收者的构造方法都自愈：返回新指针，媒体与错误按传入值落位。
func TestResultNilReceiversSelfHeal(t *testing.T) {
	var res *Result[xmlUser]

	tests := []struct {
		name   string
		got    *Result[xmlUser]
		data   xmlUser
		media  string
		hasErr bool
	}{
		{"with", res.With(xmlUser{Name: "a"}, nil), xmlUser{Name: "a"}, "", false},
		{"data", res.Data(xmlUser{Name: "b"}), xmlUser{Name: "b"}, "", false},
		{"data-media", res.Data(xmlUser{Name: "c"}, MIMEJSON), xmlUser{Name: "c"}, MIMEJSON, false},
		{"as", res.As(MIMEXML), xmlUser{}, MIMEXML, false},
		{"error", res.Error(errors.New("boom")), xmlUser{}, "", true},
	}

	for _, tt := range tests {
		if tt.got == nil {
			t.Fatalf("%s：nil 接收者应返回新指针", tt.name)
		}
		if got := tt.got.Media(); got != tt.media {
			t.Errorf("%s：media = %q，want %q", tt.name, got, tt.media)
		}
		data, err := tt.got.Split()
		if data != tt.data {
			t.Errorf("%s：data = %#v，want %#v", tt.name, data, tt.data)
		}
		if (err != nil) != tt.hasErr {
			t.Errorf("%s：err = %v，want hasErr = %v", tt.name, err, tt.hasErr)
		}
	}
}

func TestSendFormattedWithoutEncoderFails(t *testing.T) {
	r := New()
	r.Get("/raw", func(c *Ctx, _ struct{}) *Result[struct{ A int }] {
		return new(Result[struct{ A int }]).Data(struct{ A int }{1}).As("application/x-unknown")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); !strings.Contains(got, "no encoder for application/x-unknown") {
		t.Fatalf("body = %q", got)
	}
}

// 表里注册了但没有 Encode 的媒体：声明它就得编码，string 也不原样写。
func TestSendRegisteredMediaWithoutEncoderFails(t *testing.T) {
	r := New()
	r.Get("/toml", func(c *Ctx, _ struct{}) *Result[string] {
		return new(Result[string]).Data("x").As(MIMETOML)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/toml", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if got := rec.Body.String(); !strings.Contains(got, "no encoder for "+MIMETOML) {
		t.Fatalf("body = %q", got)
	}
}

// 没有编码器的格式按值类型决定：string/[]byte 原样写出，不要求媒体先注册。
func TestSendFormattedBytesWithoutEncoderWriteRaw(t *testing.T) {
	for name, value := range map[string]any{
		"string": "a,b",
		"bytes":  []byte("a,b"),
	} {
		t.Run(name, func(t *testing.T) {
			r := New()
			r.Get("/raw", func(c *Ctx, _ struct{}) *Result[any] {
				return new(Result[any]).Data(value).As("text/csv")
			})

			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/raw", nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get(HeaderContentType); got != "text/csv" {
				t.Fatalf("Content-Type = %q, want text/csv", got)
			}
			if got := rec.Body.String(); got != "a,b" {
				t.Fatalf("body = %q, want %q", got, "a,b")
			}
		})
	}
}

func TestJSONForcesJSON(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[map[string]string] {
		return new(Result[map[string]string]).Data(map[string]string{"name": "bob"}).As(MIMEJSON)
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Header().Get(HeaderVary); got != "" {
		t.Fatalf("Vary = %q, want empty", got)
	}
	if got := rec.Body.String(); got != `{"name":"bob"}` {
		t.Fatalf("body = %q", got)
	}
}

// 显式媒体优先于处理器已设的 Content-Type：声明了就不再读它。
func TestResultMediaOverridesHandlerContentType(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[map[string]string] {
		c.Type(MIMEXML)
		return new(Result[map[string]string]).Data(map[string]string{"name": "bob"}).As(MIMEJSON)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != `{"name":"bob"}` {
		t.Fatalf("body = %q", got)
	}
}

func TestJSONUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{JSON: Codec{Encode: func(any) ([]byte, error) {
		return []byte(`custom`), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[struct{}] {
		return new(Result[struct{}]).Data(struct{}{}).As(MIMEJSON)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEJSON {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEJSON)
	}
	if got := rec.Body.String(); got != "custom" {
		t.Fatalf("body = %q, want custom", got)
	}
}

func TestXMLForcesXML(t *testing.T) {
	r := New()
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[xmlUser] {
		return new(Result[xmlUser]).Data(xmlUser{Name: "bob"}).As(MIMEXML)
	})

	req := httptest.NewRequest(http.MethodGet, "/user", nil)
	req.Header.Set("Accept", MIMEJSON)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if got := rec.Header().Get(HeaderContentType); got != MIMEXML {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEXML)
	}
	if got := rec.Body.String(); got != "<xmlUser><Name>bob</Name></xmlUser>" {
		t.Fatalf("body = %q", got)
	}
}

func TestXMLUsesConfiguredEncoder(t *testing.T) {
	r := New(Config{Codecs: Codecs{XML: Codec{Encode: func(any) ([]byte, error) {
		return []byte("<custom/>"), nil
	}}}})
	r.Get("/user", func(c *Ctx, _ struct{}) *Result[xmlUser] {
		return new(Result[xmlUser]).Data(xmlUser{Name: "bob"}).As(MIMEXML)
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/user", nil))

	if got := rec.Header().Get(HeaderContentType); got != MIMEXML {
		t.Fatalf("Content-Type = %q, want %q", got, MIMEXML)
	}
	if got := rec.Body.String(); got != "<custom/>" {
		t.Fatalf("body = %q, want <custom/>", got)
	}
}

func TestResultErr(t *testing.T) {
	want := errors.New("boom")
	if got := new(Result[int]).Error(want).Err(); !errors.Is(got, want) {
		t.Fatalf("Err() = %v, want %v", got, want)
	}

	if got := new(Result[int]).Err(); got != nil {
		t.Fatalf("零值 Err() = %v, want nil", got)
	}

	var r *Result[int]
	if got := r.Err(); got != nil {
		t.Fatalf("nil 接收者 Err() = %v, want nil", got)
	}
}
