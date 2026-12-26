package mie

import (
	"io/fs"
	"net/http"

	"github.com/baagod/mie/internal/xhttp"
	"reflect"
)

// TypedHandler 是 typed 面的处理器形状：第一个参数是应用上下文 C，IN 由请求绑定，OUT 渲染为响应。
// 与 HandlerFunc 只差第一个参数由 *Ctx 换成 C，这两种处理器不能互相替换。
type TypedHandler[C, IN, OUT any] func(C, IN) OUT

// typedSlot 是 TypedRouter 上下文槽：key 是层实例身份，每个 Router.WithContext 一次 new(int)。
type typedSlot struct {
	key *int
	val any
}

// TypedRouter 是带应用上下文的注册面：处理器的第一个参数是 C，而不是 *Ctx。
// 它是 Router 的快照：Use、Group、WithContext 都只影响自身。
type TypedRouter[C any] struct {
	r       *Router
	key     *int
	factory func(*Ctx) C
}

// WithContext 在 C 之上派生更具体的上下文 *D（D 需直接或经 C 指针嵌入 *Ctx）。
// 工厂错误在首次请求时 panic，由 recoverer 接住。
func (r *TypedRouter[C]) WithContext[D mieCtxCarrier](factory func(C) *D) *TypedRouter[*D] {
	if factory == nil {
		panic("mie: WithContext requires a non-nil factory")
	}
	parent, key := r.factory, r.key
	return r.r.WithContext(func(c *Ctx) *D {
		return factory(typedContext(c, key, parent))
	})
}

// Use 追加中间件，只影响之后注册的路由；中间件必须调用 c.Next() 推进链。
// 两种形状：func(*Ctx, IN) 直接进链，不构造 C；func(P, IN) 在本位置构造 C 后调用。
// 其余形状在注册期 panic。
func (r *TypedRouter[C]) Use[P, IN, OUT any](m func(P, IN) OUT) *TypedRouter[C] {
	switch h := any(m).(type) {
	case func(*Ctx, IN) OUT:
		r.r.Use(h)
	case func(C, IN) OUT:
		r.r.Use(typedHandler(r.key, r.factory, h))
	default:
		panic("mie: Use: want a middleware on *Ctx or " + reflect.TypeFor[C]().String())
	}
	return r
}

// Group 返回带前缀的子注册面，工厂与缓存键跟随。
func (r *TypedRouter[C]) Group(prefix string) *TypedRouter[C] {
	return &TypedRouter[C]{r: r.r.Group(prefix), factory: r.factory, key: r.key}
}

// Get 注册 GET 路由
func (r *TypedRouter[C]) Get[IN, OUT any](pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	return r.Handle(http.MethodGet, pattern, h)
}

// Post 注册 POST 路由
func (r *TypedRouter[C]) Post[IN, OUT any](pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	return r.Handle(http.MethodPost, pattern, h)
}

// Put 注册 PUT 路由
func (r *TypedRouter[C]) Put[IN, OUT any](pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	return r.Handle(http.MethodPut, pattern, h)
}

// Patch 注册 PATCH 路由
func (r *TypedRouter[C]) Patch[IN, OUT any](pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	return r.Handle(http.MethodPatch, pattern, h)
}

// Delete 注册 DELETE 路由
func (r *TypedRouter[C]) Delete[IN, OUT any](pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	return r.Handle(http.MethodDelete, pattern, h)
}

// Query 注册 QUERY 路由（RFC 10008）
func (r *TypedRouter[C]) Query[IN, OUT any](pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	return r.Handle(xhttp.MethodQuery, pattern, h)
}

// Handle 注册任意方法：六个动词之外的（PROPFIND 这类）走这里
func (r *TypedRouter[C]) Handle[IN, OUT any](method, pattern string, h TypedHandler[C, IN, OUT]) *TypedRouter[C] {
	r.r.Handle(method, pattern, typedHandler(r.key, r.factory, h))
	return r
}

// Static 挂静态目录或单个文件，规则同 Router.Static。
func (r *TypedRouter[C]) Static(pattern string, fsys fs.FS, file string, cfg ...StaticConfig) *TypedRouter[C] {
	r.r.Static(pattern, fsys, file, cfg...)
	return r
}

// typedContext 取本次请求的 C：首次用到时由 factory 构造并缓存，整条请求链共享同一实例。
func typedContext[C any](c *Ctx, key *int, factory func(*Ctx) C) C {
	for _, s := range c.typed {
		if s.key == key {
			return s.val.(C)
		}
	}
	tc := factory(c)
	c.typed = append(c.typed, typedSlot{key: key, val: tc})
	return tc
}
