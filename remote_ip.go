package mie

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ProxyRule 声明一条反向代理客户端 IP 提取规则：只有当 TCP 直连对端（r.RemoteAddr）
// 落在 Proxies 指定的网段内时，框架才会采信对应的 Header。
//
// 多条规则按切片顺序匹配：
//   - Header 为 "X-Forwarded-For"（大小写不敏感）时，合并全部同名头并从右往左剥离
//     属于 Proxies 的代理 IP，返回离可信边界最近的客户端 IP。
//   - 其他 Header（如 "X-Real-IP"、"CF-Connecting-IP"）按单值头处理：严格要求仅有一行
//     且为单个合法 IP；出现多行或逗号分隔值时拒绝采信并回退直连对端 IP。
//
// 多层代理串联走 X-Forwarded-For 时（如 Cloudflare -> 本机 Nginx -> mie），
// Proxies 必须同时包含本机代理与上游代理的全部可信网段。
type ProxyRule struct {
	// Header 是要读取的代理请求头名（如 "CF-Connecting-IP"、"X-Real-IP"、"X-Forwarded-For"）。
	// 启动期会在内部副本上按 http.CanonicalHeaderKey 规范化，不修改调用方原切片。
	Header string

	// Proxies 是该头对应的可信代理列表，每项为单个 IP 或 CIDR（如 "127.0.0.1"、"10.0.0.0/8"）。
	// 无固定代理网段的云平台可显式传入 "0.0.0.0/0" 与 "::/0"。
	Proxies []string

	prefixes []netip.Prefix // 由 New 填充的可信网段（已 Unmap 且 Masked），运行时只读
}

// trusts 判断已规范化的 ip 是否落在当前规则的可信网段内。
func (r *ProxyRule) trusts(ip netip.Addr) bool {
	for _, pfx := range r.prefixes {
		if pfx.Contains(ip) {
			return true
		}
	}
	return false
}

// compileProxyRules 在 mie.New 启动期校验并预编译代理规则，返回新切片避免污染调用方原切片。
// 任何空配置或非法 IP/CIDR 直接 panic。
func compileProxyRules(rules []ProxyRule) []ProxyRule {
	if len(rules) == 0 {
		return nil
	}

	out := make([]ProxyRule, len(rules))
	for i, r := range rules {
		header := strings.TrimSpace(r.Header)
		if header == "" {
			panic(fmt.Sprintf("mie: TrustedProxies[%d].Header must not be empty", i))
		}
		if len(r.Proxies) == 0 {
			panic(fmt.Sprintf("mie: TrustedProxies[%d] (%q) must specify at least one proxy IP or CIDR", i, header))
		}

		prefixes := make([]netip.Prefix, len(r.Proxies))
		for j, raw := range r.Proxies {
			pfx, err := parseProxyPrefix(raw)
			if err != nil {
				panic(fmt.Sprintf("mie: TrustedProxies[%d] (%q) invalid proxy %q: %v", i, header, raw, err))
			}
			prefixes[j] = pfx
		}

		r.Header = http.CanonicalHeaderKey(header)
		r.prefixes = prefixes
		out[i] = r
	}

	return out
}

// parseProxyPrefix 将单个 IP 或 CIDR 解析为规范化后的 netip.Prefix：
// 拒绝带网卡 zone 的条目，并将 IPv4-mapped IPv6 统一还原为 IPv4。
func parseProxyPrefix(raw string) (netip.Prefix, error) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "/") {
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, err
		}

		if pfx.Addr().Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("IPv6 zone is not allowed")
		}

		if pfx.Addr().Is4In6() {
			if pfx.Bits() < 96 {
				return netip.Prefix{}, fmt.Errorf("IPv4-mapped IPv6 prefix length %d < 96", pfx.Bits())
			}
			pfx = netip.PrefixFrom(pfx.Addr().Unmap(), pfx.Bits()-96)
		}

		return pfx.Masked(), nil
	}

	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}

	if addr.Zone() != "" {
		return netip.Prefix{}, fmt.Errorf("IPv6 zone is not allowed")
	}

	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// resolveRemoteIP 按预编译规则提取客户端 IP：
// 未配置规则时走 SplitHostPort 快速路径；配置后先校验直连对端，
// 头缺失时继续匹配下一条规则，头存在但值非法时直接回退直连对端 IP。
func resolveRemoteIP(r *http.Request, rules []ProxyRule) string {
	if len(rules) == 0 {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			return host
		}
		return r.RemoteAddr
	}

	peer, ok := parseClientIP(r.RemoteAddr)
	if !ok {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			return host
		}
		return r.RemoteAddr
	}

	for i := range rules {
		rule := &rules[i]
		if !rule.trusts(peer) {
			continue
		}

		// rule.Header 已在启动期规范化，直接读 map 切片既避免重复规范化也防止 Header.Get 多行绕过。
		vals := r.Header[rule.Header]
		if len(vals) == 0 {
			continue
		}

		var ip netip.Addr
		if rule.Header == "X-Forwarded-For" {
			ip, ok = extractXFF(vals, rule)
		} else if len(vals) == 1 {
			ip, ok = parseClientIP(vals[0])
		} else {
			ok = false
		}

		if ok {
			return ip.String()
		}

		return peer.String()
	}

	return peer.String()
}

// extractXFF 将全部 X-Forwarded-For 行按从后到前、从右到左的顺序零分配扫描：
// 跳过可信代理，返回首个非可信合法 IP；遇空段或非法值立即终止；全链可信时返回最左合法 IP。
func extractXFF(vals []string, rule *ProxyRule) (netip.Addr, bool) {
	var last netip.Addr
	var hasLast bool

	for _, line := range slices.Backward(vals) {
		for ; ; {
			idx := strings.LastIndexByte(line, ',')
			ip, ok := parseClientIP(line[idx+1:])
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

// parseClientIP 解析单个 IP（兼容 "ip:port" 与 "[ipv6]:port"），拒绝带 zone 地址并统一 Unmap。
func parseClientIP(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}

	// 含端口（"[ipv6]:port" 或 "ipv4:port"）时先走 ParseAddrPort，避免 ParseAddr 失败分配 error。
	var addr netip.Addr
	var err error
	if s[0] == '[' || (strings.IndexByte(s, '.') >= 0 && strings.LastIndexByte(s, ':') > strings.LastIndexByte(s, '.')) {
		var ap netip.AddrPort
		ap, err = netip.ParseAddrPort(s)
		addr = ap.Addr()
	} else {
		addr, err = netip.ParseAddr(s)
	}

	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}

	return addr.Unmap(), true
}
