package bind

import (
	"mime"
	"net/http"
	"net/url"
)

// FormCache 缓存一次请求的 query 与表单体，两张表各解析一次。
type FormCache struct {
	Body        func() ([]byte, error)
	query, form url.Values
	ct          string
	err         error
}

// Type 设置内容类型
func (c *FormCache) Type(ct string) *FormCache {
	c.ct = ct
	return c
}

// Get 按 query、form、file 的优先级取第一个命中的值并转换，file 字段不查 query。
// 解析失败记在缓存上由 Decode 统一报，这里只返回值转换的错误。
func (c *FormCache) Get[T any](r *http.Request, name string) (v T, err error) {
	isFile := IsFile[T]()
	if !isFile {
		q := c.Query(r)
		if ss, ok := q[name]; ok {
			return Parse[T](ss)
		}
	}

	p := c.Form(r)
	if isFile {
		v, _ = ParseFile[T](r.MultipartForm, name)
		return
	}

	return Parse[T](p[name])
}

// Query 解析 URL 参数并缓存；错误存入 err，不打断取值。
func (c *FormCache) Query(r *http.Request) url.Values {
	if c.query == nil {
		if r.URL.RawQuery == "" || c.err != nil {
			c.query = url.Values{}
		} else {
			c.query, c.err = url.ParseQuery(r.URL.RawQuery)
		}
	}
	return c.query
}

// Form 解析 body 并缓存表单值；query 由调用方按需通过 Query 取。
// x-www-form-urlencoded 先复用中间件已解析的 r.PostForm；没有时再看 Body 回调的缓存字节，
// 避免与 Ctx.Body 争抢一次性流。multipart 仍走 ParseMultipartForm 落盘，不整块读入内存。
func (c *FormCache) Form(r *http.Request) url.Values {
	if c.form == nil {
		if c.err == nil {
			if c.ct == "" {
				c.ct, _, _ = mime.ParseMediaType(r.Header.Get("Content-Type"))
			}
			switch c.ct {
			case "multipart/form-data":
				c.err = r.ParseMultipartForm(multipartMemory)
				c.form = r.PostForm
			case "application/x-www-form-urlencoded":
				if r.PostForm != nil {
					c.form = r.PostForm
				} else if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch {
					if b := []byte(nil); c.Body != nil {
						if b, c.err = c.Body(); c.err == nil {
							c.form, c.err = url.ParseQuery(string(b)) // 实际解析表单体 b
						}
					} else {
						c.err = r.ParseForm()
						c.form = r.PostForm
					}
				}
			}
		}
		if c.form == nil {
			c.form = url.Values{}
		}
	}

	return c.form
}
