package bind_test

import (
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/baagod/mie/internal/bind"
)

func TestFormCacheURLEncoded(t *testing.T) {
	for _, tc := range []struct {
		method string
		want   string
	}{
		{http.MethodPost, "张三"},
		{http.MethodPut, "张三"},
		{http.MethodPatch, "张三"},
		{http.MethodDelete, ""},
	} {
		t.Run(tc.method, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/", strings.NewReader("name=%E5%BC%A0%E4%B8%89"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

			var cache bind.FormCache
			if got := cache.Type("application/x-www-form-urlencoded").Form(req).Get("name"); got != tc.want {
				t.Fatalf("%s PostForm[name] = %q, want %q", tc.method, got, tc.want)
			}
		})
	}
}

func TestFormCacheMultipart(t *testing.T) {
	req := multipartRequest(t, map[string]string{"name": "张三"})

	var cache bind.FormCache
	if got := cache.Form(req).Get("name"); got != "张三" {
		t.Fatalf("PostForm[name] = %q, want 张三", got)
	}
}

func TestFormCacheMalformedMultipart(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")

	var cache bind.FormCache
	if got := cache.Type("multipart/form-data").Form(req).Get("name"); got != "" {
		t.Fatalf("malformed multipart PostForm[name] = %q, want empty", got)
	}
	if req.MultipartForm != nil {
		t.Fatalf("malformed multipart MultipartForm = %+v, want nil", req.MultipartForm)
	}
}

func TestParseFile(t *testing.T) {
	req := multipartWithFiles(t, "avatar", []string{"a.txt", "b.txt"})

	var cache bind.FormCache
	cache.Type("multipart/form-data").Form(req)
	form := req.MultipartForm

	files, err := bind.ParseFile[[]*multipart.FileHeader](form, "avatar")
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	if len(files) != 2 {
		t.Fatalf("want 2 files, got %d", len(files))
	}

	if _, err := bind.ParseFile[*multipart.FileHeader](form, "avatar"); err == nil {
		t.Fatal("want error for two files into single file type")
	}

	single, err := bind.ParseFile[*multipart.FileHeader](form, "missing")
	if err != nil {
		t.Fatalf("missing file: %v", err)
	}
	if single != nil {
		t.Fatalf("want nil for missing file, got %v", single)
	}

	if _, err := bind.ParseFile[string](form, "avatar"); err == nil {
		t.Fatal("want error for non-file type")
	}

	if !bind.IsFile[*multipart.FileHeader]() || !bind.IsFile[[]*multipart.FileHeader]() {
		t.Fatal("IsFile should recognize file types")
	}
	if bind.IsFile[string]() {
		t.Fatal("IsFile should not recognize string")
	}
}
