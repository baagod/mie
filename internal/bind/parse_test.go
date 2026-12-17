package bind

import (
	"encoding"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPlanForTypeValidation(t *testing.T) {
	t.Run("rejects unsupported field type", func(t *testing.T) {
		type in struct {
			M map[string]int `form:"m"`
		}

		var v in
		err := Decode[in](httptest.NewRequest(http.MethodGet, "/?m=1", nil), &v, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "unsupported binding type map[string]int") {
			t.Fatalf("err = %v, want unsupported binding type", err)
		}
	})

	// 剥一层后的元素是 []string 时不能按标量放行：[]string 走整片写入，不是叶子。
	t.Run("rejects nested string slice", func(t *testing.T) {
		for _, typ := range []reflect.Type{reflect.TypeFor[[][]string](), reflect.TypeFor[[2][]string]()} {
			withTag := reflect.StructOf([]reflect.StructField{{Name: "X", Type: typ, Tag: `form:"x"`}})
			if _, err := PlanFor(withTag); err == nil || !strings.Contains(err.Error(), "unsupported binding type") {
				t.Errorf("PlanFor(%v) = %v, want unsupported binding type", typ, err)
			}
		}
	})

	// 声明校验与解析器必须同口径：Parse 能写多级指针，Validate 就不能拒绝它。
	t.Run("accepts multi-level pointer", func(t *testing.T) {
		withFormTag := func(typ reflect.Type) reflect.Type {
			return reflect.StructOf([]reflect.StructField{{Name: "F", Type: typ, Tag: `form:"f"`}})
		}

		for _, typ := range []reflect.Type{reflect.TypeFor[*int](), reflect.TypeFor[**int]()} {
			if _, err := PlanFor(withFormTag(typ)); err != nil {
				t.Errorf("Validate(%v) = %v, want nil", typ, err)
			}
		}
	})

	t.Run("rejects double pointer IN", func(t *testing.T) {
		type in struct {
			Name string `form:"name"`
		}

		_, err := PlanFor(reflect.TypeFor[**in]())
		if err == nil {
			t.Fatal("Validate(**in) = nil, want error")
		}
		if !strings.Contains(err.Error(), "pointer to a pointer") {
			t.Errorf("Validate(**in) = %v, want error about pointer to a pointer", err)
		}

		var dst **in
		req := httptest.NewRequest(http.MethodPost, "/?name=x", nil)
		err = Decode(req, &dst, nil, nil)
		if err == nil {
			t.Fatal("Decode(**in) = nil, want error")
		}
		if !strings.Contains(err.Error(), "pointer to a pointer") {
			t.Errorf("Decode(**in) = %v, want error about pointer to a pointer", err)
		}
	})
}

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

// upperText 是测试用的 TextUnmarshaler 实现。
type upperText string

func (u *upperText) UnmarshalText(b []byte) error {
	*u = upperText(strings.ToUpper(string(b)))
	return nil
}

type EmbedsNilTextPtr struct {
	*upperText
}

type EmbedsNilTextPtrByValue struct {
	EmbedsNilTextPtr
}

type DirectNilTextPtr struct {
	*time.Time `form:"x"`
}

type TaggedNilTextPtr struct {
	EmbedsNilTextPtr `form:"x"`
}

type TaggedNilTextPtrNested struct {
	EmbedsNilTextPtrByValue `form:"x"`
}

type EmbedsTextInterface struct {
	encoding.TextUnmarshaler
}

type DirectNilTextInterface struct {
	encoding.TextUnmarshaler `form:"x"`
}

type TaggedNilTextInterface struct {
	EmbedsTextInterface `form:"x"`
}

type embedsSafeTextValue struct {
	upperText `form:"x"`
}

type holdsNilTextPtr struct {
	X EmbedsNilTextPtr `form:"x"`
}

type holdsNilTextPtrSlice struct {
	X []EmbedsNilTextPtr `form:"x"`
}

// overridesTextWithNilEmbed 自己实现 UnmarshalText，零值安全；用于锁定注册期的保守拒绝边界。
type overridesTextWithNilEmbed struct {
	*upperText
}

func (u *overridesTextWithNilEmbed) UnmarshalText(b []byte) error {
	if u.upperText == nil {
		u.upperText = new(upperText)
	}
	return u.upperText.UnmarshalText(b)
}

func TestPlanForRejectsTextUnmarshalerThroughNilableEmbedding(t *testing.T) {
	type holdsAnonNilTextPtr struct {
		X struct{ *time.Time } `form:"x"`
	}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[TaggedNilTextPtr](),
		reflect.TypeFor[TaggedNilTextPtrNested](),
		reflect.TypeFor[DirectNilTextInterface](),
		reflect.TypeFor[TaggedNilTextInterface](),
		reflect.TypeFor[holdsNilTextPtr](),
		reflect.TypeFor[holdsNilTextPtrSlice](),
		reflect.TypeFor[holdsAnonNilTextPtr](),
	} {
		if _, err := PlanFor(typ); err == nil || !strings.Contains(err.Error(), "unsupported binding type") {
			t.Errorf("PlanFor(%v) = %v, want unsupported binding type", typ, err)
		}
	}

	t.Run("own UnmarshalText still rejected", func(t *testing.T) {
		type in struct {
			X overridesTextWithNilEmbed `form:"x"`
		}
		if _, err := PlanFor(reflect.TypeFor[in]()); err == nil || !strings.Contains(err.Error(), "unsupported binding type") {
			t.Errorf("PlanFor(%v) = %v, want unsupported binding type", reflect.TypeFor[in](), err)
		}
	})
}

func TestBindTextUnmarshalerThroughValueEmbedding(t *testing.T) {
	t.Run("direct tagged pointer embedding", func(t *testing.T) {
		var v DirectNilTextPtr
		if err := Decode[DirectNilTextPtr](httptest.NewRequest(http.MethodGet, "/?x=2026-12-08T10:00:00Z", nil), &v, nil, nil); err != nil {
			t.Fatal(err)
		}
		if v.Time == nil || v.Time.Format(time.RFC3339) != "2026-12-08T10:00:00Z" {
			t.Fatalf("Time = %v, want 2026-12-08T10:00:00Z", v.Time)
		}
	})

	t.Run("named struct", func(t *testing.T) {
		type in struct {
			X embedsSafeTextValue `form:"x"`
		}
		var v in
		if err := Decode[in](httptest.NewRequest(http.MethodGet, "/?x=hello", nil), &v, nil, nil); err != nil {
			t.Fatal(err)
		}
		if v.X.upperText != "HELLO" {
			t.Fatalf("X = %q, want HELLO", v.X.upperText)
		}
	})

	t.Run("anonymous struct with unrelated pointer embedding", func(t *testing.T) {
		type Meta struct{ N int }
		type Safe struct {
			*Meta
			upperText
		}
		type in struct {
			Safe `form:"x"`
		}
		var v in
		if err := Decode[in](httptest.NewRequest(http.MethodGet, "/?x=hello", nil), &v, nil, nil); err != nil {
			t.Fatal(err)
		}
		if v.upperText != "HELLO" {
			t.Fatalf("upperText = %q, want HELLO", v.upperText)
		}
	})
}

func TestBindTextUnmarshaler(t *testing.T) {
	type in struct {
		At  time.Time  `form:"at"`
		IP  netip.Addr `form:"ip"`
		Tag upperText  `header:"X-Tag"`
	}

	r := httptest.NewRequest(http.MethodGet, "/?at=2026-11-18T03:00:00Z&ip=127.0.0.1", nil)
	r.Header.Set("X-Tag", "low")

	var v in
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if want := time.Date(2026, 11, 18, 3, 0, 0, 0, time.UTC); !v.At.Equal(want) {
		t.Fatalf("At = %v, want %v", v.At, want)
	}
	if v.IP != netip.MustParseAddr("127.0.0.1") {
		t.Fatalf("IP = %v, want 127.0.0.1", v.IP)
	}
	if v.Tag != "LOW" {
		t.Fatalf("Tag = %q, want LOW", v.Tag)
	}
}

func TestBindTextUnmarshalerError(t *testing.T) {
	type in struct {
		At time.Time `form:"at"`
	}

	var v in
	err := Decode[in](httptest.NewRequest(http.MethodGet, "/?at=nope", nil), &v, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "bind: form.at:") {
		t.Fatalf("err = %v, want wrapped as bind: form.at", err)
	}
}

func TestBindTextUnmarshalerSliceAndPointer(t *testing.T) {
	type in struct {
		Tags    []upperText `form:"tag"`
		First   *upperText  `form:"first"`
		Missing *upperText  `form:"none"`
	}

	r := httptest.NewRequest(http.MethodGet, "/?tag=a&tag=b&first=hi", nil)
	var v in
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if len(v.Tags) != 2 || v.Tags[0] != "A" || v.Tags[1] != "B" {
		t.Fatalf("Tags = %v, want [A B]", v.Tags)
	}
	if v.First == nil || *v.First != "HI" {
		t.Fatalf("First = %v, want HI", v.First)
	}
	if v.Missing != nil {
		t.Fatalf("Missing = %v, want nil", v.Missing)
	}
}

func TestBindTextUnmarshalerNamedSlice(t *testing.T) {
	type in struct {
		IP net.IP `form:"ip"`
	}

	var v in
	if err := Decode[in](httptest.NewRequest(http.MethodGet, "/?ip=::1", nil), &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if !v.IP.Equal(net.IPv6loopback) {
		t.Fatalf("IP = %v, want ::1", v.IP)
	}
}

// macAddr 是测试用的命名数组 TextUnmarshaler：走数组整值解析路径。
type macAddr [6]byte

func (m *macAddr) UnmarshalText(b []byte) error {
	hw, err := net.ParseMAC(string(b))
	if err != nil {
		return err
	}
	copy(m[:], hw)
	return nil
}

func TestBindTextUnmarshalerArray(t *testing.T) {
	type in struct {
		At  [2]time.Time `form:"at"`
		MAC macAddr      `form:"mac"`
	}

	r := httptest.NewRequest(http.MethodGet,
		"/?at=2026-11-18T03:00:00Z&at=2026-11-19T03:00:00Z&mac=00:11:22:33:44:55", nil)

	var v in
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if v.At[0].IsZero() || v.At[1].IsZero() {
		t.Fatalf("At = %v, want both elements parsed", v.At)
	}
	if v.MAC != (macAddr{0x00, 0x11, 0x22, 0x33, 0x44, 0x55}) {
		t.Fatalf("MAC = %v, want 00:11:22:33:44:55", v.MAC)
	}
}

// 空串没有特殊语法：能否绑定由目标类型自己的解析器决定。
func TestBindEmptyValueFollowsTypeParser(t *testing.T) {
	type in struct {
		Page int       `form:"page"`
		Ptr  *int      `form:"p"`
		Nums []int     `form:"n"`
		Tags []string  `form:"tags"`
		At   time.Time `form:"at"`
		IP   net.IP    `form:"ip"`
		MAC  macAddr   `form:"mac"`
	}

	decode := func(q string) (in, error) {
		var v in
		err := Decode[in](httptest.NewRequest(http.MethodGet, "/e"+q, nil), &v, nil, nil)
		return v, err
	}

	for _, q := range []string{"?page=", "?page=&page=7", "?p=", "?n=", "?at=", "?mac="} {
		if _, err := decode(q); err == nil {
			t.Fatalf("%s: want 400, got nil", q)
		}
	}

	// 解析失败不分配指针。
	if v, err := decode("?p="); err == nil || v.Ptr != nil {
		t.Fatalf("pointer empty = %v/%v, want error/nil", err, v.Ptr)
	}

	// 空串是合法 string，切片保留空元素。
	if v, err := decode("?tags="); err != nil || len(v.Tags) != 1 || v.Tags[0] != "" {
		t.Fatalf("string slice empty = %v/%q, want nil/[\"\"]", err, v.Tags)
	}

	// net.IP 的 UnmarshalText 把空串解析成零值，这是类型自己的决定。
	if v, err := decode("?ip=&ip=::1"); err != nil || v.IP != nil {
		t.Fatalf("net.IP empty = %v/%v, want nil/nil", err, v.IP)
	}
}

// 锁定：Parse 单值得长度 1 的切片、多值按序、缺失为零值、标量取第一个。
func TestParse(t *testing.T) {
	if got, err := parse[[]int]([]string{"1"}); err != nil || !slices.Equal(got, []int{1}) {
		t.Fatalf("单值 = %v/%v, want [1]/nil", got, err)
	}
	if got, err := parse[[]int]([]string{"1", "2"}); err != nil || !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("多值 = %v/%v, want [1 2]/nil", got, err)
	}
	if got, err := parse[int]([]string{"7", "8"}); err != nil || got != 7 {
		t.Fatalf("标量 = %d/%v, want 7/nil", got, err)
	}
	if got, err := parse[[]int](nil); err != nil || got != nil {
		t.Fatalf("缺失 = %v/%v, want nil/nil", got, err)
	}
	if got, err := parse[*string]([]string{""}); err != nil || got == nil || *got != "" {
		t.Fatalf("空串指针 = %v/%v, want 指向空串", got, err)
	}
	if got, err := parse[**int]([]string{"7"}); err != nil || got == nil || **got != 7 {
		t.Fatalf("多层指针 = %v/%v, want 7/nil", got, err)
	}
	// 数组是逐元素写入的，失败后不能把前几个元素交出去。
	if got, err := parse[[2]int]([]string{"1", "abc"}); err == nil || got != [2]int{} {
		t.Fatalf("数组半截 = %v/%v, want [0 0]/err", got, err)
	}
}

// checkScalar 锁定单值解析的边界：成功值写入目标，失败返回错误且不留下半截值。
func checkScalar[T comparable](t *testing.T, ok map[string]T, bad []string) {
	t.Helper()
	for s, want := range ok {
		got, err := parse[T]([]string{s})
		if err != nil || got != want {
			t.Fatalf("Parse[%T](%q) = %v/%v, want %v/nil", got, s, got, err, want)
		}
	}
	var zero T
	for _, s := range bad {
		got, err := parse[T]([]string{s})
		if err == nil {
			t.Errorf("Parse[%T](%q) = %v/nil, want error", got, s, got)
		}
		if got != zero {
			t.Errorf("Parse[%T](%q) = %v on error, want zero %v", got, s, got, zero)
		}
	}
}

// 锁定：窄整型、无符号数与浮点在各自位宽边界上的取舍，失败不留下半截值。
func TestParseScalarBounds(t *testing.T) {
	checkScalar[int8](t, map[string]int8{"127": 127, "-128": -128}, []string{"128", "-129", "x"})
	checkScalar[uint8](t, map[string]uint8{"255": 255}, []string{"256", "-1"})
	checkScalar[int16](t, map[string]int16{"32767": 32767, "-32768": -32768}, []string{"32768", "-32769"})
	checkScalar[uint16](t, map[string]uint16{"65535": 65535}, []string{"65536", "-1"})
	checkScalar[int32](t, map[string]int32{"2147483647": 2147483647}, []string{"2147483648"})
	checkScalar[uint32](t, map[string]uint32{"4294967295": 4294967295}, []string{"4294967296", "-1"})
	checkScalar[int](t, map[string]int{"42": 42}, []string{"9223372036854775808"})
	checkScalar[uint](t, map[string]uint{"42": 42}, []string{"-1"})
	checkScalar[float32](t, map[string]float32{"3.5": 3.5}, []string{"3.5e38", "x"})
	checkScalar[float64](t, map[string]float64{"1.5": 1.5}, []string{"1e400"})
	checkScalar[bool](t, map[string]bool{"true": true, "false": false, "1": true, "0": false}, []string{"yes", "2"})
	checkScalar[string](t, map[string]string{"abc": "abc"}, nil)

	if got, err := parse[struct{}]([]string{"x"}); err == nil {
		t.Fatalf("Parse[struct{}] = %v/nil, want unsupported scalar error", got)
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

func TestBindNamedTypesWithoutTextUnmarshaler(t *testing.T) {
	type UserID int64
	type Tags []string
	type in struct {
		ID   UserID `path:"id"`
		Tags Tags   `form:"tag"`
	}

	req := httptest.NewRequest(http.MethodGet, "/?tag=go&tag=http", nil)
	req.SetPathValue("id", "99")

	var got in
	if err := Decode(req, &got, nil, nil); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.ID != 99 {
		t.Fatalf("ID = %d, want 99", got.ID)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "go" || got.Tags[1] != "http" {
		t.Fatalf("Tags = %v, want [go http]", got.Tags)
	}
}

func TestDecodeFieldKindFastPaths(t *testing.T) {
	type in struct {
		Flag bool     `form:"flag"`
		I8   int8     `form:"i8"`
		U8   uint8    `form:"u8"`
		F32  float32  `form:"f32"`
		F64  float64  `form:"f64"`
		Name string   `form:"name"`
		Tags []string `form:"tag"`
	}

	t.Run("valid values", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?flag=true&i8=-128&u8=255&f32=3.5&f64=1.25&name=mie&tag=a&tag=b", nil)
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if !got.Flag || got.I8 != -128 || got.U8 != 255 || got.F32 != 3.5 || got.F64 != 1.25 || got.Name != "mie" {
			t.Fatalf("got = %+v", got)
		}
		if len(got.Tags) != 2 || got.Tags[0] != "a" || got.Tags[1] != "b" {
			t.Fatalf("Tags = %v, want [a b]", got.Tags)
		}
	})

	for _, tc := range []struct {
		name  string
		query string
		field string
	}{
		{"invalid bool", "flag=yes", "flag"},
		{"int8 overflow", "i8=128", "i8"},
		{"uint8 negative", "u8=-1", "u8"},
		{"uint8 overflow", "u8=256", "u8"},
		{"float32 overflow", "f32=3.5e38", "f32"},
		{"float64 overflow", "f64=1e400", "f64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/?"+tc.query, nil)
			var got in
			err := Decode(req, &got, nil, nil)
			if err == nil {
				t.Fatalf("Decode(%q) = nil, want error", tc.query)
			}
			if !strings.Contains(err.Error(), "bind: form."+tc.field+":") {
				t.Fatalf("err = %v, want field %s", err, tc.field)
			}
		})
	}
}

type namedTextPtrHolder struct {
	Inner *upperText
}

func (h *namedTextPtrHolder) UnmarshalText(b []byte) error {
	var u upperText
	if err := u.UnmarshalText(b); err != nil {
		return err
	}
	h.Inner = &u
	return nil
}

func TestBindTextUnmarshalerWithNamedPointerField(t *testing.T) {
	type in struct {
		Val namedTextPtrHolder `form:"v"`
	}
	var v in
	if err := Decode[in](httptest.NewRequest(http.MethodGet, "/?v=hello", nil), &v, nil, nil); err != nil {
		t.Fatalf("Decode = %v", err)
	}
	if v.Val.Inner == nil || *v.Val.Inner != "HELLO" {
		t.Fatalf("Val.Inner = %v, want HELLO", v.Val.Inner)
	}
}

func TestBindDuration(t *testing.T) {
	if k, bits := classifyField(reflect.TypeFor[time.Duration]()); k != kindDuration || bits != 0 {
		t.Fatalf("classifyField(time.Duration) = (%v, %d), want (kindDuration, 0)", k, bits)
	}
	if k, _ := classifyField(reflect.TypeFor[[]*time.Duration]()); k != kindInvalid {
		t.Fatalf("classifyField([]*time.Duration) = %v, want kindInvalid", k)
	}

	type in struct {
		Timeout time.Duration    `form:"timeout"`
		Header  time.Duration    `header:"x-timeout"`
		Opt     *time.Duration   `form:"opt"`
		Missing *time.Duration   `form:"missing"`
		List    []time.Duration  `form:"d"`
		Pair    [2]time.Duration `form:"p"`
	}

	t.Run("valid fast and general paths", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/?timeout=1h30m&opt=500ms&d=5s&d=0&d=-2s&p=10ms&p=20ms&p=30ms", nil)
		req.Header.Set("X-Timeout", "250ms")
		var got in
		if err := Decode(req, &got, nil, nil); err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if got.Timeout != 90*time.Minute {
			t.Fatalf("Timeout = %v, want 1h30m", got.Timeout)
		}
		if got.Header != 250*time.Millisecond {
			t.Fatalf("Header = %v, want 250ms", got.Header)
		}
		if got.Opt == nil || *got.Opt != 500*time.Millisecond {
			t.Fatalf("Opt = %v, want 500ms", got.Opt)
		}
		if got.Missing != nil {
			t.Fatalf("Missing = %v, want nil", got.Missing)
		}
		wantList := []time.Duration{5 * time.Second, 0, -2 * time.Second}
		if !slices.Equal(got.List, wantList) {
			t.Fatalf("List = %v, want %v", got.List, wantList)
		}
		wantPair := [2]time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
		if got.Pair != wantPair {
			t.Fatalf("Pair = %v, want %v", got.Pair, wantPair)
		}
	})

	t.Run("invalid values preserve field and report key", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			url     string
			header  string
			wantErr string
		}{
			{"bare number rejected", "/?timeout=5000", "", "bind: form.timeout:"},
			{"invalid syntax", "/?timeout=nope", "", "bind: form.timeout:"},
			{"header canonical key", "/", "bad", "bind: header.X-Timeout:"},
			{"pointer invalid", "/?opt=bad", "", "bind: form.opt:"},
			{"slice element invalid", "/?d=1s&d=5000", "", "bind: form.d:"},
			{"array element invalid", "/?p=1s&p=5000", "", "bind: form.p:"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, tc.url, nil)
				if tc.header != "" {
					req.Header.Set("X-Timeout", tc.header)
				}
				got := in{Timeout: time.Second, Header: time.Second, Pair: [2]time.Duration{time.Minute, time.Minute}}
				err := Decode(req, &got, nil, nil)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				wantPair := [2]time.Duration{time.Minute, time.Minute}
				if got.Timeout != time.Second || got.Header != time.Second || got.Opt != nil || got.Pair != wantPair {
					t.Fatalf("invalid input mutated fields: %+v", got)
				}
			})
		}
	})

	t.Run("parse helper and named duration types", func(t *testing.T) {
		d, err := parse[time.Duration]([]string{"2m30s"})
		if err != nil || d != 150*time.Second {
			t.Fatalf("parse[time.Duration] = (%v, %v), want (2m30s, nil)", d, err)
		}
		if _, err := parse[time.Duration]([]string{"100"}); err == nil {
			t.Fatal("parse[time.Duration](100) = nil, want error")
		}

		type rawDur time.Duration
		type rawIn struct {
			D rawDur `form:"d"`
		}
		var raw rawIn
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?d=42", nil), &raw, nil, nil); err != nil || raw.D != 42 {
			t.Fatalf("named duration without TextUnmarshaler = (%v, %v), want (42, nil)", raw.D, err)
		}
	})
}

// 锁定：parse 拒绝含 nil 匿名指针/接口 TextUnmarshaler 嵌入的结构体，不触发零值空指针解引用 panic。
func TestParseRejectsNilableTextEmbedding(t *testing.T) {
	type ptrEmbed struct {
		*time.Time
	}
	type ifaceEmbed struct {
		encoding.TextUnmarshaler
	}
	type nestedPtrEmbed struct {
		ptrEmbed
	}
	type valEmbed struct {
		time.Time
	}

	const ts = "2026-12-17T10:00:00Z"

	if got, err := parse[ptrEmbed]([]string{ts}); err == nil || got != (ptrEmbed{}) {
		t.Fatalf("parse[ptrEmbed] = (%v, %v), want zero + error", got, err)
	}
	if got, err := parse[struct{ *time.Time }]([]string{ts}); err == nil || got != (struct{ *time.Time }{}) {
		t.Fatalf("parse[anon ptrEmbed] = (%v, %v), want zero + error", got, err)
	}
	if got, err := parse[ifaceEmbed]([]string{ts}); err == nil || got != (ifaceEmbed{}) {
		t.Fatalf("parse[ifaceEmbed] = (%v, %v), want zero + error", got, err)
	}
	if got, err := parse[nestedPtrEmbed]([]string{ts}); err == nil || got != (nestedPtrEmbed{}) {
		t.Fatalf("parse[nestedPtrEmbed] = (%v, %v), want zero + error", got, err)
	}
	if got, err := parse[*ptrEmbed]([]string{ts}); err == nil || got != nil {
		t.Fatalf("parse[*ptrEmbed] = (%v, %v), want nil + error", got, err)
	}
	if got, err := parse[[]ptrEmbed]([]string{ts}); err == nil || got != nil {
		t.Fatalf("parse[[]ptrEmbed] = (%v, %v), want nil + error", got, err)
	}
	if got, err := parse[[2]ptrEmbed]([]string{ts}); err == nil || got != ([2]ptrEmbed{}) {
		t.Fatalf("parse[[2]ptrEmbed] = (%v, %v), want zero + error", got, err)
	}

	// 对照：值嵌入无 nil 入口，正常解析。
	got, err := parse[valEmbed]([]string{ts})
	if err != nil || got.Year() != 2026 {
		t.Fatalf("parse[valEmbed] = (%v, %v), want year 2026 + nil", got, err)
	}
}
