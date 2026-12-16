package mie

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
)

// Send 输出 v：nil 只提交状态码、不写 body；类型化 nil 数据指针交给编码器（JSON 下是 null）。
// 格式按 Format 声明的媒体、已设 Content-Type 与 Accept 决定，无法满足返回 406；错误交给 ErrorHandler。
func (c *Ctx) Send(v any) error { return c.send(v) }

func (c *Ctx) sendAny[T any](v T, media string, isRaw bool) (err error) {
	var out any
	var ownMedia string

	// 精确 string/[]byte 时跳过装箱，避免直接分配 v。
	if !isRaw {
		if out = v; out == nil { // 兜住 Format[any] 里 r.Data == nil
			return
		}
	}

	// 101 是唯一作为最终响应的 1xx；其余 1xx 只是中间响应，body 属于后续最终状态，不能跳。
	// 204/304 写 body 会被 net/http 拒绝（ErrBodyNotAllowed）；205 由 RFC 9110 要求不带内容。
	// 三者在编码前统一跳过，避免无意义编码、也避免写 body 被 net/http 拦下。
	switch c.W.StatusCode() {
	case http.StatusSwitchingProtocols, http.StatusResetContent, http.StatusNoContent, http.StatusNotModified:
		return
	}

	if media == "" {
		if media = canonHeader(c.W.Header(), HeaderContentType); media == "" {
			// 要在任何 return 之前设：406 也要带，否则缓存会把一次 406 当成对所有 Accept 都成立。
			if wh := c.W.Header(); len(wh[HeaderVary]) == 0 {
				wh[HeaderVary] = []string{HeaderAccept}
			} else { // 走协商时框架自动补 Vary=Accept，外部不写即可。
				wh[HeaderVary] = append(wh[HeaderVary], HeaderAccept)
			}

			if isRaw {
				ownMedia = mediaOf(v)
			} else {
				ownMedia = mediaOf(out)
			}

			accept := strings.Join(c.R.Header[HeaderAccept], ",") // Accept 允许多行，语义等于逗号合并。
			if media = negotiate(accept, ownMedia, c.app.config.Codecs.parsed); media == "" {
				return Status406NotAcceptable()
			}
		}
	}

	// Codecs 仅含 8 种结构化媒体，ownMedia 100% 为表外；走到这里 media 必非空。
	if media != ownMedia {
		if codec, ok := c.app.config.Codecs.lookup(media); ok {
			if codec.Encode == nil {
				return errors.New("mie: no encoder for " + media)
			}

			if isRaw {
				out = v
			}

			var b []byte
			if b, err = codec.Encode(out); err != nil {
				return err
			}

			return c.Type(media).write(b)
		}
	}

	if isRaw {
		return c.Type(media).write(v)
	}

	switch out.(type) {
	case string, []byte:
		return c.Type(media).write(out)
	}

	// 只在这里看底层类型：编码器分支必须拿到原值，否则自定义 MarshalJSON 会被绕过。
	switch rv := reflect.ValueOf(out); {
	case rv.Kind() == reflect.String:
		return c.Type(media).write(rv.String())
	case rv.Type().AssignableTo(reflect.TypeFor[[]byte]()):
		return c.Type(media).write(rv.Bytes())
	}

	return errors.New("mie: no encoder for " + media)
}

// send 是唯一的响应输出流水线：通过泛型参数 T 让精确 string / []byte 跳过 any 装箱与 carrier，
// Format 载体在此只拆最外层一次并经 double-dispatch 回调 c.sendFormat，其余统一交给 sendAny 写出。
func (c *Ctx) send[T any](v T) (err error) {
	if isRaw := isRawType[T](); isRaw {
		return c.sendAny(v, "", isRaw)
	}

	var out any = v
	if out == nil {
		return
	}

	if p, ok := out.(ptrCarrier); ok {
		return p.sendPtr(c)
	}

	if f, ok := out.(carrier); ok {
		return f.sendValue(c)
	}

	return c.sendAny(out, "", false)
}

// sendFormat 合并 nil 判空、typed-nil 错误清洗、元信息写入与按编译期 T 回流 sendAny：
// 精确 string/[]byte 传 r.Data 命中 sendAny 的 isRaw 零装箱路径。
func (c *Ctx) sendFormat[T any, M Media](r *Format[T, M]) (err error) {
	if r == nil {
		return
	}

	if err = nilErr(r.Err); err != nil {
		return
	}

	if len(r.Headers) > 0 {
		wh := c.W.Header()
		for _, h := range r.Headers {
			wh.Set(h.Key, h.Value)
		}
	}

	if r.Status != 0 {
		c.W.SetStatus(r.Status)
	}

	return c.sendAny(r.Data, r.Media(), isRawType[T]())
}

// finish 是请求的统一收尾：写错误响应、提交预设状态、记一条访问日志。
// 取消引起的错误不写响应、记 499；其他错误照常写。handlePanic 的中止路径不经过 finish。
func (c *Ctx) finish(err error) {
	c.index = c.route.len() // 请求终态：链不再推进

	var asError bool
	// 客户端已取消，而且服务器没出错，才记 499。
	if c.IsCanceled() && (err == nil || errors.Is(err, context.Canceled)) {
		c.Status(Status499ClientClosedRequest)
	} else if err != nil {
		// 已提交/已 Hijack 后的错误，或错误被写成了 2xx/3xx，都要按 Error 记访问日志。
		asError = c.W.committed()
		c.writeError(err) // 记录真实错误，不掩盖线上故障。
		asError = asError || c.StatusCode() < http.StatusBadRequest
	}

	c.W.commit()
	c.logAccess(err, asError)
}

// writeError 写错误响应：未提交时固定 text/plain + nosniff；已提交或已 Hijack 时只记日志不再写，
// 避免把内部错误拼进已发出的响应体。err 必须是真实错误，typed nil 在 err.Error() 时 panic。
func (c *Ctx) writeError(err error) {
	if c.W.hijacked {
		c.LogWarn("mie: error after hijack", "error", err)
		return
	}

	if c.W.written { // 响应已发出，再写只会把错误文本拼进原响应体；只记日志不再写。
		c.LogWarn("mie: error after response committed", "error", err)
		return
	}

	status := http.StatusInternalServerError
	if e, ok := errors.AsType[*Error](err); ok && e != nil {
		status = e.Status
	}

	if status < http.StatusOK || status > 999 {
		panic(fmt.Sprintf("mie: invalid error status code %v", status))
	}

	wh := c.W.Header()
	delete(wh, HeaderContentLength) // 清旧长度防帧错位（205 不会被 net/http 自动删）

	// 204 / 205 / 304 无响应体，直接写状态码返回，不额外塞 text/plain 头。
	if status == http.StatusResetContent || status == http.StatusNoContent || status == http.StatusNotModified {
		c.W.WriteHeader(status)
		return
	}

	// 删掉压缩、下载和分片头，避免客户端拿错误纯文本去解压或当附件下载（416 合法携带总长除外）。
	delete(wh, HeaderContentEncoding)
	delete(wh, HeaderContentDisposition)
	if status != http.StatusRequestedRangeNotSatisfiable {
		delete(wh, HeaderContentRange) // 非 416 错误删掉旧分片头；416 需保留以告知资源总长
	}
	wh[HeaderContentType] = []string{MIMEText}
	wh[HeaderXContentTypeOptions] = []string{MIMEContentTypeNosniff}
	c.W.WriteHeader(status)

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

func (c *Ctx) write(p any) (err error) {
	switch v := p.(type) {
	case string:
		_, err = c.W.WriteString(v)
	case []byte:
		_, err = c.W.Write(v)
	default:
		// 必须静态字符串：fmt.Sprintf("%T", v) 会把参数 v 染成堆逃逸。
		panic("mie: write expects string or []byte")
	}
	return
}
