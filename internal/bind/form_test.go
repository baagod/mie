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

			var cache FormCache
			if got, err := cache.Type("application/x-www-form-urlencoded").Get[string](req, "name"); err != nil || got != tc.want {
				t.Fatalf("%s PostForm[name] = %q, want %q", tc.method, got, tc.want)
			}
		})
	}
}

func TestFormCacheMultipart(t *testing.T) {
	req := multipartRequest(t, map[string]string{"name": "张三"})

	var cache FormCache
	if got, err := cache.Get[string](req, "name"); err != nil || got != "张三" {
		t.Fatalf("PostForm[name] = %q, want 张三", got)
	}
}

func TestFormCacheMalformedMultipart(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("not multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")

	var cache FormCache
	if got, err := cache.Type("multipart/form-data").Get[string](req, "name"); err != nil || got != "" {
		t.Fatalf("malformed multipart PostForm[name] = %q, want empty", got)
	}
	if req.MultipartForm != nil {
		t.Fatalf("malformed multipart MultipartForm = %+v, want nil", req.MultipartForm)
	}
}

func TestFormCacheCachesError(t *testing.T) {
	const body = "a=%zz"
	cb := &countingBody{r: strings.NewReader(body)}
	req := httptest.NewRequest(http.MethodPost, "/", cb)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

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
	req := httptest.NewRequest(http.MethodPost, "/", cb)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var cache FormCache
	var in struct {
		Name string `form:"name"`
	}

	if err := Decode(req, &in, &cache, nil); err != nil {
		t.Fatal(err)
	}
	if in.Name != "mux" {
		t.Fatalf("Name = %q, want mux", in.Name)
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
		req := httptest.NewRequest(http.MethodPost, "/?id=7", strings.NewReader("id=9"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var c FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 7 {
			t.Fatalf("Get = %d/%v, want 7/nil", got, err)
		}
	})

	t.Run("form 回退", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("id=9"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		var c FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 9 {
			t.Fatalf("Get = %d/%v, want 9/nil", got, err)
		}
	})

	t.Run("缺失为零值", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		var c FormCache
		if got, err := c.Get[int](req, "id"); err != nil || got != 0 {
			t.Fatalf("Get = %d/%v, want 0/nil", got, err)
		}
	})

	t.Run("转换错误原样返回", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?id=abc", nil)
		var c FormCache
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

		var c FormCache
		fh, err := c.Get[*multipart.FileHeader](req, "upload")
		if err != nil || fh == nil || fh.Filename != "a.txt" {
			t.Fatalf("Get = %v/%v, want a.txt/nil", fh, err)
		}
	})

	t.Run("file 多文件、单文件冲突与缺失", func(t *testing.T) {
		req := multipartWithFiles(t, "/", "avatar", "a.txt", "b.txt")
		var c FormCache

		files, err := c.Get[[]*multipart.FileHeader](req, "avatar")
		if err != nil || len(files) != 2 {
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
		req := httptest.NewRequest(http.MethodPost, "/", cb)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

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
}

// 锁定：query 解析失败后，回退到 Form 不再读 body，也不覆盖已缓存的 query 错误。
func TestFormCacheQueryErrorSkipsBody(t *testing.T) {
	cb := &countingBody{r: strings.NewReader("name=alice")}
	req := httptest.NewRequest(http.MethodPost, "/?bad=%zz", cb)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var cache FormCache
	if got, err := cache.Get[string](req, "name"); err != nil || got != "" {
		t.Fatalf("Get = %q/%v, want empty/nil", got, err)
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

func TestFormCacheQueryErrorKeepsValidParams(t *testing.T) {
	// 一个坏参数不应连带丢弃同请求内的合法参数；首个解析错误仍留给 Decode 报 400。
	for _, raw := range []string{"page=2&bad=%zz", "page=2&bad=1;x=2", "bad=%zz&page=2"} {
		req := httptest.NewRequest(http.MethodGet, "/?"+raw, nil)
		var c FormCache
		got, err := c.Get[int](req, "page")
		if err != nil || got != 2 {
			t.Fatalf("Get[int](page) on %q = %d/%v, want 2/nil", raw, got, err)
		}
		if c.err == nil {
			t.Fatalf("%q: 首个解析错误未被记录，Decode 将漏报", raw)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("name=alice&bad=%zz"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var c FormCache
	if got, err := c.Get[string](req, "name"); err != nil || got != "alice" {
		t.Fatalf("body partial Get = %q/%v, want alice/nil", got, err)
	}

	// 键名坏转义走另一条错误分支：该对整体跳过，合法参数保留，且记的是首个错误而非最后一个。
	req = httptest.NewRequest(http.MethodGet, "/?%zz=1&page=2&b=%yy", nil)
	var bad FormCache
	if got, err := bad.Get[int](req, "page"); err != nil || got != 2 {
		t.Fatalf("key escape Get[int](page) = %d/%v, want 2/nil", got, err)
	}
	if got, err := bad.Get[string](req, "%zz"); err != nil || got != "" {
		t.Fatalf("bad key bound = %q/%v, want empty/nil", got, err)
	}
	if got, err := bad.Get[string](req, ""); err != nil || got != "" {
		t.Fatalf("malformed key leaked as empty name = %q/%v", got, err)
	}
	if bad.err == nil || !strings.Contains(bad.err.Error(), "%zz") {
		t.Fatalf("err = %v, want first bad param %%zz", bad.err)
	}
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
		req := httptest.NewRequest(http.MethodGet, buildQuery(maxPoolablePairs), nil)
		var c FormCache
		if got, err := c.Get[string](req, "ka_00"); err != nil || got != "ok" {
			t.Fatalf("boundary Get = %q/%v, want ok/nil", got, err)
		}
		if c.q.m != nil || len(c.q.kv) != maxPoolablePairs {
			t.Fatalf("at maxPoolablePairs want flat kv len=%d and m=nil, got len=%d m=%v", maxPoolablePairs, len(c.q.kv), c.q.m != nil)
		}
	}

	// maxPoolablePairs+1（65 对）：原地升级为 url.Values 并释放 kv。
	{
		req := httptest.NewRequest(http.MethodGet, buildQuery(maxPoolablePairs+1), nil)
		var c FormCache
		if got, err := c.Get[string](req, "ka_00"); err != nil || got != "ok" {
			t.Fatalf("overflow Get = %q/%v, want ok/nil", got, err)
		}
		if c.q.m == nil || c.q.kv != nil {
			t.Fatalf("expected overflow into map at maxPoolablePairs+1, got m=%v kv=%v", c.q.m != nil, c.q.kv)
		}
		reset := c.Reset()
		if reset.q.m != nil || reset.qDone || reset.fDone || len(reset.q.kv) != 0 {
			t.Fatalf("expected clean reset, got q=%+v qDone=%v fDone=%v", reset.q, reset.qDone, reset.fDone)
		}
	}

	// maxPoolablePairs+2（66 对）：升级 map 后继续追加，末尾新键也能取到。
	{
		req := httptest.NewRequest(http.MethodGet, buildQuery(maxPoolablePairs+1)+"&tail=hit", nil)
		var c FormCache
		if got, err := c.Get[string](req, "tail"); err != nil || got != "hit" {
			t.Fatalf("post-overflow append Get = %q/%v, want hit/nil", got, err)
		}
		if got := c.q.m["tail"]; len(got) != 1 || got[0] != "hit" {
			t.Fatalf("tail in map = %v, want [hit]", got)
		}
	}

	// Reset 必须同时清零 fDone，确保复用缓存后能重新解析新请求的表单体。
	{
		newReq := func(body string) *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return req
		}
		var c FormCache
		if got, err := c.Get[string](newReq("k=first"), "k"); err != nil || got != "first" || !c.fDone {
			t.Fatalf("first form Get = %q/%v fDone=%v, want first/nil/true", got, err, c.fDone)
		}
		c = c.Reset()
		if c.fDone {
			t.Fatal("expected fDone=false after Reset")
		}
		if got, err := c.Get[string](newReq("k=second"), "k"); err != nil || got != "second" {
			t.Fatalf("second form Get after Reset = %q/%v, want second/nil", got, err)
		}
	}
}

func TestKVBagQueryParamLimit(t *testing.T) {
	buildQuery := func(n int) string {
		return strings.Repeat("a=1&", n-1) + "a=1"
	}

	raw := buildQuery(maxQueryParams)
	var bag kvBag
	if err := bag.parse(raw); err != nil {
		t.Fatalf("parse at limit = %v, want nil", err)
	}
	if len(bag.m["a"]) != maxQueryParams {
		t.Fatalf("parsed %d values at limit, want %d", len(bag.m["a"]), maxQueryParams)
	}

	raw = buildQuery(maxQueryParams + 1)
	if err := bag.parse(raw); err == nil || err.Error() != "number of URL query parameters exceeded limit" {
		t.Fatalf("parse over limit = %v, want query parameter limit error", err)
	}
	if bag.m != nil || len(bag.kv) != 0 {
		t.Fatalf("over-limit query kept values: map=%v kv=%v", bag.m, bag.kv)
	}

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
		if item.k != "" || item.v != "" {
			t.Fatalf("pooled backing array[%d] = %+v, want zeroed", i, item)
		}
	}

	type in struct {
		A string `form:"a"`
	}
	var dst in
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?"+raw, nil), &dst, nil, nil); err == nil ||
		err.Error() != "number of URL query parameters exceeded limit" {
		t.Fatalf("Decode over limit = %v, want query parameter limit error", err)
	}
}

func TestKVBagUnescapeAndFastPath(t *testing.T) {
	t.Run("plus decodes to space and key unescapes", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?q=hello+world&a%2Bb=ok&k+1=v+1", nil)
		var c FormCache
		if got, err := c.Get[string](req, "q"); err != nil || got != "hello world" {
			t.Fatalf("q = %q/%v, want %q/nil", got, err, "hello world")
		}
		if got, err := c.Get[string](req, "a+b"); err != nil || got != "ok" {
			t.Fatalf("a+b = %q/%v, want ok/nil", got, err)
		}
		if got, err := c.Get[string](req, "k 1"); err != nil || got != "v 1" {
			t.Fatalf("k 1 = %q/%v, want %q/nil", got, err, "v 1")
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

	t.Run("semicolon separator returns error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?a=1;b=2", nil)
		var c FormCache
		var out struct {
			A string `form:"a"`
		}
		if err := Decode(req, &out, &c, nil); err == nil {
			t.Fatal("expected semicolon error, got nil")
		}
	})

	t.Run("preserves first error across segments", func(t *testing.T) {
		var bag kvBag
		var buf []string
		if err := bag.parse("a=1;2&%ZZ=3&b=%YY&ok=yes"); err == nil || err.Error() != "invalid semicolon separator in query" {
			t.Fatalf("parse err = %v, want first semicolon error", err)
		}
		if got, ok := bag.lookup("ok", &buf); !ok || len(got) != 1 || got[0] != "yes" {
			t.Fatalf("valid segment after errors = %v/%v, want [yes]/true", got, ok)
		}
		if err := bag.parse("%ZZ=1&b=%YY&ok=yes"); err == nil || !strings.Contains(err.Error(), "%ZZ") {
			t.Fatalf("parse err = %v, want first %%ZZ error", err)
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

	t.Run("drops oversized vals buffer", func(t *testing.T) {
		c := FormCache{vals: make([]string, 0, maxPoolablePairs+1)}
		reset := c.Reset()
		if cap(reset.vals) != 0 {
			t.Fatalf("cap(reset.vals) = %d, want 0", cap(reset.vals))
		}
	})

	// kv 与 vals 是同一条池边界：超上限的缓冲不留在池里，与上面的 vals 用例对称。
	t.Run("drops oversized kv buffer", func(t *testing.T) {
		c := FormCache{q: kvBag{kv: make([]kv, 0, maxPoolablePairs+1)}}
		reset := c.Reset()
		if cap(reset.q.kv) != 0 {
			t.Fatalf("cap(reset.q.kv) = %d, want 0", cap(reset.q.kv))
		}
	})

	t.Run("retains buffers at maxPoolablePairs", func(t *testing.T) {
		c := FormCache{
			q:    kvBag{kv: make([]kv, 1, maxPoolablePairs)},
			vals: make([]string, 1, maxPoolablePairs),
		}
		c.q.kv[0], c.vals[0] = kv{k: "k", v: "v"}, "v"
		reset := c.Reset()
		if cap(reset.q.kv) != maxPoolablePairs || len(reset.q.kv) != 0 {
			t.Fatalf("reset.q.kv len/cap = %d/%d, want 0/%d", len(reset.q.kv), cap(reset.q.kv), maxPoolablePairs)
		}
		if cap(reset.vals) != maxPoolablePairs || len(reset.vals) != 0 {
			t.Fatalf("reset.vals len/cap = %d/%d, want 0/%d", len(reset.vals), cap(reset.vals), maxPoolablePairs)
		}
		if reset.q.kv[:1][0] != (kv{}) || reset.vals[:1][0] != "" {
			t.Fatalf("retained buffers not cleared: kv=%+v vals=%q", reset.q.kv[:1][0], reset.vals[:1][0])
		}
	})
}

func TestFormCachePostFormReuseAndBodyCallback(t *testing.T) {
	t.Run("reuses preparsed r.PostForm without calling Body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("name=from-body"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		c := FormCache{Body: func() ([]byte, error) { return []byte("name=alice"), nil }}
		if got, err := c.Get[string](req, "name"); err != nil || got != "alice" {
			t.Fatalf("Get = %q/%v, want alice/nil", got, err)
		}
	})

	t.Run("caches Body callback error for Decode", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		wantErr := errors.New("body read failed")
		c := FormCache{Body: func() ([]byte, error) { return nil, wantErr }}
		type in struct {
			Name string `form:"name"`
		}
		var dst in
		if err := Decode(req, &dst, &c, nil); !errors.Is(err, wantErr) {
			t.Fatalf("Decode err = %v, want %v", err, wantErr)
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
	var first in
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?tag=a&tag=b", nil), &first, &fc, nil); err != nil {
		t.Fatalf("first Decode = %v", err)
	}
	fc = fc.Reset()

	var second in
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?tag=x&tag=y", nil), &second, &fc, nil); err != nil {
		t.Fatalf("second Decode = %v", err)
	}
	if first.Tags == nil || len(*first.Tags) != 2 || (*first.Tags)[0] != "a" || (*first.Tags)[1] != "b" {
		t.Fatalf("first.Tags = %v, want [a b] isolated from FormCache.Reset", first.Tags)
	}
}

func TestDecodeQueryPlusOnlyUnescape(t *testing.T) {
	type in struct {
		Q string `form:"q"`
	}
	var v in
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?q=hello+world", nil), &v, nil, nil); err != nil {
		t.Fatalf("Decode = %v", err)
	}
	if v.Q != "hello world" {
		t.Fatalf("Q = %q, want %q", v.Q, "hello world")
	}
}

func TestDecodeGetIgnoresURLEncodedBody(t *testing.T) {
	type in struct {
		A string `form:"a"`
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var readCalled bool
	fc := FormCache{Body: func() ([]byte, error) {
		readCalled = true
		return []byte("a=frombody"), nil
	}}
	var v in
	if err := Decode(req, &v, &fc, nil); err != nil {
		t.Fatalf("Decode = %v", err)
	}
	if readCalled || v.A != "" {
		t.Fatalf("readCalled=%v A=%q, want false and empty", readCalled, v.A)
	}
}
