# mie 客户端 IP 与反向代理信任设计

`mie` 的客户端 IP 解析默认拒绝所有代理头，仅在显式配置 `Config.TrustedProxies` 且直连 TCP 对端 `r.RemoteAddr` 落在可信网段内时，才按规则顺序解析单值头、`X-Forwarded-For` 或 RFC 7239 `Forwarded`。实现全部收敛在 `ip.go`（启动期校验 `compileProxyRules`、请求期分发 `resolveIP` 与各头解析器）与 `ctx.go`（请求内懒缓存 `Ctx.IP`）；对外接入概览见 [design-handler.md](design-handler.md)，跨模块架构取舍见 [decisions.md](decisions.md)。

## 外部漏洞教训与行业共识

反向代理链路（CDN -> LB -> Nginx -> 应用）中，`r.RemoteAddr` 始终是上一跳代理地址，而代理头属于客户端可控输入。2026 年主流 Go 框架披露的 IP 伪造漏洞集中在四类设计缺陷，最终都收敛到“默认不信任代理头、先校验直连对端再解析头”的统一底线：

| 框架 | 2026 年披露漏洞与根因 | 收敛方案 |
| :--- | :--- | :--- |
| Chi | [CVE-2026-72815](https://nvd.nist.gov/vuln/detail/CVE-2026-72815) / [GHSA-3fxj-6jh8-hvhx](https://github.com/go-chi/chi/security/advisories/GHSA-3fxj-6jh8-hvhx)：`middleware.RealIP` 取 `X-Forwarded-For` 最左端且不校验直连代理 | `v5.3.0` 修复并弃用旧中间件 |
| Echo | [CVE-2026-118653](https://www.tenable.com/cve/CVE-2026-118653)（未配置时默认读代理头）；[CVE-2026-118265](https://www.cve.org/CVERecord?id=CVE-2026-118265)（校验头值而非直连 `peer`） | `v5.1.0` 默认直连；`v5.4.1` 改为校验直连 `peer` |
| Gin | 默认信任全部代理，release 模式无警告，导致下游 [CVE-2026-86041](https://nvd.nist.gov/vuln/detail/CVE-2026-86041) | 要求显式 `SetTrustedProxies(nil)` 或指定 CIDR |
| Fiber | v2 易漏开可信代理检查开关 | v3 强制同时配齐 `TrustProxy`、`ProxyHeader` 与可信代理列表 |

## 规则配置与启动期校验

`Config.TrustedProxies` 采用按序匹配的 `[]ProxyRule`，把每个请求头与它对应的可信网段成对绑定，允许同一服务同时接入 CDN 与内网网关而互不串台：

```go
type ProxyRule struct {
	Header  string   // 如 "CF-Connecting-IP"、"X-Real-IP"、"X-Forwarded-For"、"Forwarded"
	Proxies []string // 该头对应的可信代理 IP 或 CIDR，如 "127.0.0.1"、"10.0.0.0/8"
}
```

`ip.go` 的 `compileProxyRules` 在 `mie.New` 启动期复制切片（不修改调用方入参，由 `ip_test.go` 的 `TestCompileProxyRulesDoesNotMutateInput` 锁定），对每条规则执行两项校验并生成只读 `[]netip.Prefix`。头名经 `validHeaderName` 按 RFC 9110 `tchar` 校验后规范化为 `http.CanonicalHeaderKey`，非法头名或空 `Proxies` 直接 panic；每个网段经 `parseProxyPrefix` 解析并 `.Unmap()`，拒绝带网卡 zone 的地址与 `"*"` 等语法糖（全放开只允许显式写 `0.0.0.0/0` 与 `::/0`），非法配置由 `TestCompileProxyRulesPanic` 锁定。

## 请求期解析与多跳剥离

未配置 `TrustedProxies` 时，`Ctx.IP()` 直接走 `net.SplitHostPort(r.RemoteAddr)` 快速路径，不读任何请求头。配置规则后，`ip.go` 的 `resolveIP` 先解析直连对端 `peer`（统一 `.Unmap()`，拒绝带 zone 的 IPv6），再按规则顺序执行以下决策：

| 决策点 | 行为 | 依据 |
| :--- | :--- | :--- |
| 规则匹配与回落 | `rule.trusts(peer)` 命中后直查 `r.Header[rule.Header]`；头缺失则继续匹配下一条规则，头存在但值非法立即回退 `peer` | 允许同一代理优先读 `CF-Connecting-IP`、缺失再回落 `X-Real-IP`，同时拒绝畸形伪造头 |
| 单值头 | `X-Real-IP`、`CF-Connecting-IP` 等要求 `len(vals) == 1` 且经 `parseClientIP` 解析为单个合法 IP；多行或含逗号一律回退 `peer` | 多行说明上游误用追加而非覆盖，易被伪造 |
| `X-Forwarded-For` | `extractXFF` 倒序遍历头行，用 `strings.LastIndexByte` 从右向左按 `,` 剥离可信代理；遇非法项或空段立即停止回退 `peer`，全链可信时返回最左合法 IP | 跳过非法段会落入攻击者控制的左半段；全内网链路真实调用方在最左端 |
| 地址规范化与缓存 | `parseClientIP` 兼容 `host:port`、统一 `.Unmap()`、拒绝 zone；解析结果缓存在 `Ctx.ip`，单次请求内重复调用 `c.IP()` 只解析一次 | 兼容双栈 `::ffff:127.0.0.1` 与带端口网关头；避免日志、限流与业务重复计算 |

流量经多层代理（如 `用户 -> CDN -> 本机 Nginx(127.0.0.1) -> mie`）时，直连 `peer` 始终是 `127.0.0.1`。走 `X-Forwarded-For` 或 `Forwarded` 必须将整条可信代理链的网段（`127.0.0.1/32` 与 CDN 网段）放入同一条 `ProxyRule.Proxies`，否则剥完本机 Nginx 后会停在 CDN 节点 IP；走单值头透传时，必须在代理层确保仅上游 CDN 能访问该上游。

## RFC 7239 `Forwarded` 解析

当规则头为 `HeaderForwarded`（`"Forwarded"`）时，`resolveIP` 调用 `extractForwarded` 执行从右向左引号感知剥离。该路径倒序遍历 `r.Header["Forwarded"]` 每一行，通过 `lastUnquotedByte` 按引号外 `,` 从右向左切分 `forwarded-element`（识别反斜杠奇偶转义以忽略引号内的 `,` 与 `;`），命中首个不可信合法 IP 立即返回而不解析其左侧内容。这种顺序天然免疫左侧未闭合引号破坏（Forwarded Header Sabotage），即使攻击者在左侧注入 `for="1.1.1.1`，代理追加在右侧的 `, for=203.0.113.9, for=10.0.0.2` 仍能准确提取出 `203.0.113.9`。

单个 `forwarded-element` 由 `parseForwardedFor` 按引号外 `;` 切分参数对：允许空参数段（如 `;;` 与尾随 `;`），参数名大小写不敏感且须通过 `validHeaderName`（RFC 9110 `tchar`）校验，同一段内必须有且仅有 1 个 `for=`。`parseForwardedForValue` 按 RFC 7239 第 6 节校验 `for` 节点：未加引号仅接受纯 IPv4 字面量；加引号时拒绝首尾空白、内部 `\` 与 `"`，支持 `IPv4`、`[IPv6]` 及可选数字端口或混淆端口 `obfport`（由 `validObfPort` 校验 `_` 后接至少 1 个字母、数字、`.`、`_`、`-`），拒绝 `[IPv4]`、裸 IPv6（含裸 `::ffff:IPv4`）与带 zone 的 IPv6。数字端口按 Go `netip.ParseAddrPort` 语义解析（`0..65535`，允许前导零），不额外套用 RFC 7239 `1*5DIGIT` 的长度限制。

任意扫描段遇到 `for=unknown`、混淆标识 `for=_...`、缺失或重复 `for`、空段或未闭合引号时，`extractForwarded` 立即终止并返回失败，由 `resolveIP` fail-closed 回退 `peer`，既不跳过也不穿透到后续规则。下列对抗边界全部由 `ip_test.go` 的 `TestResolveIPForwarded` 与 `TestParseForwardedForValueTruncatedQuote` 锁定（表内假设 `Header: HeaderForwarded, Proxies: ["10.0.0.0/8"]`，直连 `peer = 10.0.0.1`）：

| 场景类别 | 输入请求头（`Forwarded`） | 预期结果 | 判定依据 |
| :--- | :--- | :--- | :--- |
| 多参数与大小写 | `by=10.0.0.1;FOR="203.0.113.9:4711";proto=https` | `203.0.113.9` | 参数名大小写不敏感，剥离端口 |
| IPv6 与映射 IPv4 | `for="[2001:db8:cafe::17]"` / `for="[::ffff:203.0.113.9]:443"` | `2001:db8:cafe::17` / `203.0.113.9` | 要求方括号；IPv4-mapped 自动 `.Unmap()` |
| 混淆端口 `obfport` | `for="203.0.113.9:_p1"` / `for="[2001:db8:cafe::17]:_secret"` | `203.0.113.9` / `2001:db8:cafe::17` | 通过 `validObfPort` 校验并提取 IP |
| 多跳与全可信链 | `["for=8.8.8.8, for=203.0.113.9", "for=10.0.0.2"]` / `for=10.0.0.5, for=10.0.0.2` | `203.0.113.9` / `10.0.0.5` | 倒序剥离；全可信取最左 IP |
| 左侧未闭合引号破坏 | `for="1.1.1.1, for=203.0.113.9, for=10.0.0.2` | `203.0.113.9` | 从右向左在触及左侧污染前已返回 |
| 引号内分隔符与转义 | `for=203.0.113.9;ext="a\",b;c", for=10.0.0.2` | `203.0.113.9` | 奇偶反斜杠正确判定引号闭合 |
| 最右段未闭合引号 | `for=203.0.113.9;ext="unclosed` / `for="` | `10.0.0.1` | 检测到未闭合引号，fail-closed |
| 重复或缺失 `for` | `for=1.1.1.1;for=2.2.2.2` / `proto=https` | `10.0.0.1` | 防前后代理取首取尾不一致走私 |
| `unknown` 与混淆节点 | `for=1.1.1.1, for=unknown, for=10.0.0.2` / `for=_hidden` | `10.0.0.1` | 不跳过不可解析节点，fail-closed |
| 非法语法与 zone | `for="[1.2.3.4]"` / `for="2001:db8::1"` / `for="[fe80::1%eth0]:443"` / `for="\1.2.3.4"` | `10.0.0.1` | 拒绝非规范格式、zone 与引号内反斜杠 |

## 性能、代价与非目标

`extractXFF` 与 `extractForwarded` 全程基于原字符串下标扫描，合法输入的成功解析路径零堆分配（由 `ip_test.go` 的 `TestExtractForwardedZeroAlloc` 锁定，不含最终 `ip.String()` 的 1 次字符串分配；端到端 `BenchmarkIP/Forwarded_3Hops` 为 1 alloc/op）。`netip` 解析错误路径（例如端口溢出 `65536`）可能分配错误对象，这是复用标准库 `netip.ParseAddrPort` 的已知代价。

`ip.go` 有意保留两项边界：不提供 `TrustAll` 或 `"*"` 语法糖以防止生产误放开；`Forwarded` 只提取 `for` 节点，不解析 `proto`、`host`、`by`，也不为非 `for` 参数（如含孤立反斜杠的 `ext=foo\"bar`）引入完整 RFC 9110 词法状态机。未按 RFC 7239 为 IPv6 或 `IPv4:port` 加引号的非规范代理头会被判非法并回退 `peer`。
