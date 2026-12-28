package bind

import (
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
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
		type in struct{ N int }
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
	if !slices.Equal(v.Tags, []string{"a", "b"}) || v.N != [2]int{1, 0} {
		t.Fatalf("got Tags=%q N=%v, want [a b] and [1 0]", v.Tags, v.N)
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
		for _, kv := range [][2]string{{"sid", "abc"}, {"code", "a"}, {"code", "b"}, {"clear", ""}} {
			r.AddCookie(&http.Cookie{Name: kv[0], Value: kv[1]})
		}
		v := in{Cleared: "old"}
		if err := Decode(r, &v, nil, nil); err != nil {
			t.Fatalf("Bind: %v", err)
		}
		if v.Session != "abc" || !slices.Equal(v.Codes, []string{"a", "b"}) || v.Missing != "" || v.Cleared != "" {
			t.Fatalf("v = %+v", v)
		}
	})

	t.Run("missing header", func(t *testing.T) {
		v := struct {
			Session string `cookie:"sid"`
		}{Session: "keep"}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/", nil), &v, nil, nil); err != nil || v.Session != "keep" {
			t.Fatalf("got %q/%v, want keep/nil", v.Session, err)
		}
	})

	t.Run("invalid value", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: "n", Value: "abc"})
		var v struct {
			N int `cookie:"n"`
		}
		if err := Decode(r, &v, nil, nil); err == nil || !strings.Contains(err.Error(), "bind: cookie.n") {
			t.Fatalf("err = %v, want bind: cookie.n", err)
		}
	})

	t.Run("RFC 6265 and limits", func(t *testing.T) {
		type cookieIn struct {
			SID  string   `cookie:"sid"`
			Tags []string `cookie:"tag"`
		}

		// 构造多行短于 3000 字节的 Cookie 头，验证跨行累加预扫。
		multiLines := func(perLine int) []string {
			lines := make([]string, 4)
			for i := range 4 {
				tail := "k="
				if i == 3 {
					tail = "sid=ok"
				}
				lines[i] = strings.Repeat("k=;", perLine-1) + tail
			}
			return lines
		}

		for _, tc := range []struct {
			name     string
			lines    []string
			initSID  string
			wantSID  string
			wantTags []string
			wantErr  string
		}{
			{
				name:     "quoted multi-line and control char skip",
				lines:    []string{` a=1 ; sid="abc" ; tag=x ; tag="y" ; bad=x`, "tag=z; sid=bad\x01val"},
				wantSID:  "abc",
				wantTags: []string{"x", "y", "z"},
			},
			{
				name:    "at limit single line",
				lines:   []string{strings.Repeat("k=v;", maxCookies-1) + "sid=ok"},
				wantSID: "ok",
			},
			{
				name:    "over limit single line",
				lines:   []string{strings.Repeat("k=v;", maxCookies) + "sid=ok"},
				wantErr: "number of cookies exceeded limit",
			},
			{
				name:    "at limit multi-line short lines",
				lines:   multiLines(750),
				wantSID: "ok",
			},
			{
				name:    "over limit multi-line short lines",
				lines:   multiLines(800),
				wantErr: "number of cookies exceeded limit",
			},
			{
				name:    "over limit trailingSemi",
				lines:   []string{strings.Repeat("k=v;", maxCookies-1) + "sid=ok;"},
				wantErr: "number of cookies exceeded limit",
			},
			{
				name:    "over limit emptySlots",
				lines:   []string{strings.Repeat(";", maxCookies)},
				wantErr: "number of cookies exceeded limit",
			},
			{
				name:    "over limit malformedSlots",
				lines:   []string{strings.Repeat("bad;", maxCookies) + "bad"},
				wantErr: "number of cookies exceeded limit",
			},
			{
				name:    "quoted space preserved",
				lines:   []string{`sid="hello world"`},
				wantSID: "hello world",
			},
			{
				name:    "empty quoted clears field",
				lines:   []string{`sid=""`},
				initSID: "old",
				wantSID: "",
			},
			{
				name:     "trailing ascii whitespace trimmed",
				lines:    []string{"sid=abc\t; tag=x\r; tag=\"y\"\n"},
				wantSID:  "abc",
				wantTags: []string{"x", "y"},
			},
		} {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, line := range tc.lines {
				req.Header.Add("Cookie", line)
			}
			got := cookieIn{SID: tc.initSID}
			err := Decode(req, &got, nil, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || got.SID != "" {
					t.Fatalf("%s: got SID=%q err=%v, want empty/%q", tc.name, got.SID, err, tc.wantErr)
				}
				continue
			}
			if err != nil || got.SID != tc.wantSID || !slices.Equal(got.Tags, tc.wantTags) {
				t.Fatalf("%s: got %+v err=%v, want SID=%q Tags=%v", tc.name, got, err, tc.wantSID, tc.wantTags)
			}
		}

		// 缺少 "="、反斜杠、孤立双引号与内嵌引号属于 RFC 6265 非法片段/字节，应被过滤且不覆盖原值
		for _, hdr := range []string{"sid", "sid; other=1", `sid=bad\val`, `sid=bad"val`, `sid="`, "sid=bad\x7fval"} {
			badReq := httptest.NewRequest(http.MethodGet, "/", nil)
			badReq.Header.Set("Cookie", hdr)
			gotBad := cookieIn{SID: "keep"}
			if err := Decode(badReq, &gotBad, nil, nil); err != nil || gotBad.SID != "keep" {
				t.Fatalf("Decode(%q) = %q/%v, want keep/nil", hdr, gotBad.SID, err)
			}
		}
	})
}

func TestBindSourcePrecedence(t *testing.T) {
	t.Run("cookie overrides query", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/?id=from-query", nil)
		r.AddCookie(&http.Cookie{Name: "id", Value: "from-cookie"})
		var v struct {
			ID string `cookie:"id" form:"id"`
		}
		if err := Decode(r, &v, nil, nil); err != nil || v.ID != "from-cookie" {
			t.Fatalf("ID = %q/%v, want from-cookie/nil", v.ID, err)
		}
	})

	t.Run("header overrides cookie", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-User", "from-header")
		r.AddCookie(&http.Cookie{Name: "user", Value: "from-cookie"})
		var v struct {
			User string `header:"X-User" cookie:"user"`
		}
		if err := Decode(r, &v, nil, nil); err != nil || v.User != "from-header" {
			t.Fatalf("User = %q/%v, want from-header/nil", v.User, err)
		}
	})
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
	r := newFormReq(http.MethodPost, "/?name=from-query&page=3", strings.NewReader("name=from-form&city=Paris"))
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

	var miss in
	if err := Decode[in](httptest.NewRequest(http.MethodGet, "/users/", nil), &miss, nil, nil); err != nil || miss.ID != 0 {
		t.Fatalf("miss = %d/%v, want 0/nil", miss.ID, err)
	}

	req = httptest.NewRequest(http.MethodGet, "/users/abc", nil)
	req.SetPathValue("id", "abc")
	var bad in
	if err := Decode[in](req, &bad, nil, nil); err == nil || !strings.Contains(err.Error(), "bind: path.id:") || bad.ID != 0 {
		t.Fatalf("bad = %d/%v, want 0 and bind: path.id:", bad.ID, err)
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

type EmbPage struct {
	Page int `form:"page"`
	Size int `form:"size"`
}

type EmbAuth struct {
	Tenant string `header:"x-tenant-id"`
	Token  string `cookie:"sid"`
}

type EmbDeep struct {
	EmbPage
	Sort string `form:"sort"`
}

type EmbLeaf struct {
	Count *int                  `form:"count"`
	File  *multipart.FileHeader `form:"file"`
}

type EmbMid struct {
	*EmbLeaf
	Tag string `form:"tag"`
}

type embUnexportedVal struct {
	Limit int `form:"limit"`
	inner int `form:"inner"` // 未导出字段应跳过
}

type embUnexportedPtr struct {
	Secret string `header:"X-Secret"`
}

type embUnexportedPtrBodyOnly struct {
	Payload string `json:"payload"`
}

func assertPlanErr(t *testing.T, typ reflect.Type, wantSub string) {
	t.Helper()
	if _, err := PlanFor(typ); err == nil || !strings.Contains(err.Error(), wantSub) {
		t.Fatalf("PlanFor(%v) err = %v, want %q", typ, err, wantSub)
	}
}

func assertPlanHasSources(t *testing.T, typ reflect.Type, want bool) {
	t.Helper()
	p, err := PlanFor(typ)
	if err != nil {
		t.Fatalf("PlanFor(%v) unexpected err: %v", typ, err)
	}
	if p.HasSources() != want {
		t.Fatalf("PlanFor(%v).HasSources() = %v, want %v", typ, p.HasSources(), want)
	}
}

func TestEmbeddedValueSingleMultiAndMixed(t *testing.T) {
	type upload struct {
		Avatar *multipart.FileHeader `form:"avatar"`
	}
	type in struct {
		EmbDeep
		EmbAuth
		embUnexportedVal
		upload
		ID string `path:"id"`
	}

	req := newMultipartReq(t, "/users/42?page=3&size=20&sort=asc&limit=99&inner=7", nil, "avatar", "a.png")
	req.SetPathValue("id", "42")
	req.Header.Set("X-Tenant-Id", "acme")
	req.Header.Set("Cookie", "sid=tok-1")

	var got in
	if err := Decode(req, &got, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got.ID != "42" || got.Page != 3 || got.Size != 20 || got.Sort != "asc" || got.Limit != 99 || got.inner != 0 {
		t.Fatalf("got = %+v, unexpected fields", got)
	}
	if got.Tenant != "acme" || got.Token != "tok-1" || got.Avatar == nil || got.Avatar.Filename != "a.png" {
		t.Fatalf("auth/avatar = %+v / %+v", got.EmbAuth, got.Avatar)
	}
}

func TestEmbeddedPointerLazyAlloc(t *testing.T) {
	type in struct {
		*EmbPage
		*EmbMid
		ID string `path:"id"`
	}

	t.Run("miss keeps embedded pointers nil", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/items/7", nil)
		req.SetPathValue("id", "7")
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.ID != "7" || got.EmbPage != nil || got.EmbMid != nil {
			t.Fatalf("got = %+v, want ID=7 and nil embedded pointers", got)
		}
	})

	t.Run("hit allocates multi-level embedded pointers and pointer leaf", func(t *testing.T) {
		req := newMultipartReq(t, "/items/8?page=2&count=5", nil, "file", "doc.txt")
		req.SetPathValue("id", "8")
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.EmbPage == nil || got.Page != 2 || got.EmbMid == nil || got.EmbLeaf == nil || got.Count == nil || *got.Count != 5 || got.File == nil || got.File.Filename != "doc.txt" {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("pre-allocated pointer preserved on miss and overridden on hit", func(t *testing.T) {
		got := in{EmbPage: &EmbPage{Page: 10, Size: 50}}
		req := httptest.NewRequest(http.MethodGet, "/items/9?page=20", nil)
		req.SetPathValue("id", "9")
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.EmbPage == nil || got.Page != 20 || got.Size != 50 {
			t.Fatalf("EmbPage = %+v, want Page=20 Size=50", got.EmbPage)
		}
	})

	t.Run("file-only hit allocates nil embedded pointers", func(t *testing.T) {
		req := newMultipartReq(t, "/items/10", nil, "file", "only.txt")
		req.SetPathValue("id", "10")
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.EmbPage != nil || got.EmbMid == nil || got.EmbLeaf == nil || got.File == nil || got.File.Filename != "only.txt" {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("file miss clears pre-populated file field on non-nil embedded pointer", func(t *testing.T) {
		got := in{EmbMid: &EmbMid{EmbLeaf: &EmbLeaf{File: &multipart.FileHeader{Filename: "spoofed.txt"}}}}
		req := httptest.NewRequest(http.MethodGet, "/items/11", nil)
		req.SetPathValue("id", "11")
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.EmbMid == nil || got.EmbLeaf == nil || got.File != nil {
			t.Fatalf("EmbMid/File = %+v, want non-nil container and nil File", got.EmbMid)
		}
	})
}

func TestEmbeddedShadowing(t *testing.T) {
	t.Run("outer tagged field shadows embedded", func(t *testing.T) {
		var got struct {
			EmbPage
			Page int `form:"p"`
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?page=1&p=9&size=30", nil), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Page != 9 || got.EmbPage.Page != 0 || got.Size != 30 {
			t.Fatalf("got = %+v, want outer Page=9 inner Page=0 Size=30", got)
		}
	})

	t.Run("outer untagged field shadows embedded tagged field", func(t *testing.T) {
		var got struct {
			EmbPage
			Page int
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?page=5&size=15", nil), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Page != 0 || got.EmbPage.Page != 0 || got.Size != 15 {
			t.Fatalf("got = %+v, want both Page=0 Size=15", got)
		}
	})

	t.Run("outer field before embedded shadows inner via seen backfill", func(t *testing.T) {
		var got struct {
			Page int `form:"p"` // 位于匿名嵌入之前（i > 0），触发末尾节点补录 [0:i)
			EmbPage
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?page=1&p=9&size=30", nil), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Page != 9 || got.EmbPage.Page != 0 || got.Size != 30 {
			t.Fatalf("got = %+v, want outer Page=9 inner Page=0 Size=30", got)
		}
	})

	t.Run("outer field shadows unexported pointer embedded field", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Outer-Secret", "ok")
		var got struct {
			*embUnexportedPtr
			Secret string `header:"X-Outer-Secret"`
		}
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Secret != "ok" || got.embUnexportedPtr != nil {
			t.Fatalf("got = %+v, want Secret=ok and nil embedded ptr", got)
		}
	})
}

func TestEmbeddedConflictsAndValidation(t *testing.T) {
	type aTag struct {
		ID string `form:"a_id"`
	}
	type bTag struct {
		ID string `form:"b_id"`
	}
	type common struct {
		Page int `form:"page"`
	}
	type left struct{ common }
	type right struct{ common }
	type d1a struct{ common }
	type d1b struct{ common }
	type aNote struct{ Note string }
	type bNote struct{ Note string }
	type deepSecret struct {
		Secret string `header:"X-Secret"`
	}
	type midSecret struct{ deepSecret }
	type innerEmbPage struct {
		EmbPage `form:"ep"`
	}

	for _, tc := range []struct {
		name    string
		typ     reflect.Type
		wantErr string
	}{
		{"same depth collision with tag", reflect.TypeFor[struct {
			aTag
			bTag
		}](), "ambiguous embedded field"},
		{"diamond embedding collision", reflect.TypeFor[struct {
			left
			right
		}](), "ambiguous embedded field"},
		{"multi-layer diamond collision", buildDiamond(15, reflect.TypeFor[d1a](), reflect.TypeFor[d1b]()), "ambiguous embedded field"},
		{"unexported pointer with positional tag", reflect.TypeFor[struct{ *embUnexportedPtr }](), "unexported embedded pointer struct cannot bind"},
		{"unexported pointer through value embed", reflect.TypeFor[struct{ *midSecret }](), "unexported embedded pointer struct cannot bind"},
		{"anonymous struct non-TextUnmarshaler", reflect.TypeFor[struct {
			EmbPage `form:"pq"`
		}](), "unsupported binding type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPlanErr(t, tc.typ, tc.wantErr)
		})
	}

	for _, tc := range []struct {
		name        string
		typ         reflect.Type
		wantSources bool
	}{
		{"same depth collision without positional tags allowed", reflect.TypeFor[struct {
			aNote
			bNote
			Page int `form:"page"`
		}](), true},
		{"unexported pointer without positional tag allowed", reflect.TypeFor[struct {
			*embUnexportedPtrBodyOnly
			Page int `form:"page"`
		}](), true},
		{"unexported anonymous struct with positional tag not expanded", reflect.TypeFor[struct {
			embUnexportedVal `form:"u"`
		}](), false},
		{"shadowed anonymous struct with positional tag not expanded", reflect.TypeFor[struct {
			EmbPage string
			innerEmbPage
		}](), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPlanHasSources(t, tc.typ, tc.wantSources)
		})
	}

	wantTime := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	t.Run("anonymous time.Time with positional tag binds as TextUnmarshaler", func(t *testing.T) {
		var got struct {
			time.Time `form:"at"`
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?at=2026-12-08T10:00:00Z", nil), &got, nil, nil); err != nil || !got.Time.Equal(wantTime) {
			t.Fatalf("Time = %v/%v, want %v/nil", got.Time, err, wantTime)
		}
	})

	t.Run("anonymous struct embedding TextUnmarshaler binds via UnmarshalText", func(t *testing.T) {
		var got struct {
			T struct{ time.Time } `form:"at"`
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?at=2026-12-08T10:00:00Z", nil), &got, nil, nil); err != nil || !got.T.Time.Equal(wantTime) {
			t.Fatalf("T.Time = %v/%v, want %v/nil", got.T.Time, err, wantTime)
		}
	})
}

type SelfCycleNode struct {
	*SelfCycleNode
	Name string `form:"name"`
}

type MutualCycleA struct {
	*MutualCycleB
	A string `form:"a"`
}

type MutualCycleB struct {
	*MutualCycleA
	B string `form:"b"`
}

func TestEmbeddedPointerCyclesDoNotLoop(t *testing.T) {
	t.Run("self cycle", func(t *testing.T) {
		var got SelfCycleNode
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?name=root", nil), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Name != "root" || got.SelfCycleNode != nil {
			t.Fatalf("got = %+v, want Name=root and nil SelfCycleNode", got)
		}
	})

	t.Run("mutual cycle", func(t *testing.T) {
		var got MutualCycleA
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?a=1&b=2", nil), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.A != "1" || got.MutualCycleB == nil || got.B != "2" || got.MutualCycleB.MutualCycleA != nil {
			t.Fatalf("got = %+v, want A=1 B=2 and nil back-edge", got)
		}
	})
}

type EmbNamedShadow struct {
	Size int `form:"size"`
}

func TestEmbeddedAnonymousFieldShadowingAndConflict(t *testing.T) {
	t.Run("untagged anonymous struct shadows deeper tagged field of same name", func(t *testing.T) {
		type inner struct {
			EmbNamedShadow int `form:"shadow"`
		}
		var got struct {
			EmbNamedShadow
			inner
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?size=12&shadow=99", nil), &got, nil, nil); err != nil {
			t.Fatal(err)
		}
		if got.Size != 12 || got.inner.EmbNamedShadow != 0 {
			t.Fatalf("got = %+v, want Size=12 and inner.EmbNamedShadow=0", got)
		}
	})

	type anonWrap struct{ EmbNamedShadow }
	type taggedWrap struct {
		EmbNamedShadow string `form:"x"`
	}
	t.Run("same depth anonymous struct conflicts with tagged field (anon first)", func(t *testing.T) {
		assertPlanErr(t, reflect.TypeFor[struct {
			anonWrap
			taggedWrap
		}](), "ambiguous embedded field")
	})
	t.Run("same depth anonymous struct conflicts with tagged field (tagged first)", func(t *testing.T) {
		assertPlanErr(t, reflect.TypeFor[struct {
			taggedWrap
			anonWrap
		}](), "ambiguous embedded field")
	})
}

func TestEmbeddedFieldParseError(t *testing.T) {
	var got struct {
		*EmbPage
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?page=abc", nil), &got, nil, nil); err == nil || !strings.Contains(err.Error(), "bind: form.page:") {
		t.Fatalf("err = %v, want bind: form.page:", err)
	}
}
