# mie 请求绑定层设计

`mie` 请求绑定层在零外部依赖、零 `unsafe` 且兼容 `net/http`（含中间件预解析 `r.PostForm`）的前提下，将绑定拆为两阶段：路由注册期按层 BFS 扫描目标结构体并缓存只读 `*Plan`，请求期依靠扁平 `kvBag`、裸媒体常量快路径和预分类 `fieldKind` 完成低分配写入。实现覆盖 `handler.go`、`ctx.go` 与 `internal/bind/` 下的 `plan.go`、`bind.go`、`form.go`、`field.go`、`parse.go` 七个文件；对外 HTTP 绑定契约见 [design-handler.md](design-handler.md)。

## 文件分工

| 文件 | 阶段 | 职责 | 入口符号 |
| :--- | :--- | :--- | :--- |
| `handler.go` | 请求期 | 池化不大于 4 KiB 的非空结构体 `IN` 并触发绑定 | `ctxHandler` |
| `ctx.go` | 请求期 | 编排中间件缓存、`BindBody`、`bind.Decode` 与错误映射 | `Ctx.Bind`、`Ctx.bindErr`、`Ctx.BindBody`、`Ctx.ContentType` |
| `internal/bind/plan.go` | 注册期 | 零 map BFS 扫描结构体、校验冲突并缓存只读 `*Plan` | `Plan`、`PlanFor`、`scan` |
| `internal/bind/bind.go` | 请求期 | 按固定信任顺序四步直发，内聚 Cookie 扫描与限流 | `Decode`、`bindForm`、`bindCookie`、`bindHeader`、`bindPath` |
| `internal/bind/form.go` | 请求期 | 池化缓存 query 与表单参数，64 对双模式自动升级 | `FormCache`、`kvBag`、`Reset`、`Type`、`Get` |
| `internal/bind/field.go` | 请求期 | 48 B `field` 顶层直达写入与文件缺失安全清零 | `field`、`(*field).set`、`(*field).setFile` |
| `internal/bind/parse.go` | 注册期与请求期 | 单一类型分类表、标量校验与通用反射转换 | `Deref`、`setValues`、`setScalar`、`classifyField`、`parseText` |

## 外部参考与取舍

| 机制 | 参考来源 | `mie` 的适配 |
| :--- | :--- | :--- |
| 扁平 `[]kv` 参数表 | `cloudwego/hertz`、`gofiber/fiber/v3` | 统一承载 query 与 urlencoded 表单；表单体保留 `string(b)` 拷贝换取零 `unsafe` 内存安全 |
| 64 对双模式退化 | `gofiber/fiber/v3`（`bindPairs` / `bindMap`） | 第 65 对由 `kvBag.parse` 迁入 `url.Values`，阻断 $O(F \times N)$ 平方级 DoS |
| 池化容量护栏 | `gofiber/fiber/v3`、`danielgtaylor/huma/v2` | `cap > 72` 直接丢弃不回池，回池前对整段容量 `clear` 防旧引用泄漏 |
| 池化 `vals` 与 `IndexByte` 切分 | `danielgtaylor/huma/v2`、Go 1.27 `net/url` | 循环外预扫 `;` 与 `%`/`+`，无转义整段跳过 `url.QueryUnescape` |
| RFC 6265 Cookie 扫描 | Go 标准库 `net/http` | `strings.IndexByte` 切分，剥外层双引号并校验字节；按分号分段计（含空段与尾随分号，对齐 `net/http`），超过 3000 段直接报错 |
| 零 map 按层 BFS | Go 结构体字段提升与遮蔽语义 | 单队列 `q` 三合一加 `seen` 线性查重，同层重复类型入队封顶 2 次防 $2^N$ 膨胀 |
| `index0 int32` 首层内联 | Go 标准库 `encoding/json/v2`（`reindex`） | 塞入 `field` 末尾对齐空洞保持 48 B，顶层字段 `index == nil` 免切片分配 |

## 注册期规划与匿名嵌入

`internal/bind/plan.go` 中的 `PlanFor` 在路由注册时拆开一层指针（多层指针直接返回声明错误），调用 `scan` 生成只读 `*Plan` 并存入进程级泛型缓存 `plans`。路由类型集合在编译期有界，缓存不设淘汰。

`Plan` 用固定数组 `fields [4][]field` 按 `0=form < 1=cookie < 2=header < 3=path` 分桶，文件字段单独存入 `files []field`。`scan` 在零 map、零排序前提下一次遍历完成匿名嵌入展平、遮蔽判定、冲突拦截与热路径预计算：

1. 单队列 `q []Node` 配合层边界 `start, end` 合并当前层、下一层与已访问集合。`q[start:end]` 存放当前层待扫结构体，`q[:end]` 拦截环与深层重复嵌入，`q[end:]` 承接下一层。当 `slices.IndexFunc(q, eq)` 命中 `q[:end]`（`j < end`）或下一层已存在第二份（`slices.ContainsFunc(q[j+1:], eq)`）时跳过入队，将同层重复类型入队上限封顶为 2 次，既保留双份入队触发同层菱形冲突检测，又把连续空菱形的队列规模锁死在 $\le 2V$。
2. 单切片 `seen []string`（16 B/槽，省去 `bool` 结构体填充）配合层水位 `base`、本层原地分区边界 `tagAt`、节点快照 `limit` 与临时写入边界 `untagEnd` 记录已见导出字段名，查重上限止于 `limit` 以跳过同结构体自查。切片分为三段：`seen[:base]` 为更浅层遮蔽区，`seen[base:tagAt]` 为本层无 tag 兄弟，`seen[tagAt:limit]` 为本层带 tag 兄弟。`keep := !last || len(q) > end` 标记是否需要落账（`last := n+1 == len(layer)`）：
   - 带位置 tag 字段经 `slices.Index(seen[:limit], sf.Name)` 查全表：`j < 0` 时标记绑定并在 `keep` 为真时追加至右端带 tag 区，`j >= base` 报 `ambiguous embedded field`，`j < base` 被浅层遮蔽跳过。
   - 无位置 tag 字段先查 `seen[tagAt:limit]` 抓本层带 tag 兄弟冲突；若 `keep` 为真，仅查本层无 tag 兄弟 `seen[base:tagAt]`（跳过浅层扫描）后写入并用 `untagEnd` 暂存，节点结束统一原地交换并入 `seen[base:tagAt]`。
   - 末尾节点首次触发下一层入队（`last && len(q) == end`）时，按 `node.typ.NumField()` 扩一次容量并直接补录 `[0:i)` 与 `sf`（翻层后仅作遮蔽无需查重，单未导出嵌入跳过扩容，嵌入在第 0 位时零次重扫）；平铺与终点结构体全程零写入、零分配。
3. 普通未导出字段在读取 tag 前直接跳过。路径经过未导出指针匿名嵌入时标记 `unexpPtr = true`；Go 反射无法对未导出指针字段调用 `Set`，内部出现任意位置 tag 时在注册期直接报错，纯 body 字段放行。
4. 合法导出字段在栈上构造公共 `field` 模板，一次性完成三项预计算。首层下标写入 `index0 int32`（顶层字段 `index == nil` 免分配 `[]int`，匿名嵌入字段用 `slices.Clip(append(node.index[1:], i))` 保存剩余路径）；声明 `header` tag 时经 `textproto.CanonicalMIMEHeaderKey` 规范化；非文件字段经 `classifyField` 预填 `kind` 与 `bits`。

循环体使用 `NumField()` 与 `Field(i)` 索引迭代，避免 `range Fields()` 迭代器生成逃逸闭包将 `seen`、`q`、`end` 拖上堆；声明错误由 `(*Plan).fail` 统一记录并早退。这一实现的代价是注册期线性扫描 `seen` 和 `q`，数百字段的超大结构体启动耗时高于哈希表方案，但每个类型只扫描一次，开销不进入请求热路径。

## 请求期执行与热路径

`handler.go` 的 `ctxHandler` 对不大于 4 KiB 的非空结构体 `IN` 从路由独享 `sync.Pool` 借出 `*IN` 传入 `c.Bind(p)`，随后用 `in, *p = *p, in` 单行完成值拷贝、清零并归还池（不用 `defer`，panic 时直接丢弃脏对象）。`ctx.go` 的 `Ctx.Bind` 依次执行中间件缓存查询、`Ctx.BindBody` 与 `bind.Decode`（纯 body 的 `*T` 路由补调 `bind.Deref`），错误交由 `Ctx.bindErr` 映射为 413、透传 `*Error`、透传 `context.Canceled` 与 `c.body.err` 或 400，中间件阶段回写 `c.bound`。

`internal/bind/bind.go` 的 `Decode` 按固定信任顺序直接调用 `(*Plan).bindForm`、`bindCookie`、`bindHeader`、`bindPath` 四步直发，跳过循环与 `switch` 分发。`bindForm` 先绑文本 `p.fields[0]`（出错早退不读大文件），再绑文件 `p.files`（纯文件结构体跳过 `parseQuery`）。

### kvBag 双模式与池化边界

`internal/bind/form.go` 的 `FormCache` 持有两个 `kvBag`（分别承载 URL query 与 urlencoded 表单体）以及随 `Ctx` 池化的查询缓冲 `vals []string`。`kvBag.parse` 在循环外预扫 `;`（出现即直接报错）与 `%`/`+`，无转义字符时整段跳过 `url.QueryUnescape`，任一非法转义立即清空并中止。64 对以内追加到扁平 `[]kv`，第 65 对由 `kvBag.parse` 一次性迁入 `url.Values`。

`kvBag.lookup` 在扁平模式下复用池化 `vals []string`，升级后直接查 `b.m[name]`。中间件预解析的 `r.PostForm` 与 `multipart/form-data` 文本字段由 `parseForm` 直接挂到 `b.m`。`kvBag.reset` 与 `FormCache.Reset` 在 `cap > 72`（`maxPoolableCap`，兼容 Go 1.27 `growslice` 在 33~64 对时扩出的 `cap = 71`）时丢弃缓冲，否则归零切片并用 `clear` 清空引用（`kvBag.reset` 与 `FormCache.Reset` 均清各自底层数组的整段容量 `[:cap]`），由 `internal/bind/form_test.go` 的 `TestFormCacheResetValsClearsTailAndDropsOversized` 锁定。

这一设计的代价有三项：64 对以内 `lookup` 的线性扫描复杂度为 $O(F \times N)$（$F$ 为表单字段数，$N \le 64$），第 65 对触发一次迁移拷贝，每个池化 `Ctx` 常驻至多两组（`q` 与 `f`）各 72 个 `kv` 与 72 个 `string` 槽位的底层数组（受 `maxPoolableCap = 72` 封顶，Go 1.27 实际扩到 71 槽位）。

### 字段预分类与延迟分配写入

`internal/bind/parse.go` 的 `classifyField` 在注册期单趟完成位置参数合法性校验与热路径类型位宽预判，不支持的类型返回零值 `kindInvalid`。`[]string` 特例仅在剥壳前匹配一次，阻止 `[][]string` 等嵌套切片漏过。`hasNilableTextEmbedding` 再拦住直接或经匿名值嵌入包含零值为 nil、实现 `TextUnmarshaler` 的匿名指针或接口字段的类型：判断只看嵌入是否存在，即使外层自行重写了 `UnmarshalText` 也一律在注册期拒绝；自定义包装请把嵌入改成具名字段。普通指针字段仍由 `setValues` 按需分配后调用；值嵌入没有 nil 入口，继续允许，但其中如果还包含上述 nil 嵌入字段也会整体拒绝。

`internal/bind/field.go` 的 `(*field).set` 使用指针接收者避免复制 48 B `field`。空切片直接返回，保证未传参时不分配中间 `nil` 嵌入指针；顶层字段（`f.index == nil`）经 `out.Field(int(f.index0))` 后循环 0 次直达，7 类常见具体类型按 `f.kind` 直达写入。`(*field).setFile` 在文件缺失时从 `out.Field(int(f.index0))` 沿 `f.index` 逐层推进，遇 `nil` 嵌入指针直接早退，其余复用 `deref` 解引用并清零叶字段，防止 JSON 或 XML body 伪造 `*multipart.FileHeader`，同时避免中间 `nil` 指针分配与 `FieldByIndexErr` 的错误对象分配。

代价在于 `field` 增加 `kind` 与 `bits` 两字节元数据，4 类 `strconv` 标量解析分支（`bool`/`int`/`uint`/`float`）在 `(*field).set` 与冷路径 `setScalar` 中各维护一份，`string` 走 `SetString`，`time.Duration` 复用 `setDuration`。指针、数组、命名切片与 `encoding.TextUnmarshaler` 统一回落 `setValues`，其中 `reflect.Slice` 分支保留带 `v.CanAddr()` 守卫的 `[]string` 零装箱快路径。

### 裸媒体快路径与 Cookie 扫描

`ctx.go` 的 `Ctx.ContentType(true)` 用 `switch` 直接匹配 10 个已知裸媒体常量（2 种表单加 8 种内置结构化媒体），跳过总会分配参数 map 的 `mime.ParseMediaType`，且不读取 `c.app.config.Codecs`。带参数、大小写混写或自定义媒体回落 `mime.ParseMediaType`，解析失败置空触发 415，由 `ctx_test.go` 的 `TestContentTypeKnownMediaSkipsParse` 与 `TestContentTypeCodecEntriesAreBareMedia` 锁定。`internal/bind/form.go` 的 `parseForm` 对两种裸表单头做同构兜底，覆盖脱离 `Ctx` 直接调用 `bind.Decode` 的场景。

`internal/bind/bind.go` 的 `(*Plan).bindCookie` 在单行 `Cookie` 头长度小于 `maxCookies`（3000）时跳过预扫（分号数加 1 至多等于上限，分号段数不会越界）。`parseValue`（RFC 6265 去双引号与字节校验）与 `lookup`（`strings.IndexByte` 切分 `;` 与 `=`）内聚为局部函数，Go 1.27 编译器将两者内联，单值复用栈上 `var one [1]string` 不逃逸。代价是每个带 `cookie` tag 的字段都会扫描一遍 `Cookie` 头，超限预扫再额外扫描一遍，合计复杂度 $O((C+1) \times H)$，$H$ 为 `Cookie` 头总字节数（`maxCookies` 限制分号段数，不限制字节数，`H` 仅受 `net/http` 的 `MaxHeaderBytes` 约束），用少量字段的线性扫描换取免建 `map[string][]string`。

## 刻意保留的分配与清零

`internal/bind/form.go` 的 `parseForm` 保留 `string(b)` 拷贝，不使用 `unsafe.String`。`c.body.buf` 在定长小请求体下随 `Ctx` 跨请求复用（`ctx.go` 的 `Ctx.release`），零拷贝转 `string` 会导致后续请求覆写尚未消费的业务字段内容。保留拷贝付出 1 次与表单体等长的堆分配（`BindForm` 基准中为 48 B），换取零 `unsafe` 与跨请求内存安全。

`send.go` 的 `Vary: Accept` 与 `ctx.go` 的 `Content-Type` 每次各自创建独立的 1 元素 `[]string`，不共享包级只读切片。第三方中间件或自定义 `ResponseWriter` 可能就地改写 `h[k][0]`，共享底层数组会引发跨请求响应头污染。两处各付出 16 B / 1 次分配，由 `ctx_test.go` 的 `TestSendIsolatesVarySlice` 与 `TestTypeIsolatesHeaderSlice` 锁定。

`ctx.go` 的 `Ctx.release` 维持整块字面量重置 `*c = Ctx{...}`。整块字面量在结构体新增字段时自动归零，防止遗漏导致跨请求状态泄漏；与逐字段原地清零相比，`benchstat` 实测无统计显著差异（几何均值 `+0.03%`，$p \in [0.165, 0.912]$）。

## 关键不变量

来源覆盖优先级固定为 `body < form < cookie < header < path`，其中 `form` 内 query 优先于 form body，文本 `fields` 先于文件 `files` 早退。该顺序由 `ctx.go` 的 `Ctx.Bind` 先调 `BindBody`、`internal/bind/plan.go` 的 `scan` 按 `0..3` 写入 `Plan.fields` 与 `internal/bind/bind.go` 的 `Decode` 四步调用共同保证。

类型校验与热路径分类由 `internal/bind/parse.go` 的 `classifyField` 单一定义。`[]string` 特例必须在指针/切片剥壳前匹配，避免剥壳后的元素类型误入 `kindStringSlice` 放行 `[][]string` 等非标量组合类型。

`FormCache` 与 `Ctx` 共享池化生命周期。增删 `FormCache` 字段时必须同步更新 `internal/bind/form.go` 的 `FormCache.Reset`，确保旧请求引用全部清零且超限缓冲不回池。

## 性能验证与分配归因

`internal/bind` 热路径本身零分配（可通过 `go test -bench=BenchmarkKVBagShortQuery -benchmem ./internal/bind` 验证短 query 解析与查值 `0 B/op, 0 allocs/op`）。端到端四源绑定中，`bind` 层仅在两处有意保留分配以换取内存安全：

- `[]string` 字段写回目标结构体时执行 `slices.Clone`，脱离池化复用的 `FormCache.vals`；
- `application/x-www-form-urlencoded` 表单体执行 `string(b)` 拷贝，避免 `unsafe` 零拷贝在请求结束后悬空。

完整端到端耗时、内存对比与复现方法见 [benchmark.md](benchmark.md)。
