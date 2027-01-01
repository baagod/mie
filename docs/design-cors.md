# mie CORS 中间件设计

`github.com/baagod/mie/middleware/cors` 在根仓库同 `go.mod` 下以独立零依赖子包提供基于 Go 1.27 标准库的跨源资源共享（CORS）中间件，不修改 `mie` 根包。中间件在启动期将 `Config` 编译为只读策略并校验安全不变量，运行期无锁、无正则、不包装 `http.ResponseWriter`，并与 `middleware/csrf` 共同复用内部包 `internal/xorigin` 的精确来源与受控子域通配原语。源码位于 `middleware/cors/cors.go`、`internal/xorigin/origin.go` 与 `middleware/csrf/csrf.go`；跨模块核心路由契约见 `docs/design-core.md`，跨源写防护见 `docs/design-csrf.md`。

## 1. 公开契约与挂载边界

全包仅导出 `Config` 与 `New` 两个符号，配置校验全部在启动期完成，运行期只读并发安全：

```go
type Config struct {
	AllowOrigins     []string
	AllowOriginFunc  func(c *mie.Ctx, origin string) bool
	AllowMethods     []string
	AllowHeaders     []string
	ExposeHeaders    []string
	AllowCredentials bool
	MaxAge           int
}

func New(cfg Config) mie.HandlerFunc[struct{}, error]
```

中间件必须挂载在根 `app.Use(cors.New(...))` 上，禁止挂载在 `Router.Group.Use`。`App.ServeHTTP` 在未命中路由或方法返回 404/405 前会先执行根 `App.Use` 链，并在进入前由 `App.ServeHTTP` 清理 `http.ServeMux` 预置的 `Content-Type`、`X-Content-Type-Options` 与原始 405 `Allow` 头，使未注册 `OPTIONS` 路由的预检请求可直接由本中间件短路返回 `204 No Content`。需要按路径区分来源策略时，在根 `app.Use` 中通过 `AllowOriginFunc` 读取 `c.R.URL.Path` 判定（未注册 `OPTIONS` 路由的预检请求 `c.Pattern()` 恒为空，不可用于分支）。

构造期采用 fail-fast 策略，仅拦截安全不变量违规与空串，命中以下任一条件立即 `panic`：

| 配置项 | 启动期 `panic` 条件 | 编译结果 |
| ----- | ----- | ----- |
| 来源必填 | `len(AllowOrigins) == 0 && AllowOriginFunc == nil` | 阻止零值空配置裸跑；仅配 `AllowOriginFunc`（含 `AllowCredentials: true`）合法 |
| `AllowOrigins` | 任一项为 `""`、`"null"`、非法精确来源或非法通配语法；`AllowCredentials: true` 时含 `*`；或含 `*` 时同时配置其他来源或 `AllowOriginFunc`（`*` 须独占） | 非凭证独占 `*` 时置通配标记；否则去重写入精确切片与子域通配切片 |
| `AllowMethods` | 任一项为 `""`；或 `AllowCredentials: true` 时含 `*` | 留空采用默认 7 方法（`GET`、`HEAD`、`POST`、`PUT`、`PATCH`、`DELETE` 与 RFC 10008 `QUERY`）；非凭证含 `*` 时设为通配；否则去重并预拼静态字符串 |
| `AllowHeaders` | 任一项为 `""`；或 `AllowCredentials: true` 时含 `*` | 留空不额外放行非安全头；非凭证含 `*` 时若同时列出 `Authorization` 则预拼 `"*, Authorization"`，否则预拼 `"*"`；非通配模式预拼原样展示串并将匹配表统一转小写去重 |
| `ExposeHeaders` | 任一项为 `""`；或 `AllowCredentials: true` 时含 `*` | 留空不输出该头；非凭证含 `*` 预拼 `"*"`；否则去重预拼静态字符串 |
| `MaxAge` | 无 `panic` 条件 | `0` 不输出，负数输出 `"0"` 禁止缓存，正数启动期格式化为整数秒字符串 |

启动期刻意不做大小写规范化、纯空白字符串或 RFC 9110 token 字符检查等防开发者手误校验；此类手误在运行期自然按字面匹配 fail-closed，避免启动校验滑坡膨胀。`New` 在构造期完成切片去重与拷贝，调用方在 `New` 返回后修改传入的 `Config` 切片不影响已编译策略。

## 2. 共享来源原语（`internal/xorigin`）

`internal/xorigin` 抽离精确来源校验与子域通配匹配，供 `middleware/cors` 与 `middleware/csrf` 共同复用，仅导出值类型 `Subdomain` 以及 `ValidateExact`、`ParseWildcard`、`Subdomain.Match` 三个原语。

* `ValidateExact(raw)` 仅接受 `http://` 或 `https://` 开头、不含 `*`、经 `url.Parse` 校验无路径/查询/片段/用户信息且无末尾空冒号（如 `https://example.com:`）的精确来源。

* `ParseWildcard(pattern)` 从右向左定位最后一个 `*`，仅接受 `http(s)://*.`（单级子域）与 `http(s)://**.`（多级子域）加合法基础域名与可选固定端口，不支持裸域、多段 `*`、协议通配或端口通配。

* `(s Subdomain) Match(origin)` 零值安全（`s.prefix == ""` 直接返回 `false`），运行期零分配，仅允许子域标签出现小写 ASCII 字母 `a-z`、数字 `0-9`、连字符 `-` 以及多级模式下的非连续 `.`，阻断首尾点、连续 `..` 及 `@`、`/`、`?`、`#`、`:`、大写字母等子域注入绕过。

配置解析层（`ValidateExact` 与 `ParseWildcard` 共用 `validHost`）刻意仅校验 URL 结构（无路径/查询/片段/用户信息且无末尾空冒号），不做 DNS 域名拼写校验（如前导点、双点或下划线）；此类配置误写在运行期天然 fail-closed，不构成安全风险。而运行期 `Subdomain.Match` 面向外部不可信的 `Origin` 请求头，因此执行逐字节白名单校验。

`middleware/csrf` 将精确 `TrustedOrigins` 委托给 Go 标准库 `http.CrossOriginProtection.AddTrustedOrigin`，将含 `*` 的通配规则统一交由 `internal/xorigin` 解析与匹配。

## 3. 请求热路径与协议语义

中间件通过规范化常量键直接读写 `c.R.Header` 与 `wh := c.W.Header()`，跳过 `textproto.CanonicalMIMEHeaderKey` 开销，且在调用 `c.Next()` 前直接写入响应头，保持 `http.ResponseWriter` 未被包装（不破坏 `Flusher`、`Hijacker` 等可选接口）。

### 3.1 预检请求路径

仅当同时满足 `c.R.Method == http.MethodOptions`、`len(c.R.Header[HeaderOrigin]) > 0` 与 `len(c.R.Header[HeaderAccessControlRequestMethod]) > 0` 时判定为 CORS 预检；普通 `OPTIONS` 请求透传给业务路由。预检路径按以下顺序校验，任一步失败直接写出 `204 No Content`（空响应体、不写任何 `Access-Control-Allow-*` 头、不写 `Vary`、不打拒绝日志）并终止请求：

1. **基本形态与方法判定**：必须仅携带 1 条 `Origin` 头与 1 条非空 `Access-Control-Request-Method` 头；非通配方法模式下对 `allowMethods` 做区分大小写匹配。

2. **请求头判定**：遍历多行 `Access-Control-Request-Headers`，以零闭包 `strings.Cut` 按逗号分段并由 `trimOWS` 剥离首尾空格与制表符。每轮迭代先递增计数并在超过 `maxACRHCount`（64，含空逗号段）时直接拒绝，防止逗号 DoS。非通配模式通过 `containsFold` 匹配预转小写的白名单（先做 `s == target` 快路径命中标准库 `memequal` SIMD，未命中再回退 `strings.EqualFold`）；非凭证 `AllowHeaders: ["*"]` 模式放行非 `Authorization` 头，仅在配置为 `["*", "Authorization"]` 时以 O(1) 短路全放行。

3. **来源判定**：放在所有纯内存静态校验之后执行，避免非法方法或非法请求头预检触发动态 `AllowOriginFunc` 回调。非凭证 `AllowOrigins: ["*"]` 模式遵循 WHATWG Fetch §4.9，接受任意单个非空 `Origin`（含 `Origin: null`）并输出 `Access-Control-Allow-Origin: *`；非通配模式严格拒绝 `""`、`"null"` 及多值 `Origin` 头，且在进入 `AllowOriginFunc` 前短路拦截 `""` 与 `"null"`。静态白名单始终优先于 `AllowOriginFunc` 短路。

4. **放行写出**：写出 `Access-Control-Allow-Origin`、`Access-Control-Allow-Methods` 及按需的 `Access-Control-Allow-Credentials`、`Access-Control-Allow-Headers`、`Access-Control-Max-Age`，返回 `204 No Content` 且不进入 `c.Next()`。依据 RFC 9110 §9.3.7，`OPTIONS` 响应不可缓存，预检不写 `Vary`。

### 3.2 实际请求路径

* **静态通配模式（`AllowOrigins: ["*"]`，必为非凭证）**：无条件写出 `Access-Control-Allow-Origin: *`（及按需的 `Access-Control-Expose-Headers`），不查 `Origin` 头，不写 `Vary: Origin`，使 CDN 与共享代理全局缓存同一份响应，随后调用 `c.Next()`。

* **非通配模式**：对非 `OPTIONS` 请求（普通 `OPTIONS` 遵循 RFC 9110 §9.3.7 跳过），无论是否携带 `Origin` 或是否命中白名单，均先增量追加 `Vary: Origin`（若已有 `Vary` 包含 `*` 或大小写不敏感的 `Origin` 则短路不重复追加，保留已有 `Vary: Accept-Encoding` 等头）。随后仅当 `len(origins) == 1` 且来源命中时写出 `Access-Control-Allow-Origin`、`Access-Control-Allow-Credentials` 与 `Access-Control-Expose-Headers`。最后始终调用 `c.Next()`，确保下游 404、500、panic 恢复与内层 `csrf` 403 响应均保留已写入的 CORS 与 `Vary` 头；未命中白名单的实际请求不写 CORS 头但正常放行下游，避免误杀携带 `Origin` 的同源写请求或非浏览器客户端。

## 4. 内存隔离与实测基线

Go 中的 `[]string` 没有只读类型，响应头放进 `c.W.Header()` 后，下游 handler、挂在 `cors.New` 外层的中间件、包在 `app` 外层的 `http.Handler` 或 `httptest.ResponseRecorder` 调用方均可访问并按索引改写。因此无论是实际请求还是预检请求，均禁止暴露包级共享切片、策略只读切片或请求头 `origins` 切片。

启动期 `compilePolicy` 将全部只读静态响应头预先编译为 `actualHeaders []mie.KV` 与 `preflightHeaders []mie.KV` 两条切片，消除热路径上对凭证、暴露头、允许头与缓存时长的重复条件判断。请求期两条路径统一采用单次批量分配加 `slices.Clip` 切片隔离：按本次需写入的响应头元素总数 `n` 执行一次 `vals := make([]string, n)`，若需补写 `Vary: Origin`，会将已有 `Vary` 头与 `Origin` 一并拷入首段并以 `slices.Clip(vals[:varyN])`（`len == cap == varyN`）写出，其余单元素响应头再以 `slices.Clip(vals[i : i+1])`（`len == cap == 1`）切分写入各响应头键。这样单次请求最多产生 1 次堆分配，同时保证对任一响应头执行 `append` 或原地改写既不会串扰兄弟响应头，也不会跨请求污染或触发并发数据竞争。

在 Linux amd64（Intel Xeon 6985P-C、Go 1.27.5、`count=10`）下的微基准实测结果与测试验证状态如下：

| 基准项 | sec/op | B/op | allocs/op | 说明 |
| ----- | ----- | ----- | ----- | ----- |
| `BenchmarkActualWildcard-2` | 177.3 ns | 16 B | 1 | 静态 `*` 单头分配 |
| `BenchmarkActualExactOrigin-2` | 223.9 ns | 48 B | 1 | `Vary` + `ACAO` + `ACAC` 合并为 1 次分配 |
| `BenchmarkActualSubdomainOrigin-2` | 219.2 ns | 32 B | 1 | 子域匹配零分配，`Vary` + `ACAO` 合并为 1 次分配 |
| `BenchmarkPreflightReject-2` | 868.9 ns | 256 B | 14 | 14 次分配全部来自未注册 `OPTIONS` 路由的 405 分发，中间件自身 0 分配 |
| `BenchmarkPreflightHit-2` | 1.053 µs | 336 B | 15 | 14 次框架分发分配 + 1 次预检 5 头打包分配（80 B） |

`internal/xorigin`、`middleware/csrf` 与 `middleware/cors` 三个包在普通模式 `go test -cover` 与竞态模式 `go test -race -shuffle=on -cover` 下语句覆盖率均为 100.0%，并配套 `FuzzOrigin`、`FuzzCORS`、`TestHeaderSliceIsolation`、`TestConfigDefensiveCopy` 以及独立于 `middleware/cors/cors_alloc_test.go`（`//go:build !race`，规避 `-race` 下 `sync.Pool` 随机丢弃导致的分配计数抖动）的 `TestActualRequestAllocBudget`，锁死安全、并发隔离与分配预算不变量。

## 5. 关键取舍与代价

### 5.1 零依赖启动校验与放弃 PSL/IDNA

**What：** 仅依赖 Go 1.27 标准库，启动期强校验安全不变量与空串，不引入 `golang.org/x/net` 做公共后缀列表（PSL）或 IDNA 校验，也不做大小写/空白/RFC token 字符等防手误校验。

**Why：** 保持全仓零外部依赖与跨 Go 版本低维护成本，同时防止启动校验在开发者手误边界上无限滑坡膨胀。该取舍不解决开发者误配公共后缀通配（如 `https://*.co.uk`）或大写 Host 导致的运行期静默不匹配。

**Alternatives considered：**

* 引入 `golang.org/x/net` 校验 PSL/IDNA（`jub0bs/cors` 路线）：最强论点是在启动期即可拦住 `https://*.github.io` 类危险通配；落选原因是破坏 `mie` 零外部依赖契约并增加 Unicode 版本跟踪成本。

* 构造期静默放行非法配置（`rs/cors`、`gin-contrib/cors` 路线）：最强论点是构造不 `panic`；落选原因是会把 `ACAO: *` 与 `AllowCredentials: true` 等浏览器必拒配置放进生产。

**Fallback：** 需要拦截公共后缀通配的业务可在传入 `Config` 前于上层自检，不污染中间件本体。

### 5.2 通配 `*` 实际请求静态输出且不写 `Vary: Origin`

**What：** 非凭证 `AllowOrigins: ["*"]` 在实际请求下无条件返回 `ACAO: *` 且不写 `Vary: Origin`，预检同样按 Fetch §4.9 放行单个非空 `Origin`（含 `null`）。

**Why：** 实际请求响应头不依赖请求头 `Origin`，CDN 可全局共享单份缓存；预检与实际请求对公开 `*` 下的 `Origin: null` 行为完全一致，避免沙箱 iframe 或本地页面调公开 JSON 接口时出现简单请求通、预检失败的割裂。该取舍不解决在公开 `*` 接口上单独屏蔽 `Origin: null` 的需求。

**Alternatives considered：**

* `AllowOrigins: ["*"]` 实际请求按 `Origin` 过滤并拒绝 `null`：最强论点是全模式统一拒绝 `null`；落选原因是一旦响应头随 `Origin` 变化就必须补写 `Vary: Origin`，导致公开接口的 CDN 缓存按来源域名碎片化。

**Fallback：** 需要拒绝 `Origin: null` 的接口使用具体域名白名单或 `AllowOriginFunc` 即可。

### 5.3 预检与实际请求统一采用 `slices.Clip` 切片隔离

**What：** 放弃预检路径复用包级/策略只读切片与请求头 `origins` 切片，改为与实际请求一致的单次批量分配加 `slices.Clip(vals[i : i+1])`。

**Why：** 洋葱模型下外层中间件与 `ResponseWriter` 包装器在 `WriteHeader(204)` 返回后仍持有 `c.W.Header()`，任何共享 `[]string` 都存在原地改写引发并发竞态与跨请求污染的理论通道；改用批量 `slices.Clip` 切片只增加 1 次 80 B 分配（约 31 ns），换取全路径零共享可变切片。

**Alternatives considered：**

* 预检复用预分配只读切片：最强论点是预检中间件自身达到 `0 allocs/op`；落选原因是违背不暴露可变底层切片的并发安全红线。

**Fallback：** 若未来 Go 引入不可变切片视图，可在不破坏安全边界前提下消除该次分配。

### 5.4 手写 `strings.Cut` + `trimOWS` + 预转小写 `==` 快路径

**What：** 预检 ACRH 与 `Vary` 解析采用零闭包 `strings.Cut` 循环、`trimOWS` 字节剥离与预转小写后的 `s == target || strings.EqualFold` 匹配，不使用 `strings.SplitSeq` 与 `strings.Trim(s, " \t")`。

**Why：** 同机 `benchstat` 实测表明，去掉 `SplitSeq` 与 `ContainsFunc` 闭包把 `headersAllowed` 热点 CPU 压低约 80%，`s == target` 命中 `memequal` SIMD 使 `PreflightHit` 提速 1.49%，而 `strings.Trim(s, " \t")` 因每次构造 `asciiSet` 会导致 `PreflightHit` 回退 3.04%（约 30 ns）。代价是多维护 9 行 `trimOWS` 辅助函数。

**Alternatives considered：**

* 要求 ACRH 字典序去重单遍扫描（`jub0bs/cors` 路线）：最强论点是超长规范头严格线性；落选原因是会拒掉乱序或混合大小写的合法非浏览器请求。

**Fallback：** 若静态白名单规模未来显著扩大，内部可平滑切换为 `map[string]struct{}` 而不改动公开 API。

### 5.5 放弃 `Reconfigure` 热更新与 `Router.Group` 路由层改造

**What：** 保持 `policy` 编译后只读无锁，不提供运行期 `Reconfigure` 方法，也不改造 `Router.Group` 来承接未注册 `OPTIONS` 预检。

**Why：** 避免在热路径引入原子指针或读写锁，也避免把 CORS 特性逻辑渗入 `mie` 核心路由树。代价是需要动态增删多租户白名单的业务须在 `AllowOriginFunc` 内自行维护并发安全存储，且按路径区分策略时须在根中间件回调内自行分支。

**Alternatives considered：**

* 暴露带 `atomic.Pointer` 的 `Reconfigure` 对象：最强论点是支持运行时替换静态配置；落选原因是动态租户场景往往还需结合路径或租户上下文，`AllowOriginFunc` 已能覆盖且热路径零锁。

**Fallback：** 业务方可在 `AllowOriginFunc` 中组合 `sync.RWMutex` 或 `atomic.Pointer` 实现热更新。

## 6. 生产部署与协同边界

1. **与 `middleware/csrf` 协同挂载顺序**：同时启用 CORS 与 CSRF 时，必须将 `cors.New(...)` 挂在 `csrf.New(...)` 外层，保证 CSRF 拦截返回 403 时响应仍携带 `Access-Control-Allow-Origin` 与 `Vary: Origin`，使浏览器前端能正确读取错误响应而非被浏览器层吞成网络错误。

2. **CORS 不是服务端鉴权机制**：非浏览器客户端可任意伪造或省略 `Origin` 头，身份认证与跨站状态变更防护必须分别交给认证中间件与 `middleware/csrf`。

3. **禁止在带凭证模式下无条件放行回调**：配置 `AllowCredentials: true` 时，严禁在 `AllowOriginFunc` 中无条件返回 `true` 来回显任意 `Origin`，该写法等价于向全网暴露带凭证接口。

4. **谨慎配置公共后缀子域通配**：由于启动期不查 PSL，业务方须避免配置 `https://*.co.uk`、`https://*.github.io` 等公共后缀通配规则。
