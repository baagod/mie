package mie

import "github.com/baagod/mie/internal/xtype"

// Handler 是框架内部执行的处理器形状：链元素与中间件。
type Handler func(c *Ctx) error

// HandlerFunc 是注册口使用的处理器形状：IN 由请求绑定，OUT 渲染为响应。
type HandlerFunc[IN, OUT any] func(c *Ctx, in IN) OUT

// handler 把 HandlerFunc 适配成链元素 Handler：绑定输入、调用处理器、渲染输出。
func handler[IN, OUT any](h HandlerFunc[IN, OUT]) Handler {
	noInput := xtype.Is[IN, struct{}]()
	isErr := xtype.Is[OUT, error]()

	return func(c *Ctx) error {
		var in IN
		if !noInput {
			if err := c.Bind(&in); err != nil {
				return err
			}
		}

		if isErr {
			// OUT 精确为 error：把值交回链，nil 与 typed nil 在交链前归零。
			err, _ := any(h(c, in)).(error)
			return nilErr(err)
		}

		return c.Send(h(c, in))
	}
}
