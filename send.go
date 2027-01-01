package mie

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"reflect"
	"slices"
)

// Send 输出 v：nil 只提交状态码、不写 body；类型化 nil 数据指针交给编码器（JSON 下是 null）。
// 格式按 Format 声明的媒体、已设 Content-Type 与 Accept 决定，无法满足返回 406；错误交给 ErrorHandler。
func (c *Ctx) Send(v any) error {
	return c.send(v)
}

func (c *Ctx) sendAny[T any](v T, media string, status int, headers []KV) (err error) {
	code := c.W.StatusCode()
	if status != 0 && !c.W.committed() {
		checkStatus(status)
		code = status
	}

	// 101 是唯一作为最终响应的 1xx；其余 1xx 只是中间响应，body 属于后续最终状态，不能跳。
	// 204/304 写 body 会被 net/http 拒绝（ErrBodyNotAllowed）；205 由 RFC 9110 要求不带内容。
	// 有效状态命中四者时直接落盘元信息并跳过编码，避免无意义编码与 ErrBodyNotAllowed。
	switch code {
	case http.StatusSwitchingProtocols, http.StatusResetContent, http.StatusNoContent, http.StatusNotModified:
		c.commit(status, headers)
		return
	}

	isRaw, out := isRawType[T](), any(nil)
	if !isRaw { // 精确 string/[]byte 时跳过装箱，避免直接分配 v。
		if out = v; out == nil { // 兜住 Format[any] 里 f.Data == nil
			c.commit(status, headers)
			return
		}
	}

	var ownMedia string
	if media == "" {
		if media = canonHeader(c.W.Header(), HeaderContentType); media == "" {
			// 要在任何 return 之前设：406 也要带，否则缓存会把一次 406 当成对所有 Accept 都成立。
			if addCanonHeader(c.W.Header(), HeaderVary, HeaderAccept); isRaw {
				ownMedia = mediaOf(v)
			} else {
				ownMedia = mediaOf(out)
			}
			if media = negotiate(c.R.Header[HeaderAccept], ownMedia, c.app.config.Codecs.parsed); media == "" {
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
			b, err := codec.Encode(out)
			if err != nil {
				return err
			}
			return c.commit(status, headers).Type(media).write(b)
		}
	}

	if isRaw {
		return c.commit(status, headers).Type(media).write(v)
	}

	switch out.(type) {
	case string, []byte:
		return c.commit(status, headers).Type(media).write(out)
	}

	// 只在这里看底层类型：编码器分支必须拿到原值，否则自定义 MarshalJSON 会被绕过。
	switch rv := reflect.ValueOf(out); {
	case rv.Kind() == reflect.String:
		return c.commit(status, headers).Type(media).write(rv.String())
	case rv.Type().AssignableTo(reflect.TypeFor[[]byte]()):
		return c.commit(status, headers).Type(media).write(rv.Bytes())
	}

	return errors.New("mie: no encoder for " + media)
}

// send 是唯一的响应输出流水线：通过泛型参数 T 让精确 string / []byte 跳过 any 装箱与 carrier，
// Format 载体在此只拆最外层一次并经 double-dispatch 交回 sendAny，其余统一走 sendAny[any] 写出。
func (c *Ctx) send[T any](v T) (err error) {
	if isRawType[T]() {
		return c.sendAny(v, "", 0, nil)
	}
	switch out := any(v).(type) {
	case nil:
		return
	case ptrCarrier:
		return out.sendPtr(c)
	case carrier:
		return out.sendValue(c)
	default:
		return c.sendAny(out, "", 0, nil)
	}
}

// commit 在热路径内联短路（无自定义头与状态码时零调用开销），
// 需要落盘时再进入非泛型 applyMeta，避免整段写头逻辑按 [T, M] 重复单态化。
func (c *Ctx) commit(status int, h []KV) *Ctx {
	if len(h) > 0 || status != 0 {
		c.applyMeta(status, h)
	}
	return c
}

func (c *Ctx) applyMeta(status int, h []KV) {
	if c.W.committed() {
		return
	}

	if n := len(h); n > 0 {
		wh, buf := c.W.Header(), make([]string, n) // 整批头值共用 1 次堆分配，避免逐条写入反复扩容。
		keys := make([]string, 0, 8)
		for i := 0; i < n; {
			start, key := i, h[i].Key
			// 顺手收拢紧挨着的同名头，退出后 buf[start:i] 即为本组全部值。
			for ; i < n && h[i].Key == key; i++ {
				buf[i] = h[i].Val
			}
			k := textproto.CanonicalMIMEHeaderKey(key)
			if (k == HeaderVary && len(wh[k]) > 0) || slices.Contains(keys, k) {
				// 本切片前面已写过同名头，或已有前置 Vary：批量追加到前序切片后面。
				wh[k] = append(wh[k], buf[start:i]...)
			} else {
				keys = append(keys, k)            // 本切片首次出现该头：记录规范头名并直接覆盖写。
				wh[k] = slices.Clip(buf[start:i]) // 锁死 cap == len，防后续追加越界写穿隔壁槽位。
			}
		}
	}

	if status != 0 {
		c.W.SetStatus(status)
	}
}

// finish 是请求的统一收尾：写错误响应、提交预设状态、记一条访问日志。
// 取消引起的错误不写响应、记 499；其他错误照常写。c.panic 的中止路径不经过 finish。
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
	vals := [2]string{MIMEText, MIMEContentTypeNosniff}
	wh[HeaderContentType] = slices.Clip(vals[:1])
	wh[HeaderXContentTypeOptions] = vals[1:]
	c.W.WriteHeader(status)

	if _, e := c.W.WriteString(err.Error()); e != nil {
		c.LogWarn("mie: write error response", "error", e)
	}
}

// ======== Ctx 辅助方法 ========

func (c *Ctx) write[T any](p T) (err error) {
	_, err = c.W.write(p)
	return
}
