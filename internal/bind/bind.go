package bind

import (
	"errors"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"strings"
)

const maxCookies = 3000 // 对齐 net/http 默认 Cookie 数量上限（按分号分段计，含空段），防恶意超长头 DoS

var ErrNil = errors.New("bind: destination must be a non-nil pointer to IN")

// Decode 把请求里的位置来源写进 in；in 必须是 *IN。
// cache 为 nil 时用一次性缓存，p 为 nil 时按 IN 查表；传入已缓存方案时跳过查表。
func Decode[IN any](r *http.Request, in *IN, cache *FormCache, p *Plan) (err error) {
	if in == nil {
		return ErrNil
	}

	if p == nil {
		if p, err = PlanFor(reflect.TypeFor[IN]()); err != nil {
			return
		}
	}

	v := Deref(in) // 指针 IN 在此按需分配内层 T
	if !p.HasSources() {
		return
	}

	if err = p.bindForm(r, v, cache); err != nil {
		return
	}

	if err = p.bindCookie(r, v); err != nil {
		return
	}

	if err = p.bindHeader(r, v); err != nil {
		return
	}

	return p.bindPath(r, v)
}

// bindPath 绑定路由路径参数；索引取址避免复制 48B field，单值用栈上 [1]string 零分配。
func (p *Plan) bindPath(r *http.Request, out reflect.Value) (err error) {
	fields := p.fields[3]
	for i := range fields {
		f := &fields[i]
		if v := r.PathValue(f.key); v != "" {
			if err = f.set(out, tagPath, (&[1]string{v})[:]); err != nil {
				return
			}
		}
	}
	return
}

// bindHeader 按注册期已规范化的 f.key 直接查 r.Header 写入。
func (p *Plan) bindHeader(r *http.Request, out reflect.Value) (err error) {
	fields := p.fields[2]
	for i := range fields {
		f := &fields[i]
		if err = f.set(out, tagHeader, r.Header[f.key]); err != nil {
			return
		}
	}
	return
}

// bindCookie 零分配扫描 Cookie 头（IndexByte 切分 ; 与 =），按 RFC 6265 忽略无 = 片段；
// 分号分段数（对齐 net/http 的 maxCookies 口径，含空段与尾随分号）超过上限直接报错。
func (p *Plan) bindCookie(r *http.Request, out reflect.Value) (err error) {
	fields := p.fields[1]
	if len(fields) == 0 {
		return
	}

	lines := r.Header["Cookie"]
	if len(lines) == 0 {
		return
	}

	// 单行长度 < maxCookies 时，分号数 + 1 至多等于 maxCookies，分号段数不可能越界，直接跳过预扫。
	if len(lines) > 1 || len(lines[0]) >= maxCookies {
		var count int
		for _, line := range lines {
			if count += strings.Count(line, ";") + 1; count > maxCookies {
				return errors.New("bind: number of cookies exceeded limit")
			}
		}
	}

	// parseValue 对齐 net/http：剥去外层成对双引号并校验 RFC 6265 合法字节。
	parseValue := func(raw string) (value string, ok bool) {
		if len(raw) > 1 && raw[0] == '"' && raw[len(raw)-1] == '"' {
			raw = raw[1 : len(raw)-1]
		}
		for _, b := range []byte(raw) {
			if b < 0x20 || b >= 0x7f || b == '"' || b == ';' || b == '\\' {
				return
			}
		}
		return raw, true
	}

	lookup := func(key string) (ss []string) {
		var one [1]string
		for _, line := range lines {
			for line != "" {
				var part string
				if i := strings.IndexByte(line, ';'); i >= 0 {
					part, line = line[:i], line[i+1:]
				} else {
					part, line = line, ""
				}
				trimmed := textproto.TrimString(part)
				i := strings.IndexByte(trimmed, '=')
				if i < 0 || textproto.TrimString(trimmed[:i]) != key {
					continue
				}
				if val, ok := parseValue(trimmed[i+1:]); ok {
					if len(ss) == 0 {
						one[0], ss = val, one[:1]
					} else {
						ss = append(ss, val)
					}
				}
			}
		}
		return ss
	}

	for i := range fields {
		f := &fields[i]
		if err = f.set(out, tagCookie, lookup(f.key)); err != nil {
			return
		}
	}

	return
}

// bindForm 先按 query 优先于 form 绑定文本参数（非法早退不读大文件），再绑定上传文件。
func (p *Plan) bindForm(r *http.Request, out reflect.Value, cache *FormCache) (err error) {
	fields := p.fields[0]
	if len(fields) == 0 && len(p.files) == 0 {
		return
	}

	if cache == nil {
		cache = &FormCache{}
	}

	if len(fields) > 0 {
		if err = cache.parseQuery(r); err != nil {
			return
		}
		for i := range fields {
			f := &fields[i]
			ss, ok := cache.q.lookup(f.key, &cache.vals)
			if !ok { // URL 命中时不读 body
				if err = cache.parseForm(r); err != nil {
					return
				}
				// 文件 part 不进 PostForm，声明成非文件类型只会静默得到零值。
				if m := r.MultipartForm; m != nil && len(m.File[f.key]) > 0 {
					return f.err(tagForm, errors.New("file part must bind to *multipart.FileHeader"))
				}
				ss, _ = cache.f.lookup(f.key, &cache.vals)
			}
			if err = f.set(out, tagForm, ss); err != nil {
				return
			}
		}
	}

	if len(p.files) > 0 {
		if err = cache.parseForm(r); err != nil {
			return
		}
		var fileMap map[string][]*multipart.FileHeader
		if r.MultipartForm != nil {
			fileMap = r.MultipartForm.File
		}
		for i := range p.files {
			f := &p.files[i]
			if err = f.setFile(out, fileMap[f.key]); err != nil {
				return
			}
		}
	}

	return
}
