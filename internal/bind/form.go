package bind

import (
	"errors"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/baagod/mie/internal/xhttp"
	"github.com/baagod/mie/internal/xtype"
)

// multipartMemory = 32MiB：传给 ParseMultipartForm 的 maxMemory，也是 multipart 文件部分驻留内存的上限。
// 标准库还会为非文件字段额外保留最多 10MiB。数值取标准库内部默认值 defaultMaxMemory（32 << 20，未导出）；
// 传 0 不会回落到该默认值，文件部分会直接写盘，非文件字段仍可使用额外额度。
const (
	multipartMemory  = 32 << 20
	maxPoolablePairs = 64    // 超过上限转 map 查表，防 O(F*N) 退化
	maxPoolableCap   = 72    // growslice 在 33~64 对时会按 size class 扩到 cap=71，回池上限取 72 防空转
	maxQueryParams   = 10000 // 与 net/url.ParseQuery 的默认参数上限一致
)

// kvBag 表示一组惰性解析的键值对：小请求走扁平 []xtype.KV[string, string]，大请求或外部 map 走 url.Values。
type kvBag struct {
	kv   []xtype.KV[string, string]
	m    url.Values
	err  error
	done bool
}

// parse 对齐 net/url.ParseQuery 的校验规则（参数上限、禁止未转义分号与非法 % 转义），
// 遇错立即清空并中止，不留半截参数；整串不含 %/+ 时零分配。
func (b *kvBag) parse(raw string) (err error) {
	b.kv, b.m = b.kv[:0], nil
	if len(raw) >= maxQueryParams && strings.Count(raw, "&")+1 > maxQueryParams {
		return errors.New("number of URL query parameters exceeded limit")
	}

	// 对齐 net/url.ParseQuery 禁止未转义分号（防代理与后端参数走私），整串预扫遇错即停。
	if strings.IndexByte(raw, ';') >= 0 {
		return errors.New("invalid semicolon separator in query")
	}

	// 整串不含 '% +' 时跳过逐项 url.QueryUnescape。
	// 拆成多次 IndexByte 走 SIMD 汇编，快于 IndexAny/ContainsAny 逐字节查表与手写单循环。
	hasEscape := strings.IndexByte(raw, '%') >= 0 || strings.IndexByte(raw, '+') >= 0

	for seg := ""; raw != ""; {
		if i := strings.IndexByte(raw, '&'); i >= 0 {
			seg, raw = raw[:i], raw[i+1:] // 切出当前段，跳过 '&' 推进 raw
		} else {
			seg, raw = raw, "" // 取剩余为末段，清空 raw 供本轮后退出
		}

		if seg == "" {
			continue
		}

		k, v := seg, ""
		if i := strings.IndexByte(seg, '='); i >= 0 {
			k, v = seg[:i], seg[i+1:]
		}

		if hasEscape {
			if k, err = url.QueryUnescape(k); err != nil {
				b.kv, b.m = b.kv[:0], nil
				return
			}
			if v, err = url.QueryUnescape(v); err != nil {
				b.kv, b.m = b.kv[:0], nil
				return
			}
		}

		if b.m != nil {
			b.m[k] = append(b.m[k], v)
		} else if len(b.kv) < maxPoolablePairs {
			b.kv = append(b.kv, xtype.KV[string, string]{Key: k, Val: v})
		} else {
			m := make(url.Values, maxPoolablePairs)
			for _, p := range b.kv {
				m[p.Key] = append(m[p.Key], p.Val)
			}
			m[k] = append(m[k], v)
			b.m, b.kv = m, nil
		}
	}

	return
}

// lookup 统一查询扁平切片或回退 map；结果写入复用缓冲 buf，单值与多值均零分配。
func (b *kvBag) lookup(name string, buf *[]string) ([]string, bool) {
	if b.m != nil {
		ss, ok := b.m[name]
		return ss, ok
	}

	ss := (*buf)[:0]
	for _, p := range b.kv {
		if p.Key == name {
			ss = append(ss, p.Val)
		}
	}

	*buf = ss
	return ss, len(ss) > 0
}

// reset 清空内容并仅保留小容量切片供 Ctx 池复用。
func (b *kvBag) reset() kvBag {
	if cap(b.kv) > maxPoolableCap {
		return kvBag{}
	}
	clear(b.kv[:cap(b.kv)])
	return kvBag{kv: b.kv[:0]}
}

// FormCache 缓存一次请求的 query 与表单体，默认用扁平切片替代 url.Values map。
type FormCache struct {
	Body func() ([]byte, error)
	q, f kvBag
	vals []string // 复用查询缓冲，跨请求随 Ctx 池化（cap <= maxPoolableCap）
	ct   string
}

// Reset 清空本次请求状态，保留小容量切片供 Ctx 池复用。
func (c *FormCache) Reset() FormCache {
	var vals []string
	if cap(c.vals) <= maxPoolableCap {
		clear(c.vals[:cap(c.vals)])
		vals = c.vals[:0]
	}
	return FormCache{Body: c.Body, q: c.q.reset(), f: c.f.reset(), vals: vals}
}

// Type 设置已解析的请求媒体类型，避免 parseForm 重复解析 Content-Type。
func (c *FormCache) Type(ct string) *FormCache {
	c.ct = ct
	return c
}

// Get 取出同名参数并转换为 T：文件类型只查 multipart 文件，其余按 query、form 优先级取第一个命中的值。
// 请求解析失败时返回错误且不回退读 body。
func (c *FormCache) Get[T any](r *http.Request, name string) (v T, err error) {
	if fileKind(reflect.TypeFor[T]()) {
		if err = c.parseForm(r); err != nil {
			return
		}
		if r.MultipartForm != nil {
			err = setFiles(reflect.ValueOf(&v).Elem(), r.MultipartForm.File[name])
		}
		return
	}

	if err = c.parseQuery(r); err != nil {
		return
	}

	ss, ok := c.q.lookup(name, &c.vals)
	if !ok {
		if err = c.parseForm(r); err != nil {
			return
		}
		ss, _ = c.f.lookup(name, &c.vals)
	}

	return parse[T](ss)
}

// parseQuery 解析 URL 参数并缓存，返回解析错误；已解析过时直接返回缓存的错误。
func (c *FormCache) parseQuery(r *http.Request) error {
	if !c.q.done {
		if c.q.done = true; r.URL.RawQuery != "" {
			c.q.err = c.q.parse(r.URL.RawQuery)
		}
	}
	return c.q.err
}

// parseForm 解析 body 并缓存表单值；query 由调用方按需通过 parseQuery 取。
// x-www-form-urlencoded 先复用中间件已解析的 r.PostForm；没有时再看 Body 回调的缓存字节，
// 避免与 Ctx.Body 争抢一次性流。multipart 仍走 ParseMultipartForm 落盘，不整块读入内存。
func (c *FormCache) parseForm(r *http.Request) error {
	if c.f.done {
		return c.f.err
	}

	// 经 Ctx.Bind 调用时已由 c.form.Type(c.ContentType(true)) 注入；
	// 此处仅作脱离 Ctx 直接调 bind.Decode 时的兜底。
	if c.f.done = true; c.ct == "" {
		switch ct := r.Header.Get("Content-Type"); ct {
		case "":
		case "application/x-www-form-urlencoded", "multipart/form-data":
			c.ct = ct
		default:
			if mt, _, err := mime.ParseMediaType(ct); err == nil {
				c.ct = mt
			}
		}
	}

	switch c.ct {
	case "multipart/form-data":
		c.f.err = r.ParseMultipartForm(multipartMemory)
		c.f.m = r.PostForm
	case "application/x-www-form-urlencoded":
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, xhttp.MethodQuery:
			switch {
			case r.PostForm != nil && (r.Method != xhttp.MethodQuery || len(r.PostForm) > 0):
				c.f.m = r.PostForm
			case c.Body != nil:
				var b []byte
				if b, c.f.err = c.Body(); c.f.err == nil && len(b) > 0 {
					c.f.err = c.f.parse(string(b))
				}
			case r.Method != xhttp.MethodQuery:
				c.f.err = r.ParseForm()
				c.f.m = r.PostForm
			}
		}
	}

	return c.f.err
}
