package cors

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/baagod/mie"
	"github.com/baagod/mie/internal/xhttp"
	"github.com/baagod/mie/internal/xorigin"
	"github.com/baagod/mie/internal/xtype"
)

const maxACRHCount = 64 // 预检 Access-Control-Request-Headers 最大允许项数，防逗号 DoS

var defaultAllowMethods = []string{
	http.MethodGet, http.MethodHead, http.MethodPost,
	http.MethodPut, http.MethodPatch, http.MethodDelete, xhttp.MethodQuery,
}

// Config 配置 CORS 跨域资源共享中间件。
// AllowOrigins 与 AllowOriginFunc 至少配置其一，空配置启动期直接 panic。
type Config struct {
	// AllowOrigins 允许的来源列表，支持 "*"（仅非凭证模式且须独占，不可与其他来源或 AllowOriginFunc 混配，按 Fetch §4.9 放行 Origin: null）、精确来源、*. 单级与 **. 多级子域通配（通配基础域名须为小写域名）。
	AllowOrigins []string
	// AllowOriginFunc 动态来源判定回调；静态白名单优先短路，"" 与 "null" 不触发回调。
	AllowOriginFunc func(c *mie.Ctx, origin string) bool
	// AllowMethods 允许的预检方法列表；留空时采用默认 7 方法（GET/HEAD/POST/PUT/PATCH/DELETE/QUERY）。
	AllowMethods []string
	// AllowHeaders 允许的非安全请求头列表；留空表示不放行额外请求头。
	AllowHeaders []string
	// ExposeHeaders 暴露给前端脚本读取的响应头列表；留空时不输出该头。
	ExposeHeaders []string
	// AllowCredentials 是否允许携带凭证；为 true 时禁止上述四个列表中出现 "*"。
	AllowCredentials bool
	// MaxAge 预检缓存秒数：0 不输出，负数输出 "0" 禁止缓存，正数输出对应秒数。
	MaxAge int
}

type policy struct {
	allowOriginFunc  func(c *mie.Ctx, origin string) bool
	exactOrigins     []string
	wildcards        []xorigin.Subdomain
	allowMethods     []string // 为 nil 等价于允许全部方法（"*"）
	allowHeaders     []string
	actualHeaders    []xtype.KV[string, string] // 启动期预编：通配分支含 ACAO="*" 及可选 ACEH；非通配分支含可选 ACAC、ACEH
	preflightHeaders []xtype.KV[string, string] // 启动期预编：ACAM 及可选 ACAC、ACAH、ACMA
	allowAllOrigins  bool
	allowAllHeaders  bool
	allowAuthHeader  bool
}

// New 返回无状态 CORS 中间件；必须挂载在根 app.Use 上（勿挂在 Router.Group.Use），配置非法时启动期直接 panic。
func New(cfg Config) mie.HandlerFunc[struct{}, error] {
	if len(cfg.AllowOrigins) == 0 && cfg.AllowOriginFunc == nil {
		panic("cors: AllowOrigins or AllowOriginFunc must be set")
	}

	p := compilePolicy(cfg)
	return func(c *mie.Ctx, _ struct{}) error {
		wh := c.W.Header()
		origins := c.R.Header[mie.HeaderOrigin]

		if c.R.Method == http.MethodOptions && len(origins) > 0 {
			if acrms := c.R.Header[mie.HeaderAccessControlRequestMethod]; len(acrms) > 0 {
				p.writePreflightHeaders(c, wh, origins, acrms)
				c.W.WriteHeader(http.StatusNoContent)
				return nil
			}
		}

		// 静态 "*" 不依赖 Origin，无需写 Vary: Origin，保持 CDN 共享缓存友好。
		if p.allowAllOrigins {
			writeStaticHeaders(wh, p.actualHeaders)
			return c.Next()
		}

		// RFC 9110 §9.3.7：OPTIONS 响应不可缓存，仅对非 OPTIONS 请求补写 Vary: Origin。
		needVary := false
		if c.R.Method != http.MethodOptions {
			if vary := wh[mie.HeaderVary]; len(vary) == 0 {
				needVary = true
			} else if !hasVaryOrigin(vary) {
				wh[mie.HeaderVary] = append(vary, mie.HeaderOrigin)
			}
		}

		n := 0
		allowed := len(origins) == 1 && p.originAllowed(c, origins[0])
		if needVary {
			n++
		}

		if allowed {
			n += 1 + len(p.actualHeaders)
		}

		if n > 0 {
			vals, i := make([]string, n), 0
			if needVary {
				vals[i] = mie.HeaderOrigin
				wh[mie.HeaderVary] = vals[i : i+1 : i+1]
				i++
			}
			if allowed {
				vals[i] = origins[0]
				wh[mie.HeaderAccessControlAllowOrigin] = vals[i : i+1 : i+1]
				i++
				for _, kv := range p.actualHeaders {
					vals[i] = kv.Val
					wh[kv.Key] = vals[i : i+1 : i+1]
					i++
				}
			}
		}

		return c.Next()
	}
}

// compilePolicy 仅在启动期校验安全不变量（凭证与 "*" 互斥、Origin 合法性）与空串；
// 有意不做大小写规范化、空白或 RFC token 字符等防开发者手误校验。
func compilePolicy(cfg Config) (p policy) {
	p.allowOriginFunc = cfg.AllowOriginFunc

	for _, raw := range cfg.AllowOrigins {
		switch {
		case raw == "*":
			if cfg.AllowCredentials {
				panic("cors: AllowCredentials cannot be true with wildcard AllowOrigins")
			}
			if len(cfg.AllowOrigins) > 1 || cfg.AllowOriginFunc != nil {
				panic("cors: wildcard AllowOrigins cannot be combined with other origins or AllowOriginFunc")
			}
			p.allowAllOrigins = true
		case strings.IndexByte(raw, '*') >= 0:
			sub, err := xorigin.ParseWildcard(raw)
			if err != nil {
				panic("cors: " + err.Error())
			}
			if !slices.Contains(p.wildcards, sub) {
				p.wildcards = append(p.wildcards, sub)
			}
		default:
			if err := xorigin.ValidateExact(raw); err != nil {
				panic("cors: " + err.Error())
			}
			if !slices.Contains(p.exactOrigins, raw) {
				p.exactOrigins = append(p.exactOrigins, raw)
			}
		}
	}

	if p.allowAllOrigins {
		p.actualHeaders = append(p.actualHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowOrigin, Val: "*"})
	} else if cfg.AllowCredentials {
		p.actualHeaders = append(p.actualHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowCredentials, Val: "true"})
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowCredentials, Val: "true"})
	}

	methods := cfg.AllowMethods
	if len(methods) == 0 {
		methods = defaultAllowMethods
	}

	if parsed, allowAll := parseTokenList(methods, cfg.AllowCredentials, "AllowMethods", nil); allowAll {
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowMethods, Val: "*"})
	} else {
		p.allowMethods = parsed
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowMethods, Val: strings.Join(parsed, ", ")})
	}

	p.allowHeaders, p.allowAllHeaders = parseTokenList(cfg.AllowHeaders, cfg.AllowCredentials, "AllowHeaders", strings.EqualFold)
	if p.allowAllHeaders {
		p.allowAuthHeader = containsFold(p.allowHeaders, "authorization")
		p.allowHeaders = nil
		val := "*"
		if p.allowAuthHeader {
			val = "*, Authorization"
		}
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowHeaders, Val: val})
	} else if len(p.allowHeaders) > 0 {
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlAllowHeaders, Val: strings.Join(p.allowHeaders, ", ")})
		for i, h := range p.allowHeaders {
			p.allowHeaders[i] = strings.ToLower(h)
		}
	}

	if expose, allowAll := parseTokenList(cfg.ExposeHeaders, cfg.AllowCredentials, "ExposeHeaders", strings.EqualFold); allowAll {
		p.actualHeaders = append(p.actualHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlExposeHeaders, Val: "*"})
	} else if len(expose) > 0 {
		p.actualHeaders = append(p.actualHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlExposeHeaders, Val: strings.Join(expose, ", ")})
	}

	if cfg.MaxAge < 0 {
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlMaxAge, Val: "0"})
	} else if cfg.MaxAge > 0 {
		p.preflightHeaders = append(p.preflightHeaders, xtype.KV[string, string]{Key: mie.HeaderAccessControlMaxAge, Val: strconv.Itoa(cfg.MaxAge)})
	}

	return
}

func parseTokenList(list []string, allowCreds bool, field string, equal func(string, string) bool) (items []string, allowAll bool) {
	for _, item := range list {
		if item == "*" {
			if allowCreds {
				panic("cors: AllowCredentials cannot be true with wildcard " + field)
			}
			allowAll = true
			continue
		}
		if item == "" {
			panic("cors: empty entry in " + field)
		}
		if equal == nil {
			if !slices.Contains(items, item) {
				items = append(items, item)
			}
		} else if !slices.ContainsFunc(items, func(s string) bool { return equal(s, item) }) {
			items = append(items, item)
		}
	}
	return
}

// writeStaticHeaders 将一组只读静态响应头合并为一次堆分配写入，三索引切片 (len=cap=1) 严格隔离各头且不跨请求共享。
func writeStaticHeaders(wh http.Header, kvs []xtype.KV[string, string]) {
	vals := make([]string, len(kvs))
	for i, kv := range kvs {
		vals[i] = kv.Val
		wh[kv.Key] = vals[i : i+1 : i+1]
	}
}

func (p *policy) writePreflightHeaders(c *mie.Ctx, wh http.Header, origins, acrms []string) {
	if len(origins) != 1 || !p.originAllowed(c, origins[0]) ||
		len(acrms) != 1 || acrms[0] == "" || (p.allowMethods != nil && !slices.Contains(p.allowMethods, acrms[0])) ||
		!p.headersAllowed(c.R.Header[mie.HeaderAccessControlRequestHeaders]) {
		return
	}

	vals := make([]string, 1+len(p.preflightHeaders))
	if p.allowAllOrigins {
		vals[0] = "*"
	} else {
		vals[0] = origins[0]
	}

	wh[mie.HeaderAccessControlAllowOrigin] = vals[0:1:1]
	for i, kv := range p.preflightHeaders {
		vals[i+1] = kv.Val
		wh[kv.Key] = vals[i+1 : i+2 : i+2]
	}
}

func (p *policy) originAllowed(c *mie.Ctx, origin string) bool {
	if p.allowAllOrigins {
		return origin != ""
	}
	return origin != "" && origin != "null" && (slices.Contains(p.exactOrigins, origin) ||
		slices.ContainsFunc(p.wildcards, func(s xorigin.Subdomain) bool { return s.Match(origin) }) ||
		(p.allowOriginFunc != nil && p.allowOriginFunc(c, origin)))
}

func (p *policy) headersAllowed(lines []string) bool {
	if p.allowAllHeaders && p.allowAuthHeader {
		return true
	}
	n := 0
	for _, rest := range lines {
		for more := true; more; {
			if n++; n > maxACRHCount {
				return false
			}
			var part string
			part, rest, more = strings.Cut(rest, ",")
			if part = trimOWS(part); part == "" {
				continue
			}
			if p.allowAllHeaders {
				if part == "authorization" || strings.EqualFold(part, "authorization") {
					return false
				}
			} else if !containsFold(p.allowHeaders, part) {
				return false
			}
		}
	}
	return true
}

func hasVaryOrigin(lines []string) bool {
	for _, rest := range lines {
		for more := true; more; {
			var part string
			part, rest, more = strings.Cut(rest, ",")
			if part = trimOWS(part); part == "*" || part == mie.HeaderOrigin || strings.EqualFold(part, mie.HeaderOrigin) {
				return true
			}
		}
	}
	return false
}

func containsFold(list []string, target string) bool {
	for _, s := range list {
		if s == target || strings.EqualFold(s, target) {
			return true
		}
	}
	return false
}

// trimOWS 剥离首尾空格与制表符；有意不用 strings.Trim(s, " \t") 以避免每次调用构造 asciiSet。
func trimOWS(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}
