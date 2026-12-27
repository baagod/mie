# mie 跨源请求防护中间件设计

`github.com/baagod/mie/middleware/csrf` 在根仓库同 `go.mod` 下以独立子包提供零外部依赖的无状态跨源请求（CSRF）防护中间件，不修改 `mie` 根包。底层封装 Go 1.25+ 标准库 `http.CrossOriginProtection`，基于现代浏览器 `Sec-Fetch-Site` 与 `Origin` 请求头判定跨源请求，本包自身不引入额外锁与原子操作（跨源回退路径复用标准库内部的 `sync.RWMutex` 读锁与 `atomic.Pointer`），零配置调用 `r.Use(csrf.New())` 即可生效。源码位于 `middleware/csrf/csrf.go`；错误包装与日志脱敏契约见 [design-error.md](design-error.md)，跨模块架构取舍见 [decisions.md](decisions.md)。

## 公开契约

全包仅导出 `Err`、`Config` 与 `New` 3 个符号，配置校验全部在启动期完成，运行期保持只读并发安全：

```go
var Err = mie.Status403Forbidden("cross-origin request rejected")

type Config struct {
	TrustedOrigins []string
	Allow          func(c *mie.Ctx) bool
}

func New(cfg ...Config) mie.HandlerFunc[struct{}, error]
```

`Err` 是跨源请求被拦截时的哨兵错误。中间件返回 `Err.Wrap(err)`，对外仅写出固定 403 文案，不向客户端暴露标准库内部错误细节；`mie.Config.ErrorHandler` 与访问日志可通过 `errors.Is(err, csrf.Err)` 识别，并通过 `errors.Unwrap(err)` 获取标准库原始拦截原因。

`Config` 中的 `TrustedOrigins` 与 `Allow` 均为可选字段。`New` 最多接受 1 个 `Config`，传入多个配置或结构非法的 `TrustedOrigins` 时在启动期直接 `panic`（fail-fast），避免服务带着失效防护上线。

## 判定链路与匹配规则

请求进入中间件后按以下顺序判定，命中任一放行条件即调用 `c.Next()`，全部未命中则返回 `Err.Wrap(err)`：

1. 标准库默认防护与精确来源：放行安全方法（`GET`、`HEAD`、`OPTIONS` 及 `mie` 补充放行的 RFC 10008 安全方法 `QUERY`）、同源请求（`Sec-Fetch-Site: same-origin` 或 `none`）、无浏览器来源头的非浏览器请求，以及不含 `*` 的精确可信来源（含 IPv6 端口与 `tauri://` 等自定义协议）；放行后直接调用 `c.Next()`，不进入通配匹配，也不调用 `Allow`。
2. 受控子域通配：仅配置了通配规则时读取请求头 `Origin`；仅支持 `http(s)://*.`（单级子域）与 `http(s)://**.`（多级子域），支持固定端口，不包含裸域，不支持全通配 `*`、协议通配或端口通配。
3. 懒执行豁免 `Allow`：仅在前两阶段均未放行、请求即将被拦截时调用 `Allow(c)`；返回 `true` 则放行。

子域通配的基础域名须为小写。运行期匹配仅允许子域标签出现小写 ASCII 字母、数字、连字符和受控 `.`，拒绝 `@`、`/`、`?`、`#`、`:`、大写字母、首尾点与连续 `..`，拦截各类子域注入绕过。

`Allow` 统一承载静态路由豁免（如 Webhook 或开放回调接口）与运行期动态白名单两类场景。由于 `mie` 的路由匹配先于中间件执行，`Allow` 内可直接基于已规范化的 `c.Pattern()`（未命中路由时为空串）或请求特征放行，不会因 `/webhooks/../admin` 类路径穿越而误放行：

```go
r.Use(csrf.New(csrf.Config{
	TrustedOrigins: []string{
		"https://admin.example.com",
		"https://*.myshop.com",
		"https://**.corp.example.com:8443",
	},
	Allow: func(c *mie.Ctx) bool {
		return c.R.Method == http.MethodPost && c.Pattern() == "/webhooks/stripe"
	},
}))
```

## 关键取舍与代价

包结构按一中间件一子包独立放在 `middleware/csrf`，保持 `mie` 根包命名空间克制，调用方按需引入。安全模型直接依托 Go 1.25+ 标准库基于 `Sec-Fetch-Site` 与 `Origin` 的无状态跨源防护，不提供传统 Cookie 与 Token 双提交方案，省去令牌签发、轮换与表单注入复杂度；代价是强依赖安全方法无副作用前提，且旧浏览器回退路径要求反向代理正确透传 `Host`。

中间件不设独立的 `DenyHandler` 或 `ErrorHandler`，全部拒绝统一经 `Err.Wrap(err)` 交由 `mie.Config.ErrorHandler` 输出，保持错误响应格式与访问日志分级一致。同时不暴露运行期可变的 `Protection` 结构体，也不提供 `BypassPatterns` 或 `AddInsecureBypassPattern`：标准库 `AddTrustedOrigin` 只支持追加、不支持删除，无法覆盖租户解绑与回滚，砍掉可变对象后本包自身在运行期保持只读、不引入额外锁与原子操作（跨源回退路径复用标准库内部的 `sync.RWMutex` 读锁与 `atomic.Pointer`），静态与动态豁免统一收口到 `Allow`。该取舍的代价是，需要运行期动态增删可信来源的业务方须在 `Allow` 内自行维护并发安全的白名单存储。

启动期校验与标准库 `AddTrustedOrigin` 保持同一边界：只拦截破坏通配结构（`http(s)://*.` 与 `http(s)://**.`）或可能导致绕过的非法配置，主机与端口格式全权委托 `url.Parse`，不引入 IP 解析、端口范围表、RFC 1035 标签规则或公共后缀列表（PSL）。该取舍避免启动校验陷入无限打地鼠膨胀，代价是配置手误（例如多余点号 `*..`、大写基础域名或不存在的端口）不会在启动期 `panic`：对正常浏览器的规范 `Origin`，运行期因字面后缀无法匹配而按 fail-closed 原则返回 403，但不会额外拦截与该手误字面完全一致的非规范请求头。

## 生产部署与协同边界

业务代码不得在 `GET`、`HEAD`、`OPTIONS`、`QUERY` 安全方法中修改服务端状态，否则跨源安全方法放行会直接形成状态篡改风险。WebSocket 握手请求使用 `GET`，跨站握手会直接穿过本中间件，握手后的消息也不再经过 HTTP 中间件；基于 Cookie 鉴权的 WebSocket 端点必须在升级阶段自行校验 `Origin` 白名单。生产环境同时需要启用 HTTPS 与 HSTS，防止明文子域篡改或协议降级。

当客户端为不支持 `Sec-Fetch-Site` 的旧版浏览器，或中间网络设备剥离了该请求头时，标准库会回退到比对请求头 `Origin` 与请求 `Host`。若反向代理将 `Host` 改写为内网后端地址（如 `127.0.0.1:8080`），正常的同源请求会被误判为跨源并拦截返回 403，生产反代须透传原始 `Host`。

服务同时启用 CORS 时，应将 `cors` 中间件挂载在 `csrf` 外层，确保 `csrf` 返回 403 时响应仍携带 `Access-Control-Allow-Origin` 等 CORS 头，避免浏览器将 403 吞掉并表现为无状态码的跨域网络错误。此外，`http.ServeMux` 在中间件链之前执行：路径包含 `..` 或重复斜杠触发的规范化 307 重定向在进入中间件前直接完成；而未命中路由的 404/405 若将 `csrf` 挂在根 `App.Use` 上仍会经过本中间件（跨站非安全方法将先被 403 拦截，且会调用 `Allow`，此时 `c.Pattern()` 为空串），挂在子 `Group` 上时则不会经过。
