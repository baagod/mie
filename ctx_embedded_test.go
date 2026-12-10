package mie

import (
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type RoutePageQuery struct {
	Page int `form:"page" json:"page"`
	Size int `form:"size" json:"size"`
}

type routeUnexpPtr struct {
	Token string `header:"X-Token"`
}

func TestEmbeddedStructBindBodyOverrideAndPoolReuse(t *testing.T) {
	type in struct {
		*RoutePageQuery
		Name string `json:"name"`
	}

	r := New()
	r.Post("/search", func(c *Ctx, req in) string {
		if req.RoutePageQuery == nil {
			return fmt.Sprintf("nil:%s", req.Name)
		}
		return fmt.Sprintf("%d/%d:%s", req.Page, req.Size, req.Name)
	})

	// 1. JSON 预分配嵌入指针，URL 仅覆盖 page，size 保持 JSON 原值。
	req1 := httptest.NewRequest(http.MethodPost, "/search?page=9", strings.NewReader(`{"page":1,"size":50,"name":"alice"}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || rec1.Body.String() != "9/50:alice" {
		t.Fatalf("req1 = %d %q, want 200 9/50:alice", rec1.Code, rec1.Body.String())
	}

	// 2. 紧接着复用池化对象：无嵌入参数且 JSON 不含嵌入字段，嵌入指针必须为 nil（无跨请求残留）。
	req2 := httptest.NewRequest(http.MethodPost, "/search", strings.NewReader(`{"name":"bob"}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Body.String() != "nil:bob" {
		t.Fatalf("req2 = %d %q, want 200 nil:bob", rec2.Code, rec2.Body.String())
	}
}

func TestRouterPanicsOnInvalidEmbeddedStruct(t *testing.T) {
	t.Run("diamond conflict panics at registration", func(t *testing.T) {
		type common struct {
			Page int `form:"page"`
		}
		type a struct{ common }
		type b struct{ common }
		type in struct {
			a
			b
		}

		defer func() {
			v := recover()
			if v == nil || !strings.Contains(fmt.Sprint(v), "ambiguous embedded field") {
				t.Fatalf("panic = %v, want ambiguous embedded field", v)
			}
		}()

		r := New()
		r.Get("/bad", func(c *Ctx, _ in) string { return "" })
	})

	t.Run("unexported pointer with positional tag panics at registration", func(t *testing.T) {
		type in struct {
			*routeUnexpPtr
		}

		defer func() {
			v := recover()
			if v == nil || !strings.Contains(fmt.Sprint(v), "unexported embedded pointer struct cannot bind") {
				t.Fatalf("panic = %v, want unexported embedded pointer struct cannot bind", v)
			}
		}()

		r := New()
		r.Get("/bad-unexp", func(c *Ctx, _ in) string { return "" })
	})
}

type RouteUpload struct {
	Doc *multipart.FileHeader `form:"doc"`
}

func TestJSONCannotForgeMultipartFileHeader(t *testing.T) {
	type in struct {
		*RouteUpload
		Avatar *multipart.FileHeader `form:"avatar"`
		Name   string                `json:"name"`
	}

	r := New()
	r.Post("/upload", func(c *Ctx, req in) string {
		hasAvatar := req.Avatar != nil
		hasDoc := req.RouteUpload != nil && req.Doc != nil
		return fmt.Sprintf("name=%s,avatar=%v,doc=%v", req.Name, hasAvatar, hasDoc)
	})

	body := `{"name":"alice","Avatar":{"Filename":"fake.png","Size":10},"RouteUpload":{"Doc":{"Filename":"evil.pdf","Size":20}}}`
	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "name=alice,avatar=false,doc=false" {
		t.Fatalf("resp = %d %q, want 200 name=alice,avatar=false,doc=false", rec.Code, rec.Body.String())
	}
}
