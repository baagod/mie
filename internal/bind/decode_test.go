package bind

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestBindRequiresNonNilPointer(t *testing.T) {
	type in struct {
		ID int `form:"id"`
	}

	err := Decode[in](httptest.NewRequest(http.MethodGet, "/", nil), nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "non-nil pointer") {
		t.Fatalf("Bind(nil) err = %v, want non-nil pointer error", err)
	}
}

func TestDecodePointerInput(t *testing.T) {
	t.Run("allocates nil pointer", func(t *testing.T) {
		type in struct {
			ID int `form:"id"`
		}

		var v *in
		if err := Decode[*in](httptest.NewRequest(http.MethodGet, "/?id=7", nil), &v, nil, nil); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if v == nil || v.ID != 7 {
			t.Fatalf("v = %#v, want non-nil with ID 7", v)
		}
	})

	t.Run("preserves existing pointer", func(t *testing.T) {
		type in struct {
			ID   int    `form:"id"`
			Name string // 模拟 body 已先写入的非位置字段
		}

		v := &in{Name: "keep"}
		orig := v
		if err := Decode[*in](httptest.NewRequest(http.MethodGet, "/?id=7", nil), &v, nil, nil); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if v != orig || v.Name != "keep" || v.ID != 7 {
			t.Fatalf("v = %#v (same ptr=%v), want Name=keep ID=7 on original pointer", v, v == orig)
		}
	})

	// 锁定：无位置来源时，指针 IN 也要在 Decode 内分配非 nil 内层对象。
	t.Run("allocates without sources", func(t *testing.T) {
		type in struct{ N int } // 无 tag，扫描后没有任何来源

		var p *in
		if err := Decode[*in](httptest.NewRequest(http.MethodGet, "/", nil), &p, nil, nil); err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if p == nil {
			t.Fatal("Decode left pointer IN nil without sources")
		}
	})
}

func TestBindSliceAndArray(t *testing.T) {
	type in struct {
		Tags []string `form:"tag"`
		N    [2]int   `form:"n"`
	}

	v := in{N: [2]int{10, 20}} // 预填充以锁定短输入前会清零尾部残留
	if err := Decode[in](httptest.NewRequest(http.MethodGet, "/?tag=a&tag=b&n=1", nil), &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if len(v.Tags) != 2 || v.Tags[0] != "a" || v.Tags[1] != "b" {
		t.Fatalf("Tags = %q, want [a b]", v.Tags)
	}
	if v.N != [2]int{1, 0} {
		t.Fatalf("N = %v, want [1 0]", v.N)
	}
}

func TestDecodeCookie(t *testing.T) {
	t.Run("basic multi-value and clear", func(t *testing.T) {
		type in struct {
			Session string   `cookie:"sid"`
			Codes   []string `cookie:"code"`
			Missing string   `cookie:"none"`
			Cleared string   `cookie:"clear"`
		}

		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: "sid", Value: "abc"})
		r.AddCookie(&http.Cookie{Name: "code", Value: "a"})
		r.AddCookie(&http.Cookie{Name: "code", Value: "b"})
		r.AddCookie(&http.Cookie{Name: "clear", Value: ""})

		v := in{Cleared: "old"}
		if err := Decode(r, &v, nil, nil); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if v.Session != "abc" {
			t.Fatalf("Session = %q, want abc", v.Session)
		}
		if len(v.Codes) != 2 || v.Codes[0] != "a" || v.Codes[1] != "b" {
			t.Fatalf("Codes = %q, want [a b]", v.Codes)
		}
		if v.Missing != "" {
			t.Fatalf("Missing = %q, want empty", v.Missing)
		}
		if v.Cleared != "" {
			t.Fatalf("Cleared = %q, want empty", v.Cleared)
		}
	})

	t.Run("missing header", func(t *testing.T) {
		type in struct {
			Session string `cookie:"sid"`
		}

		r := httptest.NewRequest(http.MethodGet, "/", nil)
		v := in{Session: "keep"}
		if err := Decode(r, &v, nil, nil); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if v.Session != "keep" {
			t.Fatalf("Session = %q, want keep", v.Session)
		}
	})

	t.Run("invalid value", func(t *testing.T) {
		type in struct {
			N int `cookie:"n"`
		}

		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: "n", Value: "abc"})

		var v in
		err := Decode(r, &v, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "bind: cookie.n") {
			t.Fatalf("err = %v, want bind: cookie.n", err)
		}
	})

	t.Run("RFC 6265 and limits", func(t *testing.T) {
		type cookieIn struct {
			SID  string   `cookie:"sid"`
			Tags []string `cookie:"tag"`
		}

		// 引号剥离、前后空白、多行 Cookie 头、同名多值与非法控制字符忽略
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("Cookie", ` a=1 ; sid="abc" ; tag=x ; tag="y" ; bad=x`)
		req.Header.Add("Cookie", "tag=z; sid=bad\x01val")
		var got cookieIn
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatalf("Decode err = %v", err)
		}
		if got.SID != "abc" {
			t.Fatalf("SID = %q, want %q", got.SID, "abc")
		}
		if len(got.Tags) != 3 || got.Tags[0] != "x" || got.Tags[1] != "y" || got.Tags[2] != "z" {
			t.Fatalf("Tags = %v, want [x y z]", got.Tags)
		}

		// 刚好 3000 个分号分段（含边界）仍应正常解析，超过 3000 段直接报错
		atLimit := httptest.NewRequest(http.MethodGet, "/", nil)
		atLimit.Header.Set("Cookie", strings.Repeat("k=v;", maxCookies-1)+"sid=ok")
		var gotLimit cookieIn
		if err := Decode(atLimit, &gotLimit, nil, nil); err != nil {
			t.Fatalf("Decode atLimit err = %v", err)
		}
		if gotLimit.SID != "ok" {
			t.Fatalf("atLimit Cookie SID = %q, want ok", gotLimit.SID)
		}

		huge := httptest.NewRequest(http.MethodGet, "/", nil)
		huge.Header.Set("Cookie", strings.Repeat("k=v;", maxCookies)+"sid=ok")
		var gotHuge cookieIn
		if err := Decode(huge, &gotHuge, nil, nil); err == nil || !strings.Contains(err.Error(), "number of cookies exceeded limit") {
			t.Fatalf("Decode huge err = %v, want cookie limit error", err)
		}
		if gotHuge.SID != "" {
			t.Fatalf("huge Cookie SID = %q, want empty", gotHuge.SID)
		}

		// 多行 Cookie 每行都短于 3000 字节时，仍必须进入跨行累加预扫：合计 3000 段正常，超过报错。
		shortMultiAtLimit := httptest.NewRequest(http.MethodGet, "/", nil)
		for i := range 4 {
			line := strings.Repeat("k=;", 749) + "k="
			if i == 3 {
				line = strings.Repeat("k=;", 749) + "sid=ok"
			}
			shortMultiAtLimit.Header.Add("Cookie", line)
		}
		var gotShortLimit cookieIn
		if err := Decode(shortMultiAtLimit, &gotShortLimit, nil, nil); err != nil {
			t.Fatalf("Decode shortMultiAtLimit err = %v", err)
		}
		if gotShortLimit.SID != "ok" {
			t.Fatalf("shortMultiAtLimit Cookie SID = %q, want ok", gotShortLimit.SID)
		}

		shortMultiHuge := httptest.NewRequest(http.MethodGet, "/", nil)
		for i := range 4 {
			line := strings.Repeat("k=;", 799) + "k="
			if i == 3 {
				line = strings.Repeat("k=;", 799) + "sid=ok"
			}
			shortMultiHuge.Header.Add("Cookie", line)
		}
		var gotShortHuge cookieIn
		if err := Decode(shortMultiHuge, &gotShortHuge, nil, nil); err == nil || !strings.Contains(err.Error(), "number of cookies exceeded limit") {
			t.Fatalf("Decode shortMultiHuge err = %v, want cookie limit error", err)
		}
		if gotShortHuge.SID != "" {
			t.Fatalf("shortMultiHuge Cookie SID = %q, want empty", gotShortHuge.SID)
		}

		// 上限按分号分段计（对齐 net/http）：空段、尾随分号与无 = 片段也各占一段。
		for _, tc := range []struct {
			name string
			hdr  string
		}{
			{"trailingSemi", strings.Repeat("k=v;", maxCookies-1) + "sid=ok;"},
			{"emptySlots", strings.Repeat(";", maxCookies)},
			{"malformedSlots", strings.Repeat("bad;", maxCookies) + "bad"},
		} {
			badReq := httptest.NewRequest(http.MethodGet, "/", nil)
			badReq.Header.Set("Cookie", tc.hdr)
			var gotBad cookieIn
			if err := Decode(badReq, &gotBad, nil, nil); err == nil || !strings.Contains(err.Error(), "number of cookies exceeded limit") {
				t.Fatalf("Decode(%s) err = %v, want cookie limit error", tc.name, err)
			}
			if gotBad.SID != "" {
				t.Fatalf("Decode(%s) SID = %q, want empty", tc.name, gotBad.SID)
			}
		}

		// 缺少 "="、反斜杠、孤立双引号与内嵌引号属于 RFC 6265 非法片段/字节，应被过滤且不覆盖原值
		for _, hdr := range []string{"sid", "sid; other=1", `sid=bad\val`, `sid=bad"val`, `sid="`, "sid=bad\x7fval"} {
			badReq := httptest.NewRequest(http.MethodGet, "/", nil)
			badReq.Header.Set("Cookie", hdr)
			gotBad := cookieIn{SID: "keep"}
			if err := Decode(badReq, &gotBad, nil, nil); err != nil {
				t.Fatalf("Decode(%q) err = %v", hdr, err)
			}
			if gotBad.SID != "keep" {
				t.Fatalf("Decode(%q) SID = %q, want kept %q", hdr, gotBad.SID, "keep")
			}
		}

		// 双引号内的空格（0x20）符合 RFC 6265，必须保留。
		spaceReq := httptest.NewRequest(http.MethodGet, "/", nil)
		spaceReq.Header.Set("Cookie", `sid="hello world"`)
		var gotSpace cookieIn
		if err := Decode(spaceReq, &gotSpace, nil, nil); err != nil {
			t.Fatalf("Decode(quoted space) err = %v", err)
		}
		if gotSpace.SID != "hello world" {
			t.Fatalf("Decode(quoted space) SID = %q, want %q", gotSpace.SID, "hello world")
		}

		// 空双引号 "" 合法，剥离引号后作为空值覆盖原字段
		emptyReq := httptest.NewRequest(http.MethodGet, "/", nil)
		emptyReq.Header.Set("Cookie", `sid=""`)
		gotEmpty := cookieIn{SID: "old"}
		if err := Decode(emptyReq, &gotEmpty, nil, nil); err != nil {
			t.Fatalf("Decode(empty quoted) err = %v", err)
		}
		if gotEmpty.SID != "" {
			t.Fatalf("Decode(empty quoted) SID = %q, want empty", gotEmpty.SID)
		}

		// 值尾部 ASCII 空白（\t、\r、\n）应按 textproto.TrimString 语义一并裁剪。
		wsReq := httptest.NewRequest(http.MethodGet, "/", nil)
		wsReq.Header.Set("Cookie", "sid=abc\t; tag=x\r; tag=\"y\"\n")
		var gotWS cookieIn
		if err := Decode(wsReq, &gotWS, nil, nil); err != nil {
			t.Fatalf("Decode(trailing ws) err = %v", err)
		}
		if gotWS.SID != "abc" || len(gotWS.Tags) != 2 || gotWS.Tags[0] != "x" || gotWS.Tags[1] != "y" {
			t.Fatalf("Decode(trailing ws) = %+v, want SID=abc Tags=[x y]", gotWS)
		}
	})
}

func TestBindCookieOverridesQuery(t *testing.T) {
	type in struct {
		ID string `cookie:"id" form:"id"`
	}

	r := httptest.NewRequest(http.MethodGet, "/?id=from-query", nil)
	r.AddCookie(&http.Cookie{Name: "id", Value: "from-cookie"})

	var v in
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if v.ID != "from-cookie" {
		t.Fatalf("ID = %q, want from-cookie", v.ID)
	}
}

func TestBindHeaderOverridesCookie(t *testing.T) {
	type in struct {
		User string `header:"X-User" cookie:"user"`
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-User", "from-header")
	r.AddCookie(&http.Cookie{Name: "user", Value: "from-cookie"})

	var v in
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if v.User != "from-header" {
		t.Fatalf("User = %q, want from-header", v.User)
	}
}

// 头值转换失败必须从 bindHeader 透出，而不是静默把字段留在零值。
func TestBindHeaderInvalidValue(t *testing.T) {
	var v struct {
		N int `header:"X-N"`
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-N", "abc")

	if err := Decode(r, &v, nil, nil); err == nil {
		t.Fatal("Decode = nil, want header parse error")
	}
}

func TestBindFormReadsBodyAndQueryWins(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/?name=from-query&page=3", strings.NewReader("name=from-form&city=Paris"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	var v struct {
		Name string `form:"name"`
		Page int    `form:"page"`
		City string `form:"city"`
	}
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if v.Name != "from-query" || v.Page != 3 || v.City != "Paris" {
		t.Fatalf("v = %+v, want query over form and body-only field", v)
	}
}

// 锁定 path 来源：命中写入、缺失保持零值、解析失败带来源前缀且不写半截值。
func TestDecodePath(t *testing.T) {
	type in struct {
		ID int `path:"id"`
	}

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req.SetPathValue("id", "42")
	var hit in
	if err := Decode[in](req, &hit, nil, nil); err != nil || hit.ID != 42 {
		t.Fatalf("hit = %d/%v, want 42/nil", hit.ID, err)
	}

	req = httptest.NewRequest(http.MethodGet, "/users/", nil)
	var miss in
	if err := Decode[in](req, &miss, nil, nil); err != nil || miss.ID != 0 {
		t.Fatalf("miss = %d/%v, want 0/nil", miss.ID, err)
	}

	req = httptest.NewRequest(http.MethodGet, "/users/abc", nil)
	req.SetPathValue("id", "abc")
	var bad in
	err := Decode[in](req, &bad, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "bind: path.id:") {
		t.Fatalf("bad = %v, want bind: path.id:", err)
	}
	if bad.ID != 0 {
		t.Fatalf("bad ID = %d, want zero", bad.ID)
	}
}

// 锁定：预规划 Cookie 单值绑定内联扫描与栈上 [1]string 复用保持零堆分配。
func TestBindCookieZeroAlloc(t *testing.T) {
	type in struct {
		SID string `cookie:"sid"`
		UID int    `cookie:"uid"`
	}
	plan, err := PlanFor(reflect.TypeFor[in]())
	if err != nil {
		t.Fatalf("PlanFor: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header["Cookie"] = []string{"a=1; sid=abc123; uid=42; theme=dark"}
	var dst in
	if allocs := testing.AllocsPerRun(100, func() {
		if err = Decode(req, &dst, nil, plan); err != nil {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("Decode(cookie) allocs = %v, want 0", allocs)
	}
	if dst.SID != "abc123" || dst.UID != 42 {
		t.Fatalf("dst = %+v, want {SID:abc123 UID:42}", dst)
	}
}

func BenchmarkBindCookie(b *testing.B) {
	type in struct {
		SID string `cookie:"sid"`
		UID int    `cookie:"uid"`
	}
	plan, err := PlanFor(reflect.TypeFor[in]())
	if err != nil {
		b.Fatalf("PlanFor: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header["Cookie"] = []string{"a=1; sid=abc123; uid=42; theme=dark"}
	var dst in
	b.ReportAllocs()
	for b.Loop() {
		if err = Decode(req, &dst, nil, plan); err != nil {
			b.Fatal(err)
		}
	}
}
