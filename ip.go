// ============================================================================
// 整体心智模型：
//   mie 服务是一栋大楼，r.RemoteAddr 是“直接把快递递到前台的人”（直连对端）。
//   - 没配反向代理时：递快递的人就是用户本人，直接抄他的地址就行。
//   - 配了反向代理（Nginx / Cloudflare）时：递快递的是“小区门卫”，
//     用户真实地址写在快递单（HTTP 请求头）上。
//   - 整份代码只干两件事：
//     1) 启动时（compileProxyRules）：把“哪些人是自家门卫（CIDR 网段）”提前翻译成机器好查的格式；
//     2) 来请求时（resolveIP）：先核对递快递的人是不是自家门卫，不是就别信快递单；
//        是的话，再去读快递单（X-Forwarded-For 从右往左撕掉自家门卫的签名，单值头直接核验）。
// ============================================================================

package mie

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// errIPv6Zone 拒绝带网卡后缀的 IPv6 地址：门卫规则只认网段，不能绑到某块本机网卡。
var errIPv6Zone = errors.New("IPv6 zone is not allowed")

// ProxyRule 就是一条“门卫规则”：
// 如果递快递的人（直连对端）在 Proxies 名单里，就去读 Header 里的真实用户 IP。
type ProxyRule struct {
	// Header：要读哪个请求头，比如 "X-Forwarded-For"、"X-Real-IP"、"CF-Connecting-IP"。
	// 启动时会在内部副本上把大小写统一（例如 "x-real-ip" -> "X-Real-Ip"）。
	Header string

	// Proxies：用户填写的可信门卫名单（字符串形式），比如 "127.0.0.1" 或 "10.0.0.0/8"。
	// 写成字符串是为了方便人配置，真正跑请求时查的是下面的 prefixes。
	Proxies []string

	// prefixes：把上面人类写的 Proxies 字符串，在启动时提前解析成的“机器网段对象”。
	// 小写开头 = 未导出，外部用户看不到也不能改，运行时只读，查询极快且零分配。
	prefixes []netip.Prefix
}

// trusts 检查 “某个 IP（比如递快递的人，或快递单上的某一站）是不是自家门卫”。
func (r *ProxyRule) trusts(ip netip.Addr) bool {
	// 逐个检查这条规则里允许的所有网段（正常就 1~几个，循环非常快）。
	for _, pfx := range r.prefixes {
		// pfx.Contains(ip) 判断 ip 落不落在这个网段里，比如 10.0.0.2 在 10.0.0.0/8 里 -> true。
		if pfx.Contains(ip) {
			return true // 命中任意一个网段，就认它是自家门卫。
		}
	}
	return false // 一个网段都没中，说明不是自家门卫（是外人/真实用户）。
}

// ============================================================================
// 第一部分：启动期（mie.New 调用，只跑一次）
// 目的：1) 配置写错立刻报错（panic），别等上线后半夜出安全事故；
//       2) 把字符串提前解析成 netip.Prefix，别每次来请求都重复解析字符串。
// ============================================================================

func compileProxyRules(rules []ProxyRule) []ProxyRule {
	// 没配任何代理规则 -> 直接返回 nil，后面请求期就会走最快路径。
	if len(rules) == 0 {
		return nil
	}

	// 新建一个切片拷贝！
	// 为什么要新建而不是直接改 rules[i]？
	// 因为切片底层共享数组，直接改会污染调用方手里原来的 rules；
	// 如果调用方拿同一份 rules 并发建两个 App，直接改还会触发数据竞争（-race 报错）。
	out := make([]ProxyRule, len(rules))

	// 逐条检查并编译用户的规则（r 是 rules[i] 的值拷贝）。
	for i, r := range rules {
		// 去掉头名两边的空格，防止用户手滑写成 " X-Real-IP " 或 "   "。
		header := strings.TrimSpace(r.Header)
		// 光非空不够：CanonicalHeaderKey 对 "X-Real IP"、"X-Real-IP:" 这类非法头名会原样返回，
		// 运行期按这个名字查 map 永远查不到，规则就静默失效了，所以非法头名也在这里拦掉。
		if !validHeaderName(header) {
			panic(fmt.Sprintf("mie: TrustedProxies[%d] invalid header %q", i, r.Header))
		}

		if len(r.Proxies) == 0 {
			// 只写了头名没写可信代理 IP，等于盲信所有人（极度危险），启动期直接 panic。
			panic(fmt.Sprintf("mie: TrustedProxies[%d] (%q) must specify at least one proxy IP or CIDR", i, header))
		}

		// 准备存放解析好的网段列表。
		prefixes := make([]netip.Prefix, len(r.Proxies))
		for j, raw := range r.Proxies {
			// 把每一条字符串（如 "127.0.0.1" 或 "10.0.0.0/8"）解析成 netip.Prefix。
			pfx, err := parseProxyPrefix(raw)
			if err != nil {
				// 任意一条格式非法（比如拼错成 "10.0.0.0/33" 或 "*"），启动期直接 panic。
				panic(fmt.Sprintf("mie: TrustedProxies[%d] (%q) invalid proxy %q: %v", i, header, raw, err))
			}
			prefixes[j] = pfx
		}

		// 把头名转换成 Go net/http 内部 map 用的标准大小写格式（Canonical）：
		// 比如 "x-forwarded-for" -> "X-Forwarded-For"，"CF-Connecting-IP" -> "Cf-Connecting-Ip"。
		// 这样请求期直接 r.Header[rule.Header] 就能命中，不用每次请求再做大小写转换。
		r.Header = http.CanonicalHeaderKey(header)
		// 把解析好的网段挂到这个规则副本上。
		r.prefixes = prefixes
		// 存入新切片。
		out[i] = r
	}

	return out
}

// validHeaderName 按 HTTP 规范（RFC 9110 tchar）校验请求头名是否合法。
// 防止用户把头名错写成 "X-Real-IP:" 或 "X-Real IP" 时被 CanonicalHeaderKey 原样放行，
// 导致运行期永远查不到该头、静默回退到代理 IP。
func validHeaderName(s string) bool {
	// 逐字符检查（非 ASCII 或非法 UTF-8 字符都不在下方白名单内，会被直接拦掉）。
	for _, c := range s {
		// 允许英文字母与数字。
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			continue
		}
		// 允许 HTTP 头名规范里的特殊符号（例如常见的 '-'、'_'）。
		if strings.ContainsRune("!#$%&'*+-.^_`|~", c) {
			continue
		}
		// 遇到空格、冒号、中文、换行等任何其他字符，一律判非法。
		return false
	}
	// 空字符串也不合法。
	return s != ""
}

// parseProxyPrefix 把一条配置字符串（单个 IP 或 CIDR 网段）统一变成 netip.Prefix。
// 为什么单个 IP 也要变成 Prefix？这样后面匹配时全是 Prefix.Contains，不需要区分“单 IP”和“网段”。
func parseProxyPrefix(raw string) (netip.Prefix, error) {
	// 去掉首尾空格。
	s := strings.TrimSpace(raw)

	// 情况 A：包含 "/"，说明用户填的是 CIDR 网段（比如 "10.0.0.0/8" 或 "0.0.0.0/0"）。
	if strings.Contains(s, "/") {
		// 用标准库解析 CIDR。
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}

		// Zone 是 IPv6 本地网卡后缀，比如 "fe80::1%eth0" 里的 "eth0"。
		// 网段规则里不允许带本机网卡名，遇到直接报错。
		if pfx.Addr().Zone() != "" {
			return netip.Prefix{}, errIPv6Zone
		}

		// 什么叫 Is4In6（IPv4-mapped IPv6）？
		// 双栈系统里，IPv4 地址 10.0.0.1 有时候会被写成 IPv6 的样子 "::ffff:10.0.0.1"（前面占了 96 位固定前缀）。
		// 我们后面请求期会把所有进来的 IP 都 Unmap 成纯 IPv4，所以如果用户在配置里也写了 "::ffff:10.0.0.0/104"，
		// 这里要把前缀长度减去前面那 96 位（104 - 96 = 8），还原成纯 IPv4 网段 "10.0.0.0/8"，否则永远匹配不上！
		if pfx.Addr().Is4In6() {
			if pfx.Bits() < 96 {
				// 小于 96 说明掩码比 "::ffff:" 前缀还短，语义不合法。
				return netip.Prefix{}, fmt.Errorf("IPv4-mapped IPv6 prefix length %d < 96", pfx.Bits())
			}
			pfx = netip.PrefixFrom(pfx.Addr().Unmap(), pfx.Bits()-96)
		}

		// Masked() 把主机位清零（比如把 "10.0.0.5/8" 规整成 "10.0.0.0/8"），确保网段规范。
		return pfx.Masked(), nil
	}

	// 情况 B：不含 "/"，说明用户填的是单个 IP（比如 "127.0.0.1" 或 "::1"）。
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}

	// 同样拒绝带网卡 zone 的地址。
	if addr.Zone() != "" {
		return netip.Prefix{}, errIPv6Zone
	}

	// Unmap()：如果用户写了 "::ffff:127.0.0.1"，还原成纯 IPv4 的 "127.0.0.1"。
	addr = addr.Unmap()
	// 把单 IP 变成只包含它自己的网段：IPv4 变成 /32（BitLen=32），IPv6 变成 /128（BitLen=128）。
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// ============================================================================
// 第二部分：请求期（每次调 c.IP() 时执行）
// ============================================================================

func resolveIP(r *http.Request, rules []ProxyRule) string {
	// 快速路径：用户没配任何 TrustedProxies（最常见、也最安全）。
	// 直接把 r.RemoteAddr（如 "1.2.3.4:54321"）拆出主机部分 "1.2.3.4" 返回，只要 ~12ns 且 0 分配。
	if len(rules) == 0 {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			return host
		}
		return r.RemoteAddr // 拆不出端口（比如 Unix socket "@"）就原样返回。
	}

	// 把“直接连到本机的 TCP 对端地址（递快递的人）”解析成规范化的 IP（peer）。
	peer, ok := parseClientIP(r.RemoteAddr)
	if !ok {
		// 如果直连对端压根不是合法 IP（比如 Unix socket "@"），没法匹配任何 IP 网段，直接回退原逻辑。
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			return host
		}
		return r.RemoteAddr
	}

	// 按用户配置的顺序，一条条检查代理规则。
	for i := range rules {
		// 用指针取规则，避免把结构体（含切片头）来回拷贝。
		rule := &rules[i]

		// 第一道安检（最核心！）：递快递的人（peer）在不在当前规则的门卫名单里？
		// 不在 -> 说明不是这条规则对应的代理发来的，绝对不能信它的头，跳过看下一条规则。
		if !rule.trusts(peer) {
			continue
		}

		// 递快递的人确认是自家门卫！去读它对应的请求头。
		// 为什么直接读 r.Header[rule.Header]（拿到所有同名行 []string），而不用 r.Header.Get()？
		// 1) Header.Get() 只拿第一行！攻击者可以自己发一行假头排在前面，代理追加真头在后面，用 Get 会中招；
		// 2) rule.Header 在启动期已经 CanonicalHeaderKey 过了，直接查 map 更快。
		vals := r.Header[rule.Header]
		if len(vals) == 0 {
			// 这个请求没带当前规则要找的头（比如 Nginx 既收 Cloudflare 又收普通流量，普通流量没带 CF-Connecting-IP）。
			// 允许继续尝试下一条规则（比如回落去查 X-Real-IP）。
			continue
		}

		var ip netip.Addr
		switch {
		case rule.Header == HeaderXForwardedFor:
			// X-Forwarded-For 是“逗号分隔的多站签名链”，走专门的从右往左剥离逻辑。
			ip, ok = extractXFF(vals, rule)
		case rule.Header == HeaderForwarded:
			// Forwarded（RFC 7239）同样是从右往左追加的多站链，但带引号与分号参数，走专门解析逻辑。
			ip, ok = extractForwarded(vals, rule)
		case len(vals) == 1:
			// 其他头（X-Real-IP、CF-Connecting-IP 等）按语义只能有唯一一行、唯一一个 IP。
			// parseClientIP 遇到逗号会解析失败，所以单行里塞多个 IP（"1.1.1.1, 2.2.2.2"）也会被自动拒绝。
			ip, ok = parseClientIP(vals[0])
		default:
			// 单值头居然出现了多行（说明上游代理没覆盖而是追加了，极可能是客户端伪造），直接判非法！
			ok = false
		}

		// 提取成功 -> 返回最终客户端 IP 字符串。
		if ok {
			return ip.String()
		}

		// 注意这里：请求头“存在”但“值非法”（比如塞了垃圾字符、或者单值头多行）。
		// 这说明请求异常或疑似攻击，立刻停止，不再往下猜其他规则，直接保守回退到直连对端 peer！
		return peer.String()
	}

	// 没有任何规则命中（比如公网用户直接访问本机，不在任何可信代理网段里），直接返回直连对端 IP。
	return peer.String()
}

// extractXFF 专门处理 X-Forwarded-For（快递中转单）：
// 例子：假设自家门卫网段是 10.0.0.0/8。
//
//	攻击者发请求时自带假头 "8.8.8.8"，经过边缘代理(真实用户是 203.0.113.9)，再经过内网代理 10.0.0.2，
//	最终到达本机时，vals 里是：["8.8.8.8, 203.0.113.9, 10.0.0.2"]。
//
// 因为每经过一层代理都是往“右边（末尾）”追加，所以右边最可信、左边最不可信！
// 我们必须【从最后一行倒着扫到第一行，每行从最右边倒着扫到最左边】。
func extractXFF(vals []string, rule *ProxyRule) (netip.Addr, bool) {
	// last 记录“一路剥下来遇到的最后一个合法可信代理 IP”。
	// 它的用途：万一整条链全是自家内网机器（比如内网服务 10.0.0.5 -> 内网网关 10.0.0.2 -> 本机），
	// 全部都在可信网段里，剥到最左边都没遇到外网 IP，这时就返回最左边那个 10.0.0.5。
	var last netip.Addr
	var hasLast bool

	// slices.Backward(vals) 从最后一行倒着遍历到第一行（最新的代理追加的行在最后面）。
	for _, line := range slices.Backward(vals) {
		// 对当前这一行，从右往左按逗号 ',' 一段一段切（不用 strings.Split，避免分配 []string 切片）。
		for {
			// 找最后一个逗号的位置。如果这行已经没有逗号了，idx 会返回 -1。
			idx := strings.LastIndexByte(line, ',')

			// 小技巧：
			// - 如果找到逗号（idx >= 0），line[idx+1:] 正好是最后一个逗号右边的那段 IP；
			// - 如果没找到逗号（idx == -1），idx+1 == 0，line[0:] 正好是剩下的整段！
			ip, ok := parseClientIP(line[idx+1:])
			if !ok {
				// 遇到空段（如 "1.2.3.4, "）或非法垃圾（如 "8.8.8.8, garbage, 10.0.0.2"）：
				// 立刻停止并返回 false！绝不能跳过 garbage 继续往左找，否则会落进左边伪造的 8.8.8.8。
				return netip.Addr{}, false
			}

			// 如果这个合法 IP【不在】自家门卫网段里：
			// 它就是刚跨过可信边界的第一个外部地址——也就是真实客户端 IP！直接返回，左边剩下的全忽略。
			if !rule.trusts(ip) {
				return ip, true
			}

			// 这个 IP 还是自家门卫 -> 记下它，继续往左剥。
			last, hasLast = ip, true

			// 如果已经没有逗号了，说明这一行剥完了，跳出内层循环去处理上一行。
			if idx < 0 {
				break
			}

			// 把刚处理完的右边那段（含逗号）截掉，下一轮继续扫左边剩下的部分。
			line = line[:idx]
		}
	}

	// 走到这里说明所有行都合法，且每一跳都在可信网段里（纯内网调用），返回最左边那台机器的 IP。
	return last, hasLast
}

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

// parseClientIP 把单个 IP 字符串解析成干净统一的 netip.Addr。
// 做了 4 件事：去空格、兼容带端口的写法、拒绝带网卡 zone、把 ::ffff:IPv4 还原成纯 IPv4。
func parseClientIP(raw string) (netip.Addr, bool) {
	// 去掉首尾空格（X-Forwarded-For 逗号后面通常都有空格，如 "1.2.3.4, 5.6.7.8"）。
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}

	var addr netip.Addr
	var err error

	// 为什么要先判断有没有带端口，而不是直接先调 ParseAddr 失败再调 ParseAddrPort？
	// 性能优化！因为 r.RemoteAddr 99.9% 都带端口（如 "127.0.0.1:54321" 或 "[::1]:54321"），
	// 如果先调 ParseAddr，每次必失败并在堆上分配一个 48 字节的 error 对象。
	//
	// 判断条件拆解（两种合法的带端口格式）：
	// 1) s[0] == '[' ：IPv6 带端口一定长成 "[2001:db8::1]:443" 或 "[::ffff:127.0.0.1]:8080"；
	// 2) 既有 '.'（说明是 IPv4 或 ::ffff:IPv4），且最后一个 ':' 在最后一个 '.' 后面：
	//    - "127.0.0.1:54321"  -> 最后一个 ':' 在 '.' 后面 -> 带端口！
	//    - "::ffff:127.0.0.1" -> 最后一个 ':' 在 '.' 前面 -> 没带端口！
	//    - "127.0.0.1"        -> 没 ':'（LastIndexByte 返回 -1 < '.' 位置）-> 没带端口！
	if s[0] == '[' || (strings.IndexByte(s, '.') >= 0 && strings.LastIndexByte(s, ':') > strings.LastIndexByte(s, '.')) {
		var ap netip.AddrPort
		// ParseAddrPort 会同时校验 IP 和端口号（0~65535）都合法，然后只取出 IP 部分。
		ap, err = netip.ParseAddrPort(s)
		addr = ap.Addr()
	} else {
		// 不带端口的纯 IPv4 或纯 IPv6，直接解析。
		addr, err = netip.ParseAddr(s)
	}

	// 解析失败，或者带有本地网卡后缀（如 "fe80::1%eth0"，公网/代理头绝不应出现）-> 一律判非法。
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}

	// Unmap()：把双栈机器常见的 "::ffff:127.0.0.1" 统一变成纯 IPv4 "127.0.0.1"，
	// 这样就能和用户配置的 "127.0.0.1/32" 严丝合缝地匹配上。
	return addr.Unmap(), true
}
