# Go 1.22-1.27.5 net/http 变更

状态：参考资料，记录 Go 1.22 到 1.27.5 之间 `net/http`（另含少量 `net/url` 与表单/媒体解析）的可见变更。

核实口径：§1-§7 的符号、行为与行号均已对照 go1.27.5 源码（`$(go env GOROOT)/src/net/http` 与 `src/net/url`）逐条核实；版本归属与补丁说明依据 go.dev 官方发布说明。补丁级安全与行为修复单列在 §7。

## 1. Go 1.22

- `ServeMux` 支持方法、主机与通配段：`"GET /users/{id}"`、`"/files/{path...}"`、`"/{$}"`。注册冲突在启动期 panic；路径按段反转义（`%2F` 不再被整体还原）；`GODEBUG=httpmuxgo121=1` 可回退旧行为。
- `Request.PathValue`（`request.go:1502`）与 `SetPathValue`（`request.go:1512`）用于读取或设置上述路由模式的路径参数。
- 文件服务新增 `fs.FS` 版本：`ServeFileFS`（`fs.go:856`）、`FileServerFS`（`fs.go:992`）、`NewFileTransportFS`（`filetransport.go:49`）。
- 空 `Content-Length` 头由忽略改为报错（`transfer.go:1106` 返回 `invalid empty Content-Length`）；`GODEBUG=httplaxcontentlength=1` 可恢复宽松解析（`transfer.go:1102` 读取该开关）。

## 2. Go 1.23

- `Request.Pattern`（`request.go:332`）记录命中的 `ServeMux` 模式，未命中时为空串。
- Cookie 解析独立为函数：`ParseCookie`（`cookie.go:91`）、`ParseSetCookie`、`Request.CookiesNamed`（`request.go:439`）；`Cookie` 新增 `Quoted` 与 `Partitioned` 字段。
- `ServeContent`、`ServeFile`、`ServeFileFS` 出错时清除 `Cache-Control`、`Content-Encoding`、`Etag`、`Last-Modified` 四个响应头（`fs.go:190` 的 `serveError`），避免成功响应的缓存头泄露到错误响应；`GODEBUG=httpservecontentkeepheaders=1` 可恢复旧行为。

## 3. Go 1.24

- 协议选择：新增 `Protocols` 值类型（`http.go:29`）及 `SetHTTP1`、`SetHTTP2`、`SetUnencryptedHTTP2` 方法，通过 `Server.Protocols` 与 `Transport.Protocols` 配置。`SetUnencryptedHTTP2` 即 h2c，同一端口可同时服务 HTTP/1 与 h2c。
- HTTP/2 调参：新增 `HTTP2Config`（`http.go:249`）及 `Server.HTTP2`、`Transport.HTTP2`，包含 `MaxConcurrentStreams`、`PingTimeout`、`WriteByteTimeout` 等字段；此前需通过 `x/net/http2` 配置。

## 4. Go 1.25

- `CrossOriginProtection`（`csrf.go:36`）：内置 CSRF 校验。
  - `Check(req)` 判定顺序：`GET`/`HEAD`/`OPTIONS` 直接放行 → `Sec-Fetch-Site` 为 `same-origin`/`none` 放行、为空转下一步、其余值拒绝（exempt 例外）→ `Origin` 为空放行 → `Origin` 的 host 等于 `req.Host` 放行 → 否则拒绝。
  - `Handler(h)` 拒绝时直接返回 403；`Check` 不调用 `SetDenyHandler` 注册的钩子，只返回 error。
  - `AddTrustedOrigin` 要求带 scheme 和 host，不接受 path/query/fragment；`AddInsecureBypassPattern` 使用 `ServeMux` 语法，只匹配直达请求。
  - 校验仅比较 host，不含 scheme：HTTP 站点收到 HTTPS 同主机名的 `Origin` 同样放行。

## 5. Go 1.26

- `Transport.NewClientConn(ctx, scheme, address)`（`clientconn.go:113`）返回显式管理的 `ClientConn`，提供 `Reserve`、`Release`、`Available`、`InFlight`、`RoundTrip`、`SetStateHook`、`Close`、`Err`，用于自建连接池或手工复用连接。
- `HTTP2Config.StrictMaxConcurrentRequests`（`http.go:266`）：严格限制并发流数量。
- 解析上限：`net/http` 的 cookie 个数上限为 3000（`cookie.go:71` 的 `defaultCookieMaxNum`，`GODEBUG=httpcookiemaxnum=N`）；`net/url` 的 query 参数个数上限为 10000（`net/url/url.go:961` 的 `defaultMaxParams`，`GODEBUG=urlmaxqueryparams=N`，`0` 表示不限制）；`GODEBUG=urlstrictcolons` 控制含裸冒号 URL 的解析。

## 6. Go 1.27

- `Server.MaxHeaderValueCount`（`server.go:3133`）与 `DefaultMaxHeaderValueCount = 500`（`server.go:940`）：按值个数计数，单行逗号分隔算 1 个，多行各算 1 个；`Trailer` 例外，其逗号分隔值逐个计数（后续会逐行写出）。
- `Server.DisableClientPriority`（`server.go:3197`）：HTTP/2 默认按 RFC 9218 处理客户端优先级，设为 `true` 后改用 round-robin（`internal/http2/server.go:294`）。字段注释称「已自定义写调度器时不生效」，但当前内置 http2 未暴露该钩子，设置后始终生效。
- 客户端 `Response.Body` 调用 `Close()` 后继续排空未读数据以复用连接：排空上限 256 KiB（`transport.go:2425`）、最长等待 50 ms（`transport.go:2430`），且仅对 `ContentLength` 不超过 256 KiB 的响应尝试（`transport.go:2636`）。

## 7. 补丁版本

完整 CVE 清单以 go.dev 官方发布说明为准，本文件不转述编号。以下前两条行为已在 go1.27.5 源码中核实，具体引入补丁版本以发布说明为准：

- `Range` 请求头超过 200 段时，服务端忽略整个 `Range` 头并返回 200 全量响应，不会截断为前 200 段（`fs.go:1025` 的 `defaultMaxContentRanges`，`fs.go:1058` 的 `return nil, nil`）；`GODEBUG=httpservecontentmaxranges=N` 可调整上限，`0` 表示不限制。
- `MaxBytesReader` 超限后服务端强制关闭连接、不再复用：写响应头时若 `requestBodyLimitHit` 为真即置 `closeAfterReply`（`server.go:1438`、`server.go:1564`），HTTP/1.1 据此补上 `Connection: close`（`server.go:1580`），复用判断处会再次检查该标志（`server.go:1751`）。
- 1.27.4：安全修复版。
- 1.27.5（2026-12-08）安全与行为修复：
  - HTTPS 代理连接池隔离：经 `https://` 代理发送明文 HTTP 请求后，不再将到代理的加密连接按目标主机地址放入连接池，避免后续对同一目标的 HTTPS 请求误发给代理。
  - IDNA 主机名长度预检：Unicode 主机名转 ASCII 前先校验 DNS label 最大长度，防止超长非法主机名触发高 CPU 消耗。
  - 大量 Trailer 去重优化：`net/http` 服务端优化海量响应 Trailer 的去重实现，消除 `httputil.ReverseProxy` 转发恶意后端大量 Trailer 时的二次方 CPU 消耗。
  - 媒体类型与 multipart 头部解析加固：修复 `Content-Type` 与 `Content-Disposition` 含大量未使用 RFC 2231 续行参数时的异常内存分配（影响 `Request` 表单解析、`ReverseProxy` 与 `mime/multipart.Reader`），以及短字段名在超长 `Content-Disposition` 头部中持续引用整块底层内存的问题。
