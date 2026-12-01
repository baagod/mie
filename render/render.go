// Package render 提供响应格式声明：把值和格式一起交给框架编码。
package render

import "github.com/baagod/mie"

func JSON[T any](v T) mie.F[T]     { return mie.F[T]{Media: mie.MIMEJSON, Value: v} }
func XML[T any](v T) mie.F[T]      { return mie.F[T]{Media: mie.MIMEXML, Value: v} }
func TOML[T any](v T) mie.F[T]     { return mie.F[T]{Media: mie.MIMETOML, Value: v} }
func YAML[T any](v T) mie.F[T]     { return mie.F[T]{Media: mie.MIMEYAML, Value: v} }
func MsgPack[T any](v T) mie.F[T]  { return mie.F[T]{Media: mie.MIMEMsgPack, Value: v} }
func Protobuf[T any](v T) mie.F[T] { return mie.F[T]{Media: mie.MIMEProtobuf, Value: v} }
func CBOR[T any](v T) mie.F[T]     { return mie.F[T]{Media: mie.MIMECBOR, Value: v} }
func BSON[T any](v T) mie.F[T]     { return mie.F[T]{Media: mie.MIMEBSON, Value: v} }
