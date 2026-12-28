package bind

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/baagod/mie/internal/xhttp"
	"github.com/baagod/mie/internal/xtype"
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

func newFormReq(method, target string, body io.Reader) *http.Request {
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func assertEmptyBag(t *testing.T, label string, bag *kvBag) {
	t.Helper()
	if len(bag.kv) != 0 || bag.m != nil {
		t.Fatalf("%s: kvBag 未清空，残留 kv=%d m=%v", label, len(bag.kv), bag.m)
	}
}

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
			req := newFormReq(tc.method, "/", strings.NewReader("name=%E5%BC%A0%E4%B8%89"))
			var cache FormCache
			if got, err := cache.Type("application/x-www-form-urlencoded").Get[string](req, "name"); err != nil || got != tc.want {
				t.Fatalf("%s PostForm[name] = %q, want %q", tc.method, got, tc.want)
			}
		})
	}
}

func TestFormCacheMultipart(t *testing.T) {
	req := newMultipartReq(t, "/?page=2", map[string]string{"name": "张三"}, "")
	var cache FormCache
	if got, err := cache.Get[string](req, "name"); err != nil || got != "张三" {
		t.Fatalf("PostForm[name] = %q, want 张三", got)
	}
}

func TestFormCacheCachesError(t *testing.T) {
	const body = "a=%zz"
	cb := &countingBody{r: strings.NewReader(body)}
	req := newFormReq(http.MethodPost, "/", cb)

	var cache FormCache
	var in struct {
		A string `form:"a"`
	}
	if err := Decode(req, &in, &cache, nil); err == nil {
		t.Fatal("want parse error")
	}
	if cb.n != len(body) {
		t.Fatalf("body read = %d, want %d", cb.n, len(body))
	}
	if err := Decode(req, &in, &cache, nil); err == nil {
		t.Fatal("want cached parse error on second call")
	}
	if cb.n != len(body) {
		t.Fatalf("body read again: %d, want %d", cb.n, len(body))
	}
}

func TestDecodeSharesCache(t *testing.T) {
	const body = "name=mux"
	cb := &countingBody{r: strings.NewReader(body)}
	req := newFormReq(http.MethodPost, "/", cb)

	var cache FormCache
	var in struct {
		Name string `form:"name"`
	}
	if err := Decode(req, &in, &cache, nil); err != nil || in.Name != "mux" {
		t.Fatalf("first Decode = %q/%v, want mux/nil", in.Name, err)
	}
	if err := Decode(req, &in, &cache, nil); err != nil {
		t.Fatal(err)
	}
	if cb.n != len(body) {
		t.Fatalf("body read = %d, want %d", cb.n, len(body))
	}
}

func TestFormCacheGet(t *testing.T) {
	t.Run("query 优先于 form", func(t *testing.T) {
		var c FormCache
		if got, err := c.Get[int](newFormReq(http.MethodPost, "/?id=7", strings.NewReader("id=9")), "id"); err != nil || got != 7 {
			t.Fatalf("Get = %d/%v, want 7/nil", got, err)
		}
	})

	t.Run("form 回退", func(t *testing.T) {
		var c FormCache
		if got, err := c.Get[int](newFormReq(http.MethodPost, "/", strings.NewReader("id=9")), "id"); err != nil || got != 9 {
			t.Fatalf("Get = %d/%v, want 9/nil", got, err)
		}
	})

	t.Run("缺失为零值", func(t *testing.T) {
		var c FormCache
		if got, err := c.Get[int](httptest.NewRequest(http.MethodGet, "/", nil), "id"); err != nil || got != 0 {
			t.Fatalf("Get = %d/%v, want 0/nil", got, err)
		}
	})

	t.Run("转换错误原样返回", func(t *testing.T) {
		var c FormCache
		if got, err := c.Get[int](httptest.NewRequest(http.MethodGet, "/?id=abc", nil), "id"); err == nil || got != 0 {
			t.Fatalf("Get = %d/%v, want 0/error", got, err)
		}
	})

	t.Run("file 不查 query", func(t *testing.T) {
		req := newMultipartReq(t, "/?upload=query", nil, "upload", "a.txt")
		var c FormCache
		if fh, err := c.Get[*multipart.FileHeader](req, "upload"); err != nil || fh == nil || fh.Filename != "a.txt" {
			t.Fatalf("Get = %v/%v, want a.txt/nil", fh, err)
		}
	})

	t.Run("file 多文件、单文件冲突与缺失", func(t *testing.T) {
		req := newMultipartReq(t, "/", nil, "avatar", "a.txt", "b.txt")
		var c FormCache
		if files, err := c.Get[[]*multipart.FileHeader](req, "avatar"); err != nil || len(files) != 2 {
			t.Fatalf("Get files = %d/%v, want 2/nil", len(files), err)
		}
		if _, err := c.Get[*multipart.FileHeader](req, "avatar"); err == nil {
			t.Fatal("want error for two files into single file type")
		}
		if single, err := c.Get[*multipart.FileHeader](req, "missing"); err != nil || single != nil {
			t.Fatalf("Get missing = %v/%v, want nil/nil", single, err)
		}
	})

	t.Run("body 只读一次", func(t *testing.T) {
		const body = "id=9"
		cb := &countingBody{r: strings.NewReader(body)}
		req := newFormReq(http.MethodPost, "/", cb)
		var c FormCache
		for range 2 {
			if got, err := c.Get[int](req, "id"); err != nil || got != 9 {
				t.Fatalf("Get = %d/%v, want 9/nil", got, err)
			}
		}
		if cb.n != len(body) {
			t.Fatalf("body read = %d, want %d", cb.n, len(body))
		}
	})

	t.Run("query 只解析一次", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?id=7", nil)
		var c FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 7 {
			t.Fatalf("first Get = %d/%v, want 7/nil", got, err)
		}
		req.URL.RawQuery = "id=99"
		if got, err := c.Get[int](req, "id"); err != nil || got != 7 {
			t.Fatalf("second Get = %d/%v, want cached 7/nil", got, err)
		}
	})
}

// 锁定：query 解析失败后，Get 直接返回错误，不再读 body，也不覆盖已缓存的 query 错误。
func TestFormCacheQueryErrorSkipsBody(t *testing.T) {
	cb := &countingBody{r: strings.NewReader("name=alice")}
	req := newFormReq(http.MethodPost, "/?bad=%zz", cb)

	var cache FormCache
	if got, err := cache.Get[string](req, "name"); err == nil || got != "" {
		t.Fatalf("Get = %q/%v, want empty/error", got, err)
	}
	if cb.n != 0 {
		t.Fatalf("body read = %d, want 0（query 已出错，不应再读 body）", cb.n)
	}

	var in struct {
		Name string `form:"name"`
	}
	if err := Decode(req, &in, &cache, nil); err == nil {
		t.Fatal("Decode = nil, want preserved query parse error")
	}
}

// 锁定：parseForm 解析失败（坏 urlencoded 或坏 multipart）不会反向毒化同一请求中合法的 query 读取。
func TestFormCacheFormErrorDoesNotPoisonQuery(t *testing.T) {
	t.Run("bad urlencoded body after missing query key", func(t *testing.T) {
		var calls int
		req := newFormReq(http.MethodPost, "/?page=2", nil)
		c := FormCache{Body: func() ([]byte, error) {
			calls++
			return []byte("bad=%zz"), nil
		}}

		if got, err := c.Get[string](req, "missing"); err == nil || got != "" {
			t.Fatalf("Get(missing) = %q/%v, want empty/error", got, err)
		}
		if got, err := c.Get[int](req, "page"); err != nil || got != 2 {
			t.Fatalf("Get(page) after bad form = %d/%v, want 2/nil", got, err)
		}
		if got, err := c.Get[string](req, "missing"); err == nil || got != "" {
			t.Fatalf("repeat Get(missing) = %q/%v, want empty/cached error", got, err)
		}
		if calls != 1 {
			t.Fatalf("Body calls = %d, want 1", calls)
		}
	})

	t.Run("bad multipart body before any query read", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/?page=2", strings.NewReader("broken"))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=xyz")
		var c FormCache

		if fh, err := c.Type("multipart/form-data").Get[*multipart.FileHeader](req, "avatar"); err == nil || fh != nil {
			t.Fatalf("Get(avatar) = %v/%v, want nil/error", fh, err)
		}
		if req.MultipartForm != nil {
			t.Fatalf("malformed multipart MultipartForm = %+v, want nil", req.MultipartForm)
		}
		if got, err := c.Get[int](req, "page"); err != nil || got != 2 {
			t.Fatalf("Get(page) after bad multipart = %d/%v, want 2/nil", got, err)
		}
	})
}

// 锁定：kvBag.parse 遇分号或非法 % 转义立即清空并中止，不留半截参数。
func TestFormCacheParseFailFast(t *testing.T) {
	for _, raw := range []string{"page=2&bad=%zz", "page=2&bad=1;x=2", "bad=%zz&page=2", "%zz=1&page=2&b=%yy"} {
		var c FormCache
		if got, err := c.Get[int](httptest.NewRequest(http.MethodGet, "/?"+raw, nil), "page"); err == nil || got != 0 {
			t.Fatalf("Get[int](page) on %q = %d/%v, want 0/error", raw, got, err)
		}
		assertEmptyBag(t, raw, &c.q)
	}

	// 生产热路径（经 Body 回调走 c.f.parse）遇错同样清空，不留半截参数。
	cBody := FormCache{Body: func() ([]byte, error) { return []byte("name=alice&bad=%zz"), nil }}
	if got, err := cBody.Get[string](newFormReq(http.MethodPost, "/", nil), "name"); err == nil || got != "" {
		t.Fatalf("Body callback fail-fast Get = %q/%v, want empty/error", got, err)
	}
	assertEmptyBag(t, "Body callback", &cBody.f)

	// 超过 64 对升级为 map 后再遇非法转义，map 也必须清空为 nil。
	reqOver := httptest.NewRequest(http.MethodGet, "/?"+strings.Repeat("a=1&", maxPoolablePairs+1)+"bad=%zz", nil)
	var cOver FormCache
	if got, err := cOver.Get[string](reqOver, "a"); err == nil || got != "" {
		t.Fatalf("post-promote fail-fast Get = %q/%v, want empty/error", got, err)
	}
	assertEmptyBag(t, "post-promote", &cOver.q)
}

func TestKVBagOverflowAndReset(t *testing.T) {
	buildQuery := func(n int) string {
		var sb strings.Builder
		for i := range n {
			if i > 0 {
				sb.WriteByte('&')
			}
			sb.WriteString("k")
			sb.WriteString(strings.Repeat("a", i%3+1))
			sb.WriteByte('_')
			sb.WriteByte(byte('0' + (i / 10)))
			sb.WriteByte(byte('0' + (i % 10)))
			sb.WriteString("=ok")
		}
		return "/?" + sb.String()
	}

	// 恰好 maxPoolablePairs（64 对）：保持扁平切片，不升级 map。
	{
		var c FormCache
		if got, err := c.Get[string](httptest.NewRequest(http.MethodGet, buildQuery(maxPoolablePairs), nil), "ka_00"); err != nil || got != "ok" {
			t.Fatalf("boundary Get = %q/%v, want ok/nil", got, err)
		}
		if c.q.m != nil || len(c.q.kv) != maxPoolablePairs {
			t.Fatalf("at maxPoolablePairs want flat kv len=%d and m=nil, got len=%d m=%v", maxPoolablePairs, len(c.q.kv), c.q.m != nil)
		}
	}

	// 超过 maxPoolablePairs（65+1 对）：原地升级为 url.Values、继续追加末尾新键并释放 kv，Reset 清空全部状态。
	{
		var c FormCache
		req := httptest.NewRequest(http.MethodGet, buildQuery(maxPoolablePairs+1)+"&tail=hit", nil)
		if got, err := c.Get[string](req, "ka_00"); err != nil || got != "ok" {
			t.Fatalf("overflow Get = %q/%v, want ok/nil", got, err)
		}
		if got, err := c.Get[string](req, "tail"); err != nil || got != "hit" {
			t.Fatalf("post-overflow tail Get = %q/%v, want hit/nil", got, err)
		}
		if c.q.m == nil || c.q.kv != nil {
			t.Fatalf("expected overflow into map, got m=%v kv=%v", c.q.m != nil, c.q.kv)
		}
		reset := c.Reset()
		if reset.q.m != nil || reset.q.done || reset.f.done || reset.q.err != nil || reset.f.err != nil || len(reset.q.kv) != 0 {
			t.Fatalf("expected clean reset, got q=%+v f=%+v", reset.q, reset.f)
		}
	}

	// Reset 必须同时清零 f.done，确保复用缓存后能重新解析新请求的表单体。
	{
		var c FormCache
		if got, err := c.Get[string](newFormReq(http.MethodPost, "/", strings.NewReader("k=first")), "k"); err != nil || got != "first" || !c.f.done {
			t.Fatalf("first form Get = %q/%v f.done=%v, want first/nil/true", got, err, c.f.done)
		}
		c = c.Reset()
		if c.f.done {
			t.Fatal("expected f.done=false after Reset")
		}
		if got, err := c.Get[string](newFormReq(http.MethodPost, "/", strings.NewReader("k=second")), "k"); err != nil || got != "second" {
			t.Fatalf("second form Get after Reset = %q/%v, want second/nil", got, err)
		}
	}
}

func TestKVBagQueryParamLimit(t *testing.T) {
	buildQuery := func(n int) string {
		return strings.Repeat("a=1&", n-1) + "a=1"
	}

	var bag kvBag
	if err := bag.parse(buildQuery(maxQueryParams)); err != nil || len(bag.m["a"]) != maxQueryParams {
		t.Fatalf("parse at limit = len %d / %v, want %d / nil", len(bag.m["a"]), err, maxQueryParams)
	}

	over := buildQuery(maxQueryParams + 1)
	if err := bag.parse(over); err == nil || err.Error() != "number of URL query parameters exceeded limit" {
		t.Fatalf("parse over limit = %v, want query parameter limit error", err)
	}
	assertEmptyBag(t, "over-limit", &bag)

	// 精确 len(raw) == maxQueryParams（10000 个 "&" 产生 10001 段）必须触发上限，锁定 >= 而非 >。
	if err := bag.parse(strings.Repeat("&", maxQueryParams)); err == nil || err.Error() != "number of URL query parameters exceeded limit" {
		t.Fatalf("parse 10000 ampersands = %v, want query parameter limit error", err)
	}

	// 超限 parse 把 len 截成 0 后，reset 仍必须清空底层数组，防止旧请求键值指针残留。
	var pooled kvBag
	if err := pooled.parse("secret=token&a=1"); err != nil {
		t.Fatalf("parse pooled = %v", err)
	}
	_ = pooled.parse(strings.Repeat("&", maxQueryParams))
	pooled = pooled.reset()
	for i, item := range pooled.kv[:cap(pooled.kv)] {
		if item.Key != "" || item.Val != "" {
			t.Fatalf("pooled backing array[%d] = %+v, want zeroed", i, item)
		}
	}

	var dst struct {
		A string `form:"a"`
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?"+over, nil), &dst, nil, nil); err == nil ||
		err.Error() != "number of URL query parameters exceeded limit" {
		t.Fatalf("Decode over limit = %v, want query parameter limit error", err)
	}
}

func TestKVBagUnescapeAndFastPath(t *testing.T) {
	t.Run("plus decodes to space and key unescapes", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?q=hello+world&a%2Bb=ok&k+1=v+1", nil)
		var c FormCache
		for k, want := range map[string]string{"q": "hello world", "a+b": "ok", "k 1": "v 1"} {
			if got, err := c.Get[string](req, k); err != nil || got != want {
				t.Fatalf("%s = %q/%v, want %q/nil", k, got, err, want)
			}
		}
	})

	t.Run("plain ASCII fast path without percent or plus", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?&page=3&&active=true&", nil)
		var c FormCache
		if got, err := c.Get[int](req, "page"); err != nil || got != 3 {
			t.Fatalf("page = %d/%v, want 3/nil", got, err)
		}
		if got, err := c.Get[bool](req, "active"); err != nil || !got {
			t.Fatalf("active = %v/%v, want true/nil", got, err)
		}
	})

	t.Run("fail fast clears partial segments", func(t *testing.T) {
		var bag kvBag
		var buf []string
		if err := bag.parse("ok=yes&a=1;2&%ZZ=3"); err == nil || err.Error() != "invalid semicolon separator in query" {
			t.Fatalf("parse err = %v, want semicolon error", err)
		}
		if got, ok := bag.lookup("ok", &buf); ok || len(got) != 0 {
			t.Fatalf("partial segment after semicolon error = %v/%v, want empty/false", got, ok)
		}
		if err := bag.parse("ok=yes&%ZZ=1&b=%YY"); err == nil || !strings.Contains(err.Error(), "%ZZ") {
			t.Fatalf("parse err = %v, want first %%ZZ error", err)
		}
		if got, ok := bag.lookup("ok", &buf); ok || len(got) != 0 {
			t.Fatalf("partial segment after escape error = %v/%v, want empty/false", got, ok)
		}
	})
}

func TestKVBagShortQueryZeroAlloc(t *testing.T) {
	// 守住 kvBag 的卖点：短 query 的解析与查值不分配。退回 url.Values 会让此断言失败。
	var bag kvBag
	buf := make([]string, 0, 1)
	const raw = "page=3&sort=asc&tag=a&tag=b"
	var (
		err error
		ok  bool
	)
	allocs := testing.AllocsPerRun(100, func() {
		err = bag.parse(raw)
		_, ok = bag.lookup("page", &buf)
	})
	if err != nil || !ok {
		t.Fatalf("parse/lookup = %v/%v, want nil/true", err, ok)
	}
	if allocs != 0 {
		t.Fatalf("短 query 解析+查值分配了 %v 次，零分配快路径已退化", allocs)
	}
}

func TestFormCacheMalformedContentTypeSkipsForm(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("name=alice"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; broken")

	c := FormCache{Body: func() ([]byte, error) { return []byte("name=alice"), nil }}
	if got, err := c.Get[string](req, "name"); err != nil || got != "" {
		t.Fatalf("malformed Content-Type Get = %q/%v, want empty/nil", got, err)
	}
}

func TestFormCacheResetValsClearsTailAndDropsOversized(t *testing.T) {
	t.Run("clears full capacity after shorter lookup", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?tag=a&tag=b&tag=c&one=x", nil)
		var c FormCache
		if got, err := c.Get[[]string](req, "tag"); err != nil || len(got) != 3 {
			t.Fatalf("tag = %v/%v, want 3 items", got, err)
		}
		if got, err := c.Get[string](req, "one"); err != nil || got != "x" {
			t.Fatalf("one = %q/%v, want x", got, err)
		}
		reset := c.Reset()
		if cap(reset.vals) < 3 {
			t.Fatalf("expected pooled vals cap >= 3, got %d", cap(reset.vals))
		}
		for i, v := range reset.vals[:cap(reset.vals)] {
			if v != "" {
				t.Fatalf("reset.vals[%d] = %q, want empty (stale reference retained)", i, v)
			}
		}
	})

	for _, tc := range []struct {
		name    string
		initCap int
		wantCap int
	}{
		{"drops oversized vals and kv buffers", maxPoolableCap + 1, 0},
		{"retains buffers at exact maxPoolableCap", maxPoolableCap, maxPoolableCap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := FormCache{
				q:    kvBag{kv: make([]xtype.StrKV, 0, tc.initCap)},
				vals: make([]string, 0, tc.initCap),
			}
			reset := c.Reset()
			if cap(reset.q.kv) != tc.wantCap || cap(reset.vals) != tc.wantCap {
				t.Fatalf("cap(q.kv/vals) = %d/%d, want %d/%d", cap(reset.q.kv), cap(reset.vals), tc.wantCap, tc.wantCap)
			}
		})
	}

	t.Run("retains grown buffers at maxPoolablePairs", func(t *testing.T) {
		raw := strings.Repeat("k=v&", maxPoolablePairs-1) + "k=v"
		var c FormCache
		if got, err := c.Get[[]string](httptest.NewRequest(http.MethodGet, "/?"+raw, nil), "k"); err != nil || len(got) != maxPoolablePairs {
			t.Fatalf("Get = len %d/%v, want %d/nil", len(got), err, maxPoolablePairs)
		}
		reset := c.Reset()
		if cap(reset.q.kv) < maxPoolablePairs || cap(reset.q.kv) > maxPoolableCap || len(reset.q.kv) != 0 {
			t.Fatalf("reset.q.kv len/cap = %d/%d, want 0 in [%d,%d]", len(reset.q.kv), cap(reset.q.kv), maxPoolablePairs, maxPoolableCap)
		}
		if cap(reset.vals) < maxPoolablePairs || cap(reset.vals) > maxPoolableCap || len(reset.vals) != 0 {
			t.Fatalf("reset.vals len/cap = %d/%d, want 0 in [%d,%d]", len(reset.vals), cap(reset.vals), maxPoolablePairs, maxPoolableCap)
		}
		for i, p := range reset.q.kv[:cap(reset.q.kv)] {
			if p != (xtype.StrKV{}) {
				t.Fatalf("reset.q.kv[%d] = %+v, want zero", i, p)
			}
		}
		for i, v := range reset.vals[:cap(reset.vals)] {
			if v != "" {
				t.Fatalf("reset.vals[%d] = %q, want empty", i, v)
			}
		}
	})
}

func TestFormCachePostFormReuseAndBodyCallback(t *testing.T) {
	t.Run("reuses preparsed r.PostForm without calling Body", func(t *testing.T) {
		req := newFormReq(http.MethodPost, "/", strings.NewReader("name=from-body"))
		req.PostForm = url.Values{"name": {"from-postform"}}

		bodyCalled := false
		c := FormCache{Body: func() ([]byte, error) {
			bodyCalled = true
			return []byte("name=from-callback"), nil
		}}
		if got, err := c.Get[string](req, "name"); err != nil || got != "from-postform" {
			t.Fatalf("Get = %q/%v, want from-postform/nil", got, err)
		}
		if bodyCalled {
			t.Fatal("Body callback should not run when r.PostForm is already populated")
		}
	})

	t.Run("parses urlencoded body via Body callback", func(t *testing.T) {
		c := FormCache{Body: func() ([]byte, error) { return []byte("name=alice"), nil }}
		if got, err := c.Get[string](newFormReq(http.MethodPost, "/", nil), "name"); err != nil || got != "alice" {
			t.Fatalf("Get = %q/%v, want alice/nil", got, err)
		}
	})

	t.Run("caches Body callback error for Decode", func(t *testing.T) {
		wantErr := errors.New("body read failed")
		c := FormCache{Body: func() ([]byte, error) { return []byte("name=alice"), wantErr }}
		var dst struct {
			Name string `form:"name"`
		}
		if err := Decode(newFormReq(http.MethodPost, "/", nil), &dst, &c, nil); !errors.Is(err, wantErr) || dst.Name != "" {
			t.Fatalf("Decode = %q/%v, want empty/%v", dst.Name, err, wantErr)
		}
	})
}

// BenchmarkKVBagShortQuery 把 kvBag 的卖点（短 query 解析与查值零分配）变成可回归的数字。
func BenchmarkKVBagShortQuery(b *testing.B) {
	const raw = "page=3&sort=asc&tag=a&tag=b"
	var bag kvBag
	buf := make([]string, 0, 1)
	b.ReportAllocs()
	for b.Loop() {
		if err := bag.parse(raw); err != nil {
			b.Fatal(err)
		}
		if _, ok := bag.lookup("page", &buf); !ok {
			b.Fatal("page missing")
		}
	}
}

func TestDecodePointerStringSliceIsolatedAcrossReset(t *testing.T) {
	type in struct {
		Tags *[]string `form:"tag"`
	}

	var fc FormCache
	var first, second in
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?tag=a&tag=b", nil), &first, &fc, nil); err != nil {
		t.Fatalf("first Decode = %v", err)
	}
	fc = fc.Reset()
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?tag=x&tag=y", nil), &second, &fc, nil); err != nil {
		t.Fatalf("second Decode = %v", err)
	}
	if first.Tags == nil || len(*first.Tags) != 2 || (*first.Tags)[0] != "a" || (*first.Tags)[1] != "b" {
		t.Fatalf("first.Tags = %v, want [a b] isolated from FormCache.Reset", first.Tags)
	}
}

func TestDecodeGetIgnoresURLEncodedBody(t *testing.T) {
	var readCalled bool
	fc := FormCache{Body: func() ([]byte, error) {
		readCalled = true
		return []byte("a=frombody"), nil
	}}
	var v struct {
		A string `form:"a"`
	}
	if err := Decode(newFormReq(http.MethodGet, "/", nil), &v, &fc, nil); err != nil {
		t.Fatalf("Decode = %v", err)
	}
	if readCalled || v.A != "" {
		t.Fatalf("readCalled=%v A=%q, want false and empty", readCalled, v.A)
	}
}

func TestDecodeQueryMethodFormBody(t *testing.T) {
	type in struct {
		A string `form:"a"`
	}

	t.Run("reuses non-empty r.PostForm for QUERY without calling Body", func(t *testing.T) {
		req := newFormReq(xhttp.MethodQuery, "/", nil)
		req.PostForm = url.Values{"a": {"from-postform"}}
		var bodyCalled bool
		fc := FormCache{Body: func() ([]byte, error) {
			bodyCalled = true
			return []byte("a=from-body"), nil
		}}
		var v in
		if err := Decode(req, &v, &fc, nil); err != nil || bodyCalled || v.A != "from-postform" {
			t.Fatalf("err=%v bodyCalled=%v A=%q, want nil/false/from-postform", err, bodyCalled, v.A)
		}
	})

	t.Run("QUERY body survives prior r.ParseForm call", func(t *testing.T) {
		req := newFormReq(xhttp.MethodQuery, "/?other=1", strings.NewReader("a=after-parseform"))
		if err := req.ParseForm(); err != nil {
			t.Fatalf("ParseForm = %v", err)
		}
		fc := FormCache{Body: func() ([]byte, error) { return io.ReadAll(req.Body) }}
		var v in
		if err := Decode(req, &v, &fc, nil); err != nil || v.A != "after-parseform" {
			t.Fatalf("err=%v A=%q, want nil/after-parseform", err, v.A)
		}
	})

	t.Run("QUERY with nil Body callback skips r.ParseForm", func(t *testing.T) {
		req := newFormReq(xhttp.MethodQuery, "/", strings.NewReader("a=from-body"))
		var fc FormCache
		var v in
		if err := Decode(req, &v, &fc, nil); err != nil {
			t.Fatalf("Decode = %v", err)
		}
		if req.PostForm != nil {
			t.Fatalf("req.PostForm = %v, want nil (must not call r.ParseForm)", req.PostForm)
		}
	})
}

// newMultipartReq 构造含文字字段和/或文件 part 的 multipart 请求，每个文件写入内容 hello。
func newMultipartReq(t *testing.T, target string, fields map[string]string, fileField string, filenames ...string) *http.Request {
	t.Helper()

	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range filenames {
		f, err := w.CreateFormFile(fileField, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, target, &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

func TestDecodeMultipartQueryOverridesForm(t *testing.T) {
	var got struct {
		Page int    `form:"page"`
		Name string `form:"name"`
	}
	if err := Decode(newMultipartReq(t, "/?page=2", map[string]string{"page": "1", "name": "张三"}, ""), &got, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.Page != 2 || got.Name != "张三" {
		t.Fatalf("got = %+v, want Page=2 Name=张三", got)
	}
}

// 中间件先解析并改写 r.PostForm 后，multipart 文本字段应绑定改写后的值，与 urlencoded 一致。
func TestDecodeMultipartAfterPostFormModified(t *testing.T) {
	req := newMultipartReq(t, "/?page=2", map[string]string{"name": "raw"}, "")
	if err := req.ParseMultipartForm(32 << 20); err != nil {
		t.Fatal(err)
	}
	req.PostForm.Set("name", "patched")

	var got struct {
		Name string `form:"name"`
	}
	if err := Decode(req, &got, nil, nil); err != nil || got.Name != "patched" {
		t.Fatalf("got = %q/%v, want patched/nil", got.Name, err)
	}
}

func TestDecodeMultipartMalformed(t *testing.T) {
	newBad := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not multipart"))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
		return req
	}

	t.Run("text field", func(t *testing.T) {
		var got struct {
			Name string `form:"name"`
		}
		if err := Decode(newBad(), &got, nil, nil); err == nil {
			t.Fatal("want error for malformed multipart, got nil")
		}
	})

	t.Run("file-only field", func(t *testing.T) {
		var got struct {
			Avatar *multipart.FileHeader `form:"avatar"`
		}
		if err := Decode(newBad(), &got, nil, nil); err == nil {
			t.Fatal("want error for malformed multipart on file-only struct, got nil")
		}
	})
}

func TestDecodeMultipartFiles(t *testing.T) {
	t.Run("single file and readable content", func(t *testing.T) {
		var got struct {
			Avatar *multipart.FileHeader `form:"avatar"`
		}
		if err := Decode(newMultipartReq(t, "/", nil, "avatar", "a.txt"), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Avatar == nil || got.Avatar.Filename != "a.txt" {
			t.Fatalf("Avatar = %+v, want a.txt", got.Avatar)
		}
		f, err := got.Avatar.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if body, err := io.ReadAll(f); err != nil || string(body) != "hello" {
			t.Fatalf("content = %q/%v, want hello/nil", body, err)
		}
	})

	t.Run("multiple files and copy isolation", func(t *testing.T) {
		var got struct {
			Files []*multipart.FileHeader `form:"files"`
		}
		req := newMultipartReq(t, "/", nil, "files", "a.txt", "b.txt")
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(got.Files) != 2 || got.Files[0].Filename != "a.txt" || got.Files[1].Filename != "b.txt" {
			t.Fatalf("Files = %+v, want [a.txt b.txt]", got.Files)
		}
		// 绑定拿到的切片必须与 MultipartForm 里的列表脱钩，避免污染框架清理表。
		got.Files[0] = nil
		if req.MultipartForm.File["files"][0] == nil {
			t.Fatal("bound slice aliases MultipartForm.File")
		}
	})

	t.Run("files followed by text value", func(t *testing.T) {
		var got struct {
			Files []*multipart.FileHeader `form:"files"`
			Name  string                  `form:"name"`
		}
		req := newMultipartReq(t, "/", map[string]string{"name": "x"}, "files", "a.txt", "b.txt")
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if len(got.Files) != 2 || got.Name != "x" {
			t.Fatalf("got = len(%d)/%q, want 2/x", len(got.Files), got.Name)
		}
	})

	t.Run("missing file stays nil", func(t *testing.T) {
		var got struct {
			Name   string                `form:"name"`
			Avatar *multipart.FileHeader `form:"avatar"`
		}
		if err := Decode(newMultipartReq(t, "/?page=2", map[string]string{"name": "x"}, ""), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Avatar != nil {
			t.Fatalf("Avatar = %+v, want nil", got.Avatar)
		}
	})

	t.Run("single file rejects multiple", func(t *testing.T) {
		var got struct {
			Avatar *multipart.FileHeader `form:"avatar"`
		}
		err := Decode(newMultipartReq(t, "/", nil, "avatar", "a.txt", "b.txt"), &got, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "multiple files") {
			t.Fatalf("error = %v, want mentioning multiple files", err)
		}
	})

	t.Run("file part declared as string fails", func(t *testing.T) {
		var got struct {
			Avatar string `form:"avatar"`
		}
		if err := Decode(newMultipartReq(t, "/", nil, "avatar", "a.txt"), &got, nil, nil); err == nil {
			t.Fatal("want error for file part bound to string, got nil")
		}
	})

	t.Run("URL hit skips file part and file field ignores query", func(t *testing.T) {
		var textIn struct {
			Name string `form:"name"`
		}
		if err := Decode(newMultipartReq(t, "/?name=query", nil, "name", "a.txt"), &textIn, nil, nil); err != nil || textIn.Name != "query" {
			t.Fatalf("textIn = %q/%v, want query/nil", textIn.Name, err)
		}

		var fileIn struct {
			Avatar *multipart.FileHeader `form:"avatar"`
		}
		if err := Decode(newMultipartReq(t, "/?avatar=x", nil, "avatar", "a.txt"), &fileIn, nil, nil); err != nil || fileIn.Avatar == nil || fileIn.Avatar.Filename != "a.txt" {
			t.Fatalf("fileIn = %+v/%v, want a.txt/nil", fileIn.Avatar, err)
		}
	})
}
