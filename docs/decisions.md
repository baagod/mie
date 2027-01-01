# 设计决策与取舍

记录源码本身推不出的架构取舍、安全红线与「为什么不做」。实现机制、契约与基准见 [docs/](./)。

## 1. 处理器与输入绑定

- **`OUT` 必须是类型参数**：Go 函数类型不协变，签名若写成 `func(*Ctx, IN) any`，`func(*Ctx, IN) string` 无法传入，类型推断随之失效。
- **复用缓冲与值结构体池化上限均锁死 4 KiB**：`Ctx.Body()`（`preallocBody`）与 `handlerFn` 的 `*IN` 池（`maxPooledIN`）仅服务小请求与小结构体；大包、chunked 或解压撑大的缓冲绝不回池防常驻内存，代价是 `c.Body()` 切片仅在当前请求内有效（跨请求留存需 `c.Body(true)` 或 `bytes.Clone`；已验证 Go 1.27 `encoding/json/v2` 对输入切片均做拷贝）。
- **手扫 `Cookie` 头与扁平 `kvBag` 替代标准库全量解析**：`r.Cookies()` 会分配 `[]*http.Cookie`，`url.ParseQuery` 会建双 `map`；在常规 1-2 个 Cookie 或 `<= 64` 对查询参数下，手扫与池化扁平切片零分配且更快，超 64 对自动退化为 `url.Values` 防 $O(F \times N)$ DoS（详见 [design-bind.md](design-bind.md)）。

## 2. 响应载体与 `Format[T, M]`

- **公开 5 个字段并提前对齐 Go 1.28**：`Data`、`Err`、`Status`、`Type`、`Headers` 全部公开以支持字面量构造（Go 1.28 起可省类型名与 `&`），删除与字段重名的 getter、链式配置方法与 `Split()`；`Type` 仅在 `Result` 下生效（固定格式下 `Media()` 优先返回 `M.Media()`）；因字面量可能写入 typed-nil `Err`，`Format.sendPtr` 统一经 `nilErr(f.Err)` 清洗。
- **12 个具名别名保持值类型 `= Format[T, ...]`**：Go 1.27 下指针别名不能用于字面量构造（`&mie.JSON[T]{}` 无法编译）；保持值类型同时兼容 1.27 字面量与 1.28 隐式指针转换。
- **`KV` 保持 `{Key, Val string}` 不加 `Add bool`（直接复用 `xtype.KV`）**：保持通用二元键值对语义，不为单次响应头扩张第 3 字段；`applyMeta` 单批预分配切片并用栈上切片记录已写规范头名去重，首次出现覆盖预设头（`Vary` 已有前置值时追加不覆盖），同切片内重复同名头（如多条 `Set-Cookie`、`Link`）忽略大小写原生追加，并以 `slices.Clip` 隔离相邻槽位。
- **双私有接口 + double-dispatch 单次拆包**：未导出 `ptrCarrier` / `carrier` 封死包外伪造类型，指针载体优先走 `ptrCarrier` 避开 `(*Format)(nil)` 解引用 panic 与值拷贝；拆包后直入 `sendAny`，防止嵌套 `Format` 把外层成功头漏进错误响应。
- **`Format.sendPtr` 统一传 `f.Data`，不偷传 `&f.Data`**：偷传 `&f.Data` 虽可少一次 `reflect.New`，但会把动态类型从 `T` 改为 `*T`，导致带指针接收者 `MarshalXML`/`MarshalText`/`MarshalYAML` 的类型在裸返 `T` 与返 `*XML[T]` 时输出不一致。
- **公开 `Ctx.Send(v any)` 不加 `media ...string`**：显式媒体已有 `Format[T, M]` 与 `c.Type(media)`，加变参会与静态媒体语义冲突。

## 3. 响应输出链路与零逃逸边界

- **协商命中 `ownMedia` 天然免查 `Codecs.lookup`**：经 Go 1.27.5 `net/http/internal/sniff.go` 核实，`http.DetectContentType` 返回的所有 `application/*` 均不含 `+json`/`+xml` 且与内置 8 种结构化媒体零交集，可直接跳过查表。
- **内容协商（含 `Static` SPA Fallback）显式忽略 `q` 权重，按 `Accept` 书写顺序匹配**：现代 API 按契约交互、主流浏览器亦按权重降序发送 `Accept`，顺序匹配即可保留命中即短路的快路径；完整 `q` 语义会强制引入特异度状态机与全串扫描，且极易背上 `q=0` / 非法浮点 / 多参数解析的长期兼容债。确需按 `q` 精细协商时，可在中间件自行解析后调用 `c.Type(...)` 绕过内置协商。
- **零逃逸边界（`-gcflags="-m"` 实证）**：
  - `sendAny` 不可在主路径无条件 `out = v`，必须隔离在 `!isRaw` 与冷路径 `codec.Encode` 内，否则 `string`/`[]byte` 会退化为堆装箱；
  - 泛型 `(*ResponseWriter).write[T any]` 仅接受包内传入的 `string`/`[]byte`，靠单态化与直接断言保零逃逸，新增原始写入类型时须同步扩展断言分支。

## 4. 应用上下文（`TypedRouter[C]`）

- **独立 `TypedRouter[C]` 而非泛化 `Router[C]`**：泛化 `Router[C]` 会把类型参数扩散到导出的 `HandlerFunc`，爆炸半径远大于百行 `typed.go`；HTTP 动词集封闭（6 个动词 + `Handle`），维护面不会随迭代膨胀。
- **工厂懒执行且不返回 `error`**：鉴权与拒绝属于中间件职责（不调 `Next` 即可），工厂只负责组装上下文，避免在 `typedHandler` 引入第二条错误通道；懒执行保证未命中的路由零开销，且工厂 panic 落在链内可定位当前 `c.index`。

## 5. 客户端 IP 与反向代理信任

- **零配置默认安全，不提供 `TrustAll` 或 `"*"` 语法糖**：主流框架默认全信任反复引发代理头伪造漏洞；全放开只允许显式写 `0.0.0.0/0` 与 `::/0`。
- **按 `(Header, Proxies)` 成对声明并严格 fail-closed**：多代理链路（如 CDN + 内网网关）各信各的网段互不串台；任意非法项、空段、多行单值头或畸形 RFC 7239 `Forwarded` 一律停止解析回退 `peer`，绝不跳过非法项落入攻击者控制的左半段（详见 [design-ip.md](design-ip.md)）。

## 6. 明确不做的性能优化（红线）

基于 Go 1.27.5 pprof 实测，以下 3 处热点明确不优化，避免为跑分破坏安全或精简原则：

1. **响应头 `Vary` / `Content-Type` 的 2 次分配（32 B）**：`http.Header` 为 `map[string][]string`，共享全局或池化切片会被第三方中间件原地改写或跨请求污染；改用规范常量键 + 原地 `[]string{value}` 换取绝对隔离。
2. **`FormCache.parseForm` 的 `string(b)` 拷贝（48 B / 1 alloc）与 `Ctx.release` 整块清零**：`c.body.buf` 跨请求复用，不用 `unsafe.String` 避免悬垂竞争；`Ctx.release` 保持 `*c = Ctx{...}` 整块清零，避免新增字段时遗漏复位。
3. **`http.ServeMux` 路由与不可关闭的 `defer recover()`**：零依赖复用标准库与内置 panic 护栏的必然成本。
