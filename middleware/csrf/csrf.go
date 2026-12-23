package csrf

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/baagod/mie"
	"github.com/baagod/mie/internal/xslices"
)

// Err 是跨源请求被 CSRF 中间件拦截时返回的哨兵错误。
// 对外仅输出固定 403 文案，标准库原始拦截原因通过 Wrap 保存在内部根因中。
var Err = mie.Status403Forbidden("cross-origin request rejected")

// subdomain 表示一条已编译的只读子域通配规则。
type subdomain struct {
	prefix string // "http://" 或 "https://"
	suffix string // 带前导点的基础域名及可选固定端口，如 ".myshop.com:8443"
	multi  bool   // true 表示 ** 多级通配，false 表示 * 单级通配
}

// Config 配置 CSRF 跨源请求防护中间件，所有字段均可选。
type Config struct {
	// TrustedOrigins 允许跨源请求的来源列表，支持精确来源、*. 单级与 **. 多级子域通配（通配基础域名须为小写域名）。
	TrustedOrigins []string
	// Allow 仅在请求即将被 CSRF 拦截时懒调用；返回 true 则放行。
	Allow func(c *mie.Ctx) bool
}

// New 返回无状态跨源请求防护中间件；最多接受 1 个 Config，配置结构非法时启动期直接 panic。
func New(cfg ...Config) mie.HandlerFunc[struct{}, error] {
	if len(cfg) > 1 {
		panic("csrf: New accepts at most one Config")
	}

	conf := xslices.First(cfg)
	var cop http.CrossOriginProtection
	var wildcards []subdomain

	for _, origin := range conf.TrustedOrigins {
		// 从右往左找最后一个 '*'：其右侧天然无 '*'，左侧最多再剥一个 '*' 后必须严格为 http:// 或 https://。
		last := strings.LastIndexByte(origin, '*')
		if last < 0 {
			if err := cop.AddTrustedOrigin(origin); err != nil {
				panic("csrf: " + err.Error())
			}
			continue
		}

		prefix, multi := strings.CutSuffix(origin[:last], "*")
		suffix := origin[last+1:]
		rest, ok := strings.CutPrefix(suffix, ".")

		if (prefix != "http://" && prefix != "https://") || !ok {
			panic(fmt.Sprintf("csrf: invalid origin %q: wildcard must be http(s)://*. or http(s)://**.", origin))
		}

		// 主机与端口全权委托 url.Parse（与标准库 AddTrustedOrigin 同边界，
		// 刻意不做 DNS 标签/多余点号/端口范围校验，配置手误对正常浏览器规范 Origin 运行期 fail-closed）。
		if u, err := url.Parse(prefix + rest); err != nil || u.Host != rest || u.Hostname() == "" {
			panic(fmt.Sprintf("csrf: invalid origin %q: invalid wildcard host", origin))
		}

		rule := subdomain{prefix: prefix, suffix: suffix, multi: multi}
		if !slices.Contains(wildcards, rule) {
			wildcards = append(wildcards, rule)
		}
	}

	// 单独拷贝 Allow 回调，避免闭包捕获整个 conf 而把 TrustedOrigins 切片钉死在堆上。
	allow := conf.Allow
	return func(c *mie.Ctx, _ struct{}) (err error) {
		if err = cop.Check(c.R); err == nil {
			return c.Next()
		}

		// 仅配置了子域通配规则时读取 Origin，避免无谓的 header map 查找。
		if len(wildcards) > 0 {
			origin := c.R.Header.Get("Origin")
			if origin != "" && slices.ContainsFunc(wildcards, func(s subdomain) bool {
				return s.match(origin)
			}) {
				return c.Next()
			}
		}

		if allow != nil && allow(c) {
			return c.Next()
		}

		return Err.Wrap(err)
	}
}

// match 判断请求头 Origin 是否严格匹配当前子域通配规则，运行期零分配。
func (s subdomain) match(origin string) bool {
	sub, ok := strings.CutPrefix(origin, s.prefix)
	if !ok {
		return false
	}

	sub, ok = strings.CutSuffix(sub, s.suffix)
	if !ok || sub == "" || sub[0] == '.' || sub[len(sub)-1] == '.' {
		return false
	}

	// 逐字节白名单校验，拒绝 @ / ? # : 大写字母与连续 ".."，封死子域注入绕过。
	for i, c := range []byte(sub) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
		// 前面已拦住 sub[0] == '.'，此处 sub[i-1] 绝不越界。
		case c == '.' && s.multi && sub[i-1] != '.':
		default:
			return false
		}
	}

	return true
}
