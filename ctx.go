package mie

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/baagod/mie/render"
	"io"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/baagod/mie/internal/bind"
)

// preallocBody 是按 Content-Length 预分配容量的上限：不超过它时按声明值预分配再读到 EOF，
// 超过时退回 io.ReadAll 的渐进增长。上限同时限制放大倍数：声明长度由客户端决定，
// 停滞连接不发送 body 也会先占住这份内存，取值须远小于默认的 MaxBodyBytes。
const preallocBody = 4 << 10

type (
	// bindKey 是 store 中缓存已绑定 IN 的键；按 IN 类型分别缓存
	bindKey[IN any] struct{}
)

// reqBody 缓存 Body 的读取结果：字节与错误一起保存，保证重复调用语义一致。
// 零值（b == nil 且 err == nil）表示还没读过；读取结束时两者至少有一个非 nil。
type reqBody struct {
	b   []byte
	err error
}

// Ctx 是一次请求的上下文，包装响应写入器与请求，并承载中间件游标。
// 由框架池化复用：只在本次请求内使用，不要跨 goroutine 共享，也不要带出请求生命周期。
type Ctx struct {
	W *ResponseWriter // 响应写入器
	R *http.Request   // 本次请求；不复制、不改写

	app     *App
	chain   []Handler
	index   int
	traceid string
	start   time.Time
	store   map[any]any // 请求级键值：Bind 缓存与 Set 写入的值

	body  reqBody
	form  bind.FormCache
	ct    string // ContentType(true) 的解析结果
	ctRaw string // 上次解析用的原始头，头被改写时据此重解析
}

// newCtx 从池中取上下文（没有则新建），并装上本次请求。
func newCtx(w http.ResponseWriter, req *http.Request, a *App) *Ctx {
	c, _ := a.pool.Get().(*Ctx)
	if c == nil {
		c = &Ctx{W: new(ResponseWriter)}
	}
	c.reset(w, req, a)
	return c
}

// release 把上下文清成零值并返回自身，供归还池使用。
// 只有确认没有其他 goroutine 仍持有 c 时才能调用：流式响应、Hijack 后继续写、
// 超时后仍在运行的处理器都会在归还后继续访问它，此时应标记 abandoned，
// 等最后一个使用者结束后再释放。
func (c *Ctx) release() *Ctx {
	*c.W = ResponseWriter{}
	*c = Ctx{W: c.W, store: c.store}
	clear(c.store)
	return c
}

// reset 给上下文装上本次请求的值；复用对象在归还时已由 release 清零。
func (c *Ctx) reset(w http.ResponseWriter, req *http.Request, a *App) {
	c.app = a
	c.index = -1
	c.start = time.Now()
	c.R = req
	c.W.w = w
}

// Body 返回请求体：首次调用读取并缓存，后续调用返回同一份结果（包括读取错误）。
func (c *Ctx) Body() (b []byte, err error) {
	if c.body.b != nil || c.body.err != nil {
		return c.body.b, c.body.err
	}

	maxBody := c.app.config.MaxBodyBytes
	if n := c.R.ContentLength; n > 0 && n <= preallocBody && (maxBody <= 0 || n <= maxBody) {
		// 按声明的长度预分配容量，读到 EOF 为止。
		// 容量留 1 字节余量，让「长度正好」的常见情况在 EOF 处不再扩容。
		for b = make([]byte, 0, n+1); ; {
			if len(b) == cap(b) {
				b = append(b, 0)[:len(b)]
			}
			var m int
			m, err = c.R.Body.Read(b[len(b):cap(b)])
			if b = b[:len(b)+m]; err != nil {
				if err == io.EOF {
					err = nil
				}
				break
			}
		}
	} else {
		b, err = io.ReadAll(c.R.Body)
	}

	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			b, err = nil, Status413RequestEntityTooLarge("mie: request body too large")
		}
	}

	c.body = reqBody{b: b, err: err}
	return
}

// Set 把请求级键值写入 Ctx 的容器，不替换 c.R；c.R.Context() 里读不到这些值。
func (c *Ctx) Set(key, value any) *Ctx {
	if c.store == nil {
		c.store = map[any]any{}
	}
	c.store[key] = value
	return c
}

// Get 读取 Set 存入的值；没有或类型不符时回退请求 context，仍不符返回零值。
func (c *Ctx) Get[T any](key any) (v T) {
	if raw, ok := c.store[key].(T); ok {
		return raw
	}
	v, _ = c.Value(key).(T)
	return v
}

// SetTraceID 覆盖当前请求的追踪 ID；默认由框架生成，中间件可按自己的格式设置。
func (c *Ctx) SetTraceID(id string) {
	c.traceid = id
}

// TraceID 返回当前请求的追踪 ID
func (c *Ctx) TraceID() string {
	if c.traceid == "" {
		var b [16]byte
		binary.LittleEndian.PutUint64(b[:8], rand.Uint64())
		binary.LittleEndian.PutUint64(b[8:], rand.Uint64())
		c.traceid = hex.EncodeToString(b[:])
	}
	return c.traceid
}

// IsCanceled 判断请求是否因客户端取消而结束；不覆盖 deadline 超时。
func (c *Ctx) IsCanceled() bool { return errors.Is(c.R.Context().Err(), context.Canceled) }

// Path 返回请求的实际路径，如 /user/42。
func (c *Ctx) Path() string {
	return c.R.URL.Path
}

// Pattern 返回命中的路由模板，如 /user/{id}；未命中路由时为空串。
// HEAD 命中 GET 路由时 r.Pattern 仍是 "GET /user/{id}"，不能拿 c.R.Method 去剥。
func (c *Ctx) Pattern() (p string) {
	if p = c.R.Pattern; !strings.HasPrefix(p, "/") {
		if _, rest, ok := strings.Cut(p, " "); ok {
			return rest
		}
	}
	return
}

// Param 返回路径参数的值。
func (c *Ctx) Param(name string) string {
	return c.R.PathValue(name)
}

// Form 把同名参数解析成 T：先查 query，未命中再读 body（会消费 c.R.Body），失败返回零值。
// 上传文件也走这条路径；支持的 T 与多值规则见 docs/design-handler.md。
func (c *Ctx) Form[T any](name string) (v T) {
	v, _ = c.form.ContentType(c.ContentType(true)).Get[T](c.R, name)
	return
}

// RemoteIP 取 RemoteAddr 的主机部分；解析失败时返回原值。
func (c *Ctx) RemoteIP() string {
	if host, _, err := net.SplitHostPort(c.R.RemoteAddr); err == nil {
		return host
	}
	return c.R.RemoteAddr
}

// Header 设置响应头，返回 Ctx 以便链式调用。
func (c *Ctx) Header(name, value string) *Ctx {
	c.W.Header().Set(name, value)
	return c
}

// HeaderGet 读取请求头；为空时返回第一个默认值。
func (c *Ctx) HeaderGet(name string, or ...string) string {
	h := c.R.Header.Get(name)
	if h == "" && len(or) > 0 {
		h = or[0]
	}
	return h
}

// Type 设置 Content-Type 响应头。内置媒体写入的是共享切片，
// 拿到 Header() 后要整体替换，不要就地改它的元素。
func (c *Ctx) Type(value string) *Ctx {
	c.W.Header()[HeaderContentType] = mediaHeader(value)
	return c
}

// ContentType 返回 Content-Type 头；parsed 为 true 时返回解析后的媒体类型（不含参数）。
// 解析结果按原始头缓存，头被改写时会重新解析。
func (c *Ctx) ContentType(parsed ...bool) string {
	if len(parsed) == 0 || !parsed[0] {
		return canonHeader(c.R.Header, HeaderContentType)
	}

	if ct := canonHeader(c.R.Header, HeaderContentType); ct != c.ctRaw {
		c.ctRaw, c.ct = ct, ct
		// ct 不在编码表里才解析，因为 ParseMediaType 会无条件创建一个参数 map。
		if _, ok := c.app.config.Codecs.entries[ct]; !ok {
			c.ct, _, _ = mime.ParseMediaType(ct)
		}
	}

	return c.ct
}

// Status 预设响应状态码，返回 Ctx 以便链式调用。
// 1xx 立即写出；其余状态码在首次写 body 或请求收尾时提交。
func (c *Ctx) Status(code int) *Ctx {
	c.W.SetStatus(code)
	return c
}

// StatusCode 返回将要写出的状态码；未设置且未 Hijack 时为 200，Hijack 后为 0。
func (c *Ctx) StatusCode() int {
	return c.W.StatusCode()
}

// Send 输出 v：nil 表示没有 body，只提交状态码；类型化 nil 指针交给编码器，JSON 下写出 null（`*Result` 的 nil 与 `*Error` 的 nil 除外，它们表示不写 body）。
// render.Formatted 显式声明格式，必须有对应编码器；处理器事先设了 Content-Type 时以它为准；
// 裸值按 Accept 从已注册格式里选（默认 JSON，可用 Codecs.Order 改），没有编码器时 string/[]byte 按原字节写出。
// 无法满足时 406；提交由请求收尾负责，返回的错误交给 ErrorHandler。
func (c *Ctx) Send(v any) (err error) {
	if v == nil {
		return
	}

	// error 交给链：handler 把它返回，最终由 ErrorHandler 写出。
	// 装箱后的 typed nil 指针是“没有错误”，先归一再交链，否则 ErrorHandler 里可能对 nil 调方法。
	if err, _ = v.(error); err != nil {
		return nilErr(err)
	}

	// Result 在状态码判定之前拆包：错误先交回链，数据才轮到状态码决定要不要写。
	if r, ok := v.(interface{ Split() (any, error) }); ok {
		// Split 是值接收者，nil 指针直接调用会 panic，先认出零值。
		if n, ok := r.(interface{ isNil() bool }); ok && n.isNil() {
			return
		}
		if v, err = r.Split(); err != nil || v == nil {
			return
		}
	}

	// 101 是唯一作为最终响应的 1xx；其余 1xx 只是中间响应，body 属于后续最终状态，不能跳。
	// 204/304 按 HTTP 不允许 body；跳过编码，避免 net/http 的 ErrBodyNotAllowed 被当成框架错误。
	switch c.W.StatusCode() {
	case http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusNotModified:
		return
	}

	if r, ok := v.(render.Formatted); ok {
		media, value := r.Format()
		return c.sendFormat(value, media, false) // 显式格式覆盖 Accept，不设 Vary。
	}

	// 处理器自己设了响应 Content-Type：它就是声明的格式，不再按 Accept 协商。
	media := canonHeader(c.W.Header(), HeaderContentType)
	if media == "" {
		// 要在任何 return 之前设：406 也要带，否则缓存会把一次 406 当成对所有 Accept 都成立。
		if wh := c.W.Header(); len(wh[HeaderVary]) == 0 {
			wh[HeaderVary] = varyAccept
		} else {
			wh[HeaderVary] = append(wh[HeaderVary], HeaderAccept)
		}
		if media = negotiate(canonHeader(c.R.Header, HeaderAccept), mediaOf(v), c.app.config.Codecs.parsed); media == "" {
			return Status406NotAcceptable() // 唯一表示「没有可满足类型」的信号
		}
	}

	return c.sendFormat(v, media, true)
}

// Bind 绑定 IN：先按 Content-Type 解码 body（权重最低），再由位置来源覆盖。结果只在链上还有后续环节时缓存
// （中间件），处理器是最后一环，它再 Bind 读当前请求，中间件写过的缓存它仍读到。缓存按 IN 类型存一份：
// 值存副本，中间件改自己的参数不会传下去；指针存指针，整条链共享同一对象。失败时 in 可能已被部分写入，以 err 为准。
func (c *Ctx) Bind[IN any](in *IN) (err error) {
	if v, ok := c.store[bindKey[IN]{}]; ok {
		*in = v.(IN)
		return
	}

	if err = c.BindBody(in); err != nil {
		return err
	}

	if err = bind.Decode(c.R, in, c.form.ContentType(c.ContentType(true))); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return Status413RequestEntityTooLarge()
		}
		return Status400BadRequest(err.Error())
	}

	if c.index < len(c.chain)-1 {
		c.Set(bindKey[IN]{}, *in)
	}

	return
}

// BindBody 按 Content-Type 解码 body；GET/HEAD 不读 body。
func (c *Ctx) BindBody[IN any](in *IN) (err error) {
	if c.R.Method == http.MethodGet || c.R.Method == http.MethodHead || c.R.ContentLength == 0 {
		return
	}

	ct := c.ContentType(true)
	if ct == MIMEFormUrlencoded || ct == MIMEMultipartForm {
		return
	}

	dec, ok := c.app.config.Codecs.decoder(ct)
	if !ok {
		return Status415UnsupportedMediaType()
	}

	var b []byte
	if b, err = c.Body(); err != nil {
		return fmt.Errorf("bind body: %w", err)
	}

	// chunked 请求的 ContentLength 是 -1，早退判断拦不住零字节 body；
	// 读完为空视同无 body，不交给解码器。
	if len(b) == 0 {
		return
	}

	// IN 为指针时 in 是 **T，而解码器只该收到可写的 *T：先分配内层指针再脱一层；
	// 值类型 IN 的 in 已是 *T，原样传入。
	var target any = in
	if rv := reflect.ValueOf(in).Elem(); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			rv.Set(reflect.New(rv.Type().Elem()))
		}
		target = rv.Interface()
	}

	if err = dec(b, target); err != nil {
		if _, ok = errors.AsType[*Error](err); !ok {
			return Status400BadRequest("bind body: " + err.Error())
		}
	}

	return
}

// Next 把游标推进到下一个链元素并调用它；越过链尾后再调用返回错误。
func (c *Ctx) Next() (err error) {
	c.index++
	if c.index >= len(c.chain) {
		return errors.New("mie: Next called after the end of the chain")
	}
	if err = c.chain[c.index](c); err != nil {
		c.index = len(c.chain) // 错误之后链不可恢复
	}
	return
}

// Deadline 转发请求 context 的截止时间。
func (c *Ctx) Deadline() (time.Time, bool) { return c.R.Context().Deadline() }

// Done 返回请求 context 的取消信号。
func (c *Ctx) Done() <-chan struct{} { return c.R.Context().Done() }

// Err 返回请求 context 的错误。
func (c *Ctx) Err() error { return c.R.Context().Err() }

// Value 实现 context.Context：只读请求 context，不暴露 Ctx 容器。
func (c *Ctx) Value(key any) any {
	return c.R.Context().Value(key)
}

// finish 是请求的统一收尾：写错误响应、提交预设状态、记一条访问日志。
// 取消引起的错误不写响应、记 499；其他错误照常写。handlePanic 的中止路径不经过 finish。
func (c *Ctx) finish(err error) {
	c.index = len(c.chain) // 请求终态：链不再推进
	err = nilErr(err)

	// 客户端已取消，而且服务器没出错，才记 499。
	if c.IsCanceled() && (err == nil || errors.Is(err, context.Canceled)) {
		c.Status(Status499ClientClosedRequest)
	} else if err != nil {
		c.writeError(err) // 记录真实错误，不掩盖线上故障。
	}

	c.W.commit()
	c.logAccess(err, false)
}

// sendFormat 用 media 的编码器编码 v；没有编码器时，raw 允许 string/[]byte 原样写出，其余报错。
func (c *Ctx) sendFormat(v any, media string, raw bool) error {
	if enc, ok := c.app.config.Codecs.encoder(media); ok {
		b, err := enc(v)
		if err == nil {
			_, err = c.Type(media).W.Write(b)
		}
		return err
	}

	if raw {
		switch x := v.(type) {
		case string:
			return c.Type(media).writeString(x)
		case []byte:
			return c.Type(media).writeBytes(x)
		}
	}

	return errors.New("mie: no encoder for " + media)
}

// writeError 是所有错误响应的唯一出口。
// 未提交时错误体固定为 text/plain + nosniff，避免错误文本按调用方设置的 HTML/JSON 等类型解释；
// 已提交时状态码与 Content-Type 不再改变，错误文本追加到 body 末尾。
// 调用前 err 必须已由 nilErr 归一：唯一调用点 finish 保证了这一点。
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
		wh := c.W.Header()
		wh[HeaderContentType] = mediaPlainUTF8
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

func (c *Ctx) writeBytes(b []byte) (err error) {
	_, err = c.W.Write(b)
	return
}

func (c *Ctx) writeString(s string) (err error) {
	_, err = c.W.WriteString(s)
	return
}
