package mie

import "slices"

type splitter interface {
	Split() (any, error)
	Media() string
	applyMeta(c *Ctx)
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

// Format 同时携带响应数据、错误、成功态状态码与响应头；M 在类型层固定媒体格式。
// 零值即「零值数据 + 无错误 + 未设状态码/头」。
type Format[T any, M Media] struct {
	data    T
	err     error
	status  int
	headers []Header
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

// With 同时设置数据与错误，用于接住 (T, error) 多返回值。
func (r *Format[T, M]) With(data T, err error) *Format[T, M] {
	if err = nilErr(err); r == nil {
		return &Format[T, M]{data: data, err: err}
	}
	r.data, r.err = data, err
	return r
}

// Data 设置数据，已有错误、状态码与响应头保持不变。
func (r *Format[T, M]) Data(data T) *Format[T, M] {
	if r == nil {
		return &Format[T, M]{data: data}
	}
	r.data = data
	return r
}

// Error 只设置错误，已有数据保持不变；存在错误时状态码与响应头在 Send 时会被丢弃。
func (r *Format[T, M]) Error(err error) *Format[T, M] {
	if err = nilErr(err); r == nil {
		return &Format[T, M]{err: err}
	}
	r.err = err
	return r
}

// Err 返回携带的错误。
func (r *Format[T, M]) Err() error {
	if r == nil {
		return nil
	}
	return r.err
}

// Status 设置成功态响应状态码（仅 err == nil 时写入 c.W，覆盖 c.Status 预设）。
func (r *Format[T, M]) Status(code int) *Format[T, M] {
	if r == nil {
		return &Format[T, M]{status: code}
	}
	r.status = code
	return r
}

// Header 追加一条成功态响应头（语义同 c.Header，写入时以 Set 覆盖同名头；仅 err == nil 时写入 c.W）。
func (r *Format[T, M]) Header(name, value string) *Format[T, M] {
	if r == nil {
		headers := [2]Header{{name, value}}
		return &Format[T, M]{headers: headers[:1]}
	}

	if len(r.headers) == 0 {
		r.headers = make([]Header, 0, 2)
	}

	r.headers = append(r.headers, Header{name, value})
	return r
}

// Headers 整体替换成功态响应头；传入空切片时保持原头不变（仅 err == nil 时写入 c.W）。
func (r *Format[T, M]) Headers(h []Header) *Format[T, M] {
	if len(h) == 0 {
		return r
	}
	if r == nil {
		return &Format[T, M]{headers: slices.Clip(h)}
	}
	r.headers = slices.Clip(h)
	return r
}

// Split 返回数据与错误；值接收者让 Format 值与指针同时满足 splitter。
func (r Format[T, M]) Split() (any, error) { return r.data, r.err }

// Media 返回类型绑定的媒体；空串（Result）表示交给 Content-Type/Accept 协商。
func (Format[T, M]) Media() string {
	var m M
	if any(m) == nil {
		panic("mie: Format requires a concrete Media type")
	}
	return m.Media()
}

// applyMeta 将响应头与状态码刷入 c.W；先写头再写状态码，避免 1xx 立即 WriteHeader 漏头。
func (r Format[T, M]) applyMeta(c *Ctx) {
	if len(r.headers) > 0 {
		wh := c.W.Header()
		for _, h := range r.headers {
			wh.Set(h.Key, h.Value)
		}
	}
	if r.status != 0 {
		c.W.SetStatus(r.status)
	}
}

func (r *Format[T, M]) isNil() bool { return r == nil }
