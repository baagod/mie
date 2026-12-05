package mie

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
)

// Send 输出 v：nil 只提交状态码、不写 body；类型化 nil 数据指针交给编码器（JSON 下是 null）。
// nil 载体（*Result）同样不写 body：指针载体的 isNil 断言在 Split 之前拦下。
// 格式按 Format 声明的媒体、已设 Content-Type、Accept 决定，无法满足返回 406；错误交给 ErrorHandler。
func (c *Ctx) Send(v any) error { return c.send(v) }

// send 是唯一的响应输出流水线：通过泛型参数 T 让精确 string / []byte 跳过 any 装箱与 splitter，
// 其余类型统一走 Format 拆包、内容协商与二元写出出口。
func (c *Ctx) send[T any](v T) (err error) {
	var (
		val      any
		rawStr   string
		rawBytes []byte
		isStr    bool
		isBytes  bool
		media    string
	)

	// 用 (*T)(nil) 静态识别精确 string / []byte（零装箱、跳过 splitter）；
	// 其余类型按常规路径判 nil 与拆 Format（错误先回链、确认无错后再刷元数据）。
	switch any((*T)(nil)).(type) {
	case *string:
		rawStr, isStr = any(v).(string), true
	case *[]byte:
		rawBytes, isBytes = any(v).([]byte), true
	default:
		val = v
		if val == nil {
			return
		}

		if r, ok := val.(splitter); ok {
			if n, ok := r.(interface{ isNil() bool }); ok && n.isNil() {
				return
			}

			if val, err = r.Split(); err != nil {
				return
			}

			// 排在 val == nil 与 204/304 判定之前：无 body 的成功响应（如 res.Status(201) 或 res.Status(204)）
			// 也要写入状态码与响应头，同时让后续 204/304 分支能读到刚设置的状态码。
			if r.applyMeta(c); val == nil {
				return
			}

			media = r.Media()
		}
	}

	// 101 是唯一作为最终响应的 1xx；其余 1xx 只是中间响应，body 属于后续最终状态，不能跳。
	// 204/304 按 HTTP 不允许 body；跳过编码，避免 net/http 的 ErrBodyNotAllowed 被当成框架错误。
	switch c.W.StatusCode() {
	case http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusNotModified:
		return
	}

	fromOwn := false
	if media == "" {
		if media = canonHeader(c.W.Header(), HeaderContentType); media == "" {
			// 要在任何 return 之前设：406 也要带，否则缓存会把一次 406 当成对所有 Accept 都成立。
			if wh := c.W.Header(); len(wh[HeaderVary]) == 0 {
				wh[HeaderVary] = varyAccept
			} else if !slices.Contains(wh[HeaderVary], HeaderAccept) {
				wh[HeaderVary] = append(wh[HeaderVary], HeaderAccept)
			}

			var ownMedia string
			switch {
			case isStr:
				ownMedia = MIMEText
			case isBytes:
				ownMedia = http.DetectContentType(rawBytes)
			default:
				ownMedia = mediaOf(val)
			}

			accept := strings.Join(c.R.Header[HeaderAccept], ",") // Accept 允许多行，语义等于逗号合并。
			if media = negotiate(accept, ownMedia, c.app.config.Codecs.parsed); media == "" {
				return Status406NotAcceptable()
			}

			// Codecs 仅含 8 种结构化媒体，ownMedia 100% 为表外。
			fromOwn = ownMedia != "" && media == ownMedia
		}
	}

	if !fromOwn {
		if codec, ok := c.app.config.Codecs.lookup(media); ok {
			if codec.Encode == nil {
				return errors.New("mie: no encoder for " + media)
			}

			if isStr {
				val = rawStr
			} else if isBytes {
				val = rawBytes
			}

			b, err := codec.Encode(val)
			if err != nil {
				return err
			}

			return c.Type(media).writeBytes(b)
		}
	}

	if isStr {
		return c.Type(media).writeString(rawStr)
	}

	if isBytes {
		return c.Type(media).writeBytes(rawBytes)
	}

	return c.writeRaw(media, media != "", val)
}

func (c *Ctx) writeRaw(media string, setType bool, v any) error {
	var (
		s     string
		b     []byte
		isStr bool
	)

	switch x := v.(type) {
	case string:
		s, isStr = x, true
	case []byte:
		b = x
	default:
		// 只在这里看底层类型：编码器分支必须拿到原值，否则自定义 MarshalJSON 会被绕过。
		switch rv := reflect.ValueOf(v); {
		case rv.Kind() == reflect.String:
			s, isStr = rv.String(), true
		case rv.Type().AssignableTo(reflect.TypeFor[[]byte]()):
			b = rv.Bytes()
		default:
			return errors.New("mie: no encoder for " + media)
		}
	}

	if setType {
		c.Type(media)
	}

	if isStr {
		return c.writeString(s)
	}

	return c.writeBytes(b)
}

// finish 是请求的统一收尾：写错误响应、提交预设状态、记一条访问日志。
// 取消引起的错误不写响应、记 499；其他错误照常写。handlePanic 的中止路径不经过 finish。
func (c *Ctx) finish(err error) {
	c.index = len(c.chain) // 请求终态：链不再推进

	// 客户端已取消，而且服务器没出错，才记 499。
	if c.IsCanceled() && (err == nil || errors.Is(err, context.Canceled)) {
		c.Status(Status499ClientClosedRequest)
	} else if err != nil {
		c.writeError(err) // 记录真实错误，不掩盖线上故障。
	}

	c.W.commit()
	c.logAccess(err, false)
}

// writeError 写错误响应：未提交时固定 text/plain + nosniff，已提交时只追加文本、不改状态码。
// err 必须是真实错误：typed nil 会让 err.Error() 解引用 panic，500 头写出后按 ErrAbortHandler 中止连接。
func (c *Ctx) writeError(err error) {
	if c.W.hijacked {
		c.LogWarn("mie: error after hijack", "error", err)
		return
	}

	status := http.StatusInternalServerError
	if e, ok := errors.AsType[*Error](err); ok && e != nil {
		status = e.Status
	}

	if !c.W.written {
		if status < http.StatusOK || status > 999 {
			panic(fmt.Sprintf("mie: invalid error status code %v", status))
		}
		wh := c.W.Header()
		wh[HeaderContentType] = mediaText
		wh[HeaderXContentTypeOptions] = mediaNosniff
		c.W.WriteHeader(status)
	} else {
		c.LogWarn("mie: error after response committed", "error", err)
	}

	if _, e := c.W.WriteString(err.Error()); e != nil {
		c.LogWarn("mie: write error response", "error", e)
	}
}

// ======== Ctx 辅助方法 ========

// Out 把 v 原样返回、不写响应：供处理器链式设置后用一行返回，
// 如 return c.Status(201).Out(user)；实际编码由框架统一完成，错误交给 ErrorHandler。
func (c *Ctx) Out[T any](v T) T {
	return v
}

func (c *Ctx) writeBytes(b []byte) (err error) {
	_, err = c.W.Write(b)
	return
}

func (c *Ctx) writeString(s string) (err error) {
	_, err = c.W.WriteString(s)
	return
}
