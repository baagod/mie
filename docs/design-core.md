# 内核架构设计

本文描述这个零外部依赖 Go 1.27+ HTTP 框架的顶层内核架构、请求生命周期、对象复用策略、未匹配中间件链路、应用上下文派生与子系统边界，锚定仓库根目录（`app.go`、`router.go`、`typed.go`、`handler.go`、`ctx.go`、`write.go`、`send.go`、`static.go`）、`internal/` 与 `middleware/`。框架以标准库 `net/http.ServeMux` 作为唯一路由表，通过泛型处理器 `HandlerFunc[IN, OUT]`、池化上下文 `Ctx` 与包装响应器 `ResponseWriter` 完成请求派发、参数绑定、内容协商、错误隔离与静态文件服务。

各专项子系统的完整契约由独立文档维护，本文仅阐述内核如何串联它们，不重复展开细节：

- 处理器签名、泛型绑定路径与中间件模型：[处理器设计](design-handler.md)
- 结构体字段解码、`form` 标签与绑定计划：[绑定设计](design-bind.md)
- 错误类型、状态码、日志与 panic 恢复契约：[错误处理设计](design-error.md)
- 客户端 IP 提取与可信代理规则：[客户端 IP 设计](design-ip.md)
- 跨源资源共享中间件：[CORS 设计](design-cors.md)
- 跨站请求伪造防护中间件：[CSRF 设计](design-csrf.md)
- 单机速率限制中间件：[速率限制设计](design-limiter.md)
- 已落地的框架取舍与设计决策：[设计决策](decisions.md)
- 吞吐、分配与竞品对比数据：[基准记录](benchmark.md)

## 架构分层与文件分工

整个代码库分为三层：根目录主包承载 HTTP 内核，`internal/` 承载无状态基础设施与编译期计划缓存，`middleware/` 承载可插拔中间件。主包保持扁平组织，避免子包循环引用并允许内核组件直接操作未导出的池化字段。

| 路径 | 职责范围 | 关键入口 | 专项文档 |
|---|---|---|---|
| `app.go` | 实例配置、请求总入口、服务监听与优雅停机 | `New`、`App.ServeHTTP`、`Run`、`RunListen` | 本文 |
| `router.go`、`typed.go` | 路由树、前缀分组、方法注册与应用上下文派生 | `Router.Use`、`Router.Group`、`Router.Handle`、`TypedRouter` | 本文 |
| `handler.go` | 泛型处理器适配、每路由 `IN` 对象池与编译期分支 | `HandlerFunc`、`handlerFn`、`typedHandler` | [处理器设计](design-handler.md) |
| `ctx.go` | 池化请求上下文、链推进、请求体读取与未匹配尾节点 | `Ctx`、`Ctx.Next`、`Ctx.noMatchTail`、`Ctx.panic` | 本文 |
| `write.go`、`send.go` | 响应器包装、404/405 拦截、响应编码与收尾提交 | `ResponseWriter`、`muxState`、`Ctx.Send`、`Ctx.finish` | 本文 |
| `codecs.go`、`format.go`、`negotiate.go` | 编解码注册表、响应格式构建与 `Accept` 协商 | `Codecs`、`Format`、`negotiate` | [处理器设计](design-handler.md) |
| `error.go`、`recoverer.go`、`logger.go` | 结构化错误、panic 恢复与访问日志输出 | `Error`、`Panic`、`NewPanic`、`Ctx.logAccess` | [错误处理设计](design-error.md) |
| `ip.go` | 可信代理规则编译与客户端 IP 解析 | `compileProxyRules`、`Ctx.IP` | [客户端 IP 设计](design-ip.md) |
| `static.go` | 基于 `fs.FS` 的单文件与目录静态服务 | `Router.Static`、`StaticConfig`、`serveWriter` | 本文 |
| `internal/bind` | 启动期反射计划编译与零反射请求解码 | `PlanFor`、`Plan.Decode` | [绑定设计](design-bind.md) |
| `internal/xhttp`、`internal/xorigin` | 临时 HTTP 方法常量（`MethodQuery`）与精确/子域来源原语 | 供主包与 `middleware/` 调用 | [CORS 设计](design-cors.md) |
| `internal/xslices`、`internal/xsync`、`internal/xtype` | 泛型切片、分片并发映射与泛型键值/类型原语 | 供主包、`internal/bind` 与 `middleware/` 调用 | 无 |
| `middleware/cors` | 零依赖跨源资源共享（CORS）中间件 | `cors.New` | [CORS 设计](design-cors.md) |
| `middleware/csrf` | 基于 `http.CrossOriginProtection` 的 CSRF 中间件 | `csrf.New` | [CSRF 设计](design-csrf.md) |
| `middleware/limiter` | 零依赖单机 GCRA 速率限制中间件 | `limiter.New` | [速率限制设计](design-limiter.md) |

## 核心对象与内存复用

内核将运行期状态收拢在 5 个核心结构体中，按生命周期分为启动期只读结构（`App`、`Router`、`route`）与每请求池化结构（`Ctx`、`ResponseWriter` 及其内嵌的 `muxState`）。下表尺寸在 `linux/amd64`、Go 1.27.5 环境下通过 `unsafe.Sizeof` 实测得到，随结构体字段调整可能变化。

| 结构体 | 定义文件 | 尺寸（`linux/amd64`） | 生命周期 | 复用与清零策略 |
|---|---|---|---|---|
| `App` | `app.go` | 312 B | 进程级 | 启动期构造，`ServeHTTP` 期间只读（除 `sync.Pool` 内部状态） |
| `Router` | `router.go` | 64 B | 启动期配置 | `Group` 按值浅拷贝前缀与中间件切片，路由注册完成后不再修改 |
| `route` | `router.go` | 48 B | 启动期只读 | 每条路由一条实例，保存冻结后的 `chain`、`in` 与 `*bind.Plan` |
| `Ctx` | `ctx.go` | 416 B | 每请求池化 | `App.pool` 复用；`Ctx.release` 整块清零并保留可复用容器与缓冲 |
| `ResponseWriter` | `write.go` | 136 B | 随 `Ctx` 池化 | 内嵌 `muxState`（104 B）；`Ctx.release` 中执行 `*c.W = ResponseWriter{}` |

`Ctx`（`ctx.go`）将高频热路径字段排列在结构体最前端：`W`、`R`、`app`、`route`、`index` 共占 40 字节，全部落入第一个 64 字节缓存行。次高频的可复用容器（`store`、`bound`、`typed`、`body`、`form`）紧随其后，冷字段（`start`、`traceid`、`ip`、`ct`、`ctRaw`）置于末尾。`Ctx.release` 通过整块结构体字面量赋值清空所有标量与指针引用，避免新增字段时遗漏复位，同时按以下规则复用底层容器：

- `store`（`map[any]any`）仅在 `len(c.store) > 0` 时执行 `clear(c.store)`，空表直接跳过 `runtime.mapclear` 调用。
- `bound` 与 `typed` 切片先用 `clear` 抹去元素引用再截断至 `[:0]`，消除对上一次请求对象或闭包的隐式保留。
- `body.buf`（回写时保证长度归零且容量不超过 `preallocBody+1`）与 `form`（经 `c.form.Reset()` 复位）保留底层容量供下次请求复用。
- `W` 在归还前先执行 `*c.W = ResponseWriter{}`，解除对底层 `http.ResponseWriter`、路由指针和暂存头切片的全部引用。

除 `Ctx` 池外，处理器层与静态文件层各自维护独立的对象池：

- `handlerFn`（`handler.go`）为每个 `0 < sizeof(IN) <= 4 KiB`（`maxPooledIN`）的结构体输入路由分配独立 `sync.Pool`；执行前由池中借出 `*IN`，解码与调用后通过值交换 `in, *p = *p, in` 在归还前把池内对象复位为零值。
- `sfWriterPool`（`static.go`）池化静态文件响应拦截器 `serveWriter`，避免静态请求为状态码拦截产生额外堆分配。

## 单次请求生命周期

所有进入 `App.ServeHTTP`（`app.go`）的 HTTP 请求走同一条确定性路径：从池中借出上下文，经由 `net/http.ServeMux` 完成一次路由查找，再根据命中与否进入对应的中间件链并统一收尾。

1. 入口初始化：`App.ServeHTTP` 调用 `newCtx(w, r, a)` 从 `App.pool` 取出并复位 `Ctx` 与 `ResponseWriter`；若 `r.Body == nil` 则归一为 `http.NoBody`。
2. 请求体上限保护：当 `r.Body != http.NoBody`、`Config.MaxBodyBytes > 0`（默认 1 MiB，`defaultMaxBodyBytes`）且请求类型不是 `multipart/form-data` 时，若 `r.ContentLength < 0` 或大于上限，`App.ServeHTTP` 用 `http.MaxBytesReader` 包装 `c.R.Body` 并传入原始 `w`，使超限时底层连接可被标记为不可复用；已知长度且未超限的请求跳过包装，由 `net/http` 自行截断。
3. 退出清理与 panic 捕获：注册单层 `defer` 负责清理 `MultipartForm` 临时文件、捕获 panic 并归还 `Ctx`。仅当 `recover()` 命中非空 panic 时才挂入内层 `defer func() { a.pool.Put(c.release()) }()`，在 `Ctx.panic` 重抛 `http.ErrAbortHandler` 或 `RecoverHandler` 自身崩溃时仍确保 `Ctx` 归还池，同时正常请求路径不多付一次 `defer` 调度成本。
4. `ServeMux` 路由查找与边界交接：设置 `c.W.mux.intercept = cfg.NoMatchHandler != nil || a.noMatch != nil` 后调用 `a.mux.ServeHTTP(c.W, c.R)`。命中路由时，由 `Router.Handle`（`router.go`）注册在 `ServeMux` 上的适配器闭包只做一行赋值 `w.(*ResponseWriter).mux.route = rt` 即返回；未命中路由时，若 `intercept` 为真，`ResponseWriter.WriteHeader`（`write.go`）截住 `ServeMux` 发出的 404/405 状态码并置位 `mux.noMatch`，`ResponseWriter.write`（`write.go`）静默丢弃 `ServeMux` 紧随其后写出的默认文本正文。退出 `a.mux.ServeHTTP` 后，`App.ServeHTTP` 读取 `mux.noMatch` 与 `mux.route`，并立即将 `*mux = muxState{}` 清零。
5. 未匹配分支准备：若 `noMatch` 为真且存在根中间件链 `a.noMatch`，内核从 `c.W.Header()` 中取出 `ServeMux` 写入的 `Content-Type`、`X-Content-Type-Options` 以及（405 场景下的）`Allow` 切片，暂存到 `mux.ct`、`mux.nosniff`、`mux.allow` 中并从响应头删除，再将 `c.W.status` 复位为 `0`、`c.route` 指向 `a.noMatch`。若无根中间件但配置了 `NoMatchHandler`，直接调用 `cfg.NoMatchHandler(c)`。
6. 链式派发与错误处理：当 `c.route != nil`（覆盖全部命中路由及带根中间件的未匹配请求），内核调用 `Ctx.Next` 沿 `c.route.chain` 推进。若 `Ctx.Next` 返回非空错误，且不满足客户端主动取消条件 `c.IsCanceled() && errors.Is(err, context.Canceled)`，内核将其交由 `cfg.ErrorHandler(c, err)` 处理；若 `Ctx.Next` 返回 `nil`，内核再读取 `mux.noMatchErr` 以接住链尾 `NoMatchHandler` 返回的错误。
7. 收尾与访问日志：`Ctx.finish`（`send.go`）负责处理客户端取消（记录 499）、对未提交的错误调用 `writeError`、在需要时提交状态码并写入访问日志。函数返回后触发步骤 3 的 `defer` 完成池归还。

## 路由注册、中间件分层与未匹配链路

路由组织基于 `Router` 树（`router.go`），支持 `App.Use` 挂载根中间件、`Router.Group` 派生子路由分组，以及 `Get`/`Post`/`Put`/`Patch`/`Delete`/`Query` 与 `Handle` 注册处理器。中间件切片在 `Router.Group` 和 `Router.Handle` 时刻做快照拷贝，路由注册完成后形成不可变的 `route.chain`，运行期不再拼接切片或加锁。

### 根中间件类型约束与未匹配链构造

根中间件同时覆盖命中路由与未匹配（404/405）请求，因此在 `Router.Use`（`router.go`）施加一项硬约束：在根路由 `App.Use`（判定条件 `r == r.app.Router`）上只允许注册无输入类型（`IN = struct{}`）的中间件，传入带结构体 `IN` 的中间件会在启动期 panic。未匹配请求没有目标路由的 `bind.Plan`，限制根中间件不依赖路由参数绑定，确保根链对任意请求都能直接执行。子分组 `Group.Use` 不受此限制，照常支持按分组锁定 `r.in` 并共享绑定结果。

每次调用 `App.Use` 后，内核都会重建一条只读的未匹配链并缓存在 `App.noMatch`：

```go
r.app.noMatch = &route{chain: append(slices.Clip(r.mws), (*Ctx).noMatchTail)}
```

使用 `slices.Clip` 保证追加固定尾节点 `(*Ctx).noMatchTail` 时分配独立底层数组，不与后续路由注册复用的 `r.mws` 共享尾部容量。

### 尾节点 `noMatchTail` 与头切片零分配复用

当未匹配请求沿 `a.noMatch` 推进且前置根中间件均调用 `c.Next()` 时，控制权落入 `Ctx.noMatchTail`（`ctx.go`）。其状态转移遵循三条规则：

- 若前置中间件已经写出响应或提交状态码（`c.W.committed()` 为真，例如 CORS 预检提前返回 204、限流器返回 429 或前置拦截器已写出响应），`noMatchTail` 直接返回 `nil`，不覆盖前置中间件的响应。
- 若响应尚未提交，`noMatchTail` 根据 `len(mux.allow) > 0` 推导原生状态码与正文：非空为 `405 Method Not Allowed`（`body405`），空为 `404 Not Found`（`body404`）。若根中间件未预设 `Allow`，将暂存的 `mux.allow` 直接写回 `wh[HeaderAllow]`，不触发额外切片分配。
- 若配置了 `Config.NoMatchHandler`，内核在根中间件未预设对应响应头时零分配写回 `mux.ct` 与 `mux.nosniff`，将 `c.W.status` 设为 404/405 作为默认状态码提示，再调用 `NoMatchHandler(c)` 并把其返回值写入 `mux.noMatchErr`。若未配置 `NoMatchHandler`，内核删除根中间件可能预设的 `Content-Length`，直接写回 `mux.ct`、`mux.nosniff` 与固定正文 `body404`/`body405`，保持与 `http.Error` / `http.NotFound` 相同的原生契约。

暂存并回写 `ServeMux` 生成的 `mux.ct` 与 `mux.nosniff` 切片（而非使用包级常量切片赋值），是因为调用方或后续中间件可能就地修改 `w.Header()[k][0]`；复用本次请求中 `ServeMux` 刚产生的头切片既能避免污染共享包变量，又实现零额外分配。

### `mux.noMatchErr` 隔离通道

`NoMatchHandler` 返回的错误刻意不作为 `Ctx.noMatchTail` 的返回值回传给 `Ctx.Next`，而是经 `mux.noMatchErr` 独立传递到 `App.ServeHTTP` 末尾并直达 `Ctx.finish`。这保持了有无根中间件两种配置下的语义一致：

- 无论是否挂载根中间件，`NoMatchHandler` 返回的错误都不会再进入 `Config.ErrorHandler`，也不会被当作普通业务错误在根中间件中二次拦截，避免在未匹配路径上形成错误递归。
- 若用户主动在根中间件里返回错误（例如鉴权失败返回 401 或限流返回 429），该错误由 `c.Next()` 正常返回并进入 `Config.ErrorHandler`，与命中路由的错误处理行为完全一致。

### 未匹配链路性能与已知边界

在同一机器上执行 `go test -run=^$ -bench=BenchmarkNoMatchMiddleware -benchmem -count=3 .`（`linux/amd64`，Go 1.27.5），挂载根中间件的未匹配请求与无中间件基线保持零额外堆分配：

| 基准用例 | 每次请求分配字节 | 每次请求分配次数 | 相对基线增量 |
|---|---|---|---|
| `baseline_404`（无中间件 404） | 192 B/op | 12 allocs/op | 基线 |
| `passthrough_404`（根中间件透传 404） | 192 B/op | 12 allocs/op | +0 B / +0 allocs |
| `baseline_405`（无中间件 405） | 256 B/op | 14 allocs/op | 基线 |
| `passthrough_405`（根中间件透传 405） | 256 B/op | 14 allocs/op | +0 B / +0 allocs |
| `early_204_preflight`（根中间件提前返回 204） | 256 B/op | 14 allocs/op | +0 B / +0 allocs |

未匹配链路存在两项明确的设计边界，调用方在编写根中间件时需遵守：

1. 不经过 `ServeMux` 301/307 路径规范化重定向：`ResponseWriter.WriteHeader`（`write.go`）仅拦截 404 与 405，对 `ServeMux` 自身发出的尾部斜杠重定向或路径清理重定向直接透传，不绕经根中间件。
2. 不可直接绕过 `c.W` 写裸 `http.ResponseWriter`：若根中间件绕过 `c.W` 直接向 `c.W.Unwrap()` 写入响应，内核无法感知响应已提交，`noMatchTail` 会再次尝试写出 404/405。

### 应用上下文派生（`TypedRouter`）

`Router.WithContext`（`router.go`）与 `TypedRouter[C]`（`typed.go`）在 `Router` 之上提供应用级强类型上下文注册面：调用 `Router.WithContext[T](func(*Ctx) *T)` 返回 `*TypedRouter[*T]`，将处理器的第一个参数从 `*Ctx` 替换为应用上下文 `*T`，绑定、协商、日志与恢复规则保持不变，不引入额外运行期路由表。

- 类型约束：`T` 必须是结构体且直接或跨层指针嵌入 `*Ctx`（受 `[T mieCtxCarrier]` 编译期约束；值嵌入、命名字段包装与 `T = Ctx` 无法通过编译，跨层值嵌入在首次请求校验 `(*tc).mieCtx() == c` 时 panic）。
- 懒执行与层键缓存：工厂 `func(*Ctx) *T` 在链上首次用到 `*T` 的位置执行，每请求最多运行一次，结果缓存在 `Ctx.typed` 槽中供同层 typed 中间件与处理器复用；每次 `WithContext` 分配独立 `*int` 键（`pair[*int, any]`），同类型多层派生互不串台。依赖的前置普通中间件（如鉴权）需排在首个用到 `*T` 的节点之前。
- 中间件、快照与多层派生：`TypedRouter[*T].Use` 同时接受 `func(*Ctx, IN) OUT`（不构造 `*T`）与 `func(*T, IN) OUT`（在本位置构造 `*T`），其余形状在注册期 panic；`WithContext` 与 `Group` 均拷贝当前前缀与中间件快照，不继承 `r.in` 约束；`TypedRouter[*T].WithContext[D](func(*T) *D)` 可继续派生更具体的上下文 `*D`，父上下文在同请求内复用。
- 校验时机：`factory == nil`、nil 处理器或非结构体 `C` 在注册期 panic；工厂返回 nil 或携带错误 `*Ctx` 在首次请求时 panic，由 `RecoverHandler` 捕获。

## 静态文件与扩展边界

内核在保持零外部依赖的前提下，通过 `Router.Static`、`Config` 钩子与独立 `middleware/` 包提供扩展入口。

### 静态文件服务

`Router.Static`（`static.go`）基于标准库 `io/fs.FS` 提供单文件模式（直接映射固定资源）与目录模式（前缀挂载目录树），默认关闭目录列表浏览（`StaticConfig.Browse = false`），可选配置 SPA 回退文件（`StaticConfig.Fallback`）。目录服务推荐由调用方传入 `embed.FS` 或 Go 1.24+ 的 `os.Root.FS()`，将路径遍历与符号链接逃逸隔离在内核之外的文件系统能力层。

静态处理器通过两层包装将 `http.FileServerFS` 接入框架的错误与响应头契约：

- `serveWriter`（`static.go`）实现 `http.ResponseWriter` 与 `io.ReaderFrom`，保留 `sendfile` 零拷贝传输路径；当底层文件服务返回 5xx 时拦截响应并转为框架错误交由 `ErrorHandler` 统一处理，返回 4xx 时清除 14 个预置响应头，但为 `416 Range Not Satisfiable` 还原 `Content-Type` 与 `Content-Range`。
- `noSeekFile`（`static.go`）为非 `io.ReadSeeker` 的 `fs.File` 补上受限的 `Seek` 方法以适配 `http.ServeContent` 入口的 `sizeFunc`：仅在尚未 `Read` 且 `offset == 0` 时响应 `io.SeekEnd`（返回 `f.size`）与 `io.SeekStart`（返回 `0`），开始 `Read` 后任何 `Seek` 一律返回 `fs.ErrInvalid`，防止静默假倒带。

### 配置钩子与服务生命周期

- 服务启动与优雅停机：`App.Run` 与 `App.RunListen` 共用内部 `App.serve`（`app.go`）。默认 `http.Server` 超时设置为 `ReadHeaderTimeout: 5s`、`ReadTimeout: 10s`、`WriteTimeout: 15s`、`IdleTimeout: 90s`，调用方可通过 `Config.Server` 回调在监听前自定义 `http.Server`（包括 HTTP/2、TLS、连接钩子与 Go 1.26/1.27 新增的 `http.Server` 字段）。收到 `os.Interrupt` 或 `syscall.SIGTERM` 后，内核执行带 8 秒超时的 `Server.Shutdown`（小于容器默认 10 秒宽限期），超时后调用 `Server.Close()` 强制退出。
- 编解码与内容协商：`Config.Codecs` 在 `New` 阶段通过 `Codecs.resolve()` 完成注册表冻结，支持替换 JSON 引擎或按需接入其余 7 种内置结构化媒体编解码器，`Ctx.Send` 与 `negotiate` 在运行期只读查表。
- 中间件生态：官方中间件位于 `middleware/` 子包（如 `middleware/cors`、`middleware/csrf`、`middleware/limiter`），只依赖根包导出 API 与 `internal/` 共享原语，不反向侵入内核。

## 内核不变量与边界

内核的正确性与性能依赖以下五条不变量，后续演进不得破坏：

1. 单次路由查找：每个请求最多进入 `http.ServeMux.ServeHTTP` 一次；命中与未匹配决策全部在这次调用内通过 `ResponseWriter.mux` 完成交接，严禁为 404/405 或预检请求做二次路由探测。
2. 零 `r.WithContext` 分配：内核不在请求热路径上调用 `http.Request.WithContext` 或克隆 `http.Request`；请求作用域键值存储在池化的 `Ctx.store` 中，`Ctx` 自身实现 `context.Context`（`IsCanceled`、`Deadline`、`Done`、`Err`、`Value`）时仅透传只读的 `c.R.Context()`。
3. 整块复位归还：`Ctx.release` 必须通过整块结构体清零（`*c = Ctx{...}`）与 `*c.W = ResponseWriter{}` 复位状态，任何新增到 `Ctx` 或 `ResponseWriter` 的请求级字段默认自动清零，不依赖人工逐字段补写重置语句。
4. 响应提交与错误隔离：一旦 `c.W.committed()` 为真，框架不再向客户端覆盖状态码或追加错误正文；`ErrorHandler` 仅处理命中路由或用户中间件返回的错误，不接管 `NoMatchHandler` 错误，也不在 `c.IsCanceled() && errors.Is(err, context.Canceled)` 成立时被调用。
5. 零外部依赖与核心边界：根包与 `internal/`、`middleware/` 仅依赖 Go 标准库，不内置 ORM、模板引擎、任务调度、服务发现或全局单例状态。
