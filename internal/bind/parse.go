package bind

import (
	"encoding"
	"errors"
	"mime/multipart"
	"reflect"
	"slices"
	"strconv"
	"time"
)

// fieldKind 标记 scan 期预判的具体字段形态，用于 (*field).set 热路径直达写入，绕开通用反射分发。
type fieldKind uint8

const (
	kindInvalid fieldKind = iota // 不支持的绑定类型（map、普通 struct 等）
	kindGeneral                  // TextUnmarshaler、指针、数组、非 []string 切片等回落 setValues
	kindString
	kindBool
	kindInt
	kindUint
	kindFloat
	kindDuration
	kindStringSlice
)

var (
	durationType    = reflect.TypeFor[time.Duration]()
	fileHeaderType  = reflect.TypeFor[*multipart.FileHeader]()
	fileHeadersType = reflect.TypeFor[[]*multipart.FileHeader]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// Deref 解引用非 nil 的 *IN 返回可寻址的 T；若 IN 是 *T 且为 nil，先分配内层对象再解引用。
func Deref[IN any](in *IN) reflect.Value {
	return deref(reflect.ValueOf(in).Elem())
}

// deref 若 v 是指针则按需分配并解引用，否则原样返回。
func deref(v reflect.Value) reflect.Value {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	return v
}

// parse 把一组参数值解析成 T：标量取第一个，切片/数组写入全部，指针按需分配。
// 失败返回零值：自定义解析器可能已半写，不能把半截结果交给丢弃 err 的调用方。
func parse[T any](s []string) (v T, err error) {
	if err = setValues(reflect.ValueOf(&v).Elem(), s); err != nil {
		var zero T
		return zero, err
	}
	return
}

// parseText 尝试把 s 交给 v 实现的 encoding.TextUnmarshaler 解析；ok 报告是否已接管。
func parseText(v reflect.Value, s string) (ok bool, err error) {
	// 仅命名类型或匿名结构体（可经嵌入提升方法）可能实现 TextUnmarshaler；需写回原值，必须可寻址。
	if (v.Type().PkgPath() != "" || v.Kind() == reflect.Struct) && v.CanAddr() {
		// 按 *T 断言对齐标准库，避免中间装箱；需写回原值的类型应使用指针接收者。
		if u, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr()); ok {
			// 拒绝含 nil 匿名指针/接口 TextUnmarshaler 嵌入的结构体，防零值调用提升方法时解引用空指针。
			if !hasNilTextEmbed(v.Type()) {
				return true, u.UnmarshalText([]byte(s))
			}
		}
	}
	return
}

// setFiles 把文件列表写入 v：文件切片整体替换并复制 slice，
// 避免 handler 替换元素时反向改到 MultipartForm 里用于清理的列表；*FileHeader 本身仍共享。
// 单文件要求至多一个。
func setFiles(v reflect.Value, files []*multipart.FileHeader) (err error) {
	if len(files) == 0 {
		v.SetZero()
		return
	}

	if v.Type() == fileHeadersType {
		p, _ := reflect.TypeAssert[*[]*multipart.FileHeader](v.Addr())
		*p = slices.Clone(files)
		return
	}

	if len(files) > 1 {
		return errors.New("multiple files for single field")
	}

	v.Set(reflect.ValueOf(files[0]))
	return
}

// setValues 把一组字符串写入 v：命名类型交给 TextUnmarshaler 整体解析、指针按需分配，
// 其余按形状分发——标量取第一个，切片整体替换，数组按序覆盖（多余丢弃、不足补零）。
func setValues(v reflect.Value, s []string) (err error) {
	if len(s) == 0 {
		return
	}

	// 命名切片/数组（如 net.IP）必须整体解析，不能进 Slice 分支被拆成元素；
	// 其它形状由 setScalar 自己判定，这里跳过，免得每个标量多付一次 Implements。
	if v.Kind() == reflect.Slice || v.Kind() == reflect.Array {
		if ok, e := parseText(v, s[0]); ok {
			return e
		}
	}

	switch v.Kind() {
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		if err = setValues(p.Elem(), s); err == nil {
			v.Set(p) // 解析成功后再写回
		}
	case reflect.Slice:
		if v.CanAddr() {
			if p, ok := reflect.TypeAssert[*[]string](v.Addr()); ok {
				*p = slices.Clone(s)
				return
			}
		}
		ss := reflect.MakeSlice(v.Type(), len(s), len(s))
		for i := range s {
			if err = setScalar(ss.Index(i), s[i]); err != nil {
				return
			}
		}
		v.Set(ss)
	case reflect.Array:
		// 先解析到临时数组，全部成功后再整体写回：失败时原字段保持不变。
		tmp := reflect.New(v.Type()).Elem()
		for i := range min(len(s), v.Len()) {
			if err = setScalar(tmp.Index(i), s[i]); err != nil {
				return
			}
		}
		v.Set(tmp)
	default:
		return setScalar(v, s[0])
	}

	return
}

// setScalar 把字符串解析成标量写入；内置类型解析失败不写，TextUnmarshaler 是否已写由实现决定。
// 仅服务于指针、数组、切片元素与 TextUnmarshaler 等冷路径；常见顶层标量已由 (*field).set 直达写入。
func setScalar(v reflect.Value, s string) (err error) {
	// 逐元素路径（[]time.Time 等）与标量路径共用同一判定。
	if ok, e := parseText(v, s); ok {
		return e
	}

	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Bool:
		var b bool
		if b, err = strconv.ParseBool(s); err == nil {
			v.SetBool(b)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v.Type() == durationType {
			return setDuration(v, s)
		}
		var n int64
		if n, err = strconv.ParseInt(s, 10, v.Type().Bits()); err == nil {
			v.SetInt(n)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var n uint64
		if n, err = strconv.ParseUint(s, 10, v.Type().Bits()); err == nil {
			v.SetUint(n)
		}
	case reflect.Float32, reflect.Float64:
		var f float64
		if f, err = strconv.ParseFloat(s, v.Type().Bits()); err == nil {
			v.SetFloat(f)
		}
	default:
		return errors.New("unsupported scalar kind " + v.Kind().String())
	}

	return
}

// setDuration 解析时长字符串并写入 v；失败时不修改目标字段。
func setDuration(v reflect.Value, s string) error {
	d, err := time.ParseDuration(s)
	if err == nil {
		v.SetInt(int64(d))
	}
	return err
}

// classifyField 在 scan 阶段一次性完成位置参数合法性校验与热路径预分类，返回 (fieldKind, 位宽)；
// 不支持的类型返回 (kindInvalid, 0)；指针、数组、非 []string 切片及 TextUnmarshaler 返回 (kindGeneral, 0)。
func classifyField(t reflect.Type) (kind fieldKind, bits uint8) {
	// 仅在剥壳前精确匹配 []string（避免 [][]string 剥壳后误入），命名切片类型落回 kindGeneral。
	if t == reflect.TypeFor[[]string]() {
		return kindStringSlice, 0
	}

	// 仅放行 *t 实现 TextUnmarshaler 且不含 nil 嵌入入口的类型。
	isText := func(t reflect.Type) bool {
		return reflect.PointerTo(t).Implements(textUnmarshaler) && !hasNilTextEmbed(t)
	}

	// 逐层拆开指针并标记 wrapped：包装类型校验合法后统一回落 kindGeneral，不走标量直达分支。
	var wrapped bool
	for t.Kind() == reflect.Pointer {
		t, wrapped = t.Elem(), true
	}

	// 命名类型或匿名结构体（如 time.Time、netip.Addr、net.IP）实现 TextUnmarshaler 时整体合法。
	if isText(t) {
		return kindGeneral, 0
	}

	// 切片或数组剥离一层检查元素类型（元素本身实现 TextUnmarshaler 如 []net.IP 也直接放行）。
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		if t, wrapped = t.Elem(), true; isText(t) {
			return kindGeneral, 0
		}
	}

	switch t.Kind() {
	case reflect.String:
		kind = kindString
	case reflect.Bool:
		kind = kindBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if t == durationType {
			kind = kindDuration
		} else {
			kind, bits = kindInt, uint8(t.Bits())
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		kind, bits = kindUint, uint8(t.Bits())
	case reflect.Float32, reflect.Float64:
		kind, bits = kindFloat, uint8(t.Bits())
	default:
		return
	}

	if wrapped {
		return kindGeneral, 0
	}

	return
}

// hasNilTextEmbed 报告结构体 t 是否直接或经匿名值嵌入包含零值为 nil、实现 TextUnmarshaler 的匿名指针或接口字段。
// 判断只看嵌入字段是否存在，不区分外层是否自行重写了 UnmarshalText：只要存在，注册期就拒绝该类型。
// 这是有意的保守限制；确需包装请把嵌入改成具名字段。值嵌入没有 nil 入口，返回 false。
func hasNilTextEmbed(t reflect.Type) (ok bool) {
	if t.Kind() != reflect.Struct {
		return
	}
	//goland:noinspection GoFixStdIterators
	for i := range t.NumField() {
		if f := t.Field(i); f.Anonymous {
			switch f.Type.Kind() {
			case reflect.Pointer, reflect.Interface:
				ok = f.Type.Implements(textUnmarshaler)
			case reflect.Struct:
				ok = hasNilTextEmbed(f.Type)
			default:
			}
			if ok {
				return
			}
		}
	}
	return
}

// fileKind 判断字段是否承载上传文件：单文件或文件切片。
func fileKind(t reflect.Type) bool {
	return t == fileHeaderType || t == fileHeadersType
}
