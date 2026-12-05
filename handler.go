package mie

import (
	"github.com/baagod/mie/internal/xtype"
)

// Handler 是框架内部执行的处理器形状：链元素与中间件。
type Handler func(c *Ctx) error

// HandlerFunc 是注册口使用的处理器形状：IN 由请求绑定，OUT 渲染为响应。
type HandlerFunc[IN, OUT any] func(c *Ctx, in IN) OUT

// ctxHandler 把 HandlerFunc 适配成链元素 Handler：绑定输入、调用处理器、按 OUT 静态分流输出。
func ctxHandler[IN, OUT any](h HandlerFunc[IN, OUT]) Handler {
	return func(c *Ctx) error {
		var in IN
		if !xtype.Is[IN, struct{}]() {
			if err := c.Bind(&in); err != nil {
				return err
			}
		}

		if xtype.Is[OUT, error]() {
			// OUT 精确为 error：值交回链，typed nil 先归零。
			err, _ := any(h(c, in)).(error)
			return nilErr(err)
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
