// Package render 提供响应格式声明：把值和格式一起交给框架编码。
package render

import "github.com/baagod/mie"

// JSON 以 application/json 输出 v，忽略 Accept 协商。
func JSON[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEJSON) }

// XML 以 application/xml 输出 v，忽略 Accept 协商。
func XML[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEXML) }

// TOML 以 application/toml 输出 v，忽略 Accept 协商。
func TOML[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMETOML) }

// YAML 以 application/yaml 输出 v，忽略 Accept 协商。
func YAML[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEYAML) }

// Msgpack 以 application/msgpack 输出 v，忽略 Accept 协商。
func Msgpack[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEMsgpack) }

// Protobuf 以 application/x-protobuf 输出 v，忽略 Accept 协商。
func Protobuf[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEProtobuf) }

// CBOR 以 application/cbor 输出 v，忽略 Accept 协商。
func CBOR[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMECBOR) }

// BSON 以 application/bson 输出 v，忽略 Accept 协商。
func BSON[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEBSON) }

// HTML 以 text/html 原样输出 v；v 只能是 string 或 []byte 的定义类型。
func HTML[T ~string | ~[]byte](v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, mie.MIMEHTML)
}

// Text 以 text/plain 原样输出 v；v 只能是 string 或 []byte 的定义类型。
func Text[T ~string | ~[]byte](v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, mie.MIMEText)
}

// Markdown 以 text/markdown 原样输出 v；v 只能是 string 或 []byte 的定义类型。
func Markdown[T ~string | ~[]byte](v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, mie.MIMEMarkdown)
}

// Raw 以调用方指定的 media 原样输出 v；media 为空串时改按 Accept 协商。
func Raw[T ~string | ~[]byte](media string, v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, media)
}
