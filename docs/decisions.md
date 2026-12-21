# 设计决策与取舍

记录代码本身推不出的架构取舍、安全红线与「为什么不做」。契约规格见 [design-handler.md](design-handler.md)，实测数据见 [benchmark.md](benchmark.md)。

## 1. 处理器与输入绑定

- **`OUT` 必须是类型参数**：Go 函数类型不协变，签名若写成 `func(*Ctx, IN) any`，`func(*Ctx, IN) string` 无法传入，类型推断随之失效。
- **通过只读 `*route` 传递预规划 `*bind.Plan`**：注册期一次性校验并固化 `chain`、`in` 与 `*bind.Plan`，运行期不再每请求查 `xsync.Map`；纯 body 值结构体路由直接跳过 `FormCache` 与 `bind.Decode`，手调不同类型 `c.Bind(&other)` 时回落查表。
- **`Ctx.Body()` 复用的缓冲上限为 4 KiB（`preallocBody`）**：对不超过 4 KiB 且未超 `MaxBodyBytes` 的定长请求复用池化 `Ctx` 内部缓冲；大包、chunked、读取出错或解压中间件撑大超过 `preallocBody+1` 时绝不回写池中，防大内存常驻。代价是切片仅在本次请求生命周期内有效（跨请求留存传 `c.Body(true)` 或 `bytes.Clone`）；已验证 Go 1.27 `encoding/json/v2` 对 `string`/`[]byte`/`jsontext.Value` 均拷贝，不共享输入切片。
- **值结构体 `IN` 池化上限 4 KiB（`maxPooledIN`）**：`ctxHandler` 仅对 `Struct && 0 < Size <= maxPooledIN` 建 `sync.Pool` 复用 `*IN`，消除 `c.Bind(&in)` 装箱导致的堆逃逸；`in, *p = *p, in` 一行完成值拷贝并清零 `*p` 后归还，`Bind` 阶段 panic 时不 `Put` 直接丢弃脏对象。
- **零分配扫描 `Cookie` 头替代 `r.Cookies()`**：`r.Cookies()` 会全量解析并分配 `[]*http.Cookie`；直接扫描 `r.Header["Cookie"]` 并对齐 `net/http` 的 RFC 6265 字节校验与 `maxCookies = 3000` 上限，消除 2 次分配。按 `p.fields[1]` 外层循环配合 `strings.IndexByte` 重扫在常规 1-2 个 cookie 字段下比建 `map` 更快且零分配。
- **零 `map` 扁平 `kvBag` + `fieldKind` 预编译分发**：99.9% 正常请求（`<= 64` 对）以随 `Ctx` 池化复用的扁平 `[]kv` 与 `vals []string` 替代 `net/url.ParseQuery` 双 `map`，超限自动退化为 `url.Values` 防 $O(F \times N)$ DoS，并以整串 `%`/`+` 守卫跳过无转义 `url.QueryUnescape`；注册期 `classifyField` 预判常见具体类型（`string`/`bool`/`int*`/`uint*`/`float*`/`[]string`/`time.Duration`）让 `(*field).set` 绕开通用反射分发（详见 [design-bind.md](design-bind.md)）。

## 2. 响应载体与 `Format[T, M]`

- **公开 4 个字段并提前对齐 Go 1.28**：`Data`、`Err`、`Status`、`Headers` 全部公开，支持字面量直接构造（Go 1.28 起可省略类型名与 `&`）；同时删去与字段重名的 getter 及 `Split()`，公开方法收口为 `With` / `Error` / `Meta` / `Header` / `Media`。因 `Err` 可由字面量直接写入 typed-nil，`sendFormat` 统一经 `nilErr(r.Err)` 清洗。
- **12 个具名别名保持值类型 `= Format[T, ...]`**：Go 1.27 下指针类型别名不能做字面量构造（`&mie.JSON[T]{}` 无法编译）；保持值类型同时兼容 1.27 字面量与 1.28 隐式指针转换。
- **`Header` 保持 `{Key, Value string}` 不加 `Add bool`**：增加第 3 字段会破坏位置字面量 `{"X-A", "1"}`；不能逗号合并的多值头（如多条 `Set-Cookie`）直接走标准库 `http.SetCookie`。
- **`Meta` 恒返非 `nil`、`Header` 预分配容量 2**：`Meta(0)` 同样返回非 `nil` `*Format`，避免返回值是否为空随运行时参数漂移；`Meta` 用 `slices.Clip` 防写穿外部切片，`Header` 在 `cap == 0` 时预分配 2 且不 `Clip`，避免链式 `.Header().Header()` 反复拷贝。
- **双私有接口 `ptrCarrier` / `carrier` + double-dispatch 单次拆包**：未导出方法 `sendPtr`/`sendValue` 封口包外同名伪造类型；指针载体优先走 `ptrCarrier` 避开 `(*Format)(nil)` 值接收者解引用 panic 与整结构体拷贝；回调 `c.sendFormat` 后直接进 `c.sendAny`，保证载体只拆最外层一次，嵌套 `Format` 不会把外层成功响应头漏进错误响应或覆盖外层媒体。
- **`sendFormat` 统一传 `r.Data`，不对结构体偷传 `&r.Data`**：偷传 `&r.Data` 虽可省去一次 `reflect.New`，但会把交给 `codec.Encode` 的动态类型从 `T` 偷偷改成 `*T`，导致带指针接收者 `MarshalXML`/`MarshalText`/`MarshalYAML` 的结构体在裸返 `T` 与返 `*XML[T]` 时输出不一致，并破坏按值断言的自定义编码器。
- **公开 `Ctx.Send(v any)` 不加 `media ...string`**：显式媒体已有 `Format[T, M]` 与 `c.Type(media)`，公开 `Send` 再加变参会与静态媒体语义冲突。

## 3. 响应输出链路与零逃逸边界

- **四层正交职责**：`handler.go` 只做 `IN → h → error / c.send` 包装；`send.go` 承载唯一泛型流水线 `send[T]` / `sendAny[T]`；`negotiate.go` 只做纯 MIME 协商；`codecs.go` 只做固定 8 种结构化媒体表，不维护 `Send`/`sendRaw` 平行流水线。
- **协商命中 `ownMedia` 天然免查 `Codecs.lookup`**：经 Go 1.27.5 `net/http/internal/sniff.go` 核实，`http.DetectContentType` 返回的所有 `application/*` 均不含 `+json`/`+xml` 且与 8 种 `Codecs` 零交集，因此 `media == ownMedia` 在数学上必然表外，可直接跳过查表。
- **内容协商（含 `Static` SPA Fallback）显式忽略 `q` 权重，按 `Accept` 书写顺序匹配**：
  - 现代 API 均由客户端与服务端按契约定制，主流浏览器亦按权重降序发送 `Accept`，按顺序匹配即可覆盖绝大多数真实流量，并保留命中即短路的快路径；
  - 完整 `q` 语义无法靠简单最大值实现，`application/json;q=0, */*;q=0.8` 会强制引入特异度状态机与全串扫描，且极易背上长期兼容与边界维护债：
    - Fiber v3 围绕 `Accept` 参数与 `q` 权重多轮返工（`#2387` / `#3383` / `#4993` 的特异度、参数 map 池化污染与 `charset` 误判，`#4915` / `#4935` 的 `-0` / `nan` / `1.` 与 Java `HttpURLConnection` 默认 `q=.2` 冲突）；
    - Huma `SelectQValueFast` 历经多轮修复（`#961` / `#1128`）后仍实测存在 `q=0` 落回 `1.0`、多参数误切、`q=inf` 生效及 `#1128` 补丁导致末项 `q` 失效等缺陷；
  - 确需按 `q` 精细协商的多格式开放 API，可在中间件或处理器中自行解析后调用 `c.Type(...)` 绕过内置协商。
- **零逃逸边界（`-gcflags="-m"` 实证）**：
  - `sendAny` 不可在主路径无条件 `out = v`，必须隔离在 `!isRaw` 与冷路径 `codec.Encode` 内，否则精确 `string`/`[]byte` 会退化为堆装箱；
  - 泛型 `(*ResponseWriter).write[T any]` 仅由包内 `Write`/`WriteString`/`sendAny` 传入 `string` 或 `[]byte`，靠单态化与直接类型断言保零逃逸；若新增原始写入类型，须同步扩展断言分支。
- **移除全局共享响应头切片（以 32 B / 2 allocs 换绝对隔离）**：`http.Header` 是 `map[string][]string`，共享全局切片或池化 `Ctx` 内联数组都会在第三方中间件就地改元素或 `ResponseRecorder` 跨请求读取时引发污染。改用规范常量键 + 原地 `[]string{value}`，消灭全部全局可变状态。

## 4. 应用上下文（`TypedRouter[C]`）

- **独立 `TypedRouter[C]` 而非泛化 `Router[C]`**：泛化 `Router[C]` 会把类型参数扩散到导出的 `HandlerFunc`，爆炸半径远大于 100 行的 `typed.go`；HTTP 动词集封闭（5 个动词 + `Handle`），重复面不会随迭代增长。
- **工厂懒执行且不返回 `error`**：拒绝请求属于中间件职责（不调 `Next` 即可），工厂只负责组装上下文，避免在 `typedHandler` 引入第二条错误通道；懒执行确保不经该路由的请求零开销，且工厂 panic 落在链内可定位当前 `c.index`。
- **层键 `*int` 缓存而非按类型缓存**：每层 `WithContext` 分配独立 `key *int` 写入 `c.typed`，确保同类型多层派生互不干扰，且不经过 `c.Value`（避免把框架键暴露进 `req.Context()`）。
- **私有约束 `[C mieCtxCarrier]` 在编译期拦住值嵌入**：指针嵌入会把 `*Ctx` 的 `mieCtx()` 提升到值 `C`，值嵌入只提升到 `*C`；编译期即可拒绝值嵌入、命名字段包装与 `C = Ctx`，跨层值嵌入则在首次请求由 `(*tc).mieCtx() == c` 拦下。

## 5. 客户端 IP 与反向代理信任

- **零配置默认安全，不提供 `TrustAll` 或 `"*"` 语法糖**：对照 Chi（CVE-2026-72815）、Echo（CVE-2026-118653 / 118265）、Gin（默认全信任导致下游 CVE-2026-86041）与 Fiber v3 的收敛方向，安全边界不能靠默认放开加日志警告兜底；全放开只允许显式写 `0.0.0.0/0` 与 `::/0`。
- **按 `(Header, Proxies)` 成对声明**：同一服务同时接入 CDN 与内网网关时各信各的网段，互不串台；启动期一次性校验头名合法性与 CIDR 并编译为只读 `[]netip.Prefix`。
- **严格防伪造解析**：单值头出现多行或逗号一律拒绝回退 `peer`；`X-Forwarded-For` 从右往左剥离可信代理，遇非法项或空段立即停止回退 `peer`（绝不跳过，防止落入攻击者控制的左半段），全链可信时取最左侧合法 IP。
- **支持 RFC 7239 `Forwarded`**：仅提取 `for` 即可满足 `Ctx.IP()` 的职责，标准头在现代代理与 CDN 中可用。解析从右向左、引号感知，只认唯一 `for`；未加引号仅限纯 IPv4，带引号支持 `IPv4`、`[IPv6]` 及可选数字/混淆端口；`unknown`、混淆标识、缺失或重复 `for`、zone 或未闭合引号一律 fail-closed 回退 `peer`。非 `for` 参数不做完整词法校验，详见 [design-ip.md](design-ip.md)。

## 6. 明确不做的性能优化（红线）

基于 Go 1.27.5 pprof 实测，以下 3 处热点明确不优化，避免后续为跑分破坏安全或精简原则：

1. **响应头 `Vary` / `Content-Type` 的 2 次分配（32 B）**：防外部改写共享切片的安全底线，不回退。
2. **`FormCache.parseForm` 的 `string(b)` 拷贝（`BindForm` 基准中 48 B / 1 alloc）与 `Ctx.release` 整块清零**：`c.body.buf` 跨请求复用，不用 `unsafe.String` 避免悬垂竞争；`Ctx.release` 保持 `*c = Ctx{...}` 整块清零（实测逐字段原地重置无显著收益且破坏新增字段自动清零安全网）。
3. **`http.ServeMux` 路由与不可关闭的 `defer recover()`**：分别是零依赖复用标准库与内置安全护栏的必然成本。
