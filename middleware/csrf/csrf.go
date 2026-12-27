package csrf

import (
	"net/http"
	"slices"
	"strings"

	"github.com/baagod/mie"
	"github.com/baagod/mie/internal/xhttp"
	"github.com/baagod/mie/internal/xorigin"
	"github.com/baagod/mie/internal/xslices"
)

// Err 是跨源请求被 CSRF 中间件拦截时返回的哨兵错误。
// 对外仅输出固定 403 文案，标准库原始拦截原因通过 Wrap 保存在内部根因中。
var Err = mie.Status403Forbidden("cross-origin request rejected")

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
	var wildcards []xorigin.Subdomain

	for _, raw := range conf.TrustedOrigins {
		if strings.IndexByte(raw, '*') < 0 {
			if err := cop.AddTrustedOrigin(raw); err != nil {
				panic("csrf: " + err.Error())
			}
			continue
		}

		rule, err := xorigin.ParseWildcard(raw)
		if err != nil {
			panic("csrf: " + err.Error())
		}

		if !slices.Contains(wildcards, rule) {
			wildcards = append(wildcards, rule)
		}
	}

	// 单独拷贝 Allow 回调，避免闭包捕获整个 conf 而把 TrustedOrigins 切片钉死在堆上。
	allow := conf.Allow
	return func(c *mie.Ctx, _ struct{}) (err error) {
		// RFC 10008 定义 QUERY 为安全方法。
		// 标准库 CrossOriginProtection 仅放行 GET HEAD OPTIONS，此处提前放行。
		if c.R.Method == xhttp.MethodQuery {
			return c.Next()
		}

		if err = cop.Check(c.R); err == nil {
			return c.Next()
		}

		// 仅配置了子域通配规则时读取 Origin，避免无谓的 header map 查找；与标准库 CrossOriginProtection 一致仅取首条 Origin。
		if len(wildcards) > 0 {
			origin := xslices.First(c.R.Header[mie.HeaderOrigin])
			if origin != "" && slices.ContainsFunc(wildcards, func(s xorigin.Subdomain) bool {
				return s.Match(origin)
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
