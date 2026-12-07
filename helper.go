package mie

import (
	"net/http"
	"reflect"
)

// canonHeader 读取已规范形式的键，跳过 Header.Get 的键规范化；key 必须是框架里的常量。
func canonHeader(h http.Header, key string) string {
	if values := h[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// nilErr 把直接装箱的 typed nil 指针归一成 nil；包装过的错误不在此列，
// 它是一条真实的错误链，包装动作本身就说明调用方认为它存在。
func nilErr(err error) error {
	if err == nil || isNilPtr(err) {
		return nil
	}
	return err
}

// isNilPtr 识别装箱后的类型化 nil 指针：接口本身非 nil，里面装的是 nil 指针。
func isNilPtr(v any) bool {
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}
