package bind

import (
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"reflect"
	"strings"
)

var ErrNil = errors.New("bind: destination must be a non-nil pointer to IN")

// Deref 解引用 *IN 返回可寻址的 T；若 IN 是 *T 且为 nil，先分配内层对象再解引用。
func Deref[IN any](in *IN) reflect.Value {
	v := reflect.ValueOf(in).Elem() // IN
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	return v
}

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

	if len(p.sources) == 0 && reflect.TypeFor[IN]().Kind() != reflect.Pointer {
		return
	}

	v := Deref(in) // 指针 IN 在此按需分配内层 T
	if len(p.sources) == 0 {
		return
	}

	if cache == nil {
		cache = &FormCache{}
	}

	for _, s := range p.sources {
		if err = s.bind(s, r, v, cache); err != nil {
			return
		}
	}

	return
}

func (s *source) bindPath(r *http.Request, out reflect.Value, _ *FormCache) (err error) {
	for _, sf := range s.fields {
		var ss []string
		if v := r.PathValue(sf.key); v != "" {
			ss = []string{v}
		}
		if err = setValues(out.Field(sf.index), ss); err != nil {
			return s.err(sf, err)
		}
	}
	return
}

func (s *source) bindHeader(r *http.Request, out reflect.Value, _ *FormCache) (err error) {
	for _, f := range s.fields {
		ss := r.Header.Values(f.key)
		if err = setValues(out.Field(f.index), ss); err != nil {
			return s.err(f, err)
		}
	}
	return
}

const maxCookies = 3000 // 对齐 net/http 默认 Cookie 数量上限，防恶意超长头 DoS

func (s *source) bindCookie(r *http.Request, out reflect.Value, _ *FormCache) (err error) {
	lines := r.Header["Cookie"]
	if len(lines) == 0 {
		return
	}

	var count int
	for _, line := range lines {
		count += strings.Count(line, ";") + 1
	}

	if count > maxCookies {
		return
	}

	var one [1]string // 跨字段复用安全：setValues 对切片总是新建分配，不持有 ss 底层数组
	for _, f := range s.fields {
		var ss []string
		for _, line := range lines {
			for line = textproto.TrimString(line); len(line) > 0; {
				var part string
				part, line, _ = strings.Cut(line, ";")
				name, val, _ := strings.Cut(textproto.TrimString(part), "=")
				if textproto.TrimString(name) != f.key {
					continue
				}
				if val, ok := parseCookieValue(val); ok {
					if len(ss) == 0 {
						one[0], ss = val, one[:1]
					} else {
						ss = append(ss, val)
					}
				}
			}
		}
		if err = setValues(out.Field(f.index), ss); err != nil {
			return s.err(f, err)
		}
	}
	return
}

// parseCookieValue 对齐 net/http：剥去外层成对双引号并校验 RFC 6265 合法字节。
func parseCookieValue(raw string) (value string, ok bool) {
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

func (s *source) bindForm(r *http.Request, out reflect.Value, cache *FormCache) (err error) {
	for _, f := range s.fields {
		v := out.Field(f.index)

		if !f.isfile {
			query := cache.Query(r)
			if cache.err != nil {
				return cache.err
			}
			if ss, ok := query[f.key]; ok { // URL 命中时不读 body
				if err = setValues(v, ss); err != nil {
					return s.err(f, err)
				}
				continue
			}
		}

		form := cache.Form(r)
		if cache.err != nil {
			return cache.err
		}

		if f.isfile { // 文件需要先解析 body；缺失保留 nil，单字段收到多文件报错。
			var files []*multipart.FileHeader
			if m := r.MultipartForm; m != nil {
				files = m.File[f.key]
			}

			if err = setFiles(v, files); err != nil {
				return s.err(f, err)
			}

			continue
		}

		// 文件 part 不进 PostForm，声明成非文件类型只会静默得到零值。
		if m := r.MultipartForm; m != nil && len(m.File[f.key]) > 0 {
			return s.err(f, errors.New("file part must bind to *multipart.FileHeader"))
		}

		if err = setValues(v, form[f.key]); err != nil {
			return s.err(f, err)
		}
	}

	return
}

// err 标注失败的来源与 IN 字段。
func (s *source) err(f field, err error) error {
	return fmt.Errorf("bind: %s.%s: %w", s.tag, f.name, err)
}
