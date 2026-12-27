package xorigin

import (
	"fmt"
	"net/url"
	"strings"
)

// validSubLabel 标记子域标签允许的 ASCII 字节（小写字母、数字、连字符），用于热路径零分支查表校验。
var validSubLabel = func() (t [256]bool) {
	for c := 'a'; c <= 'z'; c++ {
		t[c] = true
	}
	for c := '0'; c <= '9'; c++ {
		t[c] = true
	}
	t['-'] = true
	return t
}()

// Subdomain 表示一条已编译的只读子域通配规则。
type Subdomain struct {
	prefix string // "http://" 或 "https://"
	suffix string // 带前导点的基础域名及可选固定端口，如 ".myshop.com:8443"
	multi  bool   // true 表示 ** 多级通配，false 表示 * 单级通配
}

// ValidateExact 校验精确来源格式（不含通配符）。
// 仅接受 http:// 或 https:// 开头、无路径/查询/片段且非空非 "null" 的合法 Origin。
func ValidateExact(raw string) error {
	if strings.IndexByte(raw, '*') < 0 {
		for _, prefix := range [...]string{"http://", "https://"} {
			if host, ok := strings.CutPrefix(raw, prefix); ok && validHost(raw, host) {
				return nil
			}
		}
	}
	return fmt.Errorf("invalid origin %q", raw)
}

// ParseWildcard 解析 http(s)://*. 或 http(s)://**. 子域通配规则。
func ParseWildcard(pattern string) (sub Subdomain, err error) {
	// 从右往左找最后一个 '*'：其右侧天然无 '*'，左侧最多再剥一个 '*' 后必须严格为 http:// 或 https://。
	if last := strings.LastIndexByte(pattern, '*'); last >= 0 {
		prefix, multi := strings.CutSuffix(pattern[:last], "*")
		suffix := pattern[last+1:]
		rest, ok := strings.CutPrefix(suffix, ".")
		if ok && (prefix == "http://" || prefix == "https://") && validHost(prefix+rest, rest) {
			return Subdomain{prefix: prefix, suffix: suffix, multi: multi}, nil
		}
	}
	return sub, fmt.Errorf("invalid origin %q", pattern)
}

// validHost 仅校验 URL 结构（无路径/查询/片段且拦截 url.Parse 放行的末尾空冒号如 example.com:），
// 刻意不做 DNS 域名拼写校验（如前导点或双点）；此类配置误写在运行期天然 fail-closed，不构成安全风险。
func validHost(rawURL, host string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && u.Host == host && u.Hostname() != "" && !strings.HasSuffix(host, ":")
}

// Match 判断请求头 Origin 是否严格匹配当前子域通配规则，运行期零分配。
func (s Subdomain) Match(origin string) bool {
	if s.prefix == "" {
		return false
	}
	sub, ok := strings.CutPrefix(origin, s.prefix)
	if !ok {
		return false
	}
	if sub, ok = strings.CutSuffix(sub, s.suffix); !ok || sub == "" || sub[0] == '.' || sub[len(sub)-1] == '.' {
		return false
	}
	// 逐字节白名单查表校验，拒绝 @ / ? # : 大写字母与连续 ".."，封死子域注入绕过。
	var prev byte
	for _, c := range []byte(sub) {
		if !validSubLabel[c] && (c != '.' || !s.multi || prev == '.') {
			return false
		}
		prev = c
	}
	return true
}
