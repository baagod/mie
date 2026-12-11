package bind

import (
	"errors"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"strings"
)

const maxCookies = 3000 // 对齐 net/http 默认 Cookie 数量上限，防恶意超长头 DoS

var ErrNil = errors.New("bind: destination must be a non-nil pointer to IN")

// Decode 把请求里的位置来源写进 in；in 必须是 *IN。
// cache 为 nil 时用一次性缓存，p 为 nil 时按 IN 查表；传入已缓存方案时跳过查表。
func Decode[IN any](r *http.Request, in *IN, cache *FormCache, p *Plan) (err error) {
	if in == nil {
		return ErrNil
	}

	if p == nil {
		if p, err = PlanFor(reflect.TypeFor[IN]()); err != nil {
			return err
		}
	}

	v := Deref(in) // 指针 IN 在此按需分配内层 T
	if !p.HasSources() {
		return
	}

	for i := range p.sources {
		if err = p.sources[i].bind(r, v, cache); err != nil {
			return
		}
	}

	return
}

// bind 按来源 tag 分发到对应位置绑定实现。
func (s *source) bind(r *http.Request, out reflect.Value, cache *FormCache) error {
	if cache == nil {
		cache = &FormCache{}
	}
	switch s.tag {
	case tagForm:
		return s.bindForm(r, out, cache)
	case tagCookie:
		return s.bindCookie(r, out)
	case tagHeader:
		return s.bindHeader(r, out)
	case tagPath:
		return s.bindPath(r, out)
	}
	return nil
}

// bindPath 绑定路由路径参数；索引取址避免复制 64B field，单值复用栈上 [1]string 零分配。
func (s *source) bindPath(r *http.Request, out reflect.Value) (err error) {
	var one [1]string
	for i := range s.fields {
		f := &s.fields[i]
		if v := r.PathValue(f.key); v != "" {
			one[0] = v
			if err = f.set(out, tagPath, one[:1]); err != nil {
				return
			}
		}
	}
	return
}

// bindHeader 按注册期已规范化的 f.key 直接查 r.Header 写入。
func (s *source) bindHeader(r *http.Request, out reflect.Value) (err error) {
	for i := range s.fields {
		f := &s.fields[i]
		if err = f.set(out, tagHeader, r.Header[f.key]); err != nil {
			return
		}
	}
	return
}

// bindCookie 零分配扫描 Cookie 头（IndexByte 切分 ; 与 =），对齐 net/http RFC 6265 校验与 maxCookies 上限。
func (s *source) bindCookie(r *http.Request, out reflect.Value) (err error) {
	lines := r.Header["Cookie"]
	if len(lines) == 0 {
		return
	}

	// 单行长度 < maxCookies 时，分号数 + 1 数学上不可能超过 maxCookies，直接跳过预扫。
	if len(lines) > 1 || len(lines[0]) >= maxCookies {
		var count int
		for _, line := range lines {
			count += strings.Count(line, ";") + 1
		}
		if count > maxCookies {
			return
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

	var one [1]string // 跨字段复用安全：setValues 对切片总是新建分配，不持有 ss 底层数组
	scanCookie := func(key string) (ss []string) {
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

	for i := range s.fields {
		f := &s.fields[i]
		if err = f.set(out, tagCookie, scanCookie(f.key)); err != nil {
			return
		}
	}

	return
}

// bindForm 先按 query 优先于 form 绑定文本参数（非法早退不读大文件），再绑定上传文件。
func (s *source) bindForm(r *http.Request, out reflect.Value, cache *FormCache) (err error) {
	if len(s.fields) > 0 {
		if cache.parseQuery(r); cache.err != nil {
			return cache.err
		}
		for i := range s.fields {
			f := &s.fields[i]
			ss, ok := cache.q.lookup(f.key, &cache.vals)
			if !ok { // URL 命中时不读 body
				if cache.parseForm(r); cache.err != nil {
					return cache.err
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

	if len(s.files) > 0 {
		if cache.parseForm(r); cache.err != nil {
			return cache.err
		}
		var fileMap map[string][]*multipart.FileHeader
		if r.MultipartForm != nil {
			fileMap = r.MultipartForm.File
		}
		for i := range s.files {
			f := &s.files[i]
			if err = f.setFile(out, fileMap[f.key]); err != nil {
				return
			}
		}
	}

	return
}
