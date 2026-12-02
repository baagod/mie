// Package render 提供响应格式声明：把值和格式一起交给框架编码。
package render

import "github.com/baagod/mie"

func JSON[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v, mie.MIMEJSON) }
func XML[T any](v T) *mie.Result[T]      { return new(mie.Result[T]).Data(v, mie.MIMEXML) }
func TOML[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v, mie.MIMETOML) }
func YAML[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v, mie.MIMEYAML) }
func MsgPack[T any](v T) *mie.Result[T]  { return new(mie.Result[T]).Data(v, mie.MIMEMsgPack) }
func Protobuf[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v, mie.MIMEProtobuf) }
func CBOR[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v, mie.MIMECBOR) }
func BSON[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v, mie.MIMEBSON) }

func HTML[T ~string | ~[]byte](v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, mie.MIMETextHTMLUTF8)
}

func Text[T ~string | ~[]byte](v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, mie.MIMETextPlainUTF8)
}

func Markdown[T ~string | ~[]byte](v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, mie.MIMEMarkdown)
}

func Raw[T ~string | ~[]byte](media string, v T) *mie.Result[T] {
	return new(mie.Result[T]).Data(v, media)
}
