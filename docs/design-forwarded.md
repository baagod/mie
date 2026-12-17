# RFC 7239 Forwarded 请求头解析设计

| 项目 | 说明 |
| ----- | ----- |
| 状态 | 已实现 |
| 范围 | 生产代码仅涉及 `ip.go` 与 `ip_test.go`；同步更新 `README.md`、`CHANGELOG.md`、`docs/decisions.md`、`docs/design-handler.md` 并新增本设计文档；不改动 `ip.go` 原有注释，不新增公开 API |
| 关联文档 | [design-handler.md](design-handler.md)、[decisions.md](decisions.md) |

## 1. 摘要

本方案在 `ip.go` 的 `resolveIP` 中新增对标准请求头 `HeaderForwarded`（`"Forwarded"`，RFC 7239）的专用解析分支，复用既有从右向左剥离可信代理链的语义，在成功解析路径上零堆分配地提取 `for=` 客户端 IP（不含最终 `ip.String()`）。改动约 160 行生产代码（含注释）；生产代码仅涉及 `ip.go` 与 `ip_test.go`，另同步更新 `README.md`、`CHANGELOG.md`、`docs/decisions.md`、`docs/design-handler.md` 并新增本设计文档；不改动公开配置结构 `ProxyRule`，也不影响 `X-Forwarded-For` 与单值头的现有热路径。

当前框架在 `const.go:80` 导出了 `HeaderForwarded = "Forwarded"`，但 `resolveIP`（`ip.go:235-245`）仅对 `HeaderXForwardedFor` 做了多跳链处理，其余请求头均落入单值裸 IP 分支（`parseClientIP(vals[0])`）。当用户在 `TrustedProxies` 中配置 `HeaderForwarded` 时，合法的 `Forwarded: for=203.0.113.9` 或多跳 `Forwarded: for=203.0.113.9, for=10.0.0.2` 必然解析失败并静默回退到直连代理 IP。RFC 7239 语法自 2014 年定稿后稳定不变，一次性补齐解析能力即可永久消除该配置陷阱。

## 2. 现状基线与非目标

基线提交：`11d04cf`。

| 位置 | 当前行为 | 与本方案的关系 |
| ----- | ----- | ----- |
| `const.go:80` | 导出常量 `HeaderForwarded = "Forwarded"` | `resolveIP` 分发直接复用该常量 |
| `ip.go:62-112` | `compileProxyRules` 校验头名、非空网段并规范化 `r.Header` | 无需改动；`"forwarded"` 已自动规范化为 `"Forwarded"` |
| `ip.go:235-254` | `resolveIP` 仅区分 `HeaderXForwardedFor` 与单值头，解析失败立即返回 `peer.String()` | 改为 `switch`，新增 `HeaderForwarded` 分支，保持 fail-closed |
| `ip.go:269-314` | `extractXFF` 倒序遍历 `vals` 并从右向左按 `,` 剥离可信代理，全可信链返回最左 IP | `extractForwarded` 对齐相同多跳与全可信语义 |
| `ip.go:318-356` | `parseClientIP` 处理 `IP`、`IPv4:port`、`[IPv6]:port`，拒绝 zone 并执行 `Unmap()`；`"[IPv6]"` 无端口会走 `ParseAddrPort` 而失败 | `parseForwardedForValue` 直接使用 `netip.ParseAddr` / `netip.ParseAddrPort` 按 RFC 7239 第 6 节严格解析，同时沿用拒绝 zone 与 `Unmap()` 语义 |

本方案明确不做以下改动：

* 不解析、不对外暴露 `Forwarded` 中的 `proto`、`host`、`by` 或自定义扩展参数（仅用于 `Ctx.IP()`）。
* 不将 RFC 7239 中的 `for=unknown` 或混淆标识（如 `for=_hidden`）当作可跳过节点，遇到即按非法值 fail-closed 回退至 `peer`。
* 不修改 `ip.go` 中既有的教学注释，不在热路径分配 `map` 或切片。
* 不对非 `for` 参数的值执行完整 RFC 9110 `qdtext` 词法校验，只要求参数名满足 `validHeaderName`（`tchar`）、值非空且引号成对。

## 3. 方案设计与核心取舍

### 3.1 `resolveIP` 分发改动

`ip.go:234-245` 由 `if / else if / else` 调整为 `switch`，与 `HeaderXForwardedFor` 保持同一层级：

```go
		var ip netip.Addr
		switch {
		case rule.Header == HeaderXForwardedFor:
			ip, ok = extractXFF(vals, rule)
		case rule.Header == HeaderForwarded:
			ip, ok = extractForwarded(vals, rule)
		case len(vals) == 1:
			ip, ok = parseClientIP(vals[0])
		default:
			ok = false
		}
```

### 3.2 从右向左引号感知解析算法

核心逻辑拆为 5 个私有函数，全部基于原字符串切片索引推进，成功解析路径零堆分配：

```go
// extractForwarded 按 RFC 7239 从右向左剥离可信代理链，提取首个不可信客户端 IP。
func extractForwarded(vals []string, rule *ProxyRule) (netip.Addr, bool) {
	var last netip.Addr
	var hasLast bool

	for _, line := range slices.Backward(vals) {
		for {
			idx, ok := lastUnquotedByte(line, ',')
			if !ok {
				return netip.Addr{}, false
			}

			ip, ok := parseForwardedFor(line[idx+1:])
			if !ok {
				return netip.Addr{}, false
			}
			if !rule.trusts(ip) {
				return ip, true
			}
			last, hasLast = ip, true

			if idx < 0 {
				break
			}
			line = line[:idx]
		}
	}

	return last, hasLast
}

// lastUnquotedByte 从右向左寻找第一个不在双引号内的分隔符 sep。
// 遇到未闭合双引号时返回 (-1, false)。
func lastUnquotedByte(s string, sep byte) (int, bool) {
	inQuote := false
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case '"':
			bs := 0
			for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
				bs++
			}
			if bs%2 == 0 {
				inQuote = !inQuote
			}
		case sep:
			if !inQuote {
				return i, true
			}
		}
	}
	return -1, !inQuote
}

// parseForwardedFor 从单个 forwarded-element 中提取唯一的 for 参数并解析为客户端 IP。
func parseForwardedFor(elem string) (netip.Addr, bool) {
	var addr netip.Addr
	var found bool

	rest := elem
	for {
		idx, ok := lastUnquotedByte(rest, ';')
		if !ok {
			return netip.Addr{}, false
		}

		part := strings.TrimSpace(rest[idx+1:])
		if part != "" {
			name, val, hasEq := strings.Cut(part, "=")
			if !hasEq || !validHeaderName(name) || val == "" {
				return netip.Addr{}, false
			}
			if len(name) == 3 && strings.EqualFold(name, "for") {
				if found {
					return netip.Addr{}, false
				}
				parsed, ok := parseForwardedForValue(val)
				if !ok {
					return netip.Addr{}, false
				}
				addr, found = parsed, true
			}
		}

		if idx < 0 {
			break
		}
		rest = rest[:idx]
	}

	return addr, found
}

// parseForwardedForValue 按 RFC 7239 第 6 节解析 for 参数值。
// 未加引号仅接受纯 IPv4；加引号接受 IPv4、[IPv6] 及其可选数字端口或混淆端口（obfport）。
func parseForwardedForValue(val string) (netip.Addr, bool) {
	if val[0] != '"' {
		addr, err := netip.ParseAddr(val)
		return addr, err == nil && addr.Is4()
	}
	if len(val) < 2 || val[len(val)-1] != '"' {
		return netip.Addr{}, false
	}
	s := val[1 : len(val)-1]
	if s == "" || s != strings.TrimSpace(s) || strings.IndexAny(s, `\"`) >= 0 {
		return netip.Addr{}, false
	}

	// RFC 7239 规定 IPv6 节点必须带方括号，可选端口或混淆端口（如 "[2001:db8::1]:_p"）。
	if s[0] == '[' {
		host, rest, ok := strings.Cut(s[1:], "]")
		if !ok {
			return netip.Addr{}, false
		}
		if rest != "" {
			if rest[0] != ':' {
				return netip.Addr{}, false
			}
			if port := rest[1:]; port == "" || port[0] != '_' {
				ap, err := netip.ParseAddrPort(s)
				if err != nil || ap.Addr().Zone() != "" {
					return netip.Addr{}, false
				}
				return ap.Addr().Unmap(), true
			} else if !validObfPort(port) {
				return netip.Addr{}, false
			}
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return netip.Addr{}, false
		}
		return addr.Unmap(), true
	}

	// 其余合法带引号形式仅限 IPv4 及可选数字/混淆端口；拒绝不带方括号的裸 IPv6（含 ::ffff:IPv4）。
	host, port, hasPort := strings.Cut(s, ":")
	if hasPort {
		if port == "" || port[0] != '_' {
			ap, err := netip.ParseAddrPort(s)
			return ap.Addr(), err == nil && ap.Addr().Is4()
		}
		if !validObfPort(port) {
			return netip.Addr{}, false
		}
	}
	addr, err := netip.ParseAddr(host)
	return addr, err == nil && addr.Is4()
}

// validObfPort 按 RFC 7239 第 6 节校验混淆端口：obfport = "_" 1*(ALPHA / DIGIT / "." / "_" / "-")。
func validObfPort(s string) bool {
	if len(s) < 2 {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
```

> **Why & What - 从右向左逐段解析而非从左向右整行解析**
>
> **What:** `extractForwarded` 与 `extractXFF` 一致，倒序遍历头行并从右向左按引号外 `,` 切片，命中首个不可信合法 IP 立即返回，不解析其左侧内容。
>
> **Why:** 从左向右解析整行 `Forwarded` 存在已知安全缺陷（Forwarded Header Sabotage）：攻击者可在请求左侧注入未闭合引号 `Forwarded: for="1.1.1.1`，导致边缘代理追加在右侧的 `, for=203.0.113.9, for=10.0.0.2` 被整段吞入引号并使解析失效，从而破坏限流、封禁或审计。从右向左扫描在碰到左侧污染前就已提取出可信边界外的真实客户端 `203.0.113.9`；同时无需预先分配 `[]map[string]string`。该设计无法挽救“最右侧可信代理自身输出了未闭合引号”的情况，此时仍会 fail-closed。
>
> **Alternatives considered:**
>
> * *从左向右完整解析为切片或 map（如 `theckman/httpforwarded`）*：实现贴近 RFC 7239 ABNF 顺序，且易于同时提取 `proto`/`host`/`by`，但每请求至少触发多次切片与 map 堆分配，并天然易受左侧未闭合引号破坏。
> * *复用标准库解析器*：截至 Go 1.27，标准库 `net/http` 与 `net/http/httputil` 未提供 `Forwarded` 解析函数（`golang/go#30963` 仍未合入）。
>
> **Fallback:** 若未来需要同时解析 `proto`/`host`，可在不改变 `extractForwarded` 外部契约的前提下扩展单段解析结构。

> **Why & What - 校验 `for` 节点格式并拒绝引号内反斜杠**
>
> **What:** 未加引号的 `for` 仅接受纯 IPv4；加引号的 `for` 拒绝首尾空白、内部反斜杠与双引号，支持 `IPv4`、`[IPv6]` 及其可选数字端口或混淆端口（`obfport`），并拒绝 `[IPv4]` 与不带方括号的裸 IPv6（含裸 `::ffff:IPv4`）。数字端口按 Go `netip.ParseAddrPort` 语义解析（0..65535，允许前导零），不额外套用 RFC 7239 `port = 1*5DIGIT` 的长度限制。
>
> **Why:** RFC 7239 第 6 节明确要求含 `:` 或 `[` 的节点必须加双引号，IPv6 必须带方括号。拒绝带引号值中的 `\`（如 `for="\1.2.3.4"`）既避免为反转义分配新字符串，也消除了不同代理对 IP 字面量是否反转义产生的解析差异。该规则会拒绝少数不合规代理发出的未加引号 `for=2001:db8::1` 或 `for=192.0.2.60:4711`。
>
> **Alternatives considered:**
>
> * *宽松模式：未加引号也直接交给 `parseClientIP`*：可兼容极少数不遵循 RFC 7239 的自研代理，但会放行非法语法并增加代理间解析不一致面。
> * *支持 RFC 9110 `quoted-pair` 反转义*：严格覆盖 `"\1.2.3.4"` 这类合法但反常的编码，但真实代理不会在 IP 字面量中转义数字或冒号，反而引入堆分配与走私风险。
>
> **Fallback:** 若生产中确实遇到主流代理发出未加引号的 `IPv4:port`，只需放宽 `val[0] != '"'` 分支一行即可向后兼容。

> **Why & What - 遇到 `unknown`、混淆标识、缺失或重复 `for` 时立即 fail-closed**
>
> **What:** 单个 `forwarded-element` 中出现 `for=unknown`、`for=_obfuscated`、缺失 `for`、或同一段内出现多个 `for=` 时，直接判定整链非法并回退到 `peer.String()`。
>
> **Why:** 与 `extractXFF` 遇到非法段立刻终止的安全铁律保持一致。若在 `for=1.1.1.1, for=unknown, for=10.0.0.2` 中跳过 `unknown` 继续向左读，就会落入左侧伪造的 `1.1.1.1`；同一段内出现重复 `for=`（`for=1.1.1.1;for=2.2.2.2`）在 RFC 7239 第 4 节属于非法头，拒绝可彻底杜绝前后代理取首取尾不一致导致的 IP 走私。该策略的代价是，当代理明确标记 `for=unknown` 时不返回上一跳代理 IP，而是返回直连 `peer`。
>
> **Alternatives considered:**
>
> * *遇到 `unknown` 时返回右侧最后一个可信代理 IP `last`*：可保留部分链路信息，但改变了 `extractXFF` “链中任一段不可信解析失败即回退 `peer`”的统一心智模型。
>
> **Fallback:** `resolveIP` 的返回契约固定为 `string`，如需调整 `unknown` 的回退目标，仅需改 `extractForwarded` 内部返回分支。

## 4. 安全边界与对抗用例矩阵

下表假设 `TrustedProxies` 配置为 `Header: HeaderForwarded, Proxies: ["10.0.0.0/8"]`，直连 `peer = 10.0.0.1`：

| 场景类别 | 输入请求头（`Forwarded`） | 预期返回值 | 原因 |
| ----- | ----- | ----- | ----- |
| 单跳纯 IPv4 | `for=203.0.113.9` | `203.0.113.9` | 合法未加引号 IPv4 |
| 大小写混合与多参数 | `by=10.0.0.1;FOR="203.0.113.9:4711";proto=https;host=example.com` | `203.0.113.9` | 参数名大小写不敏感，剥离端口 |
| 带方括号 IPv6（无端口） | `for="[2001:db8:cafe::17]"` | `2001:db8:cafe::17` | 剥引号与方括号并通过 `Is6()` 校验 |
| 带方括号 IPv6（带端口） | `for="[2001:db8:cafe::17]:4711"` | `2001:db8:cafe::17` | `netip.ParseAddrPort` 校验端口并提取 IP |
| IPv4 映射 IPv6 | `for="[::ffff:203.0.113.9]:443"` | `203.0.113.9` | `Unmap()` 归一为纯 IPv4 |
| 多跳与多行请求头 | `["for=8.8.8.8, for=203.0.113.9", "for=10.0.0.2"]` | `203.0.113.9` | 倒序剥离 `10.0.0.2`，命中首个不可信 IP 即停 |
| 全可信内网链 | `for=10.0.0.5, for=10.0.0.2` | `10.0.0.5` | 全部可信时返回最左端 IP，对齐 `extractXFF` |
| Forwarded Header Sabotage | `for="1.1.1.1, for=203.0.113.9, for=10.0.0.2` | `203.0.113.9` | 从右向左在命中左侧未闭合引号前已返回真实 IP |
| 引号内含 `,` 与 `;` | `for=203.0.113.9;ext="a,b;c", for=10.0.0.2` | `203.0.113.9` | 引号感知扫描忽略引号内分隔符 |
| 反斜杠奇偶转义 | `for=203.0.113.9;ext="a\\";proto=https` | `203.0.113.9` | 偶数反斜杠后 `"` 正常闭合引号 |
| 奇数反斜杠转义引号 | `for=203.0.113.9;ext="a\",b;c"` | `203.0.113.9` | 奇数反斜杠后 `"` 留在引号内，不误切 `,` |
| 最右段未闭合引号 | `for=203.0.113.9;ext="unclosed` | `10.0.0.1` | `lastUnquotedByte` 检测到未闭合引号，fail-closed |
| 重复 `for` 参数 | `for=1.1.1.1;for=2.2.2.2` | `10.0.0.1` | 拒绝同段重复 `for`，防止走私 |
| 缺失 `for` 参数 | `proto=https;host=example.com` | `10.0.0.1` | 缺 `for` 判非法，fail-closed |
| `unknown` 与混淆标识 | `for=1.1.1.1, for=unknown, for=10.0.0.2` 与 `for=_hidden` | `10.0.0.1` | 不跳过不可解析节点，fail-closed |
| 尾随空段 | `for=203.0.113.9, ` | `10.0.0.1` | 空段无 `for`，对齐 `extractXFF` |
| 非法方括号 IPv4 | `for="[1.2.3.4]"` | `10.0.0.1` | `addr.Is6()` 为 `false`，拒绝 |
| 非法裸 IPv6（无方括号） | `for="2001:db8::1"`、`for="::ffff:203.0.113.9"` 与 `for=2001:db8::1` | `10.0.0.1` | 违背 RFC 7239 第 6 节方括号与引号要求 |
| IPv6 带 zone | `for="[fe80::1%eth0]"` | `10.0.0.1` | `addr.Zone() != ""`，拒绝 |
| IPv4/IPv6 配混淆端口 | `for="203.0.113.9:_p1"` 与 `for="[2001:db8:cafe::17]:_secret"` | `203.0.113.9` / `2001:db8:cafe::17` | 按 RFC 7239 第 6 节校验 `obfport` 并提取 IP |
| 非法混淆端口 | `for="203.0.113.9:_"` 与 `for="[2001:db8::1]:_bad!"` | `10.0.0.1` | 违背 `obfport` 字符集与长度规则，拒绝 |
| 引号内含反斜杠或空格 | `for="\1.2.3.4"` 与 `for=" 1.2.3.4 "` | `10.0.0.1` | 拒绝反斜杠与内部空白 |

## 5. 代价与边界

* **代码体量**：`ip.go` 净增约 160 行私有代码（含注释；5 个辅助函数 + `resolveIP` 的 2 行 `case`），零外部依赖，零公开 API 扩张。
* **性能与内存**：扫描全程仅做字符串切片下标移动与 `strings.Cut` / `strings.TrimSpace` / `strings.EqualFold`，合法输入的成功解析路径零堆分配；`netip` 解析错误时可能分配错误值（例如端口溢出的 `for="203.0.113.9:65536"` 约 4 allocs/op）。成功命中并返回最终 IP 时仅由 `ip.String()` 产生 1 次字符串分配，与 `extractXFF` 一致。
* **不覆盖的语义**：不解析 `proto`、`host`、`by`；若用户将来需要判断代理后真实协议或主机名，需另行设计（不在 `Ctx.IP()` 职责范围内）。
* **对非规范代理的严格度**：未按 RFC 7239 给 IPv6 或 `IPv4:port` 加双引号的代理头会被判非法并回退到 `peer`，而非尽力猜测。
* **非 `for` 参数校验边界**：对 `for=203.0.113.9;ext=foo\"bar` 这类带孤立反斜杠的非 `for` 参数，由于不影响 `for` 提取与边界安全，本方案不引入完整 RFC 9110 词法状态机。

## 6. 验收标准与单测清单

合入实现前需完成以下验证与同步：

1. 在 `ip_test.go` 新增表格驱动测试，完整覆盖第 4 节矩阵中的 20 类正反与对抗用例，包括 `Forwarded` 规则后接 `X-Real-IP` 规则时，非法 `Forwarded` 必须直接回退 `peer` 而不得穿透到下一条规则。
2. 运行 `go test -race -shuffle=on -count=1 ./...` 与 `go vet ./...` 全部通过。
3. 使用 `go test -run=^$ -bench=Benchmark -benchmem ./...` 或针对 `extractForwarded` 的基准测试确认合法输入的成功解析路径为 `0 B/op, 0 allocs/op`（不含错误路径与最终 `ip.String()`）。
4. 同步更新 [design-handler.md](design-handler.md)（补充 `HeaderForwarded` 行为说明）、[decisions.md](decisions.md)、`README.md` 与 `CHANGELOG.md`。
