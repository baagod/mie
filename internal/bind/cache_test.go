package bind_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/baagod/mie/internal/bind"
)

type countingBody struct {
	r io.Reader
	n int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.n += n
	return n, err
}

func TestFormCacheCachesError(t *testing.T) {
	const body = "a=%zz"
	cb := &countingBody{r: strings.NewReader(body)}
	req := httptest.NewRequest(http.MethodPost, "/", cb)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var cache bind.FormCache
	var in struct {
		A string `form:"a"`
	}

	if err := bind.Decode(req, &in, &cache, nil); err == nil {
		t.Fatal("want parse error")
	}
	if cb.n != len(body) {
		t.Fatalf("body read = %d, want %d", cb.n, len(body))
	}

	if err := bind.Decode(req, &in, &cache, nil); err == nil {
		t.Fatal("want cached parse error on second call")
	}
	if cb.n != len(body) {
		t.Fatalf("body read again: %d, want %d", cb.n, len(body))
	}
}

func TestDecodeSharesCache(t *testing.T) {
	const body = "name=mux"
	cb := &countingBody{r: strings.NewReader(body)}
	req := httptest.NewRequest(http.MethodPost, "/", cb)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var cache bind.FormCache
	var in struct {
		Name string `form:"name"`
	}

	if err := bind.Decode(req, &in, &cache, nil); err != nil {
		t.Fatal(err)
	}
	if in.Name != "mux" {
		t.Fatalf("Name = %q, want mux", in.Name)
	}
	if err := bind.Decode(req, &in, &cache, nil); err != nil {
		t.Fatal(err)
	}
	if cb.n != len(body) {
		t.Fatalf("body read = %d, want %d", cb.n, len(body))
	}
}

func TestFormCacheGet(t *testing.T) {
	t.Run("query 优先于 form", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/?id=7", strings.NewReader("id=9"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var c bind.FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 7 {
			t.Fatalf("Get = %d/%v, want 7/nil", got, err)
		}
	})

	t.Run("form 回退", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("id=9"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var c bind.FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 9 {
			t.Fatalf("Get = %d/%v, want 9/nil", got, err)
		}
	})

	t.Run("缺失为零值", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		var c bind.FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 0 {
			t.Fatalf("Get = %d/%v, want 0/nil", got, err)
		}
	})

	t.Run("转换错误原样返回", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?id=abc", nil)
		var c bind.FormCache
		if got, err := c.Get[int](req, "id"); err == nil || got != 0 {
			t.Fatalf("Get = %d/%v, want 0/error", got, err)
		}
	})

	t.Run("file 不查 query", func(t *testing.T) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, err := mw.CreateFormFile("upload", "a.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte("hi")); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}

		req := httptest.NewRequest(http.MethodPost, "/?upload=query", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())

		var c bind.FormCache
		fh, err := c.Get[*multipart.FileHeader](req, "upload")
		if err != nil || fh == nil || fh.Filename != "a.txt" {
			t.Fatalf("Get = %v/%v, want a.txt/nil", fh, err)
		}
	})

	t.Run("body 只读一次", func(t *testing.T) {
		const body = "id=9"
		cb := &countingBody{r: strings.NewReader(body)}
		req := httptest.NewRequest(http.MethodPost, "/", cb)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		var c bind.FormCache
		for i := 0; i < 2; i++ {
			if got, err := c.Get[int](req, "id"); err != nil || got != 9 {
				t.Fatalf("Get = %d/%v, want 9/nil", got, err)
			}
		}
		if cb.n != len(body) {
			t.Fatalf("body read = %d, want %d", cb.n, len(body))
		}
	})
}

// 锁定：query 解析失败后，回退到 Form 不再读 body，也不覆盖已缓存的 query 错误。
func TestFormCacheQueryErrorSkipsBody(t *testing.T) {
	cb := &countingBody{r: strings.NewReader("name=alice")}
	req := httptest.NewRequest(http.MethodPost, "/?bad=%zz", cb)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var cache bind.FormCache
	if got, err := cache.Get[string](req, "name"); err != nil || got != "" {
		t.Fatalf("Get = %q/%v, want empty/nil", got, err)
	}
	if cb.n != 0 {
		t.Fatalf("body read = %d, want 0（query 已出错，不应再读 body）", cb.n)
	}

	var in struct {
		Name string `form:"name"`
	}
	if err := bind.Decode(req, &in, &cache, nil); err == nil {
		t.Fatal("Decode = nil, want preserved query parse error")
	}
}
