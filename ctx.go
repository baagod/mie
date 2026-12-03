package mie

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/baagod/mie/internal/bind"
)

// preallocBody 是 Content-Length 预分配的上限，超过就渐进读取：长度由客户端决定，不能据此预占大块内存。
const preallocBody = 4 << 10

// boundSlot 是 Bind 缓存槽：key 是 IN 的类型身份，同一 IN 每请求只解码一次。
type boundSlot struct {
	key reflect.Type
	val any
}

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
	store   map[any]any // 用户键值：只由 Set/Get 读写

	bound     []boundSlot // Bind 缓存：同一 IN 每请求只解码一次
	typed     []typedSlot // TypedRouter 上下文：每层一个
	body      reqBody
	form      bind.FormCache
	ip        string
	ct, ctRaw string // ContentType(true) 的解析结果及原始缓存
	sent      bool   // 本请求内是否已调用过 Send，用于 handler 层防双写
	sendErr   error  // Send 产生的错误，由框架在出口经 takeSendErr 统一接管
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

// release 清空上下文并归还池；调用方必须保证没有其他 goroutine 仍会访问 c——
// 流式响应或 Hijack 后继续写的处理器，归还后拿到的可能已是复用过的 Ctx。
func (c *Ctx) release() *Ctx {
	*c.W = ResponseWriter{}
	clear(c.store)
	clear(c.bound)
	clear(c.typed)
	*c = Ctx{W: c.W, store: c.store, bound: c.bound[:0], typed: c.typed[:0]}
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

	n := c.R.ContentLength
	maxBody := c.app.config.MaxBodyBytes
	fitsPrealloc := n > 0 && n <= preallocBody
	withinLimit := maxBody <= 0 || n <= maxBody

	if fitsPrealloc && withinLimit {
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

// IP 返回客户端 IP：未配置 Config.TrustedProxies 时取 RemoteAddr 主机部分；
// 配置后按规则校验可信代理并提取。
func (c *Ctx) IP() string {
	if c.ip == "" {
		c.ip = resolveIP(c.R, c.app.config.TrustedProxies)
	}
	return c.ip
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

// Send 立刻编码并写出 out，返回 T 的零值以匹配处理器签名 OUT；
// 处理器调用过 Send 后，返回值不再被编码（OUT = error 应返回 nil，写后再返错会追加错误文本）。
// 写出过程中的错误（如 406、编码失败）由框架在出口统一接管，不经返回值暴露。
func (c *Ctx) Send[T any](out T) (zero T) {
	c.sent = true
	c.sendErr = c.send(out)
	return
}

// takeSendErr 取出并清空 Send 暂存的错误，保证同一条发送错误只被消费一次，
// 避免残留到后续的 ErrorHandler 或 finish 中被重复处理。
func (c *Ctx) takeSendErr() (err error) {
	err = c.sendErr
	c.sendErr = nil
	return
}

// Send 输出 v：nil 只提交状态码、不写 body；类型化 nil 数据指针交给编码器（JSON 下是 null）。
// nil 载体（*Result）同样不写 body：指针载体的 isNil 断言在 Split 之前拦下。
// 格式按 As 声明的媒体、已设 Content-Type、Accept 决定，无法满足返回 406；错误交给 ErrorHandler。
func (c *Ctx) send(out any) (err error) {
	if out == nil {
		return
	}

	// Result 在状态码判定前拆包：错误先回链，数据才由状态码决定写不写。
	// sealed() 防止包外类型靠 Split 撞名冒充载体；isNil 只拦 nil 指针。
	var media string
	if r, ok := out.(splitter); ok {
		if n, ok := r.(interface{ isNil() bool }); ok && n.isNil() {
			return
		}
		if out, err = r.Split(); err != nil || out == nil {
			return
		}
		media = r.Media()
	}

	// 101 是唯一作为最终响应的 1xx；其余 1xx 只是中间响应，body 属于后续最终状态，不能跳。
	// 204/304 按 HTTP 不允许 body；跳过编码，避免 net/http 的 ErrBodyNotAllowed 被当成框架错误。
	switch c.W.StatusCode() {
	case http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusNotModified:
		return
	}

	if media == "" {
		// 处理器自己设了响应 Content-Type：它就是声明的格式，不再按 Accept 协商。
		if media = canonHeader(c.W.Header(), HeaderContentType); media == "" {
			// 要在任何 return 之前设：406 也要带，否则缓存会把一次 406 当成对所有 Accept 都成立。
			if wh := c.W.Header(); len(wh[HeaderVary]) == 0 {
				wh[HeaderVary] = varyAccept
			} else {
				wh[HeaderVary] = append(wh[HeaderVary], HeaderAccept)
			}
			accept := strings.Join(c.R.Header[HeaderAccept], ",") // Accept 允许多行，语义等于逗号合并。
			if media = negotiate(accept, mediaOf(out), c.app.config.Codecs.parsed); media == "" {
				return Status406NotAcceptable() // 唯一表示「没有可满足类型」的信号
			}
		}
	}

	if codec, ok := c.app.config.Codecs.lookup(media); ok {
		if codec.Encode != nil {
			b, err := codec.Encode(out)
			if err == nil {
				_, err = c.Type(media).W.Write(b)
			}
			return err
		}
	} else {
		switch x := out.(type) {
		case string:
			return c.Type(media).writeString(x)
		case []byte:
			return c.Type(media).writeBytes(x)
		default:
			// 只在这里看底层类型：编码器分支必须拿到原值，否则自定义 MarshalJSON 会被绕过。
			switch rv := reflect.ValueOf(out); {
			case rv.Kind() == reflect.String:
				return c.Type(media).writeString(rv.String())
			case rv.Type().AssignableTo(reflect.TypeFor[[]byte]()):
				return c.Type(media).writeBytes(rv.Bytes())
			}
		}
	}

	return errors.New("mie: no encoder for " + media)
}

// Bind 绑定 IN：body 按 Content-Type 解码（权重最低），再被位置来源覆盖。
// 中间件的结果按 IN 类型缓存给后续环节（值存副本、指针共享）；失败时 in 可能已被部分写入。
func (c *Ctx) Bind[IN any](in *IN) (err error) {
	inType := reflect.TypeFor[IN]()
	for _, s := range c.bound {
		if s.key == inType {
			*in = s.val.(IN)
			return
		}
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
		c.bound = append(c.bound, boundSlot{key: inType, val: *in})
	}

	return
}

// BindBody 按 Content-Type 解码 body；GET/HEAD 不读 body。
func (c *Ctx) BindBody[IN any](in *IN) (err error) {
	if c.R.Method == http.MethodGet || c.R.Method == http.MethodHead || c.R.ContentLength == 0 {
		return
	}

	ct := c.ContentType(true)
	if ct == MIMEFormURLEncoded || ct == MIMEMultipartForm {
		return
	}

	dec, ok := c.app.config.Codecs.decoder(ct)
	if !ok {
		return Status415UnsupportedMediaType()
	}

	var b []byte
	if b, err = c.Body(); err != nil {
		return fmt.Errorf("mie: bind body: %w", err)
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
		return errors.New("mie: next called after the end of the chain")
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
	if sendErr := c.takeSendErr(); err == nil {
		err = sendErr
	}

	// 客户端已取消，而且服务器没出错，才记 499。
	if c.IsCanceled() && (err == nil || errors.Is(err, context.Canceled)) {
		c.Status(Status499ClientClosedRequest)
	} else if err != nil {
		c.writeError(err) // 记录真实错误，不掩盖线上故障。
	}

	c.W.commit()
	c.logAccess(err, false)
}

// handlePanic 处理 ServeHTTP 的 defer 捕获的 panic。它先结束中间件链，
// 再把 panic 交给 RecoverHandler；响应未写出时按普通错误提交，已写出时中止连接。
func (c *Ctx) handlePanic(p any) {
	// 这里逃出的 panic（含 RecoverHandler 自己崩）也要留访问日志，
	// 否则请求会从日志里消失；记完按原值抛回交给 net/http 兜底。
	defer func() {
		if err := recover(); err != nil {
			c.logAccess(nil, true)
			panic(err)
		}
	}()

	// 链已终止：游标推到链尾，恢复后再调 Next() 会直接报错。
	if c.index = len(c.chain); p == http.ErrAbortHandler {
		panic(p) // 调用方要求中止连接，不写响应。
	}

	committed := c.W.written || c.W.hijacked
	err := c.app.config.RecoverHandler(c, NewPanic(c, p))
	if committed {
		// panic 前响应已发出，状态不可信：再写只会污染半截响应，按中止交给 net/http。
		panic(http.ErrAbortHandler)
	}

	c.finish(err)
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

func (c *Ctx) writeBytes(b []byte) (err error) {
	_, err = c.W.Write(b)
	return
}

func (c *Ctx) writeString(s string) (err error) {
	_, err = c.W.WriteString(s)
	return
}
