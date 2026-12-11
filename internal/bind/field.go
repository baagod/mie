package bind

import (
	"fmt"
	"mime/multipart"
	"reflect"
	"slices"
	"strconv"
)

// field 是 struct IN 的一个取值项；同一字段声明多个来源时在对应切片各存一项。
type field struct {
	index []int     // 字段索引路径：len == 1 为顶层字段，len > 1 为匿名嵌入提升字段
	name  string    // 仅用于错误文案
	key   string    // tag 值
	kind  fieldKind // 预判字段类型，热路径直达写入
	bits  uint8     // 数值位宽（int/uint/float）
}

// value 沿字段路径定位目标字段，仅对路径中间的 nil 嵌入指针按需分配，不解引用叶字段本身。
func (f *field) value(out reflect.Value) reflect.Value {
	v := out.Field(f.index[0])
	for _, i := range f.index[1:] {
		v = deref(v).Field(i)
	}
	return v
}

// set 非空时写入字段并包装错误来源；空切片跳过，不分配中间 nil 嵌入指针。
// 顶层字段免调 value()；常见具体类型按预判 kind 直达写入，跳过 setValues/setScalar/parseText 反射链路。
func (f *field) set(out reflect.Value, tag string, ss []string) (err error) {
	if len(ss) == 0 {
		return
	}
	var v reflect.Value
	if len(f.index) == 1 {
		v = out.Field(f.index[0])
	} else {
		v = f.value(out)
	}
	switch f.kind {
	case kindString:
		v.SetString(ss[0])
		return
	case kindBool:
		var b bool
		if b, err = strconv.ParseBool(ss[0]); err == nil {
			v.SetBool(b)
			return
		}
	case kindInt:
		var n int64
		if n, err = strconv.ParseInt(ss[0], 10, int(f.bits)); err == nil {
			v.SetInt(n)
			return
		}
	case kindUint:
		var n uint64
		if n, err = strconv.ParseUint(ss[0], 10, int(f.bits)); err == nil {
			v.SetUint(n)
			return
		}
	case kindFloat:
		var n float64
		if n, err = strconv.ParseFloat(ss[0], int(f.bits)); err == nil {
			v.SetFloat(n)
			return
		}
	case kindStringSlice:
		p, _ := reflect.TypeAssert[*[]string](v.Addr())
		*p = slices.Clone(ss)
		return
	default:
		err = setValues(v, ss)
	}
	if err != nil {
		return f.err(tag, err)
	}
	return
}

// setFile 写入文件字段；文件缺失时清零已有路径上的文件字段，不分配中间 nil 嵌入指针。
func (f *field) setFile(out reflect.Value, files []*multipart.FileHeader) (err error) {
	if len(files) == 0 {
		if v, e := out.FieldByIndexErr(f.index); e == nil {
			v.SetZero()
		}
		return
	}
	if err = setFiles(f.value(out), files); err != nil {
		return f.err(tagForm, err)
	}
	return
}

// err 标注失败的来源与 IN 字段。
func (f *field) err(tag string, err error) error {
	return fmt.Errorf("bind: %s.%s: %w", tag, f.name, err)
}
