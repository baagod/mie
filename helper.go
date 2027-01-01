package mie

import (
	"net/http"
	"reflect"

	"github.com/baagod/mie/internal/xtype"
)

// KV 表示字符串键值对 {Key, Val string}
type KV = xtype.KV
type pair[K, V any] = xtype.Pair[K, V]

var (
	body404 = []byte("404 page not found\n")
	body405 = []byte("Method Not Allowed\n")
)

// canonHeader 读取已规范形式的键，跳过 Header.Get 的键规范化；key 必须是框架里的常量。
func canonHeader(h http.Header, key string) string {
	if values := h[key]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// addCanonHeader 向已规范形式的键追加值，跳过键规范化与 growslice；key 必须是框架里的常量。
func addCanonHeader(wh http.Header, key, val string) {
	if len(wh[key]) == 0 {
		wh[key] = []string{val}
	} else {
		wh[key] = append(wh[key], val)
	}
}

// clearStaleHeaders 清理预置的缓存、验证器、表示层、分片与传输头（14 个），
// 保留 CORS、Vary、安全头、追踪头与 Set-Cookie。
func clearStaleHeaders(h http.Header) {
	for _, k := range [...]string{
		HeaderAge, HeaderETag, HeaderExpires,
		HeaderContentType, HeaderLastModified, HeaderAcceptRanges,
		HeaderContentRange, HeaderCacheControl, HeaderContentLength,
		HeaderContentLanguage, HeaderContentLocation, HeaderContentEncoding,
		HeaderTransferEncoding, HeaderContentDisposition,
	} {
		delete(h, k)
	}
}

// isRawType 判断 T 是否为 string 或 []byte：两者直接写原始字节，不经过编解码器。
func isRawType[T any]() bool {
	switch any((*T)(nil)).(type) {
	case *string, *[]byte:
		return true
	}
	return false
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
