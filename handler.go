package mie

import (
	"reflect"
	"sync"

	"github.com/baagod/mie/internal/xtype"
)

const (
	preallocBody = 4 << 10 // Content-Length 预分配上限，超过则渐进读取
	maxPooledIN  = 4 << 10 // IN 值池化上限，超过则每请求分配
)

// Handler 是框架内部执行的处理器形状：链元素与中间件。
type Handler func(c *Ctx) error

// HandlerFunc 是注册口使用的处理器形状：IN 由请求绑定，OUT 渲染为响应。
type HandlerFunc[IN, OUT any] func(c *Ctx, in IN) OUT

// ctxHandler 把 HandlerFunc 适配成链元素 Handler：绑定输入、调用处理器、按 OUT 静态分流输出。
func ctxHandler[IN, OUT any](h HandlerFunc[IN, OUT]) Handler {
	var pool *sync.Pool
	t := reflect.TypeFor[IN]()
	if size := t.Size(); t.Kind() == reflect.Struct && size > 0 && size <= maxPooledIN {
		pool = &sync.Pool{New: func() any { return new(IN) }}
	}

	out := reflect.TypeFor[OUT]()
	isErr := out == reflect.TypeFor[*Error]() || (out.Kind() == reflect.Interface && out.Implements(reflect.TypeFor[error]()))

	return func(c *Ctx) error {
		var in IN
		if pool != nil {
			p := pool.Get().(*IN)
			err := c.Bind(p)
			in, *p = *p, in // in 此时为零值，一行同时拷贝并清零 *p
			// put(p) 不用 defer：Bind panic 时直接丢弃脏对象，且免热路径 defer 开销。
			if pool.Put(p); err != nil {
				return err
			}
		} else if !xtype.Is[IN, struct{}]() {
			var tmp IN // 作用域隔离在 else 内，避免池化路径上的 in 逃逸
			if err := c.Bind(&tmp); err != nil {
				return err
			}
			in = tmp
		}

		if isErr {
			err, _ := any(h(c, in)).(error)
			return nilErr(err) // 值交回链前 typed nil 先归零
		}

		return c.send(h(c, in))
	}
}

// typedHandler 把应用签名的处理器包成普通处理器：C 由工厂构造并缓存，IN 用绑定好的那份。
// 缓存键是这一层 TypedRouter 独有的 key，整条请求链共享同一实例。
func typedHandler[C any, IN, OUT any](key *int, factory func(*Ctx) C, h TypedHandler[C, IN, OUT]) HandlerFunc[IN, OUT] {
	if h == nil {
		panic("mie: TypedHandler must not be nil")
	}
	return func(c *Ctx, in IN) OUT {
		return h(typedContext(c, key, factory), in)
	}
}
