package bind

import (
	"encoding"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPlanForTypeValidation(t *testing.T) {
	t.Run("rejects unsupported field type", func(t *testing.T) {
		var v struct {
			M map[string]int `form:"m"`
		}
		err := Decode(httptest.NewRequest(http.MethodGet, "/?m=1", nil), &v, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "unsupported binding type map[string]int") {
			t.Fatalf("err = %v, want unsupported binding type", err)
		}
	})

	// 剥一层后的元素是 []string 时不能按标量放行：[]string 走整片写入，不是叶子。
	t.Run("rejects nested string slice", func(t *testing.T) {
		for _, typ := range []reflect.Type{reflect.TypeFor[[][]string](), reflect.TypeFor[[2][]string]()} {
			assertPlanErr(t, reflect.StructOf([]reflect.StructField{{Name: "X", Type: typ, Tag: `form:"x"`}}), "unsupported binding type")
		}
	})

	// 声明校验与解析器必须同口径：Parse 能写多级指针，Validate 就不能拒绝它。
	t.Run("accepts multi-level pointer", func(t *testing.T) {
		for _, typ := range []reflect.Type{reflect.TypeFor[*int](), reflect.TypeFor[**int]()} {
			st := reflect.StructOf([]reflect.StructField{{Name: "F", Type: typ, Tag: `form:"f"`}})
			if _, err := PlanFor(st); err != nil {
				t.Errorf("Validate(%v) = %v, want nil", typ, err)
			}
		}
	})

	t.Run("rejects double pointer IN", func(t *testing.T) {
		type in struct {
			Name string `form:"name"`
		}
		assertPlanErr(t, reflect.TypeFor[**in](), "pointer to a pointer")

		var dst **in
		if err := Decode(httptest.NewRequest(http.MethodPost, "/?name=x", nil), &dst, nil, nil); err == nil || !strings.Contains(err.Error(), "pointer to a pointer") {
			t.Errorf("Decode(**in) = %v, want error about pointer to a pointer", err)
		}
	})
}

// upperText 是测试用的 TextUnmarshaler 实现。
type upperText string

func (u *upperText) UnmarshalText(b []byte) error {
	*u = upperText(strings.ToUpper(string(b)))
	return nil
}

type EmbedsNilTextPtr struct{ *upperText }
type EmbedsNilTextPtrByValue struct{ EmbedsNilTextPtr }
type DirectNilTextPtr struct {
	*time.Time `form:"x"`
}
type TaggedNilTextPtr struct {
	EmbedsNilTextPtr `form:"x"`
}
type TaggedNilTextPtrNested struct {
	EmbedsNilTextPtrByValue `form:"x"`
}
type EmbedsTextInterface struct{ encoding.TextUnmarshaler }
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
type overridesTextWithNilEmbed struct{ *upperText }

func (u *overridesTextWithNilEmbed) UnmarshalText(b []byte) error {
	if u.upperText == nil {
		u.upperText = new(upperText)
	}
	return u.upperText.UnmarshalText(b)
}

func TestPlanForRejectsTextUnmarshalerThroughNilableEmbedding(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[TaggedNilTextPtr](),
		reflect.TypeFor[TaggedNilTextPtrNested](),
		reflect.TypeFor[DirectNilTextInterface](),
		reflect.TypeFor[TaggedNilTextInterface](),
		reflect.TypeFor[holdsNilTextPtr](),
		reflect.TypeFor[holdsNilTextPtrSlice](),
		reflect.TypeFor[struct {
			X struct{ *time.Time } `form:"x"`
		}](),
		reflect.TypeFor[struct {
			X overridesTextWithNilEmbed `form:"x"`
		}](),
	} {
		assertPlanErr(t, typ, "unsupported binding type")
	}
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
		var v struct {
			X embedsSafeTextValue `form:"x"`
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?x=hello", nil), &v, nil, nil); err != nil || v.X.upperText != "HELLO" {
			t.Fatalf("X = %q/%v, want HELLO/nil", v.X.upperText, err)
		}
	})

	t.Run("anonymous struct with unrelated pointer embedding", func(t *testing.T) {
		type Meta struct{ N int }
		type Safe struct {
			*Meta
			upperText
		}
		var v struct {
			Safe `form:"x"`
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?x=hello", nil), &v, nil, nil); err != nil || v.upperText != "HELLO" {
			t.Fatalf("upperText = %q/%v, want HELLO/nil", v.upperText, err)
		}
	})
}

func TestBindTextUnmarshaler(t *testing.T) {
	var v struct {
		At    time.Time  `form:"at"`
		IP    netip.Addr `form:"ip"`
		NetIP net.IP     `form:"netip"` // 命名切片实现 TextUnmarshaler
		Tag   upperText  `header:"X-Tag"`
	}

	r := httptest.NewRequest(http.MethodGet, "/?at=2026-11-18T03:00:00Z&ip=127.0.0.1&netip=::1", nil)
	r.Header.Set("X-Tag", "low")

	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if want := time.Date(2026, 11, 18, 3, 0, 0, 0, time.UTC); !v.At.Equal(want) {
		t.Fatalf("At = %v, want %v", v.At, want)
	}
	if v.IP != netip.MustParseAddr("127.0.0.1") || !v.NetIP.Equal(net.IPv6loopback) || v.Tag != "LOW" {
		t.Fatalf("v = %+v", v)
	}
}

func TestBindTextUnmarshalerError(t *testing.T) {
	var v struct {
		At time.Time `form:"at"`
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?at=nope", nil), &v, nil, nil); err == nil || !strings.Contains(err.Error(), "bind: form.at:") {
		t.Fatalf("err = %v, want wrapped as bind: form.at", err)
	}
}

func TestBindTextUnmarshalerSliceAndPointer(t *testing.T) {
	var v struct {
		Tags    []upperText `form:"tag"`
		First   *upperText  `form:"first"`
		Missing *upperText  `form:"none"`
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?tag=a&tag=b&first=hi", nil), &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if !slices.Equal(v.Tags, []upperText{"A", "B"}) || v.First == nil || *v.First != "HI" || v.Missing != nil {
		t.Fatalf("v = %+v", v)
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
	var v struct {
		At  [2]time.Time `form:"at"`
		MAC macAddr      `form:"mac"`
	}
	r := httptest.NewRequest(http.MethodGet,
		"/?at=2026-11-18T03:00:00Z&at=2026-11-19T03:00:00Z&mac=00:11:22:33:44:55", nil)
	if err := Decode(r, &v, nil, nil); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	if v.At[0].IsZero() || v.At[1].IsZero() || v.MAC != (macAddr{0x00, 0x11, 0x22, 0x33, 0x44, 0x55}) {
		t.Fatalf("v = %+v", v)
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

	for _, q := range []string{"?page=", "?page=&page=7", "?n=", "?at=", "?mac="} {
		if _, err := decode(q); err == nil {
			t.Fatalf("%s: want 400, got nil", q)
		}
	}
	if v, err := decode("?p="); err == nil || v.Ptr != nil {
		t.Fatalf("pointer empty = %v/%v, want error/nil", err, v.Ptr)
	}
	if v, err := decode("?tags="); err != nil || !slices.Equal(v.Tags, []string{""}) {
		t.Fatalf("string slice empty = %v/%q, want nil/[\"\"]", err, v.Tags)
	}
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
		if got, err := parse[T]([]string{s}); err != nil || got != want {
			t.Fatalf("Parse[%T](%q) = %v/%v, want %v/nil", got, s, got, err, want)
		}
	}
	var zero T
	for _, s := range bad {
		if got, err := parse[T]([]string{s}); err == nil || got != zero {
			t.Errorf("Parse[%T](%q) = %v/%v, want zero/error", got, s, got, err)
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

func TestBindNamedTypesWithoutTextUnmarshaler(t *testing.T) {
	type UserID int64
	type Tags []string
	var got struct {
		ID   UserID `path:"id"`
		Tags Tags   `form:"tag"`
	}
	req := httptest.NewRequest(http.MethodGet, "/?tag=go&tag=http", nil)
	req.SetPathValue("id", "99")
	if err := Decode(req, &got, nil, nil); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.ID != 99 || !slices.Equal(got.Tags, Tags{"go", "http"}) {
		t.Fatalf("got = %+v", got)
	}
}

func TestDecodeFieldKindFastPaths(t *testing.T) {
	type in struct {
		Flag bool     `form:"flag"`
		I8   int8     `form:"i8"`
		I16  int16    `form:"i16"`
		I32  int32    `form:"i32"`
		I64  int64    `form:"i64"`
		U    uint     `form:"u"`
		U8   uint8    `form:"u8"`
		U16  uint16   `form:"u16"`
		U32  uint32   `form:"u32"`
		U64  uint64   `form:"u64"`
		F32  float32  `form:"f32"`
		F64  float64  `form:"f64"`
		Name string   `form:"name"`
		Tags []string `form:"tag"`
	}

	t.Run("valid values", func(t *testing.T) {
		var got in
		const raw = "/?flag=true&i8=-128&i16=-32768&i32=-2147483648&i64=-9223372036854775808" +
			"&u=65536&u8=255&u16=65535&u32=4294967295&u64=18446744073709551615" +
			"&f32=3.5&f64=1.25&name=mie&tag=a&tag=b"
		if err := Decode(httptest.NewRequest(http.MethodGet, raw, nil), &got, nil, nil); err != nil {
			t.Fatalf("Decode: %v", err)
		}
		if !got.Flag || got.I8 != -128 || got.I16 != -32768 || got.I32 != -2147483648 || got.I64 != -9223372036854775808 ||
			got.U != 65536 || got.U8 != 255 || got.U16 != 65535 || got.U32 != 4294967295 || got.U64 != 18446744073709551615 ||
			got.F32 != 3.5 || got.F64 != 1.25 || got.Name != "mie" || !slices.Equal(got.Tags, []string{"a", "b"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	for _, tc := range []struct {
		name  string
		query string
		field string
	}{
		{"invalid bool", "flag=yes", "flag"},
		{"int8 overflow", "i8=128", "i8"},
		{"int16 overflow", "i16=32768", "i16"},
		{"int32 overflow", "i32=2147483648", "i32"},
		{"int64 overflow", "i64=9223372036854775808", "i64"},
		{"uint negative", "u=-1", "u"},
		{"uint overflow", "u=18446744073709551616", "u"},
		{"uint8 negative", "u8=-1", "u8"},
		{"uint8 overflow", "u8=256", "u8"},
		{"uint16 negative", "u16=-1", "u16"},
		{"uint16 overflow", "u16=65536", "u16"},
		{"uint32 negative", "u32=-1", "u32"},
		{"uint32 overflow", "u32=4294967296", "u32"},
		{"uint64 negative", "u64=-1", "u64"},
		{"uint64 overflow", "u64=18446744073709551616", "u64"},
		{"float32 overflow", "f32=3.5e38", "f32"},
		{"float64 overflow", "f64=1e400", "f64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got in
			if err := Decode(httptest.NewRequest(http.MethodGet, "/?"+tc.query, nil), &got, nil, nil); err == nil || !strings.Contains(err.Error(), "bind: form."+tc.field+":") {
				t.Fatalf("Decode(%q) err = %v, want field %s", tc.query, err, tc.field)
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
	var v struct {
		Val namedTextPtrHolder `form:"v"`
	}
	if err := Decode(httptest.NewRequest(http.MethodGet, "/?v=hello", nil), &v, nil, nil); err != nil || v.Val.Inner == nil || *v.Val.Inner != "HELLO" {
		t.Fatalf("Val.Inner = %v/%v, want HELLO/nil", v.Val.Inner, err)
	}
}

func TestBindDuration(t *testing.T) {
	if k, _ := classifyType(reflect.TypeFor[time.Duration]()); k != kDuration {
		t.Fatalf("classifyType(time.Duration) = %v, want kDuration", k)
	}
	if k, _ := classifyType(reflect.TypeFor[[]*time.Duration]()); k != kInvalid {
		t.Fatalf("classifyType([]*time.Duration) = %v, want kInvalid", k)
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
		if got.Timeout != 90*time.Minute || got.Header != 250*time.Millisecond || got.Opt == nil || *got.Opt != 500*time.Millisecond || got.Missing != nil {
			t.Fatalf("got = %+v", got)
		}
		if !slices.Equal(got.List, []time.Duration{5 * time.Second, 0, -2 * time.Second}) || got.Pair != [2]time.Duration{10 * time.Millisecond, 20 * time.Millisecond} {
			t.Fatalf("List=%v Pair=%v", got.List, got.Pair)
		}
	})

	t.Run("invalid values preserve field and report key", func(t *testing.T) {
		for _, tc := range []struct {
			name, url, header, wantErr string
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
				wantPair := [2]time.Duration{time.Minute, time.Minute}
				got := in{Timeout: time.Second, Header: time.Second, Pair: wantPair}
				if err := Decode(req, &got, nil, nil); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if got.Timeout != time.Second || got.Header != time.Second || got.Opt != nil || got.Pair != wantPair {
					t.Fatalf("invalid input mutated fields: %+v", got)
				}
			})
		}
	})

	t.Run("parse helper and named duration types", func(t *testing.T) {
		if d, err := parse[time.Duration]([]string{"2m30s"}); err != nil || d != 150*time.Second {
			t.Fatalf("parse[time.Duration] = (%v, %v), want (2m30s, nil)", d, err)
		}
		if _, err := parse[time.Duration]([]string{"100"}); err == nil {
			t.Fatal("parse[time.Duration](100) = nil, want error")
		}

		type rawDur time.Duration
		var raw struct {
			D rawDur `form:"d"`
		}
		if err := Decode(httptest.NewRequest(http.MethodGet, "/?d=42", nil), &raw, nil, nil); err != nil || raw.D != 42 {
			t.Fatalf("named duration = (%v, %v), want (42, nil)", raw.D, err)
		}
	})
}

func assertParseZeroErr[T comparable](t *testing.T, label, val string) {
	t.Helper()
	var zero T
	if got, err := parse[T]([]string{val}); err == nil || got != zero {
		t.Fatalf("parse[%s] = (%v, %v), want zero + error", label, got, err)
	}
}

// 锁定：parse 拒绝含 nil 匿名指针/接口 TextUnmarshaler 嵌入的结构体，不触发零值空指针解引用 panic。
func TestParseRejectsNilableTextEmbedding(t *testing.T) {
	type ptrEmbed struct{ *time.Time }
	type ifaceEmbed struct{ encoding.TextUnmarshaler }
	type nestedPtrEmbed struct{ ptrEmbed }
	type valEmbed struct{ time.Time }

	const ts = "2026-12-17T10:00:00Z"
	assertParseZeroErr[ptrEmbed](t, "ptrEmbed", ts)
	assertParseZeroErr[struct{ *time.Time }](t, "anon ptrEmbed", ts)
	assertParseZeroErr[ifaceEmbed](t, "ifaceEmbed", ts)
	assertParseZeroErr[nestedPtrEmbed](t, "nestedPtrEmbed", ts)
	assertParseZeroErr[*ptrEmbed](t, "*ptrEmbed", ts)
	assertParseZeroErr[[2]ptrEmbed](t, "[2]ptrEmbed", ts)
	if got, err := parse[[]ptrEmbed]([]string{ts}); err == nil || got != nil {
		t.Fatalf("parse[[]ptrEmbed] = (%v, %v), want nil + error", got, err)
	}

	// 对照：值嵌入无 nil 入口，正常解析。
	if got, err := parse[valEmbed]([]string{ts}); err != nil || got.Year() != 2026 {
		t.Fatalf("parse[valEmbed] = (%v, %v), want year 2026 + nil", got, err)
	}
}

func TestClassifyType(t *testing.T) {
	for _, tc := range []struct {
		typ      reflect.Type
		wantKind fieldKind
		wantBits uint8
	}{
		{reflect.TypeFor[int](), kInt, strconv.IntSize},
		{reflect.TypeFor[int8](), kInt, 8},
		{reflect.TypeFor[int16](), kInt, 16},
		{reflect.TypeFor[int32](), kInt, 32},
		{reflect.TypeFor[int64](), kInt, 64},
		{reflect.TypeFor[uint](), kUint, strconv.IntSize},
		{reflect.TypeFor[uint8](), kUint, 8},
		{reflect.TypeFor[uint16](), kUint, 16},
		{reflect.TypeFor[uint32](), kUint, 32},
		{reflect.TypeFor[uint64](), kUint, 64},
		{reflect.TypeFor[float32](), kFloat, 32},
		{reflect.TypeFor[float64](), kFloat, 64},
		{reflect.TypeFor[string](), kString, 0},
		{reflect.TypeFor[bool](), kBool, 0},
		{reflect.TypeFor[[]string](), kStringSlice, 0},
		{reflect.TypeFor[*int64](), kGeneral, 0},
		{reflect.TypeFor[[]int32](), kGeneral, 0},
		{reflect.TypeFor[map[string]int](), kInvalid, 0},
	} {
		gotKind, gotBits := classifyType(tc.typ)
		if gotKind != tc.wantKind || gotBits != tc.wantBits {
			t.Errorf("classifyType(%v) = (%d, %d), want (%d, %d)", tc.typ, gotKind, gotBits, tc.wantKind, tc.wantBits)
		}
	}
}
