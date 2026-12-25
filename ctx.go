package mie

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"mime"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/baagod/mie/internal/bind"
)

// boundSlot 是 Bind 缓存槽：key 是 IN 的类型身份，同一 IN 每请求只解码一次。
type boundSlot struct {
	key reflect.Type
	val any
}

// reqBody 缓存 Body 读取结果（字节与错误同存，保证重复调用一致）：未读时 b 与 err 均为 nil；
// buf 跨请求复用（上限 preallocBody+1），pooled 表示 b 与 buf 共享底层数组，需留存时由 Body(true) 克隆脱离。
type reqBody struct {
	b, buf []byte
	err    error
	pooled bool
}

// Ctx 是一次请求的上下文，包装响应写入器与请求，并承载中间件游标。
// 由框架池化复用：只在本次请求内使用，不要跨 goroutine 共享，也不要带出请求生命周期。
type Ctx struct {
	// 公开 + 热路径核心（40 B，共占第 1 条缓存行）
	W     *ResponseWriter // 响应写入器
	R     *http.Request   // 本次请求；不复制、不改写
	app   *App
	route *route
	index int

	// 跨请求复用容器与缓存（与 release() 保留项一一对应）
	store map[any]any // 用户键值：只由 Set/Get 读写
	bound []boundSlot // Bind 缓存：同一 IN 每请求只解码一次
	typed []typedSlot // TypedRouter 上下文：每层一个
	body  reqBody
	form  bind.FormCache

	// 单请求懒计算 / 日志冷字段
	start   time.Time
	traceid string
	ip      string
	ct      string // ContentType(true) 的解析结果
	ctRaw   string // 上次解析用的原始头，头被改写时据此重解析
}

// newCtx 从池中取上下文（没有则新建），并装上本次请求。
func newCtx(w http.ResponseWriter, req *http.Request, a *App) (c *Ctx) {
	if c, _ = a.pool.Get().(*Ctx); c == nil {
		c = &Ctx{W: new(ResponseWriter)}
		c.form.Body = c.readBody
	}
	return c.reset(w, req, a)
}

// release 清空上下文并归还池；调用方必须保证没有其他 goroutine 仍会访问 c——
// 流式响应或 Hijack 后继续写的处理器，归还后拿到的可能已是复用过的 Ctx。
func (c *Ctx) release() *Ctx {
	// map 的 clear 会无条件调 runtime.mapclear，空时手动跳过；
	// slice 的 clear 编译器已内联 len == 0 守卫。
	if len(c.store) > 0 {
		clear(c.store)
	}
	clear(c.bound)
	clear(c.typed)

	*c.W = ResponseWriter{}
	*c = Ctx{
		W:     c.W,
		store: c.store,
		bound: c.bound[:0],
		typed: c.typed[:0],
		body:  reqBody{buf: c.body.buf}, // 回写时已保证 len==0 且 cap<=preallocBody+1
		form:  c.form.Reset(),
	}

	return c
}

// reset 给上下文装上本次请求的值；复用对象在归还时已由 release 清零。
func (c *Ctx) reset(w http.ResponseWriter, req *http.Request, a *App) *Ctx {
	if a.config.Logger.Handler() != slog.DiscardHandler {
		c.start = time.Now()
	}
	c.app = a
	c.index = -1
	c.W.w, c.R = w, req
	return c
}

// Bind 绑定 IN：body 按 Content-Type 解码（权重最低），再被位置来源覆盖。
// 中间件的结果按 IN 类型缓存给后续环节（值存副本、指针共享）；失败时 in 可能已被部分写入。
func (c *Ctx) Bind[IN any](in *IN) (err error) {
	if in == nil {
		return Status400BadRequest(bind.ErrNil.Error())
	}

	typeIn := reflect.TypeFor[IN]()
	for _, s := range c.bound {
		if s.key == typeIn {
			*in = s.val.(IN)
			return
		}
	}

	if err = c.BindBody(in); err != nil {
		return err
	}

	// 有位置来源（或未命中预规划）进 Decode 覆盖 body 并按需分配 *T；
	// 纯 body 路由跳过 Decode，但 GET / 空 body 跳过 BindBody 后，*T 仍需在此补分配。
	if p := c.route.plan(typeIn); p == nil || p.HasSources() {
		if err = bind.Decode(c.R, in, c.form.Type(c.ContentType(true)), p); err != nil {
			return c.bindErr(err)
		}
	} else if typeIn.Kind() == reflect.Pointer {
		bind.Deref(in)
	}

	if c.index < c.route.len()-1 {
		c.bound = append(c.bound, boundSlot{key: typeIn, val: *in})
	}

	return
}

// bindErr 把 bind.Decode 返回的错误映射为 HTTP 错误：
// 超限转 413、已有 *Error 与客户端取消/body 读错原样透传，其余按 400 处理。
func (c *Ctx) bindErr(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return Status413RequestEntityTooLarge()
	}
	if _, ok := errors.AsType[*Error](err); ok {
		return err
	}
	// 表单体在 bind.Decode 内读取：客户端取消（499）与 body 读错（500）原样透传，不当 400。
	if errors.Is(err, context.Canceled) || errors.Is(err, c.body.err) {
		return err
	}
	return Status400BadRequest(err.Error())
}

// BindBody 按 Content-Type 解码 body；GET/HEAD 不读 body。
func (c *Ctx) BindBody[IN any](in *IN) (err error) {
	if in == nil {
		return Status400BadRequest(bind.ErrNil.Error())
	}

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
	if b, err = c.readBody(); err != nil {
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
	if reflect.TypeFor[IN]().Kind() == reflect.Pointer {
		target = bind.Deref(in).Addr().Interface()
	}

	if err = dec(b, target); err != nil {
		if _, ok = errors.AsType[*Error](err); !ok {
			return Status400BadRequest("bind body: " + err.Error())
		}
	}

	return
}

// Body 返回请求体：首次调用读取并缓存，后续调用返回同一份结果（包括读取错误）。
// 默认可能复用内部缓冲，仅本次请求内有效；需跨请求留存时传 clone=true（池化缓冲才复制，独立分配的大包不重复拷贝）。
func (c *Ctx) Body(clone ...bool) (b []byte, err error) {
	b, err = c.readBody()
	if c.body.pooled && len(clone) > 0 && clone[0] {
		c.body.b = bytes.Clone(b)
		c.body.pooled = false
		b = c.body.b
	}
	return
}

// readBody 读取并缓存请求体，<= preallocBody 的定长请求复用 c.body.buf。
func (c *Ctx) readBody() (b []byte, err error) {
	if c.body.b != nil || c.body.err != nil {
		return c.body.b, c.body.err
	}

	n := c.R.ContentLength
	maxBody := c.app.config.MaxBodyBytes
	fitsPrealloc := n > 0 && n <= preallocBody
	withinLimit := maxBody <= 0 || n <= maxBody

	if fitsPrealloc && withinLimit {
		// 容量多留 1 字节，避免长度正好时在 EOF 读前多扩一次容。
		if need := int(n) + 1; cap(c.body.buf) >= need {
			b = c.body.buf[:0]
		} else {
			b = make([]byte, 0, need)
		}

		for m := 0; ; {
			if len(b) == cap(b) {
				b = append(b, 0)[:len(b)]
			}
			m, err = c.R.Body.Read(b[len(b):cap(b)])
			if b = b[:len(b)+m]; err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				break
			}
		}

		// 仅读取成功且未超上限时回写（防解压中间件把小包撑大后常驻池中）；
		// 若复用自 c.body.buf 且未扩容，即便中途读错也仍共享底层数组，标记 pooled 以便 Body(true) 克隆脱离。
		if err == nil && cap(b) <= preallocBody+1 {
			c.body.buf = b[:0]
			c.body.pooled = true
		} else if cap(b) == cap(c.body.buf) {
			c.body.pooled = true
		}
	} else {
		// 大包或 chunked 单独读取，不覆盖已预热的 c.body.buf。
		b, err = io.ReadAll(c.R.Body)
	}

	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			b, err = nil, Status413RequestEntityTooLarge("mie: request body too large")
			c.body.pooled = false
		}
	}

	c.body.b, c.body.err = b, err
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

// Path 返回请求的实际路径，如 /user/42。
func (c *Ctx) Path() string {
	return c.R.URL.Path
}

// Pattern 返回命中的路由模板，如 /user/{id}；未命中路由时为空串。
// HEAD 命中 GET 路由时 r.Pattern 仍是 "GET /user/{id}"，不能拿 c.R.Method 去剥。
func (c *Ctx) Pattern() (p string) {
	if p = c.R.Pattern; !strings.HasPrefix(p, "/") {
		if i := strings.IndexByte(p, ' '); i >= 0 {
			return p[i+1:]
		}
	}
	return
}

// Param 返回路径参数的值。
func (c *Ctx) Param(name string) string {
	return c.R.PathValue(name)
}

// Form 把同名参数解析成 T：先查 query，未命中再读 body（urlencoded 复用 c.Body 缓存，multipart 消费 c.R.Body），失败返回零值。
// 上传文件也走这条路径。
func (c *Ctx) Form[T any](name string) (v T) {
	v, _ = c.form.Type(c.ContentType(true)).Get[T](c.R, name)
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

// Type 设置 Content-Type 响应头。
func (c *Ctx) Type(value string) *Ctx {
	c.W.Header()[HeaderContentType] = []string{value}
	return c
}

// ContentType 返回 Content-Type 头；parsed 为 true 时返回解析后的媒体类型（不含参数）。
// 解析结果按原始头缓存，头被改写时会重新解析。
func (c *Ctx) ContentType(parsed ...bool) string {
	if len(parsed) == 0 || !parsed[0] {
		return canonHeader(c.R.Header, HeaderContentType)
	}

	if ct := canonHeader(c.R.Header, HeaderContentType); ct != c.ctRaw {
		c.ctRaw, c.ct = ct, ""
		// 已知裸媒体免调 mime.ParseMediaType（后者无条件建参数 map）。
		switch ct {
		case MIMEFormURLEncoded, MIMEMultipartForm,
			MIMEJSON, MIMEXML, MIMETOML, MIMEYAML,
			MIMEMsgpack, MIMEProtobuf, MIMECBOR, MIMEBSON:
			c.ct = ct
		default:
			if mt, _, err := mime.ParseMediaType(ct); err == nil {
				c.ct = mt
			}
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

// Next 把游标推进到下一个链元素并调用它；越过链尾后再调用返回错误。
func (c *Ctx) Next() (err error) {
	c.index++
	if h := c.route.at(c.index); h != nil {
		if err = h(c); err != nil {
			c.index = c.route.len() // 错误之后链不可恢复
		}
		return
	}
	return errors.New("mie: next called after the end of the chain")
}

// IsCanceled 判断请求是否因客户端取消而结束；不覆盖 deadline 超时。
func (c *Ctx) IsCanceled() bool { return errors.Is(c.R.Context().Err(), context.Canceled) }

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

// noMatchTail 是未匹配中间件链的固定尾节点：仅当全部根中间件均调用 c.Next() 且响应未提交时，
// 恢复 404/405 状态码与响应头，并交由 NoMatchHandler 或按原生 404/405 契约写出。
func (c *Ctx) noMatchTail() (err error) {
	if c.W.committed() { // 前置中间件已写出响应体或提交状态码时不再覆盖
		return
	}

	mux := &c.W.mux
	wh, code := c.W.Header(), http.StatusNotFound // 默认按 404 回落

	if allow := mux.allow; len(allow) > 0 { // 非空说明 ServeMux 原本判定为 405
		code = http.StatusMethodNotAllowed
		if _, ok := wh[HeaderAllow]; !ok { // 根中间件未预设 Allow 时写回暂存切片（零分配）
			wh[HeaderAllow] = allow
		}
	}

	if h := c.app.config.NoMatchHandler; h != nil { // 配了自定义未匹配钩子：未预设时零分配写回暂存默认头
		if _, ok := wh[HeaderContentType]; !ok {
			wh[HeaderContentType] = mux.ct
		}
		if _, ok := wh[HeaderXContentTypeOptions]; !ok {
			wh[HeaderXContentTypeOptions] = mux.nosniff
		}
		c.W.status = code
		if e := h(c); e != nil {
			mux.noMatchErr = e // 独立通道直达 finish，不回流根中间件与 ErrorHandler。
		}
		return
	}

	// 按 http.Error / http.NotFound 契约直接写出原生 404/405：
	// 清掉根中间件可能预设的 Content-Length，复用 ServeMux 暂存头切片与固定正文，避免二次分配。
	delete(wh, HeaderContentLength)
	wh[HeaderContentType] = mux.ct
	wh[HeaderXContentTypeOptions] = mux.nosniff
	if c.W.WriteHeader(code); code == http.StatusMethodNotAllowed {
		_, _ = c.W.Write(body405)
	} else {
		_, _ = c.W.Write(body404)
	}

	return
}

// panic 处理 ServeHTTP 的 defer 捕获的 panic。它先结束中间件链，
// 再把 panic 交给 RecoverHandler；响应未写出时按普通错误提交，已写出时中止连接。
func (c *Ctx) panic(p any) {
	// 这里逃出的 panic（含 RecoverHandler 自己崩）也要留访问日志，否则请求会从日志里消失；
	// 访问日志保留最初的 p，再把新的 panic 按原值抛回交给 net/http 兜底。
	defer func() {
		if err := recover(); err != nil {
			c.logAccess(fmt.Errorf("panic: %v", p), true)
			panic(err)
		}
	}()

	// 链已终止：游标推到链尾，恢复后再调 Next() 会直接报错。
	if c.index = c.route.len(); p == http.ErrAbortHandler {
		panic(p) // 调用方要求中止连接，不写响应。
	}

	// 调 RecoverHandler 前先记 committed：它自己也可能写响应，事后分不清是否 panic 前已提交。
	committed := c.W.committed()
	if !committed {
		// 按头名清掉表示层、缓存、Cookie 与重定向头；不区分设置方，中间件预设的同名头也会清，保留其余头及原状态码。
		wh := c.W.Header()
		clearStaleHeaders(wh)
		delete(wh, HeaderLocation)
		delete(wh, HeaderSetCookie)
	}

	err := c.app.config.RecoverHandler(c, NewPanic(c, p))
	if committed {
		// panic 前响应已发出，状态不可信：再写只会污染半截响应，按中止交给 net/http。
		panic(http.ErrAbortHandler)
	}

	c.finish(err)
}
