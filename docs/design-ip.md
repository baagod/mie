# 客户端 IP 与反向代理信任设计

状态：调研与契约文档，对应 `../ip.go` 实现。

## 1. 背景：为什么客户端 IP 提取频繁爆安全漏洞

在反向代理架构（CDN → LB → Nginx → 应用）中，TCP 直连地址 `r.RemoteAddr` 永远是上一跳代理的 IP。为了获取真实客户端 IP，应用不得不读取 `X-Forwarded-For`、`X-Real-IP`、`CF-Connecting-IP` 等 HTTP 请求头。

但 HTTP 请求头本质上是**客户端可控的不可信输入**。只要框架或业务在“谁发来的（信任边界）”与“怎么解析（协议语义）”这两个环节里漏掉任意一个，攻击者就能通过伪造请求头绕过 IP 白名单、限流器（Rate Limiter）、防刷风控，或污染审计日志。

## 2. 主流 Go 框架的暴雷历史与修复

### 2.1 Chi：盲信 `X-Forwarded-For` 最左端（CVE-2026-72815）

- **影响版本**：`github.com/go-chi/chi/v5` `>= 5.2.1, < 5.3.0`
- **安全公告**：[GHSA-3fxj-6jh8-hvhx](https://github.com/go-chi/chi/security/advisories/GHSA-3fxj-6jh8-hvhx) / [CVE-2026-72815](https://nvd.nist.gov/vuln/detail/CVE-2026-72815)（2026 年 5 月发布）
- **根因**：`middleware.RealIP` 在解析 `X-Forwarded-For` 时直接用 `strings.Cut(xff, ",")` 取逗号前的**第一个（最左端）值**，且不校验直连对端是否来自可信代理。由于代理是向尾部追加，客户端只要在请求里自带 `X-Forwarded-For: 1.2.3.4`，经过代理变成 `1.2.3.4, <真实IP>` 后，Chi 依然会取走伪造的 `1.2.3.4`。
- **修复**：`v5.3.0` 修复该问题，并将旧版 `middleware.RealIP` 标记弃用。

### 2.2 Echo：连续两起 IP 提取漏洞（CVE-2026-118653 & CVE-2026-118265）

Echo 在 2026 年 10 月连续披露两起不同层面的 IP 伪造漏洞，几乎精准踩中了“默认策略”和“校验对象”两个最典型的坑：

1. **默认盲信代理头**（[CVE-2026-118653](https://www.tenable.com/cve/CVE-2026-118653)，影响 `>= 4.0.0, < 5.1.0`）
   - **根因**：未设置 `Echo.IPExtractor` 时，`Context.RealIP()` 默认回退去读客户端可控的 `X-Forwarded-For` 或 `X-Real-IP`，而内置 `RateLimiter` 又以 `RealIP()` 作为限流 key。攻击者只需每次请求轮换一个假 IP 即可完全绕过限流。
   - **修复**：`v5.1.0` 将未配置时的默认行为改为只信任直连对端 `RemoteAddr`。

2. **校验头的值而不是校验直连对端**（[CVE-2026-118265](https://www.cve.org/CVERecord?id=CVE-2026-118265) / [GHSA-h53f-rm2w-w7rg](https://github.com/advisories/GHSA-h53f-rm2w-w7rg)，影响 `>= 5.0.0, < 5.4.1`）
   - **根因**：Echo v5 的 `ExtractIPFromRealIPHeader` 判断的是**客户端传入的 `X-Real-IP` 的值**是否落在可信网段内，而不是判断**直连 TCP 对端（`RemoteAddr`）**是否落在可信网段内。攻击者直连服务时只要发 `X-Real-IP: 127.0.0.1` 就能通过校验并伪造内网身份。
   - **修复**：`v5.4.1` 修正为先校验直连网络对端是否处于可信网段，通过后再采信头值。

### 2.3 Gin：默认信任全部代理导致下游持续踩雷

- **历史背景**：为兼容旧版本，Gin 的 `gin.New()` / `gin.Default()` 默认信任所有代理（`0.0.0.0/0`、`::/0`）。虽然 `v1.7.3` 引入了 `SetTrustedProxies` 并在 debug 模式打印 `[WARNING] You trusted all proxies, this is NOT safe`（参见 [gin#2809](https://github.com/gin-gonic/gin/issues/2809) 与 [Gin 官方文档](https://gin-gonic.com/zh-cn/docs/server-config/trusted-proxies/)），但生产环境开启 release 模式后警告消失，大量下游项目仍忘记关闭。
- **下游实战案例**：2026 年 11 月披露的 [CVE-2026-86041](https://nvd.nist.gov/vuln/detail/CVE-2026-86041) / [GHSA-wchh-mrv2-5h4q](https://github.com/advisories/GHSA-wchh-mrv2-5h4q)（ezBookkeeping `< 1.6.0`），正是因为直接调用 `gin.New()` 且未配置 `SetTrustedProxies`，导致源 IP 白名单和审计日志可被 `X-Forwarded-For` 直接绕过。
- **教训**：安全边界不能靠“默认放开 + 日志警告”来兜底，**零配置必须默认安全**。

### 2.4 Fiber：从 v2 误配坑到 v3 的三元强制配置

- **演进**：Fiber v2 中，用户常出现只配了 `ProxyHeader` 却漏开 `EnableTrustedProxyCheck` 的误配。
- **v3 方案**：Fiber v3 在破坏性升级中彻底收紧（参见 [What's New in v3](https://docs.gofiber.io/next/whats_new/) 与 [Reverse Proxy 指南](https://docs.gofiber.io/next/guide/reverse-proxy/)）：默认忽略所有代理头；要让 `c.IP()` 读代理头，**必须同时显式配置** `TrustProxy: true`、`ProxyHeader` 以及 `TrustProxyConfig` 中的可信代理列表，缺一不可。

### 四家对比小结

| 框架 | 历史问题 | 最终收敛方向 |
| :--- | :--- | :--- |
| **Chi** | `middleware.RealIP` 盲信 XFF 最左端，无代理校验 | `v5.3.0` 修复并弃用旧中间件 |
| **Echo** | 未配置时默认读代理头；v5 误校验头值而非直连 peer | `v5.1.0` 默认直连；`v5.4.1` 改为校验直连 peer |
| **Gin** | 默认信任全部代理，仅靠 debug 警告提醒 | 要求显式 `SetTrustedProxies(nil)` 或指定 CIDR |
| **Fiber** | v2 易漏配可信代理检查开关 | v3 强制三项全配，缺任一项一律忽略代理头 |

## 3. 行业标准决策（6 条核心契约）

综合 Nginx `ngx_http_realip_module`、Envoy、OWASP 建议及上述四家修复后的共识，客户端 IP 解析的 6 个关键决策点与标准做法如下：

| 决策点 | 行业标准方案 | 原因 |
| :--- | :--- | :--- |
| **1. 默认行为** | 零配置不信任任何代理头，只返回 `r.RemoteAddr` 主机部分 | 避免 Gin/Echo 式的默认不安全陷阱，且无代理时零额外开销 |
| **2. 单值头出现多行或逗号** | 严格要求 `len(vals) == 1` 且为单个合法 IP，否则拒绝并回退 `peer` | `X-Real-IP` / `CF-Connecting-IP` 按语义为单值；多行说明上游误用追加而非覆盖，易被伪造 |
| **3. XFF 全链均为可信代理** | 返回**最左侧的合法 IP** | 内网服务 A (`10.0.0.5`) 经内网网关 (`10.0.0.2`) 访问时均在 `10.0.0.0/8` 内，真实调用方是 `10.0.0.5` |
| **4. XFF 剥离遇非法项或空段** | 立即停止，**绝不跳过**，直接回退 `peer` | 若跳过 `伪造IP, garbage, 代理IP` 中的 `garbage`，会落入攻击者控制的左半段 |
| **5. 命中规则但头缺失 vs 头非法** | 头缺失时继续匹配下一条规则；头存在但值非法时直接回退 `peer` | 允许同一代理优先读 `CF-Connecting-IP`、缺失再回落 `X-Real-IP`，同时拒绝畸形伪造头 |
| **6. 端口、IPv4-mapped IPv6、zone 与全放开** | 统一 `.Unmap()`；兼容 `host:port`；拒绝带网卡 zone 的 IP；不提供 `"*"` 糖，允许显式写 `0.0.0.0/0` 和 `::/0` | 双栈机器常见 `::ffff:127.0.0.1`；Azure 等网关 XFF 会带端口；显式 CIDR 兼顾无固定网关 IP 的云平台与防误配 |

## 4. `mie` 的方案设计与契约

### 4.1 规则按“(头, 可信网段)”成对声明

相比 Gin / Fiber 的“全局代理列表 + 全局单头”，`mie` 采用按序匹配的规则切片，把每个头和它对应的可信网段绑定在一起：

```go
type ProxyRule struct {
    Header  string   // 如 "CF-Connecting-IP"、"X-Real-IP"、"X-Forwarded-For"
    Proxies []string // 该头对应的可信代理 IP 或 CIDR，如 "127.0.0.1"、"10.0.0.0/8"
}
```

同一台服务同时接入 Cloudflare 与内网 Nginx 时，可以各信各的网段、互不串台：

```go
app := mie.New(mie.Config{
    TrustedProxies: []mie.ProxyRule{
        {Header: "CF-Connecting-IP", Proxies: []string{"173.245.48.0/20", "103.21.244.0/22"}},
        {Header: "X-Real-IP", Proxies: []string{"127.0.0.1", "10.0.0.0/8"}},
    },
})
```

### 4.2 多层代理的写法约定

若流量经过多层代理（如 `用户 → Cloudflare → 本机 Nginx(127.0.0.1) → mie`），`mie` 看到的直连 `peer` 始终是 `127.0.0.1`：

- 走 `X-Forwarded-For` 时，必须把**整条可信代理链**的网段（`127.0.0.1/32` 和 Cloudflare 网段）都放进同一条 `ProxyRule.Proxies` 中，否则从右往左剥完 `127.0.0.1` 后会停在 Cloudflare 节点 IP。
- 走单值头透传（如 Nginx 透传 `CF-Connecting-IP`）时，必须在 Nginx 层确保只有 Cloudflare 能访问该上游，防止公网直连 Nginx 伪造该头。

### 4.3 启动期校验与运行期开销

- **启动期校验**：在 `mie.New` 中一次性完成 `http.CanonicalHeaderKey` 规范化，以及所有 IP / CIDR 向 `netip.Prefix` 的转换。`Header` 为空或不是合法头名（含空格、冒号等 token 外字符）、`Proxies` 为空、或任意 IP / CIDR 非法（含带网卡 zone）直接 `panic`，不把配置错误留到运行期。
- **运行期性能**：
  - 未配置 `TrustedProxies` 时走原 `net.SplitHostPort` 快速路径，零额外开销。
  - 配置后直接查 `r.Header[rule.Header]`（利用启动期已规范化的头名，同时避免 `Header.Get` 多行绕过）配合 `strings.LastIndexByte` 倒序扫描，无需 `strings.Split` 分配临时切片；结合 `Ctx.ip` 请求内懒缓存，同一次请求里多次调用 `c.IP()`（日志、限流、业务）仅解析一次。

### 4.4 非目标

- 不支持 RFC 7239 `Forwarded`（语法复杂、生产极少使用；确有需求可在中间件解析后自行处理）。
- 不提供 `TrustAll: true` 或 `"*"` 语法糖。
