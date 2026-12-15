# Go 1.28 HTTP 相关变更

本文整理 Go 1.28 中 `net/http`、`mime/multipart`、`net/url` 以及关联 HTTPS 默认行为的可见变更。所有符号、默认值与行号均对照 Go 1.28 冻结分支源码（`src/net/http`、`src/mime/multipart`、`src/net/url`、`doc/godebug.md`）与 `go.dev/doc/go1.28` 官方草案核实；Go 1.28 预计于 2027 年 2 月正式发布，具体行号以正式版为准。

## 1. 表单与查询解析拆分与限额

Go 1.28 将原先混在 `Request.ParseForm` 和 `Request.FormValue` 中的 URL query、`application/x-www-form-urlencoded` 表单与 `multipart/form-data` 表单拆为独立入口，并为三者分别补齐 `Server` 级与 `Request` 级限额。

| 解析类型 | `Request` 入口 | 限额类型与默认值 | 对应 `Server` 字段 |
| :--- | :--- | :--- | :--- |
| URL query | `Query`、`QueryValue`、`ParseQuery`、`ParseQueryWithLimits`（`request.go:324, 1502-1532`） | `url.QueryLimits`（`url.go:953`）：`MaxValueCount` 零值取 `urlmaxqueryparams`（默认 10000），负值拒绝 | `QueryLimits`（`server.go:3312`） |
| PostForm（urlencoded） | `PostForm`、`ParsePostForm`、`ParsePostFormWithLimits`（`request.go:1552-1562`） | `http.PostFormLimits`（`request.go:1402`）：`MaxMemory` 零值取 10 MiB（若 `Body` 已包 `MaxBytesReader` 则不额外设限），`MaxValueCount` 零值同上，负值拒绝 | `PostFormLimits`（`server.go:3319`） |
| Multipart 表单 | `MultipartForm`、`ParseMultipartForm`、`ParseMultipartFormWithLimits`（`request.go:1619-1633`） | `multipart.FormLimits`（`formdata.go:26`）：`MaxMemory` 零值取 `MaxFileMemory + 10 MiB`；`MaxFileMemory` 零值取 `MaxMemory`（皆零时为 32 MiB）；`MaxFileDisk` 零值不限，负值禁落盘；`MaxPartCount` 零值取 `multipartmaxparts`（默认 1000）；`MaxHeaderValueCount` 控头值总数 | `MultipartFormLimits`（`server.go:3326`） |

底层包同步提供了两个带限额的解析函数：`net/url.ParseQueryWithLimits`（`url.go:978`）与 `(*multipart.Reader).ReadFormWithLimits`（`formdata.go:95`）。显式设置 `FormLimits.MaxMemory` 时，标准库不再像旧 `ReadForm` 那样额外叠加 10 MiB 内存余量。

### 非显而易见的行为与注意点

`Request.ParsePostForm` 只写 `r.PostForm`，不写 `r.Form`，也不解析 URL query。与旧 `ParseForm` 静默跳过无关请求不同，方法不是 `POST`、`PUT`、`PATCH` 或 `Content-Type` 不是 `application/x-www-form-urlencoded` 时，`ParsePostForm` 不读请求体并直接返回错误，同时将 `r.PostForm` 置为空 map 以保持后续调用幂等（`request.go:1562-1594`）。

`Request.ParseMultipartFormWithLimits` 按字段使用 `cmp.Or(limits.Field, server.Field)` 合并 `Server.MultipartFormLimits`（`request.go:1646-1653`）。旧方法 `ParseMultipartForm(maxFileMemory)` 会先把 0 改成 -1，再委托给 `ParseMultipartFormWithLimits({MaxFileMemory: maxFileMemory})`（`request.go:1620-1624`）。因此它总是覆盖 `Server.MultipartFormLimits.MaxFileMemory`：传 0 表示文件数据不驻留内存，传非零值则按原值设限；要完整继承 `Server` 级限额，应直接调用 `ParseMultipartFormWithLimits({})`。

`Server.DisableImplicitMultipartForm`（`server.go:3247`）设为 `true` 后，`Request.FormValue`（`request.go:1696`）与 `Request.PostFormValue`（`request.go:1715`）不再隐式解析 multipart 请求，显式调用 `FormFile`、`MultipartReader`、`ParseMultipartForm` 或 `ParseMultipartFormWithLimits` 不受影响。官方草案提到该开关开启后 multipart 解析不再填充 `r.PostForm`，但冻结分支源码中 `ParseMultipartFormWithLimits` 仍会将非文件字段写入 `r.PostForm`（`request.go:1665-1672`）；两者是否脱钩以正式版为准。

## 2. 服务端运行期与新接口

HTTP/2 服务端在连接空闲或处理器中途长时间挂起（例如长轮询或流式等待）且无待处理帧时，会退出该连接的 serve goroutine，等新帧或写事件到来再按需重新拉起（`internal/http2/server.go:289, 961, 1051`）。该机制在大量空闲连接场景下自动降低内存占用，无需改动业务代码；冻结分支源码保留了 `GODEBUG=http2serveparking=0` 用于临时关闭。

`(*Server).HandleRequest(w ResponseWriter, req *Request) error`（`server.go:3882`）使外部传入的请求（例如自定义 HTTP/3 服务端或单元测试）完整经过 `http.Server` 的请求处理外壳：

- 将 `req` 关联到当前 `Server`，使 `QueryLimits`、`PostFormLimits`、`MultipartFormLimits` 与 `DisableImplicitMultipartForm` 生效（`server.go:3911`）。
- 未设置 `DisableGeneralOptionsHandler` 时自动响应 `OPTIONS *` 为 `200 OK`。
- `Server.Handler` 为 `nil` 时回退到 `DefaultServeMux`。
- 请求结束时自动调用 `req.MultipartForm.RemoveAll()` 清理临时文件（`server.go:3919-3923`）。
- 捕获处理器 panic，非 `ErrAbortHandler` 时记录日志并返回错误，为 `ErrAbortHandler` 时原样返回。

此外，`net/http` 与 `net/url` 新增了三项小型接口：

- `HTTP2Config.EnableConnectProtocol`（`http.go:303`、`internal/http2/server.go:848`）：启用 RFC 8441 Extended CONNECT，用于 HTTP/2 承载 WebSocket 等扩展协议。
- `http.MethodQuery`（`method.go:20`）：新增 RFC 10008 定义的 `"QUERY"` 方法常量。
- `net/url.MustParse`（`url.go:417`）：解析失败直接 panic，用于常量初始化或测试构造。

## 3. 客户端 `Transport` 与代理

`http.Transport` 重写了底层连接池，将 HTTP/1 与 HTTP/2 纳入统一池管理。`MaxIdleConns`、`MaxIdleConnsPerHost` 与 `MaxConnsPerHost` 现在对 HTTP/1 和 HTTP/2 连接总数合并计数；启用 HTTP/2 时，发往同一主机的并发请求会合并为单次拨号，协商成功即共享同一条连接。

两项行为变化可能影响现有客户端代码：

- `Transport.CancelRequest`（`transport.go:1005`）现为空操作，取消请求应改用 `NewRequestWithContext`。可通过 `GODEBUG=httptransportcancelrequest=1` 临时恢复旧行为（计划在 Go 1.32 移除）。
- `ProxyFromEnvironment`（`vendor/golang.org/x/net/http/httpproxy/proxy.go:93`）改为优先读取小写环境变量 `http_proxy`、`https_proxy`、`no_proxy`，与大写版本同时存在且值不同时以小写为准。

## 4. 关联 HTTPS 与 TLS 默认行为变化

以下变更位于 `crypto/tls` 与 `net/http` 静态文件服务（均记录于 `doc/godebug.md` 的 Go 1.28 节），升级后会影响 HTTPS 服务与出站请求。

| 变更项 | Go 1.28 默认行为 | 控制或回退方式 |
| :--- | :--- | :--- |
| UPKI 证书吊销检查 | 目标版本为 `go 1.28+` 的 TLS 客户端若发现本机 UPKI 吊销缓存，默认校验证书吊销状态，命中则返回 `ErrUPKIRevoked` | `tls.Config.UPKIRevocation` 显式配置，或 `GODEBUG=tlsupki=0` 关闭 |
| `signature_algorithms_cert` 扩展 | TLS 握手不再发送该扩展，以避免部分中间盒因含 ML-DSA 而拒连；不再默认通告 SHA-1 证书签名 | `GODEBUG=tlssigalgscert=1` 恢复旧扩展（不含 ML-DSA） |
| TLS 1.3 曲线与 ECH GREASE | 密钥交换顺序将 P-384、P-521 提前至 X25519、P-256 之前；无真实 ECH 配置时默认发送 GREASE ECH 扩展 | `tlsdemote256ecc=0`、`tlsechgrease=0`；另新增 `tlskex` 与 `tlsauth` 全局策略开关 |
| `Range` 头段数上限 | `FileServer`、`ServeContent`、`ServeFile` 等限制单次 `Range` 头最多 200 段，超限忽略 `Range` 头返回 200（已回移至 1.27.2） | `GODEBUG=httpservecontentmaxranges=N`（0 表示不限） |
