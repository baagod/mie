package mie

import (
	"encoding/json/v2"
	"slices"
)

var mediaOffers = [8]string{
	MIMEJSON, MIMEXML, MIMETOML, MIMEYAML,
	MIMEMsgpack, MIMEProtobuf, MIMECBOR, MIMEBSON,
}

// Encoder 把值编码成媒体类型的字节；Content-Type 由格式的媒体类型决定。
type Encoder func(v any) ([]byte, error)

// Decoder 把媒体类型的字节解码进 in。b 可能复用 Ctx 的池化缓冲，只在本次调用内有效；
// in 需要留存时必须拷贝（内置 JSON 解码器会拷贝）。
type Decoder func(b []byte, in any) error

// Codec 是一种格式的编解码实现；零值表示不提供该格式。
type Codec struct {
	Encode Encoder
	Decode Decoder
}

// Codecs 声明能提供哪些媒体及其编解码实现；字段不为零值即提供该媒体。
type Codecs struct {
	JSON     Codec
	XML      Codec
	TOML     Codec
	YAML     Codec
	Msgpack  Codec
	Protobuf Codec
	CBOR     Codec
	BSON     Codec

	// Order 是 Accept 通配时的优先级：列出的媒体按此顺序排在前，其余按声明序
	// （JSON、XML、TOML、YAML、Msgpack、Protobuf、CBOR、BSON）追加。
	// 条目必须是裸媒体类型（小写、不带参数），否则 New 会 panic。
	Order []string

	parsed []string // 由 New 填充的有序媒体名，运行时只读它。
}

// exact 按编译期常量字符串查内置编解码器，零哈希、零堆分配。
func (c *Codecs) exact(media string) (Codec, bool) {
	switch media {
	case MIMEJSON:
		return c.JSON, true
	case MIMEXML:
		return c.XML, true
	case MIMETOML:
		return c.TOML, true
	case MIMEYAML:
		return c.YAML, true
	case MIMEMsgpack:
		return c.Msgpack, true
	case MIMEProtobuf:
		return c.Protobuf, true
	case MIMECBOR:
		return c.CBOR, true
	case MIMEBSON:
		return c.BSON, true
	default:
		return Codec{}, false
	}
}

// lookup 查媒体对应的编解码器条目：精确命中优先，未命中按 baseMedia 去参数、转小写，
// 再按同 top-level 的结构化后缀（+json/+xml 等）回退到基类型。Accept 与 Content-Type 共用这条。
func (c *Codecs) lookup(media string) (codec Codec, ok bool) {
	if codec, ok = c.exact(media); ok {
		return codec, true
	}

	base := baseMedia(media)
	if codec, ok = c.exact(base); ok {
		return codec, true
	}

	if major, suffix := suffixMedia(base); major != "" {
		return c.exact(major + suffix)
	}
	return Codec{}, false
}

// decoder 复用 lookup：Content-Type 的通配符不在表里，直接 415，不会随机挑一个解码器。
func (c *Codecs) decoder(media string) (Decoder, bool) {
	if codec, ok := c.lookup(media); ok && codec.Decode != nil {
		return codec.Decode, true
	}
	return nil, false
}

// resolve 补齐内置媒体并生成有序媒体名：Order 列出的媒体在前（未实现的跳过），其余按声明序追加。
// Order 引用未知媒体或重复媒体时 panic，避免静默错序。
func (c *Codecs) resolve() {
	if c.JSON.Encode == nil {
		c.JSON.Encode = jsonEncode
	}

	if c.JSON.Decode == nil {
		c.JSON.Decode = jsonDecode
	}

	parsed := make([]string, 0, len(mediaOffers))

	for i, media := range c.Order {
		codec, ok := c.exact(media)

		if !ok {
			panic("mie: Order lists unknown media " + media)
		}

		if slices.Contains(c.Order[:i], media) {
			panic("mie: Order lists " + media + " twice")
		}

		if codec.Encode != nil {
			parsed = append(parsed, media)
		}
	}

	for _, media := range mediaOffers {
		if codec, _ := c.exact(media); !slices.Contains(c.Order, media) && codec.Encode != nil {
			parsed = append(parsed, media)
		}
	}

	c.parsed = parsed
}

// jsonEncode 是内置 JSON 编码器：json.Marshal 有可选的 Options 参数，不能直接赋给 Encoder。
func jsonEncode(v any) ([]byte, error) {
	return json.Marshal(v)
}

// jsonDecode 是内置 JSON 解码器：json.Unmarshal 有可选的 Options 参数，不能直接赋给 Decoder。
func jsonDecode(b []byte, in any) error {
	return json.Unmarshal(b, in)
}
