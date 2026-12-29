package mie

import (
	"cmp"
	"github.com/baagod/mie/internal/xslices"
)

type carrier interface {
	Media() string
	sendValue(*Ctx) error
}

type ptrCarrier interface {
	sendPtr(*Ctx) error
}

// Header 表示一条响应头键值对，供 Format.Headers 批量传入。
type Header struct {
	Key, Value string
}

// Media 声明 Format 的固定响应媒体类型；返回空串表示按 Content-Type/Accept 协商。
// 业务方可通过实现该接口自定义具名响应格式，如 type CSV[T ~string | ~[]byte] = mie.Format[T, fmtCSV]。
type Media interface {
	Media() string
}

type (
	fmtAuto     struct{}
	fmtJson     struct{}
	fmtXml      struct{}
	fmtToml     struct{}
	fmtYaml     struct{}
	fmtMsgpack  struct{}
	fmtProtobuf struct{}
	fmtCbor     struct{}
	fmtBson     struct{}
	fmtHtml     struct{}
	fmtText     struct{}
	fmtMarkdown struct{}
)

func (fmtAuto) Media() string     { return "" }
func (fmtJson) Media() string     { return MIMEJSON }
func (fmtXml) Media() string      { return MIMEXML }
func (fmtToml) Media() string     { return MIMETOML }
func (fmtYaml) Media() string     { return MIMEYAML }
func (fmtMsgpack) Media() string  { return MIMEMsgpack }
func (fmtProtobuf) Media() string { return MIMEProtobuf }
func (fmtCbor) Media() string     { return MIMECBOR }
func (fmtBson) Media() string     { return MIMEBSON }
func (fmtHtml) Media() string     { return MIMEHTML }
func (fmtText) Media() string     { return MIMEText }
func (fmtMarkdown) Media() string { return MIMEMarkdown }

// Format 同时携带响应数据、错误、成功态状态码、动态媒体类型与响应头；M 在类型层固定媒体格式。
// Type 仅在 Result（M.Media() == ""）下生效，固定格式下忽略；动态媒体请通过 Type 或 c.Type 设置，勿写入 Headers。
// 字段全部公开以支持字面量构造（在 Go 1.28+ 中可直接省略类型名）；
// 零值即「零值数据 + 无错误 + 未设状态码/类型/头」。
type Format[T any, M Media] struct {
	Data    T
	Err     error
	Status  int
	Type    string
	Headers []Header
}

// Result 按 Content-Type / Accept 协商响应格式。
// 8 种 Codec 格式（注册期校验对应 Encode 是否已配置）。
// 3 种文本原样格式（编译期约束 ~string | ~[]byte）。
type (
	Result[T any]                 = Format[T, fmtAuto]
	JSON[T any]                   = Format[T, fmtJson]
	XML[T any]                    = Format[T, fmtXml]
	TOML[T any]                   = Format[T, fmtToml]
	YAML[T any]                   = Format[T, fmtYaml]
	Msgpack[T any]                = Format[T, fmtMsgpack]
	Protobuf[T any]               = Format[T, fmtProtobuf]
	CBOR[T any]                   = Format[T, fmtCbor]
	BSON[T any]                   = Format[T, fmtBson]
	HTML[T ~string | ~[]byte]     = Format[T, fmtHtml]
	Text[T ~string | ~[]byte]     = Format[T, fmtText]
	Markdown[T ~string | ~[]byte] = Format[T, fmtMarkdown]
)

// With 设置数据与可选错误：单参 With(v) 保持已有 Err 不变；
// 双参 With(fn()) 可直接接住 (T, error) 多返回值。传入多个错误时只取第一个。
func (f *Format[T, M]) With(data T, err ...error) *Format[T, M] {
	if f == nil {
		return &Format[T, M]{Data: data, Err: nilErr(xslices.First(err))}
	}
	if f.Data = data; len(err) > 0 {
		f.Err = nilErr(err[0])
	}
	return f
}

// Media 返回声明的媒体类型：固定格式返回 M 绑定的媒体，Result 返回 Type；
// 空串表示交由已设响应 Content-Type 或 Accept 协商决定。
func (f Format[T, M]) Media() string {
	var m M
	if any(m) == nil {
		panic("mie: Format requires a concrete Media type")
	}
	return cmp.Or(m.Media(), f.Type)
}

func (f *Format[T, M]) sendPtr(c *Ctx) (err error) {
	if f == nil {
		return
	}
	if err = nilErr(f.Err); err != nil {
		return
	}
	return c.sendAny(f.Data, f.Media(), f.Status, f.Headers)
}

func (f Format[T, M]) sendValue(c *Ctx) error { return f.sendPtr(c) }
