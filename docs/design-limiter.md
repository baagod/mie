# mie 速率限制中间件设计

`github.com/baagod/mie/middleware/limiter` 在根仓库同 `go.mod` 下以独立零依赖子包提供单机速率限制中间件，采用纯整数纳秒 GCRA 算法、256 固定分片 8 路组相联无指针槽位表与零后台协程设计，仅在根包 `const.go` 补充 `HeaderRateLimit` 与 `HeaderRateLimitPolicy` 两个标准响应头常量。默认配置调用 `r.Use(limiter.New())` 即按每分钟 100 次生效，静默放行路径零堆分配。

源码位于 `middleware/limiter/limiter.go` 与 `const.go`；相关设计见 [design-ip.md](design-ip.md)（客户端 IP 与可信代理）、[design-core.md](design-core.md)（路由与中间件顺序）、[design-cors.md](design-cors.md)（跨域协同）与 [design-error.md](design-error.md)（错误处理）。

- **第 1 至 5 章（事实层）**：记录当前已落地的 V1 设计与生产边界。
- **第 6 章（提案层）**：保留暂缓至 Go 1.28 正式版后评估的 V2-V5 架构提案、安全护栏与待定问题。
- **附录 A（参考台账）**：保留 40 个竞品标的、26 站企业级标杆与补充安全案例的 ☯ 借力总览。

## 1. 公开契约与启动校验（V1 已落地）

全包仅导出 `ErrLimited`、`Reject`、`Config` 与 `New` 4 个符号，全部配置校验与表内存预分配在启动期完成，运行期配置只读：

```go
var ErrLimited = mie.Status429TooManyRequests("too many requests")

type Reject struct {
    Key        string
    Cost       int
    RetryAfter time.Duration
}

type Config struct {
    Limit   int
    Window  time.Duration
    Burst   int
    Key     func(*mie.Ctx) (key string, cost int)
    Reject  func(*mie.Ctx, Reject) error
    Headers bool
    Entries int
}

func New(cfg ...Config) mie.HandlerFunc[struct{}, error]
```

`ErrLimited` 是触发限流且未设置 `Config.Reject` 时返回的默认 429 错误。`New` 最多接受 1 个 `Config`，所有字段均为可选；调用方省略参数时按默认值填充，构造期命中非法配置或溢出风险立即 `panic`（fail-fast）：

| 配置项 | 默认值 | 启动期 `panic` 条件 | 语义说明 |
| ----- | ----- | ----- | ----- |
| `cfg` 数量 | 0 个 | `len(cfg) > 1` | 禁止传入多份配置 |
| `Limit` | `100` | `Limit < 0` 或 `int64(Window)/int64(Limit) == 0` | 每个 `Window` 内的基准配额，强制单次发射间隔不小于 1 ns |
| `Window` | `time.Minute` | `Window < 0` 或 `int64(Window)/int64(Limit) == 0` | 基准统计时间窗 |
| `Burst` | 等于 `Limit` | `Burst < 0` 或 `int64(Burst) > maxSpan/interval` | 允许的最大突发配额（可小于或大于 `Limit`），总蓄水跨度上限为 `365 * 24h`（`maxSpan`） |
| `Entries` | `65536`（约 1 MiB） | `Entries < 0` 或 `Entries > 67108864`（`1 << 26`） | 总槽位目标容量，向上对齐为 `256 * 8 * 2^k`；硬上限 67,108,864 槽（1 GiB） |
| `Key` | `nil`（按 `c.IP()`） | 无 | 三合一回调，返回 `(key, cost)`，详见下表 |
| `Reject` | `nil`（返回 `ErrLimited`） | 无 | 自定义拒绝回调，调用前已按需写入 `Retry-After` 及可选配额头 |
| `Headers` | `false`（安全静音） | 无 | 为 `true` 时输出 IETF draft-12 `RateLimit` 与 `RateLimit-Policy` 头（`w` 向上取整至整秒，非整秒或亚秒级 `Window` 按整秒通告） |

`Config.Key` 将跳过、自定义限流键与动态权重收口到单一回调，返回值按以下矩阵分派：

| `key` | `cost` | 行为 |
| ----- | ----- | ----- |
| `""` | `0` | 跳过本次限流，直接调用 `c.Next()` |
| `""` | `> 0` | 沿用默认 `c.IP()` 指纹（IPv6 按 `/64` 聚合），按 `cost` 扣费 |
| 非空 | `0` | 按自定义 `key` 限流，自动补齐权重为 `1` |
| 非空 | `> 0` | 按自定义 `key` 与指定 `cost` 扣费 |
| 任意 | `< 0` 或 `> Burst` | Fail-Closed 提前拒绝，不解析 IP、不锁分片、不修改槽位，不输出 `Retry-After` 与 `RateLimit` / `RateLimit-Policy` 头（`Reject.RetryAfter == 0`） |

## 2. 内存布局与 GCRA 判定机制（V1 已落地）

### 2.1 固定容量分片表与缓存行隔离

限流器在 `New` 中一次性分配整块连续数组 `buckets := make([][8]slot, 256<<bits.Len(uint((c.Entries-1)/2048)))`（总桶数恒为 $256 \times 2^k$，最小 256 桶），搭配 256 个固定无指针锁分片；运行期绝不扩容、不创建 Go `map`，也不启动任何后台清理协程。

核心数据结构尺寸在单测 `TestSlotAndShardLayout` 中通过 `unsafe.Sizeof` 锁死：

| 类型 | 尺寸 | 字段布局 | 设计约束 |
| ----- | ----- | ----- | ----- |
| `slot` | 16 B | `h uint64`、`reset int64` | 纯数值零指针，Go GC 完全免扫描；`reset == 0` 表示空槽 |
| `[8]slot` | 128 B | 连续 8 个槽位 | 刚好占 2 条 64 B 缓存行，组相联单趟顺序扫描 |
| `shard` | 64 B | `mu sync.Mutex`（8 B）、`_ [56]byte`（56 B） | 独占 1 条 CPU 缓存行防多核伪共享，且全无指针使 16 KiB 分片数组免 GC 扫描 |
| `limiter` | 16 KiB + 只读字段 | `shards [256]shard` 置首，后接 `buckets`、`seed`、`ipSeed`、`epoch`、`interval`、`limit`、`burst`、`policy`、`key`、`reject` | 只读字段与高频写分片锁自然隔离缓存行；以 `policy != ""` 兼作 `Headers` 开关，`buckets` 长度恒为 $2^{8+k}$ |

### 2.2 零分配指纹与 IPv6 `/64` 聚合

进程启动时 `New` 生成两颗独立 `maphash.Seed`（`seed` 与 `ipSeed`），在热路径零额外开销的前提下隔离自定义键与原始 IP 字节空间（避免 4/8 字节 ASCII 键与 IPv4/IPv6 `/64` 确定性撞槽），且内存中不保存原始 Key 字符串，防御哈希洪水与超长输入占用内存：

- **自定义键路径**：非空 `key` 直接经 `maphash.String(l.seed, key)` 计算 64 位哈希。
- **默认 IP 路径**：经 `netip.ParseAddr(c.IP())` 解析后，在 `handle` 中直接通过 `ip = ip.Unmap()` 将 IPv4 映射的 IPv6 地址（如 `::ffff:192.0.2.1`）还原为 IPv4；`ip.Is4()` 分支以 `l.ipSeed` 对 `As4()` 完整 4 字节哈希，纯 IPv6 分支以 `l.ipSeed` 对 `As16()` 前 8 字节（`/64` 前缀）哈希（两者字节长度恒异，互不碰撞），全程在栈上完成且不调用 `String()`（0 分配）。若 `c.IP()` 解析失败，保守调用 `c.Next()` 放行。

### 2.3 纯整数纳秒 GCRA 与单趟查表驱逐

`(*limiter).allow(h, now, cost)` 在单次分片锁内完成查表、驱逐选择与 GCRA 判定，锁内不执行用户回调、哈希计算或 I/O：

1. **分片与桶定位**：取低 8 位 `uint8(h)` 选定分片，并直接以 `&l.buckets[h&uint64(len(l.buckets)-1)]` 定位目标桶指针（因 `len(l.buckets)` 恒为 $2^{8+k}$，同桶哈希的低 8 位必然一致，确保同桶必同分片且避免复制 128 B 桶值）。
2. **8 槽单趟扫描**：经 `for i, r := 0, b[0].reset; i < len(b); i++` 单趟遍历桶内 8 槽；命中 `p.h == h` 时记录槽位与剩余占用 `used = max(p.reset-now, 0)` 并立即跳出；未命中时以 `p.reset < r` 同步追踪 `reset` 最小的槽位下标 `pos`（空槽 `reset == 0` 优先于最早过期槽，满桶时自动回收最早到期槽位）。
3. **单调时间基准与拒绝分支复读**：锚定启动期单调时钟 `l.epoch`，放行快路径在锁外读取 `max(int64(time.Since(l.epoch)), 0)` 以保持极短临界区；仅在拟拒绝（`next > l.limit`）时于分片锁内复读一次时钟重算 `used`/`next`，消除并发停顿带入过期 `now` 导致的误限流与虚高 `Retry-After`。
4. **纯整数 GCRA 判定**：调用方 `handle` 已保证 `1 <= cost <= l.burst`，锁内直接计算 `next := used + cost*l.interval`。若 `next <= l.limit`（`l.limit = l.burst * l.interval`），更新 `used = next` 并写回 `b[pos&7] = slot{h, now + next}`（位掩码消除写回边界检查）后放行；否则保持原槽与 `used` 不变，返回精确等待纳秒 `retry = next - l.limit`。启动期已锁死 `burst <= maxSpan/interval`（365 天），热路径超过 291 年运行期内无 `int64` 溢出风险，且无 64 位整数除法或浮点运算。

## 3. 请求热路径与协议语义（V1 已落地）

单次请求进入 `(*limiter).handle` 后按以下顺序执行：

1. **上下文取消早退**：若 `c.Err() != nil`，直接返回该错误，不消耗配额、不抢分片锁。
2. **键与权重解析**：若配置了 `Key`，调用 `l.key(c)`；返回 `("", 0)` 时跳过限流调用 `c.Next()`，否则将 `cost == 0` 补齐为 `1`；若 `cost < 0 || int64(cost) > l.burst`，立即走拒绝回调或返回 `ErrLimited`（不解析 IP、不锁分片，也不输出 `RateLimit` / `RateLimit-Policy` / `Retry-After` 头）。
3. **指纹计算与核心判定**：计算 64 位哈希 `h`（自定义键或解析后的 IP；非法 IP 保守放行），取单调时间 `now` 并调用 `l.allow(h, now, int64(cost))`。
4. **可选 IETF draft-12 配额头**：仅当 `l.policy != ""`（`Headers: true`）时，调用 `l.writeHeaders` 直接基于 `allow` 返回的 `used` 派生剩余配额 `r = max(l.limit-used, 0)/l.interval` 与满额重置秒数 `t = ceilSec(used)`，经栈上 `[64]byte` 缓冲与 `strconv.AppendInt` 拼装后，按放行 `[2]string` / 被拒 `[3]string` 单次分配并借 `slices.Clip` 隔离各头，直接写入规范化常量键 `wh[mie.HeaderRateLimitPolicy]`（预格式化 `"default";q=<Limit>;w=<ceilSec(Window)>`）、`wh[mie.HeaderRateLimit]`（`"default";r=<r>;t=<t>`）及被拒时的 `wh[mie.HeaderRetryAfter]`，跳过 `textproto.CanonicalMIMEHeaderKey` 开销；静默被拒路径仅单次分配写入 `Retry-After`。
5. **放行或拒绝分发**：`sec := ceilSec(retry)` 为 `0` 时调用 `c.Next()` 放行；否则调用 `l.reject(c, Reject{Key, Cost, RetryAfter})` 或返回 `ErrLimited`。

## 4. 关键取舍与代价（V1 已落地）

- **固定容量 8 路组相联 + 零后台协程**：以满表时提前回收冷门 IP 计数与无后台主动统计为代价，换取内存硬封顶（默认 1 MiB、上限 1 GiB）、最坏 O(1) 扫描与零协程生命周期管理。
- **16 B 单 64 位随机盐指纹**：相比 128 位双指纹或存原始 `string`，节省一半槽位内存、单桶落入 2 条缓存行且免 GC 扫描；代价是无法反查明文 Key，并接受约 $10^{-10}$ 量级理论碰撞概率（V2+ 升级 32 B 槽位时一并切双指纹）。
- **纯整数纳秒 GCRA + 365 天 `maxSpan` 上界**：消除 `float64` 精度误差、固定窗口 2 倍边界突发与热路径整数除法；代价是不支持亚纳秒级速率（`Window/Limit < 1ns`）或跨年超长蓄水配置。
- **默认安全静音模式（`Headers: false`）**：200 不输出配额头、429 仅输出 `Retry-After`，遵循 IETF draft-12 §8.2 避免向不可信方泄露容量阈值并保持静默路径零分配；面向开放 API 网关需显式开启 `Headers: true`。
- **三合一 `Key` 回调 + 非导出 `limiter` 收口**：保持公开 API 仅 4 个符号、7 个字段，避免单次请求在多回调间重复解析上下文；代价是 V1 不支持跨独立中间件挂载点共享内存账本或运行期 `Peek`/`Reset`（跨路由共享可在同一 `Router.Group` 通过 `Key` 分支实现，独立 `Engine` 归入第 6 章）。

## 5. 生产部署与协同边界（V1 已落地）

1. **反向代理与 `TrustedProxies` 红线**：默认限流依赖 `c.IP()`。部署在 Nginx、Cloudflare 或负载均衡后时，必须在 `mie.Config.TrustedProxies` 正确配置可信代理网段（见 [design-ip.md](design-ip.md)），否则所有用户共享代理出口 IP 导致全站连坐限流；若经 Unix Domain Socket 接入且未正确配置可信代理提取真实 IP，`c.IP()` 解析失败将静默放行全部请求。
2. **与 `middleware/cors` 的挂载顺序**：同时启用 CORS 与限流时，应将 `cors.New(...)` 挂在 `limiter.New(...)` 外层，确保 `OPTIONS` 预检先由 CORS 处理且 429 响应仍携带 `Access-Control-Allow-Origin` 头，避免浏览器将 429 吞为无状态码的跨域网络错误。
3. **健康检查与静态资源分档**：K8s 探针（如 `/healthz`）与静态资源目录不应与高危写接口共用严厉阈值；可通过 `Key` 返回 `("", 0)` 跳过探针，或按 `Router.Group` 分组挂载不同限流档位。
4. **低速持久请求（Low-and-Slow）组合防御**：针对登录、短信或重查询接口，可串联两份 `limiter.New(...)` 实例（如短窗 10 次/秒加长窗 200 次/小时）同时约束突发与持久抓取；慢连接占坑须配合服务端 `ReadHeaderTimeout`、`ReadTimeout` 与 `WriteTimeout` 协同防护。
5. **单机作用域边界**：本实现状态仅驻留单机内存，多节点部署时集群总放行上限约为单机配置乘以节点数；跨节点全局精确配额需在网关层或分布式存储层实现。

## 6. V2-V5 完整架构演进提案（未实现，暂缓至 Go 1.28 正式版后统筹）

> **提案状态（未实现）**：本章完整保留暂缓至 Go 1.28 正式版后评估的 V2-V5 终态概念设计、安全护栏、流转模型、交付预算与语言特性落位备忘，不代表当前 V1 已实现行为。

V2-V5 采用“零值即关闭”的模块化嵌套子配置（如 `BanConfig`、`PoWConfig`、`StoreConfig`），在启动期对外部传入的配置切片（自定义状态码列表、白名单网段、分档规则切片等）强制深拷贝入只读隔离区，并执行跨字段逻辑校验（`MaxBan < BaseBan`、`BaseBan == 0 && MaxBan > 0`、`PerKeyMaxInFlight > GlobalMaxInFlight`、静态 `Cost > Burst`、自定义拒绝状态码限定 `[400, 599]`）。

### 6.1 四道闸门合一

速率限制控制单位时间进入频率，并发限制控制同时在途请求数，两者正交互补：

| 防线类型 | 控制目标 | 典型场景 | 超限响应 |
| ----- | ----- | ----- | ----- |
| 速率限制（GCRA） | 单位时间内的请求频率与突发额度 | 防止高频狂刷、爬虫抓取、暴力破解、接口滥用 | `429 Too Many Requests` + `Retry-After` |
| 并发限制（In-Flight） | 同时正在处理的在途请求总数 | 保护慢接口、数据库连接池与下游服务，防雪崩与慢速占坑 | `503 Service Unavailable` + 自适应 `Retry-After` |

HTTP 层规划四道核心闸门；针对无前置反代的直连公网部署，另在 6.2.5 节提供默认关闭、显式开启的可选直连 TCP 前置闸门（`Engine.WrapListener`）。未开启的闸门在热路径零开销跳过：

- **Gate 1（全局并发闸门）**
  - **无锁 CAS 占坑**：单个原子计数器配合 `Load + CAS` 占坑（借鉴 Envoy `GradientController`），满载被拒仅触发只读 `Load` 短路返回 503，杜绝先 `Add(1)` 再 `Sub(1)` 的缓存行写乒乓。
  - **冷路径 AIMD 退避**：借鉴 Kubernetes APF 与 Netflix `concurrency-limits`，纯整数惰性时间衰减（1 秒起步，距上次过载超过 `2 * currentBackoff` 重置回 1s，否则倍增至 32s 封顶，可叠加 `math/rand/v2` Jitter 错峰）。
  - **有证流量并发保底（Soft Shedding Reserve）**：全局并发触及软水位（如 80%）时，无证新流量提前短路返回 503，将顶部预留坑位（如最后 20%）专留给持有效通行证的老用户或已登录流量。

- **Gate 2（单 Key 并发闸门）**
  - 限制单个客户端同时挂起的慢请求数量。
  - 放行时将定位结果 `(shardIdx, slotIdx, h1, h2)` 保存在栈上供 `defer` 直接 O(1) 校验归还，绝不在退出阶段重调 `KeyFunc` 或重算哈希，避免下游改头或改 Context 导致归还错 Key、原槽位因 `inflight > 0` 永久锁死。
  - 严格绑定归还所有权（没占到不放、只放自己那份、最多放一次）并执行零下溢守卫。

- **Gate 3（单 Key 速率闸门与引擎解耦）**
  - **引擎解耦**：`Engine` 实例与中间件外壳分离，多条关联路由（登录、发短信、找回密码）共享同一配额账本并各自指定 `Cost`。
  - **纯查找只读契约**：`Peek`、`Remaining`、`Reset(key)` 与解封接口一律走纯查找路径，未命中直接 O(1) 短路返回，绝不触发建槽或驱逐。
  - **业务反哺闭环**：提供 `Penalize`/`Block`/`Reward`（遇 `cost <= 0` 或 `duration <= 0` 均 No-op，算术溢出饱和截断，`Reward` 回退下限钳位至 `now` 防攒无限余额）。
  - **事后追扣钩子**：`PostCostFunc(c *mie.Ctx, dur time.Duration, status int) int` 返回 0 时零额外加锁；返回 `extra > 0` 时复用栈上 `(shardIdx, slotIdx, h1, h2)` 原地追扣，统一承接 Slow Read 耗时折算、HTTP/2 反复 499 早断反罚与 401/403/404 撞库重罚。

- **Gate 4（外部存储扩展闸门）**
  - **职责边界与 4 字段契约**：外部 Store（如 Redis）仅负责分布式速率限流，全局与单 Key 并发闸门永留本机内存防节点宕机泄漏；判定结果统一收敛为 `Allowed`、`Remaining`、`ResetAfter`、`RetryAfter` 4 字段（对齐 `go-redis/redis_rate` 与 `throttled` 生态）。
  - **单一时钟源与键隔离**：Lua 脚本强制使用 Redis 服务端 `redis.call('TIME')`，严禁传入各 Go 节点本地墙钟；支持 `KeyPrefix` 隔离与超长 Key 摘要封顶。
  - **降级、短拦截与半开熔断**：支持 `FailOpen`/`FailClosed`/`FailLocal` 三态降级（`FailLocal` 可配多节点降级缩放因子 `FallbackScaleFactor` 防止集群放行膨胀 N 倍）；被拒后复用本机 32 B 槽位短暂短路拦截（借鉴 `node-rate-limiter-flexible` 的 `inMemoryBlockOnConsumed` 防打穿 Redis）；配套 `StoreTimeout`（默认 50ms）与 8 B 原子 `storeOpenUntil` 无协程半开熔断器。

### 6.2 V2-V5 核心机制详述

#### 6.2.1 32 B 零指针 7 字段槽位、128 位双指纹与四级驱逐

V2-V5 将单槽位扩展至 32 B（按对齐降序 8+8+8+4+2+1+1 = 32 B，0 padding，65,536 槽约占 2 MiB，依然 0 指针免 Go GC 扫描），采用双随机种子 128 位 `maphash` 指纹 `(h1, h2)`，64 B 缓存行隔离分片锁、全局原子计数器、冷路径 AIMD 状态与只读配置字段：

| 字段名 | 占用大小 | 作用说明 |
| ----- | ----- | ----- |
| `h1` (`uint64`) | 8 字节 | 客户端 Key 的 `maphash` 种子 1 指纹前半段，替代原始字符串 |
| `h2` (`uint64`) | 8 字节 | 客户端 Key 的 `maphash` 种子 2 指纹后半段，保证工程级零碰撞 |
| `reset` (`int64`) | 8 字节 | 单调纳秒整数；正常态为 GCRA 理论放行时间，封禁态复用为 `banUntil` |
| `inflight` (`uint32`) | 4 字节 | 当前在途并发数，`> 0` 时绝对免驱逐 |
| `banHits` (`uint16`) | 2 字节 | 封禁期内累计撞门次数（区分手滑刷新与脚本狂刷） |
| `strikes` (`uint8`) | 1 字节 | 阶梯封禁档位（0 至 255），驱动指数罚时与 PoW 难度 |
| `flags` (`uint8`) | 1 字节 | bit 0 Clock 访问位，bit 1 `banned` 标志，bit 2 `flagNATSeen` 已知 NAT 协同位 |

满表时按四级防 Ban-Flood 自杀驱逐优先级“现用现清”（建议 `GlobalMaxInFlight < 总槽位 10%` 配合鸽巢原理防单桶 8 槽全被慢请求钉死）：

1. **第 1 级（绝对免驱逐）**：`inflight > 0` 的在途槽位；仅当候选窗口全为在途时走 Fail-Closed 返回 503。
2. **第 2 级（优先回收）**：已过期且未封禁的空闲槽位（`reset <= now`、`!banned`、`inflight == 0`）。
3. **第 3 级（按冷热淘汰）**：活跃未封禁常规老槽位（Clock / 最早到期）。
4. **第 4 级（兜底回收）**：最早到期的 `banned` 槽位，防止海量假 IP 触发封禁塞满槽位引发永久 503 自杀（Anti-Ban-Flood Self-DoS）。

#### 6.2.2 多实例协同与慢速攻击四重反杀

**多实例协同：**

- **防重入双扣**：同一 `Engine` 实例在单次请求中防重入双扣。
- **最严格响应头合并**：多个不同 `Engine` 实例叠加时，`RateLimit` 头按最严格规则择优（被拒优先；均放行时 `remaining` 小者优先，相同则 `reset` 晚者优先）。

**慢速死角四重反杀（零槽位扩张）：**

- **Slow Read 占坑追扣**：普通接口配 `WriteTimeout`（SSE/流式单帧 `SetWriteDeadline`），退出 `defer` 经 `Penalize`/`PostCostFunc` 按真实占坑耗时事后追扣。
- **Slow POST 滴灌（RUDY）**：结合 `http.MaxBytesReader` 与 `http.ResponseController.SetReadDeadline` 滑动读超时与最低吞吐守卫。
- **HTTP/2 多慢流与 499 早断逃逸**：收紧 `MaxConcurrentStreams`（如 32-64），下游透传 `r.Context()` 断连秒停计算并归还 `inflight`，冷路径对反复 `499`/`context.Canceled` 反罚。
- **分布式低速“蚂蚁搬家”双维围堵**：高危入口叠挂“按目标维度为 Key”（如 `login:<username>`）的第二道限流器，随机慢扫由 V5 全站无证水位切入战时 PoW 兜底。

#### 6.2.3 违章计数、阶梯封禁与冷路径 `OnReject`

- **单红线指数加封**：配置 `BaseBan` 与 `MaxBan`（`BaseBan == 0` 退化为纯 GCRA）；位移前饱和截断（`if shift >= 62 || baseBan > maxBan>>shift { ban = maxBan }`），`banUntil` 加法防溢出、`strikes` 封顶；封禁截止时间复用 `reset` 并置 `banned` 位。
- **防误加刑与安静清零**：封禁期内 `banHits` 未达红线仅拦截不加刑；撞满阈值或未过安静窗口再踩线才递增 `strikes`、翻倍封禁并清零 `banHits`；解封度过安静窗口自动清零 `strikes`。
- **冷路径 `OnReject` 与 Shadow**：仅拒绝或封禁升级时触发，传递结构化拒绝原因 6 枚举（`GlobalConcurrency`、`PerKeyConcurrency`、`RateLimited`、`Banned`、`PoWFailed`、`CostExceedsBurst`）与 `strikes`（严禁回显响应体，敏感 Key 脱敏），支持异步联动 Redis/Nginx/iptables/Cloudflare；`banned` 态可附 `Connection: close`（触发 HTTP/2 GOAWAY）；提供零热路径开销 Shadow 演练开关。

#### 6.2.4 防 NAT 连坐双轨通行证与无感 PoW（含 16 条内置安全护栏）

- **无状态双轨通行证**：基于标准库 `crypto/hmac` + `crypto/sha256` 为浏览器导航请求签发通行证（草案概念代称 `mie_pass`、`X-Mie-Pass`、`X-Mie-PoW`）；有证请求按 `passID` 进独立命名空间槽位，无证/伪造请求进 IP 无证槽位，互不连坐；`flagNATSeen` 记录曾成功持证的 IP 供 TCP 层协同避让。
- **滞回水位与黄/红两级戒严**：全站无证流量 8 B 水位采用双阈值滞回防抖（高水位 100% 立即进战时，降至低水位如 50% 并维持 30s-60s 冷却窗才退出；支持加权累加，401/403/404 或 `PostCostFunc` 重罚 +N）。黄色戒严对无证浏览器返回 0.1s 无感 SHA-256 验证页筛选放行；洪水打穿 Gate 1 软水位（80%）升为红色紧急戒严，无证洪水零分配秒回 503 清场，顶部 20% 并发保底留给持证老用户与已登录流量。
- **持久战两条兜底**：老用户通行证剩余 TTL 低于一半时滑窗静默续签；红色戒严保留极窄 PoW 领证门缝（如 5% 独立小坑位），保障新访客仍有机会换证进入。

16 条内置安全护栏：

1. **内容协商分轨**：仅 `GET`/`HEAD` 且 `Accept` 含 `text/html` 下发 HTML；`POST`/JSON/Webhook/App 一律标准 429。
2. **防 SEO 与社交卡片误伤**：PoW 页强制非 2xx（429/503）+ `Cache-Control: no-store` + `X-Robots-Tag: noindex, nofollow`。
3. **禁 Cookie 防死循环与低端机防卡死**：先检 `navigator.cookieEnabled`，`sessionStorage` 限自动重试 1-2 次；优先 `crypto.subtle.digest` 分片 yield，非 HTTPS 回退约 30 行纯 JS SHA-256。
4. **正常 IP 变更/过期免罚**：Wi-Fi 切 5G 或通行证过期仅静默降级为无证请求，不计 `strikes`（仅伪造/验算失败的 `X-Mie-PoW` 计 `strikes`）。
5. **Cookie 定长纳秒短路**：入口先判 `len(v) != passTokenLen`，不符直接跳过解码与 HMAC。
6. **0 内存防重放白嫖**：挑战 nonce 直接映射为 `passID`，同一答案重放只占 1 槽。
7. **验题频次守卫**：进入 SHA-256 前先经该 IP 32 B 槽位轻限流（如 30s 限 2-3 次），防窗口内并发重放刷 CPU。
8. **防跨 IP 共享**：HMAC 绑定归一化 IP（IPv4 或 IPv6 `/64`）。
9. **多机密钥共享**：支持 `PassSecret`（留空单机自动生成 32 B 随机密钥，集群共享）。
10. **Cookie 安全与缓存避让**：`HttpOnly; SameSite=Lax; Path=/`（HTTPS 补 `Secure`）+ 显式 `Max-Age`；下游设 `Cache-Control: public` 时跳过平时顺手 `Set-Cookie`；战时页与 204 验题响应强制 `Cache-Control: no-store`。
11. **零路由侵入提交**：验证页向原 URL 发带 `X-Mie-PoW` 头的 `POST`，中间件前置拦截验题并返 204 自动刷新。
12. **防和平期慢速囤证**：平时免费发证在 IP 无证槽位记账扣费，触发红线切战时 PoW；默认 TTL 收敛为 30 分钟至 2 小时。
13. **防 GPU 单 IP Sybil 刷证**：单 IP 每窗口新签通行证数量硬顶 + 连续刷证自动抬升 PoW 难度。
14. **挑战先验签再零分配哈希 + 二次难度校验**：挑战参数（nonce、IP、难度、30-60s 短 TTL）由服务端 HMAC 签名；`X-Mie-PoW` 超 128 B 直接 400；HMAC 用 `subtle.ConstantTimeCompare`；SHA-256 流式写入栈上 `[32]byte` + `math/bits` 按位验前导零（0 堆分配）；签发前二次核对挑战难度 `>=` 当前 `strikes` 要求防低难度囤题套利。
15. **API / App 双载体**：同时支持 Cookie 与 Header；已登录 API 优先按 `KeyFunc`（UserID/APIKey）脱离 IP；纯匿名 App 战时 429 可附轻量 PoW 挑战头后台静默换证。
16. **线上零指纹与去品牌化**：默认不对外暴露含 `mie` 字样的 Cookie 名、Header 名或验证页特征，统一采用通用中性默认名并支持业务自定义；429/503 默认拒绝响应不回显组件身份与内部策略细节。

#### 6.2.5 可选直连 TCP 前置闸门（`Engine.WrapListener`）

- **启用条件与冲突拦截**：默认关闭、显式开启，仅限无反代直连公网场景；与 `TrustedProxies` 同时开启时启动期 fail-fast 报错。
- **TLS 前只读 `Peek`**：在 `Accept()` 阶段（早于 TLS 握手）对对端 IP 做 O(1) 只读 `Peek`；仅对 `banned` 且未置位 `flagNATSeen` 的纯攻击 IP 立即 `conn.Close()` 断开，已置 `flagNATSeen` 的 NAT 出口放行至 HTTP 层双轨隔离。
- **连接上限与幂等释放**：单 IP TCP 并发上限防 Slowloris，包装 `Conn.Close()` 用 `atomic.Bool.CompareAndSwap(false, true)` 保证最多归还一次计数，并提供独立深拷贝 `BypassCIDRs`（默认含 `127.0.0.1/8`、`::1`）。

### 6.3 终态请求 6 步流转与 7 条生产护栏

**完整 6 步概念流转：**

- **步骤 0（直连公网可选）**：`Engine.WrapListener` 在 TCP `Accept()` 阶段只读 `Peek`，命中 `banned && !flagNATSeen` 即刻断开并校验单 IP TCP 连接上限。
- **步骤 1（入口豁免）**：执行入口前置 `Skip` 豁免钩子，健康探针与白名单跳过全部闸门。
- **步骤 2（全局并发与 PoW 前置拦截）**：
  - Gate 1 全局并发无锁 CAS 占坑（满载 503 + 冷路径 AIMD `Retry-After`；占坑成功立即 `defer` 保证 LIFO 逆序释放）。
  - 若携带 `X-Mie-PoW` 提交头，依次执行 128 B 截断 -> HMAC 与 TTL 校验 -> 二次难度核对 -> 30s 验题频次轻限流 -> 零分配 SHA-256 验题；通过后签发通行证返 204，失败计入该 IP 无证槽位违章。
- **步骤 3（双轨计算 Key）**：优先校验通行证（通过按 `passID` 进有证槽位），否则回落至默认 IP（IPv6 `/64` 聚合）或 `KeyFunc` 进无证槽位；`KeyFunc` 返回 `""` 时跳过单 Key 限制与封禁（仍受 Gate 1 保护）。
- **步骤 4（单 Key 并发与速率/封禁判定）**：
  - **纯内存路径**：在一次分片锁内同时判 Gate 2 并发（占坑即 `defer` 栈缓存 O(1) 归还）、`banned`（`banHits` 撞满才加刑）与 GCRA 速率；浏览器无证战时态下发无感 PoW 页，否则返 429 + `Retry-After`。
  - **外部 Store 路径**：先本机占 Gate 2 并发 -> 查本机 32 B 短拦截窗 -> 调外部 Store 并按三态降级兜底 -> 被拒立刻归还本机并发并触发 `OnReject`。
- **步骤 5（执行业务与平时发证）**：全部通过后执行后续中间件与业务处理函数；平时未持证的浏览器 `GET` HTML 请求且下游未设 `Cache-Control: public` 时顺手下发签名通行证 Cookie。
- **步骤 6（确定性清理与追扣）**：无论正常返回还是 panic，均经 `defer` 按零下溢守卫归还单 Key 与全局并发计数，并按需执行 `PostCostFunc` 事后追扣。

**7 条防误封与抗慢速生产护栏：**

1. **CORS `OPTIONS` 预检避让**：`middleware/cors` 挂在 `middleware/limiter` 外层；limiter 内部对 `OPTIONS` 预检不触发无感 PoW、不计无证违章。
2. **静态资源与动态接口分档挂载**：静态资源目录挂独立宽松档，严禁套用登录/短信严厉阈值。
3. **健康检查探针放行**：探针必须经入口前置 `Skip` 跳过全部闸门（不可仅靠步骤 3 空 Key，否则全局满载仍会被 Gate 1 返回 503）。
4. **同实例单次请求防重入双扣**：同一 `Engine` 意外重复挂载时跳过二次扣费与占坑（不同 `Engine` 正常叠加）。
5. **短窗 + 长窗分层防低速持久战**：高价值接口串联两套独立 `Engine`（如 10 次/秒 + 200 次/小时）配合服务端读超时与并发闸门形成横纵闭环。
6. **慢速四死角纵深配置**：`WriteTimeout` + `Penalize`/`PostCostFunc` 追扣、`MaxBytesReader` + 滑动 `SetReadDeadline`、收紧 HTTP/2 `MaxConcurrentStreams` + 499 反罚、高危入口“来源 IP + 目标资源”双维限流 + V5 全站水位。
7. **抢单秒杀与高并发互动关闭长封禁（`BaseBan = 0`）**：退化为纯 GCRA 429 温柔限速并配合 Gate 1 保护下游，避免误封连点用户。

### 6.4 V2-V5 交付路线、生态扩展与 Go 1.27/1.28 落位

核心本体总预算 1,150-1,400 行（硬预算 1,500 行，不含单测），全程守住三块零返工接缝（32 B 零指针 `slot` 编译期尺寸锁死、哈希 1 字节命名空间前缀 `ns`、可注入单调时钟或 `testing/synctest`）：

| 阶段 | 预算规模 | 归属 | 核心交付范围 |
| ----- | ----- | ----- | ----- |
| **V2** | 约 +200-230 行 | 核心本体 | Gate 1/Gate 2 并发闸门、`Engine` 解耦与防重入/最严格头合并/业务反哺、外部 Store 4 字段契约与熔断降级 |
| **V3** | 约 +130-150 行 | 核心本体 | `banHits`/`strikes` 阶梯封禁、四级防 Ban-Flood 驱逐、冷路径 `OnReject` 6 枚举、`Connection: close` 与 Shadow 开关 |
| **V4** | 约 +300-340 行 | 核心本体 | 双载体 HMAC 通行证、`X-Mie-PoW` 零路由侵入验题链、内置极简中性验证页与 16 条安全护栏 |
| **V5** | 约 +120-140 行 | 核心本体 | 8 B 全站无证滞回水位 + 黄/红戒严、`Engine.WrapListener` 直连 TCP 前置闸门、100% 覆盖/Fuzz/0-alloc 验收 |
| **V6** | 约 60-80 行 Go + 40 行 Lua | 生态适配层（不占核心预算） | Redis/Valkey `TIME` 标杆适配 |
| **V7** | 约 40-60 行 | 生态适配层 | `atomic.Pointer` 热调参 |
| **V8** | 约 60-90 行 | 生态适配层 | `Engine.Stats()` 零分配原子快照 |
| **V9** | 各约 40-80 行 | 生态适配层 | `OnReject` 异步直连 nftables/Nginx/Cloudflare WAF |
| **V10** | 约 80 行 Go + 30 行 eBPF | 生态适配层 | 共享 eBPF Map 网卡层 `XDP_DROP` |

**Go 1.27 / Go 1.28 语言与标准库特性落位**（参考 [Go 1.27 Release Notes](https://go.dev/doc/go1.27) 与 [Go 1.28 Release Notes](https://go.dev/doc/go1.28)）：

- **Go 1.27（已采用 / 可立即采用）**
  - `testing/synctest.Sleep` 实现 0ms 确定性时钟测试；`runtime/pprof` 与 `/debug/pprof/goroutineleak` 形成防协程泄漏闭环。
  - 结构体字面量提升字段支持嵌套子配置平铺初始化；`stdversion` vet 与 `<80 B` 小对象特化分配自动受益。
  - 明确不采用 `hash/maphash.Hasher`/`ComparableHasher`（接口动态派发易导致逃逸，坚持直接调用 `maphash.Bytes`/`maphash.String`）。

- **Go 1.28（预计 2027 年 2 月正式版，二阶段落位）**
  - `simd`/`simd/archsimd` 评估将 `[8]slot` 从 AoS 升级为 SoA（连续 `[8]uint64` 与 `[8]int64`）并在 CPU 特性检测下向量化扫描。
  - `sync.Counter[T]` 承接 V5 全站无证粗粒度水位与 V8 统计（严禁替代 Gate 1 精确并发 CAS 硬闸门）。
  - 复合字面量省略类型名；`procmem` 核验满载 RSS 上限；前瞻关注 `GOEXPERIMENT=vetfiles`（计划 Go 1.29 转正）静态拦截反代 `TrustedProxies` 漏配。

### 6.5 待定问题（负责人：`mie` 维护者）

1. **底层零 Go `map` 索引结构**：V2+ 引入 `inflight > 0` 免驱逐约束后，需通过高在途并发压测对比 32 B 开放寻址 + Clock 与 8 路组相联，专项评估单桶 8 槽全被慢请求钉死触发 503 的概率。
2. **双轨通行证默认参数与 V4 战时 PoW 三条硬约束**：确定通行证默认 TTL（30 分钟至 2 小时）、挑战短 TTL（30-60 秒）与起始算力难度阶梯表；结合 Anubis 生产实证锁定三条硬约束：
   - 难度必须按 bit 前导零（每 +1 bit 仅 2x 步进），而非十六进制 nibble（16x 悬崖）。
   - PoW 严禁脱离 Gate 1-4 限流独立使用，必须由全站滞回水位在战时触发。
   - 严禁基于 `User-Agent` 字符串的启发式豁免，浏览器与 API/探针边界统一由 `Router.Group` 与显式 `Skip` 划分。
3. **全站战时水位与直连 TCP 默认阈值**：确定全站无证流量水位触发阈值（无证 QPS 或 Gate 1 并发占比）以及 `Engine.WrapListener` 单 IP 最大 TCP 连接数默认建议值。

## 附录 A：40 个竞品标的与 26 站企业级标杆 ☯ 借力总览

竞品源码级审计覆盖前期 15 家主流库（11 家 Go：Hertz、Fiber v3、Echo v5、Chi httprate、tollbooth/v9、throttled、ulule/limiter、uber-go/ratelimit、go-redis/redis_rate、juju/ratelimit、mennanov/limiters；1 家 Rust：governor；3 家 Python：limits、slowapi、Litestar）与以下 26 站企业及专项标杆（横跨 12 种主流语言，去重共计 40 个独立标的，Go 官方 `netutil`/`rate`/`semaphore` 三件套全部闭环）：

| 站次 | 框架 / 标杆 | Commit | 核心吸收的 ☯ 细则 |
| ----- | ----- | ----- | ----- |
| 1 | Kubernetes APF (`kubernetes/apiserver`) | `b0f7c22` | 入口 `Skip` 置 Gate 1 前护探针；冷路径 503 AIMD 自适应 `Retry-After`；`defer` 强归还；响应不泄露规则名与内部信息 |
| 2 | Cloudflare `pingora-limits` (`cloudflare/pingora`) | `cdf55a0` | 多核时钟乱序 `now < storedTime` 零下限保护；栈上缓存 `(shardIdx, slotIdx, h1, h2)` O(1) 释放并发名额 |
| 3 | Envoy (`envoyproxy/envoy`) | `470908c` | 全局并发 `Load` + CAS 零满载写争用；`cost <= 0` 不绕过 `banned`；Shadow 模式；先 Set 标准头再调 `OnReject` |
| 4 | Kong Community (`Kong/kong`) | `f545024` | 启动期跨字段 fail-fast 交叉校验；外部 Redis Store 可选 `KeyPrefix` 隔离与超长 Key 摘要封顶 |
| 5 | NGINX (`nginx/nginx`) | `a6e4d98` | 启动期硬校验自定义拒绝状态码限定在 `[400, 599]` 区间 |
| 6 | Alibaba Sentinel-Go (`alibaba/sentinel-golang`) | `f7a7f95` | `KeyFunc` 返回 `""` 跳过单 Key 限制与封禁防全站连坐；并发释放零下溢守卫；主动排除后台采样与阻塞排队 |
| 7 | Traefik v3 (`traefik/traefik`) | `b66bd2d` | `Retry-After` 纯整数向上取整且下限 1 秒防零重试风暴；外部 Redis Store 强制服务端 `TIME` 单一时钟源铁律 |
| 8 | HAProxy (`haproxy/haproxy`) | `322d497` | 分片锁、全局计数器与冷热字段 64 B Cache-Line 填充防伪共享；在途 `inflight > 0` 最高免驱逐铁律 |
| 9 | Rust `governor` (`antifuchs/governor`) | `c14b7ff` | 动态 `CostFunc > Burst` 前置短路拒绝（不改 `reset`/`strikes`、不报 `Retry-After`）；启动校验 `emissionInterval >= 1ns` 与零下溢单测 |
| 10 | Stripe `redis-cell` (`brandur/redis-cell`) | `be8d93c` | 启动期 `burst > math.MaxInt64/emissionInterval` 乘法溢出守卫；全程纯整数纳秒计算（禁微秒截断与 `float64`） |
| 11 | Caddy `caddy-ratelimit` (`mholt/caddy-ratelimit`) | `5625512` | 冷路径 Jitter 强制 `math/rand/v2` 并发安全顶级函数；32 B 槽位零明文 Key 驻留与防泄露契约 |
| 12 | Netflix `concurrency-limits` (`Netflix/concurrency-limits`) | `78a74b9` | 冷路径 503 AIMD 纯整数惰性时间衰减闭环（距上次过载 `> 2*currentBackoff` 惰性重置回 1s，否则倍增至 32s 封顶） |
| 13 | Varnish `vmod_vsthrottle` (`varnish/varnish-modules`) | `d8be107` | 只读探测（`Peek`）、`Reset` 与解封严格走纯查找路径，未命中直接 O(1) 短路返回，严禁触发建槽或驱逐 |
| 14 | Java Bucket4j (`bucket4j/bucket4j`) | `13edfc5` | 阶梯封禁指数退避移位前饱和截断（防溢出 0 秒解封）与 `banUntil` 加法防溢出，`strikes` 到顶封顶 |
| 15 | Meta `folly::TokenBucket` (`facebook/folly`) | `2664a10` | 零新增 ☯（单调时钟、单状态纳秒 GCRA、Cache-Line 隔离、满载零原子写、超桶深必拒已由前 14 站 100% 覆盖） |
| 16 | `TecharoHQ/anubis`（Go PoW 防护网关） | `1b50fc1` | 战时 PoW 页与 204 发证强制 `Cache-Control: no-store`；`mie_pass` 强制 `Max-Age`；栈上 `[32]byte` 前导零校验与 `ConstantTimeCompare` |
| 17 | `golang.org/x/net/netutil`（Go 官方 `LimitListener`） | `75aa760` | `WrapListener` 包装 `Conn.Close()` 以 `atomic.Bool` 幂等单次释放锁保证最多归还一次 TCP 连接计数，防重复 `Close` 下溢 |
| 18 | Apple `swift-nio-http2`（Swift 官方 HTTP/2 DoS 限流） | `a4130b9` | 零新增 ☯（可注入单调时钟与纯状态机解耦已覆盖；反向规避其 O(N) Deque 滑动日志开销） |
| 19 | Microsoft `dotnet/runtime`（C# `System.Threading.RateLimiting`） | `83d6db9` | Gate 1 与 Gate 2 占坑成功即刻 `defer` 落实 LIFO 逆序回滚（防中间环节 panic 泄漏并发名额）；规避全局单锁与定时器 |
| 20 | Node.js `@fastify/rate-limit` | `07e57ac` | 同引擎实例单次请求防重入双扣保护（防全局与子路由重复挂载同一 Engine 导致配额与并发双扣） |
| 21 | PHP `symfony/rate-limiter` | `0c8ddb0` | 多不同 Engine 实例叠加时，`RateLimit` 响应头按最严格规则择优输出（被拒优先；均放行则 `remaining` 小者优先，相同则 `reset` 晚者优先） |
| 22 | Node.js `animir/node-rate-limiter-flexible` | `dd34f0d` | 外部 Store 被拒后本机 32 B 槽位短路拦截；`FailLocal` 无缝回落本机引擎；`Peek`/`Reset`/`Penalize`/`Block`/`Reward` 业务反哺闭环（溢出饱和、下限钳位） |
| 23 | Ruby `rack/rack-attack` | `6e417ab` | 零新增 ☯（中间件链天然免疫路径绕过；其单档双 Key 封禁与固定窗口已全面超越） |
| 24 | Elixir `ExHammer/hammer` | `ededffc` | 零新增 ☯（单变量纳秒 `tat` 的 GCRA 天然 `newTat = max(tat, now) + increment` 绝无倒拨，且无 22 位 70 分钟回绕隐患） |
| 25 | `golang.org/x/time/rate`（Go 官方速率限制器） | `fb013b3` | 零新增 ☯（值类型预留、时钟倒拨夹紧、溢出截断已覆盖；反证其 `AllowN` 漏防负数、单桶 80 B、`sync.Mutex` 与 `float64` 精度缺陷） |
| 26 | `golang.org/x/sync/semaphore`（Go 官方加权信号量） | `1f920df` | 编码防御：未来若扩展加权并发占坑必用 `limit - cur >= n` 减法判余防加法溢出；其余排队阻塞模式与即时 503 违背，归还守卫已覆盖 |

### 补充对照与安全案例 ☯

- **Go `bshome19/rateshield`**：进分片锁前先检查 `ctx.Err()`（V1 已落地，防早断请求空抢锁）；外部 Redis 故障降级至 `FailLocal` 时引入多节点缩比例因子 `FallbackScaleFactor`（如 4 节点填 `0.25`），避免降级后全局限流额度膨胀 N 倍；默认不信任 `X-Forwarded-For`。
- **Go `libp2p/go-libp2p`（`CVE-2026-160653` / `GHSA-3w36-v2mx-qw5j`）**：失败/异常清理路径释放并发槽位或连接配额前必须严格绑定所有权，配合单次释放守卫确保“没占到不放、只放自己那份、最多放一次”，防止未认证失败请求清零并发上限触发资源耗尽（CWE-770）。
