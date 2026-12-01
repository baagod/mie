// Package render 提供响应格式声明：把值和格式一起交给框架编码。
package render

import "github.com/baagod/mie"

func JSON[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v).As(mie.MIMEJSON) }
func XML[T any](v T) *mie.Result[T]      { return new(mie.Result[T]).Data(v).As(mie.MIMEXML) }
func TOML[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v).As(mie.MIMETOML) }
func YAML[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v).As(mie.MIMEYAML) }
func MsgPack[T any](v T) *mie.Result[T]  { return new(mie.Result[T]).Data(v).As(mie.MIMEMsgPack) }
func Protobuf[T any](v T) *mie.Result[T] { return new(mie.Result[T]).Data(v).As(mie.MIMEProtobuf) }
func CBOR[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v).As(mie.MIMECBOR) }
func BSON[T any](v T) *mie.Result[T]     { return new(mie.Result[T]).Data(v).As(mie.MIMEBSON) }
