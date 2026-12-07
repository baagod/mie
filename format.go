package mie

import (
	"github.com/baagod/mie/internal/xslices"
	"slices"
)

type carrier interface {
	Media() string
	sendValue(*Ctx) error
}

type ptrCarrier interface {
	sendPtr(*Ctx) error
}

// Header 表示一条响应头键值对，供 Format.Headers 与 Format.Meta 批量传入。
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

// Format 同时携带响应数据、错误、成功态状态码与响应头；M 在类型层固定媒体格式。
// 字段全部公开以支持字面量构造（在 Go 1.28+ 中可直接省略类型名）；
// 零值即「零值数据 + 无错误 + 未设状态码/头」。
type Format[T any, M Media] struct {
	Data    T
	Err     error
	Status  int
	Headers []Header
}

// Result 按 Content-Type / Accept 协商响应格式。
// 8 种 Codec 格式（注册期校验对应 Encode 是否已配置）。
// 3 种文本原样格式（编译期约束 ~string | ~[]byte）。
type (
	Result[T any] = Format[T, fmtAuto]

	JSON[T any]     = Format[T, fmtJson]
	XML[T any]      = Format[T, fmtXml]
	TOML[T any]     = Format[T, fmtToml]
	YAML[T any]     = Format[T, fmtYaml]
	Msgpack[T any]  = Format[T, fmtMsgpack]
	Protobuf[T any] = Format[T, fmtProtobuf]
	CBOR[T any]     = Format[T, fmtCbor]
	BSON[T any]     = Format[T, fmtBson]

	HTML[T ~string | ~[]byte]     = Format[T, fmtHtml]
	Text[T ~string | ~[]byte]     = Format[T, fmtText]
	Markdown[T ~string | ~[]byte] = Format[T, fmtMarkdown]
)

// With 设置数据与可选错误：单参 With(v) 保持已有 Err 不变；
// 双参 With(fn()) 可直接接住 (T, error) 多返回值。
func (r *Format[T, M]) With(data T, err ...error) *Format[T, M] {
	if r == nil {
		return &Format[T, M]{Data: data, Err: nilErr(xslices.First(err))}
	}

	if r.Data = data; len(err) > 0 {
		r.Err = nilErr(err[0])
	}

	return r
}

// Error 只设置错误，已有数据保持不变；存在错误时状态码与响应头在发送时会被丢弃。
func (r *Format[T, M]) Error(err error) *Format[T, M] {
	if err = nilErr(err); r == nil {
		return &Format[T, M]{Err: err}
	}
	r.Err = err
	return r
}

// Meta 设置成功态状态码与可选批量响应头：
// status == 0 时保持已有 Status 不变；传入 headers 时整体替换并 slices.Clip 防写穿外部切片。
func (r *Format[T, M]) Meta(status int, headers ...Header) *Format[T, M] {
	if r == nil {
		return &Format[T, M]{Status: status, Headers: slices.Clip(headers)}
	}

	if status != 0 {
		r.Status = status
	}

	if len(headers) > 0 {
		r.Headers = slices.Clip(headers)
	}

	return r
}

// Header 追加一条成功态响应头（语义同 c.Header，写入时以 Set 覆盖同名头；仅 Err == nil 时写入 c.W）。
func (r *Format[T, M]) Header(name, value string) *Format[T, M] {
	if r == nil {
		headers := [2]Header{{name, value}}
		return &Format[T, M]{Headers: headers[:1]}
	}

	if cap(r.Headers) == 0 {
		r.Headers = make([]Header, 0, 2)
	}

	r.Headers = append(r.Headers, Header{name, value})
	return r
}

// Media 返回类型绑定的媒体；空串（Result）表示交给 Content-Type/Accept 协商。
func (Format[T, M]) Media() string {
	var m M
	if any(m) == nil {
		panic("mie: Format requires a concrete Media type")
	}
	return m.Media()
}

func (r *Format[T, M]) sendPtr(c *Ctx) error  { return c.sendFormat(r) }
func (r Format[T, M]) sendValue(c *Ctx) error { return c.sendFormat(&r) }
