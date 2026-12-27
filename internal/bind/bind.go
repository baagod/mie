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

// validCookieByte 标记合法 Cookie 值字节（0x20..0x7e 排除 '"' 与 '\\'；';' 已在切分阶段剥离）。
var validCookieByte = func() (t [256]bool) {
	for c := 0x20; c < 0x7f; c++ {
		if c != '"' && c != '\\' {
			t[c] = true
		}
	}
	return t
}()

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
	fields, lines := p.fields[1], r.Header["Cookie"]
	if len(fields) == 0 || len(lines) == 0 {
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

	var one [1]string
	for i := range fields {
		f, ss := &fields[i], one[:0]
		for _, line := range lines {
		nextPart:
			for line != "" {
				part := line
				if j := strings.IndexByte(line, ';'); j >= 0 {
					part, line = line[:j], line[j+1:]
				} else {
					line = ""
				}
				eq := strings.IndexByte(part, '=')
				if eq < 0 || textproto.TrimString(part[:eq]) != f.key {
					continue
				}
				// '=' 非空白，先切 '=' 再仅去值尾空白等价于先对 part 去首尾空白（保留 '=' 后前导空格）。
				raw := part[eq+1:]
				for len(raw) > 0 && (raw[len(raw)-1] == ' ' || raw[len(raw)-1] == '\t' || raw[len(raw)-1] == '\n' || raw[len(raw)-1] == '\r') {
					raw = raw[:len(raw)-1]
				}
				if len(raw) > 1 && raw[0] == '"' && raw[len(raw)-1] == '"' {
					raw = raw[1 : len(raw)-1]
				}
				// part 已按 ';' 切分，raw 数学上不可能含 ';'，查表做零分支合法性校验。
				for _, b := range []byte(raw) {
					if !validCookieByte[b] {
						continue nextPart
					}
				}
				ss = append(ss, raw)
			}
		}
		if err = f.set(out, tagCookie, ss); err != nil {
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
