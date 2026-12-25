# mie 未匹配请求中间件执行设计

`mie` 将未命中路由的请求（404、405 及未注册方法的预检请求）纳入根 `App.Use` 中间件链执行，同时保持 `Router.Group` 中间件仅在命中组内具体路由时触发，并在注册期禁止根 `App.Use` 声明非空 `IN` 绑定。实现分布在 `app.go`、`ctx.go`、`router.go` 与 `write.go`，行为由 `app_nomatch_test.go` 与 `app_nomatch_middleware_test.go` 锁定；处理器签名与 `OUT` 分流契约见 [design-handler.md](design-handler.md)，错误出口与 panic 恢复见 [design-error.md](design-error.md)。

## 文件分工

| 文件 | 职责 | 入口符号 |
| :--- | :--- | :--- |
| `router.go` | 拒绝根 `App.Use` 的非 `struct{}` 输入并在注册期预拼未匹配链 | `Router.Use`、`App.noMatch` |
| `write.go` | 在 `ServeMux` 边界截获原生 404/405 状态码并吞掉默认错误体 | `muxState`、`ResponseWriter.WriteHeader`、`ResponseWriter.write` |
| `app.go` | 清理原生 404/405 响应头并派发未匹配链或 `NoMatchHandler` | `App.ServeHTTP` |
| `ctx.go` | 在全部根中间件放行后恢复状态码与 `Allow` 头并完成未匹配收尾 | `Ctx.noMatchTail` |
| `app_nomatch_middleware_test.go` | 覆盖根中间件执行顺序、分组隔离、提前截断、错误出口、panic 与基准测试 | `TestNoMatch*`、`BenchmarkNoMatchMiddleware` |

## 职责边界与注册约束

`app.Use` 服务于应用级横切关注点（访问日志、链路追踪、限流、全局安全头、跨源预检拦截），对命中路由与未匹配请求统一生效。`group.Use` 服务于业务分组（鉴权查库、租户加载、强类型输入绑定），未匹配请求跳过所有分组中间件，防止 404/405 扫描流量穿透业务分组。

`router.go:54-82` 的 `Router.Use` 在 `r == r.app.Router` 时强制要求类型参数 `IN` 为 `struct{}`，传入任何非空类型在注册期直接 panic。这一约束消除未匹配路径触发自动 `c.Bind` 解码请求体的攻击面，也避免中间件挂在根 `App` 上却在未匹配请求中被静默跳过。

每次向根 `App` 追加中间件时，`Router.Use` 在 `router.go:76-79` 同步构建只读 `r.app.noMatch`：

```go
if r.mws = append(r.mws, handlerFn(m)); r == r.app.Router {
	r.app.noMatch = &route{chain: append(slices.Clip(r.mws), (*Ctx).noMatchTail)}
}
```

`slices.Clip(r.mws)` 切断多余容量，避免后续 `r.Use` 覆写已生成的链切片。尾节点 `(*Ctx).noMatchTail` 是方法表达式，编译期生成静态函数值，不绑定接收者实例，也不捕获请求级变量。

## 状态交接与执行流程

`http.ServeMux` 只将 `http.ResponseWriter` 传给已注册路由闭包，`write.go:12-20` 通过 `ResponseWriter.mux`（`muxState`，104 B）穿过这层边界，不在 `Ctx` 上新增字段。

| 字段 | 类型 | 作用 |
| :--- | :--- | :--- |
| `route` | `*route` | 命中路由时由注册闭包写入，`App.ServeHTTP` 据此派发 |
| `allow` | `[]string` | 未匹配进入中间件链前暂存 405 原生 `Allow` 切片；空表示 404，非空表示 405 |
| `ct` | `[]string` | 未匹配进入中间件链前暂存原生 `Content-Type` 切片，避免落底重建分配 |
| `nosniff` | `[]string` | 未匹配进入中间件链前暂存原生 `X-Content-Type-Options` 切片，避免落底重建分配 |
| `noMatchErr` | `error` | 链尾 `NoMatchHandler` 返回的错误，独立直达 `finish`，不经过 `ErrorHandler` |
| `intercept` | `bool` | 进入 `ServeMux` 前置位，指示 `WriteHeader` 拦截原生 404/405 |
| `noMatch` | `bool` | 截获 404/405 后置位，吞掉默认错误体并通知 `App.ServeHTTP` 走未匹配分支 |

单次请求的流转按以下顺序执行：

1. `App.ServeHTTP`（`app.go:131`）在配置了 `NoMatchHandler` 或存在根中间件时置位 `c.W.mux.intercept`，随后调用 `a.mux.ServeHTTP(c.W, c.R)`。
2. 当请求未命中路由或方法不匹配时，`ServeMux` 调用 `http.Error` 写入 404 或 405。`ResponseWriter.WriteHeader`（`write.go:80-84`）在 `m.intercept` 为真时清除 `m.intercept`、置位 `m.noMatch`、记录 `w.status` 并直接返回；随后的默认错误体在 `ResponseWriter.write`（`write.go:187-189`）中被丢弃。
3. 退出 `ServeMux` 后，`App.ServeHTTP`（`app.go:134-136`）取 `mux := &c.W.mux` 指针，读取 `noMatch` 后以 `c.route, *mux = mux.route, muxState{}` 同步带出命中路由并整块清零交接区。
4. 当 `noMatch` 为真时，`App.ServeHTTP`（`app.go:140-155`）分两条路径处理。无根中间件但配置了 `NoMatchHandler` 时保留原生头与状态码，直接执行 `err = cfg.NoMatchHandler(c)`。存在根中间件时，405 额外暂存并删除 `Allow`，同时将 `ServeMux` 为本次请求分配的 `Content-Type` 与 `X-Content-Type-Options` 切片经 `mux` 暂存到 `mux.ct`/`mux.nosniff` 后从响应头删除，将 `c.W.status` 归零，再把 `c.route` 指向预拼的 `a.noMatch`。
5. `App.ServeHTTP`（`app.go:157-167`）与命中路由共用统一的 `if c.route != nil` 出口执行 `c.Next()`。中间件提前返回且未调用 `c.Next()` 时，响应保持干净头集合且不触发底部 404/405（由 `TestNoMatchMiddlewareCleanEntryAndEarlyIntercept` 锁定）。
6. 全部根中间件均调用 `c.Next()` 后，链路落入 `Ctx.noMatchTail`（`ctx.go:432-473`）。若 `c.W.committed()` 已为真则直接返回，避免覆盖前置中间件已写出的响应（由 `TestNoMatchMiddlewareCommitsBeforeNext` 锁定）；否则按 `len(c.W.mux.allow) > 0` 推导 405 并在 `Allow` 未预设时零分配写回 `wh[HeaderAllow]`，空则按 404 处理。配置了 `NoMatchHandler` 时在 `Content-Type`、`X-Content-Type-Options` 未预设时零分配写回暂存切片，并还原 `c.W.status` 后调用钩子；未配置时删除 `Content-Length`、写回暂存 `ct`/`nosniff`、提交状态码并直接写出固定 404/405 字节切片。

## 错误出口与 panic 隔离

未匹配链复用 `App.ServeHTTP` 的错误与 panic 出口，同时保持 `ErrorHandler` 与 `NoMatchHandler` 各自独立：

- 根中间件在 `c.Next()` 前后返回非 nil 错误时，`c.route` 保持非 nil，错误进入 `Config.ErrorHandler` 处理（客户端已取消且 `errors.Is(err, context.Canceled)` 除外）。
- `Ctx.noMatchTail` 调用 `NoMatchHandler(c)` 返回非 nil 错误时，在 `ctx.go:455-458` 将错误记入 `mux.noMatchErr` 并对根中间件返回 `nil`，不回流业务错误链；`App.ServeHTTP` 出口在 `c.Next()` 返回 `nil` 且 `mux.noMatchErr != nil` 时跳过 `ErrorHandler` 直接进入 `c.finish(err)`，若根中间件在 `c.Next()` 后自身返回新错误则按用户链错误进入 `ErrorHandler`（由 `TestNoMatchMiddlewareWithNoMatchHandlerAndErrors` 锁定）。
- 根中间件在 `c.Next()` 前发生 panic 时，由 `App.ServeHTTP` 的 `defer` 捕获并交由 `Ctx.panic` 与 `Config.RecoverHandler` 恢复（由 `TestNoMatchMiddlewarePanicBeforeNext` 锁定）。

## 设计取舍与已知边界

本设计复用了既有 `route` 结构与 `muxState` 交接区，未引入第二棵路由器或向 `ServeMux` 注册无方法通配路由。若向 `ServeMux` 注册无方法通配路由，标准库不再为已注册路径的未知方法自动生成 405 与 `Allow` 头；当前方案保留标准库原生 405 语义，在 `BenchmarkNoMatchMiddleware` 中，因 `App.ServeHTTP` 暂存并复用 `ServeMux` 为本次请求分配的 `Allow`/`Content-Type`/`X-Content-Type-Options` 切片，且 `noMatchTail` 直接写出固定 404/405 字节体而不二次调用 `http.Error`/`fmt.Fprintln`，未匹配穿透路径与无根中间件基线分配完全一致（`baseline_404` 与 `passthrough_404` 均为 192 B/op 12 allocs，`baseline_405` 与 `passthrough_405` 均为 256 B/op 14 allocs，`early_204_preflight` 256 B/op 14 allocs，相对基线 +0 B / +0 allocs）。

该设计包含两项明确边界：

- 根 `App.Use` 仅接受 `struct{}` 输入；需要强类型输入绑定的中间件必须挂载在 `Router.Group` 上。
- 若调用方在 `mie.App` 外层再包装原生 `net/http` 中间件并预设了 `Content-Type` 或 `X-Content-Type-Options`，当未匹配请求进入根 `app.Use` 并提前截断返回时，外层预设的这两项响应头会随 `ServeMux` 清理一并被移除。
