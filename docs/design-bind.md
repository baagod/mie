# mie 请求绑定层设计

本文档描述 `mie` 请求绑定层的当前架构、核心算法实现、热路径优化、代价边界与实测数据，覆盖 `handler.go`、`ctx.go` 及 `internal/bind/` 下的 `plan.go`、`bind.go`、`form.go`、`field.go`、`parse.go` 七个文件。对外 HTTP 绑定契约（状态码、空串语义、multipart 上传上限等）见 [design-handler.md](design-handler.md)。

`mie` 在零外部依赖、零 `unsafe` 且兼容 `net/http`（含中间件预解析 `r.PostForm`）的前提下，将绑定分为两阶段：路由注册期一次性按层 BFS 扫描目标结构体并缓存只读 `*Plan`；请求期通过扁平 `paramBag` 缓存、裸媒体常量快路径和注册期 `fieldKind` 预判完成低分配写入，同时为每项优化保留明确的内存安全与 DoS 防护边界。

## 设计参考与来源

下表记录绑定层各项核心机制的外部参考来源，以及 `mie` 在零依赖、零 `unsafe` 约束下的适配与取舍。

| `mie` 机制 | 参考来源 | `mie` 的适配与取舍 |
| :--- | :--- | :--- |
| `paramBag` 扁平 `[]kv` 参数表 | `cloudwego/hertz`（`protocol.Request` 扁平 `[]argsKV`）与 `gofiber/fiber/v3`（`binder/form.go` `bindPairs`） | 将 query 与 urlencoded 表单统一抽象为 `paramBag{kv, m, done}`，64 对以内不建 `map[string][]string`；不引入 `unsafe.String`（`B2s`），表单体保留 `string(b)` 拷贝换取跨请求内存安全 |
| 64 对双模式自动退化（`[]kv` 转 `url.Values`） | `gofiber/fiber/v3`（`binder/mapping.go` `bindPairs` / `bindMap` 双模式） | 第 65 对由 `paramBag.promote` 一次性迁移为 `url.Values` 走 $O(1)$ 查表，避免超长参数触发 $O(F \times N)$ 平方级 DoS |
| 随 `Ctx` 池化复用与容量上限淘汰 | `gofiber/fiber/v3`（`maxPoolablePairs`）与 `danielgtaylor/huma/v2`（`cap` 池化护栏） | `paramBag.reset` 与 `FormCache.Reset` 在 `cap > 64` 时直接丢弃不回池，保留切片前对整段容量 `clear`，防止大请求钉死池内存或残留旧请求字符串引用 |
| 池化 `vals []string` 缓冲与 `IndexByte` 切分 | `danielgtaylor/huma/v2`（无 map query 扫描）与 Go 1.27 `net/url.unescape` | `lookup` 复用随 `Ctx` 池化的 `vals []string`；循环外整串扫描 `;` 与 `%`/`+`，无转义字符时整段跳过 `url.QueryUnescape`，语义与标准库 `url.ParseQuery` 对齐 |
| RFC 6265 Cookie 零分配扫描 | Go 标准库 `net/http` Cookie 解析规则 | `bindCookie` 直接以 `strings.IndexByte` 切分 `r.Header["Cookie"]`，剥离成对双引号并校验合法字节，超 `maxCookies`（3000）整头忽略；单值复用栈上 `[1]string` |
| 按层 BFS 匿名嵌入提升与遮蔽 | Go 语言结构体字段提升与遮蔽语义 | 用单队列 `q []Node`（三合一 `cur`/`next`/`visited`）与单切片 `seen []Seen` 零 map 实现按层 BFS，同深度冲突与未导出指针嵌入绑定在注册期 fail-fast |

## 文件分工

绑定层 7 个文件按生命周期与职责划分如下。

| 文件 | 生命周期 | 核心职责 | 关键入口 |
| :--- | :--- | :--- | :--- |
| `handler.go` | 请求期入口 | 适配 `HandlerFunc[IN, OUT]`，池化不大于 `maxPooledIN`（4 KiB，`handler.go:12`）的非空结构体 `IN` 并调用 `c.Bind` | `ctxHandler`（`handler.go:22`） |
| `ctx.go` | 请求期编排 | 串联 `c.bound` 中间件缓存、`BindBody`、`bind.Decode` 与 `bindErr` 状态码映射；`ContentType(true)` 独立解析请求媒体类型，不读取 `Codecs` | `Ctx.Bind`（`ctx.go:107`）、`Ctx.bindErr`（`ctx.go:143`）、`Ctx.BindBody`（`ctx.go:158`）、`Ctx.ContentType`（`ctx.go:363`） |
| `internal/bind/plan.go` | 注册期（一次） | 按层 BFS 扫描 `struct IN`，展开匿名嵌入、检查遮蔽与冲突、规范化 `header` 键、预判字段 `kind` 与 `bits`，压缩非空来源为稀疏 `sources []source` 写入进程级只读缓存 `plans` | `source`（`plan.go:20`）、`Plan`（`plan.go:31`）、`PlanFor`（`plan.go:48`）、`scan`（`plan.go:68`） |
| `internal/bind/bind.go` | 请求期调度 | 遍历 `Plan.sources` 经 `(*source).bind` 按固定信任顺序分发 4 类非空来源绑定（`bindForm` 内先文本后文件）；各 `bind*` 脱离 `*Plan`，Cookie 切分、RFC 6265 值校验与 `maxCookies`（3000，`bind.go:12`）限流内聚在 `bindCookie` 内部 | `Decode`（`bind.go:18`）、`(*source).bind`（`bind.go:48`）、`(*source).bindForm`（`bind.go:157`）、`(*source).bindCookie`（`bind.go:89`）、`(*source).bindHeader`（`bind.go:78`）、`(*source).bindPath`（`bind.go:63`） |
| `internal/bind/form.go` | 请求期缓存 | 惰性解析并随 `Ctx` 池化缓存 query 与表单参数；不超过 64 对走扁平 `[]kv`，超限经 `promote` 升级为 `url.Values`；提供单值读取 `Get[T]` | `FormCache`（`form.go:119`）、`paramBag`（`form.go:24`）、`Reset`（`form.go:128`）、`Get`（`form.go:145`） |
| `internal/bind/field.go` | 请求期写入 | 执行顶层快路径定位、6 类常见具体类型直达写入以及文件缺失路径安全清零 | `(*field).value`（`field.go:21`）、`(*field).set`（`field.go:31`）、`(*field).setFile`（`field.go:83`） |
| `internal/bind/parse.go` | 类型分类与通用反射转换 | 维护唯一类型分类函数 `classifyField` 与 `fieldKind` 枚举；提供指针按需分配、文件写入、切片/数组与 `encoding.TextUnmarshaler` 通用写入，并在注册期通过 `scalarKind` 校验标量合法性 | `Deref`（`parse.go:55`）、`setValues`（`parse.go:93`）、`setScalar`（`parse.go:146`）、`scalarKind`（`parse.go:185`）、`classifyField`（`parse.go:206`）、`parseText`（`parse.go:235`） |

## 注册期规划与匿名嵌入

路由注册时调用 `bind.PlanFor(reflect.TypeFor[IN]())`（`plan.go:48-64`），拆开一层指针（多层指针直接返回声明错误）并将扫描结果写入全局只读缓存 `plans`（`plan.go:27`）。路由表在编译期有界，缓存不设淘汰。

`scan(t)`（`plan.go:68-221`）在零 map 前提下同时完成匿名嵌入展平、遮蔽判定、同层冲突检测、环剪枝、header 键规范化与字段热路径分类：

1. 单队列 `q []Node` 配合层边界 `start, end` 将当前层、下一层与已访问集合合三为一：`q[start:end]` 是当前层待扫结构体，`q[:end]` 是更浅层与本层已展开的节点（用于拦截自引用、互引用及更深层重复嵌入），本层新发现的匿名结构体追加到 `q[end:]`。同深度菱形嵌入落在 `q[end:]`（即 `q[:end]` 之外），因此双方都会进入下一层并触发冲突检测。
2. 单切片 `seen []Seen` 记录已见导出字段名、是否带位置 tag 以及所在层号 `depth int32`（刚好填进 `bool` 后的对齐空洞，总大小仍为 24 B）：`seen[j].depth < depth` 为更浅层（命中则遮蔽深层同名字段），`seen[j].depth == depth` 为本层（命中且任一方带位置 tag 即报 `ambiguous embedded field`）。
3. 路径经过未导出指针匿名嵌入时标记 `unexpPtr = true`；Go 反射无法对未导出指针字段调用 `Set`，一旦内部存在任意位置 tag 即在注册期报错（纯 body 字段放行）。
4. 合法导出字段在注册期一次性完成两项预计算：`header` 键经 `textproto.CanonicalMIMEHeaderKey` 规范化，非文件字段经 `classifyField(f.Type)` 预填 `kind` 与 `bits`。

核心结构与主干扫描循环（`internal/bind/plan.go:20-39`、`plan.go:68-221`）：

```go
type source struct {
	tag    string
	fields []field
	files  []field // 仅 tagForm 使用，其余来源为 nil
}

type Plan struct {
	sources []source // 按信任顺序只存非空来源：form < cookie < header < path
	err     error
}

func scan(t reflect.Type) (p *Plan) {
	p = &Plan{}
	if t.Kind() != reflect.Struct {
		return p
	}
	type Node struct {
		typ      reflect.Type
		index    []int
		unexpPtr bool
	}
	type Seen struct {
		name  string
		tag   bool
		depth int32
	}
	var seen []Seen
	q := []Node{{typ: t}}
	buckets := [4]source{{tag: tagForm}, {tag: tagCookie}, {tag: tagHeader}, {tag: tagPath}}
	for start, end, depth := 0, 1, int32(0); start < end; start, end, depth = end, len(q), depth+1 {
		for _, node := range q[start:end] {
			for i := range node.typ.NumField() {
				f := node.typ.Field(i)
				idx := slices.Clip(append(node.index, f.Index[0]))
				isfile := fileKind(f.Type)
				var hasTag bool
				for j := range buckets {
					if f.Tag.Get(buckets[j].tag) != "" {
						hasTag = true
						break
					}
					if isfile {
						break
					}
				}

				var shadowed bool
				if f.IsExported() {
					if j := slices.IndexFunc(seen, func(s Seen) bool { return s.name == f.Name }); j >= 0 {
						if seen[j].depth == depth && (seen[j].tag || hasTag) {
							return p.fail(t, f.Name, "ambiguous embedded field")
						}
						shadowed = true
					} else {
						seen = append(seen, Seen{name: f.Name, tag: hasTag, depth: depth})
					}
				}

				if f.Anonymous && !hasTag {
					ft := f.Type
					isPtr := ft.Kind() == reflect.Pointer
					if isPtr {
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Struct && !slices.ContainsFunc(q[:end], func(n Node) bool { return n.typ == ft }) {
						q = append(q, Node{
							typ:      ft,
							index:    idx,
							unexpPtr: node.unexpPtr || (isPtr && !f.IsExported()),
						})
					}
					continue
				}

				if !f.IsExported() || shadowed || !hasTag {
					continue
				}
				if node.unexpPtr {
					return p.fail(t, f.Name, "unexported embedded pointer struct cannot bind")
				}
				if isfile {
					buckets[0].files = append(buckets[0].files, field{index: idx, name: f.Name, key: f.Tag.Get(tagForm)})
					continue
				}
				if !scalarKind(f.Type) {
					return p.fail(t, f.Name, "unsupported binding type "+f.Type.String())
				}
				kind, bits := classifyField(f.Type)
				for j := range buckets {
					if k := f.Tag.Get(buckets[j].tag); k != "" {
						if buckets[j].tag == tagHeader {
							k = textproto.CanonicalMIMEHeaderKey(k)
						}
						buckets[j].fields = append(buckets[j].fields, field{index: idx, name: f.Name, key: k, kind: kind, bits: bits})
					}
				}
			}
		}
	}
	for _, s := range buckets {
		if len(s.fields) > 0 || len(s.files) > 0 {
			p.sources = append(p.sources, s)
		}
	}
	return p
}
```

循环体使用 `NumField()` 与 `Field(i)` 索引迭代并由 `(*Plan).fail` 方法（`plan.go:42-45`）记录声明错误，避免 `range Fields()` 迭代器与局部闭包将 `seen`、`q`、`end` 拖上堆。该算法的代价在于注册期使用线性扫描 `seen` 和 `q[:end]`（而非哈希表），对于包含数百个字段的超大结构体，启动期规划会略慢于 map 方案；由于每个类型只扫描一次并永久缓存，这一开销不进入请求热路径。

## 请求期执行与零 map 热路径

请求进入 `ctxHandler`（`handler.go:22-54`）后，若 `IN` 为不大于 4 KiB 的非空结构体，从路由独享的 `sync.Pool` 取出 `*IN` 传入 `c.Bind(p)`，随后用 `in, *p = *p, in` 单行完成值拷贝与 `*p` 清零并直接归还池（不用 `defer`，panic 时直接丢弃脏对象）。`Ctx.Bind`（`ctx.go:107-139`）依次执行：`c.bound` 中间件缓存查询、`c.BindBody(in)`、`bind.Decode`（纯 body 的 `*T` 路由则补调 `bind.Deref`），出错经 `c.bindErr`（`ctx.go:143-155`）映射为 413 / 透传 `*Error` / 透传 `context.Canceled` 与 `c.body.err` / 400，中间件阶段回写 `c.bound`。

`bind.Decode`（`bind.go:18-45`）遍历 `Plan.sources` 并经 `(*source).bind`（`bind.go:48-60`）按固定信任顺序分发到非空的 `bindForm`、`bindCookie`、`bindHeader`、`bindPath`（`bindForm` 内先绑文本 `fields`，出错早退不读大文件，再绑文件 `files`；纯文件结构体跳过 `parseQuery`）。其中四处热路径直接决定了常规请求的分配与耗时。

### paramBag 双模式与池化边界

`FormCache`（`form.go:119-125`）用两个 `paramBag` 分别承载 URL query 与 urlencoded 表单体，并持有一个随 `Ctx` 池化的查询缓冲 `vals []string`。解析与查询主干实现（`internal/bind/form.go:24-135`）：

```go
const maxPoolablePairs = 64

type kv struct{ k, v string }

type paramBag struct {
	kv   []kv
	m    url.Values
	done bool
}

func (b *paramBag) parse(raw string) (err error) {
	b.kv, b.m = b.kv[:0], nil
	hasSemi := strings.IndexByte(raw, ';') >= 0
	needUnescape := strings.IndexByte(raw, '%') >= 0 || strings.IndexByte(raw, '+') >= 0
	for raw != "" {
		var seg string
		if i := strings.IndexByte(raw, '&'); i >= 0 {
			seg, raw = raw[:i], raw[i+1:]
		} else {
			seg, raw = raw, ""
		}
		if seg == "" {
			continue
		}
		if hasSemi && strings.IndexByte(seg, ';') >= 0 {
			if err == nil {
				err = errors.New("invalid semicolon separator in query")
			}
			continue
		}
		k, v := seg, ""
		if i := strings.IndexByte(seg, '='); i >= 0 {
			k, v = seg[:i], seg[i+1:]
		}
		if needUnescape {
			var kerr, verr error
			if k, kerr = url.QueryUnescape(k); kerr != nil {
				if err == nil {
					err = kerr
				}
				continue
			}
			if v, verr = url.QueryUnescape(v); verr != nil {
				if err == nil {
					err = verr
				}
				continue
			}
		}
		if b.m != nil {
			b.m[k] = append(b.m[k], v)
		} else if len(b.kv) < maxPoolablePairs {
			b.kv = append(b.kv, kv{k, v})
		} else {
			b.promote(k, v)
		}
	}
	return err
}

func (b *paramBag) promote(k, v string) {
	m := make(url.Values, maxPoolablePairs)
	for _, p := range b.kv {
		m[p.k] = append(m[p.k], p.v)
	}
	m[k] = append(m[k], v)
	b.m, b.kv = m, nil
}

func (b *paramBag) lookup(name string, buf *[]string) ([]string, bool) {
	if b.m != nil {
		ss, ok := b.m[name]
		return ss, ok
	}
	ss := (*buf)[:0]
	for _, p := range b.kv {
		if p.k == name {
			ss = append(ss, p.v)
		}
	}
	*buf = ss
	return ss, len(ss) > 0
}

func (b *paramBag) reset() paramBag {
	if cap(b.kv) > maxPoolablePairs {
		return paramBag{}
	}
	clear(b.kv)
	return paramBag{kv: b.kv[:0]}
}
```

`FormCache.Reset`（`form.go:128-135`）对 `c.vals` 执行对称护栏：容量超过 64 时直接丢弃，否则 `clear(c.vals[:cap(c.vals)])` 清空整段容量并切片归零（由 `TestFormCacheResetValsClearsTailAndDropsOversized`，`internal/bind/form_test.go:415` 锁定）。中间件预先解析的 `r.PostForm` 与 `multipart/form-data` 文本字段直接挂载到 `b.m`（`form.go:196-204`）。

代价在于：参数对不超过 64 时，`lookup` 线性扫描 `b.kv` 的复杂度为 $O(F \times N)$（$F$ 为表单字段数，$N \le 64$）；第 65 对触发一次迁移拷贝；每个池化 `Ctx` 会常驻至多 64 个 `kv` 和 64 个 `string` 槽位的底层数组。

### 字段预分类与延迟分配写入

`classifyField`（`parse.go:206-227`）是类型分类的唯一定义表，同时服务于 `scan` 预分类与注册期 `scalarKind` 校验（`parse.go:197` 校验单值标量时显式排除 `kindStringSlice`，防止 `[][]string` 等嵌套切片被误放行）。`(*field).set`（`field.go:31-80`）使用指针接收者避免复制 `field`，空切片直接跳过（保证未传参时不分配中间 `nil` 嵌入指针），顶层字段免调 `value()`，常见 6 类具体类型按 `f.kind` 直达写入；`(*field).setFile`（`field.go:83-94`）在文件缺失时用 `out.FieldByIndexErr(f.index)` 仅清零已存在的路径，防止 JSON/XML body 伪造 `*multipart.FileHeader` 且不触发中间 `nil` 指针分配。

核心实现（`internal/bind/parse.go:206-227`、`field.go:21-80`）：

```go
func classifyField(t reflect.Type) (fieldKind, uint8) {
	if t == reflect.TypeFor[[]string]() {
		return kindStringSlice, 0
	}
	if t.PkgPath() != "" && reflect.PointerTo(t).Implements(textUnmarshaler) {
		return kindGeneral, 0
	}
	switch t.Kind() {
	case reflect.String:
		return kindString, 0
	case reflect.Bool:
		return kindBool, 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return kindInt, uint8(t.Bits())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return kindUint, uint8(t.Bits())
	case reflect.Float32, reflect.Float64:
		return kindFloat, uint8(t.Bits())
	default:
		return kindGeneral, 0
	}
}

func (f *field) value(out reflect.Value) reflect.Value {
	v := out.Field(f.index[0])
	for _, i := range f.index[1:] {
		v = deref(v).Field(i)
	}
	return v
}

func (f *field) set(out reflect.Value, tag string, ss []string) (err error) {
	if len(ss) == 0 {
		return
	}
	var v reflect.Value
	if len(f.index) == 1 {
		v = out.Field(f.index[0])
	} else {
		v = f.value(out)
	}
	switch f.kind {
	case kindString:
		v.SetString(ss[0])
		return
	case kindBool:
		if b, e := strconv.ParseBool(ss[0]); e == nil {
			v.SetBool(b)
			return
		} else {
			err = e
		}
	case kindInt:
		if n, e := strconv.ParseInt(ss[0], 10, int(f.bits)); e == nil {
			v.SetInt(n)
			return
		} else {
			err = e
		}
	case kindUint:
		if n, e := strconv.ParseUint(ss[0], 10, int(f.bits)); e == nil {
			v.SetUint(n)
			return
		} else {
			err = e
		}
	case kindFloat:
		if n, e := strconv.ParseFloat(ss[0], int(f.bits)); e == nil {
			v.SetFloat(n)
			return
		} else {
			err = e
		}
	case kindStringSlice:
		p, _ := reflect.TypeAssert[*[]string](v.Addr())
		*p = slices.Clone(ss)
		return
	default:
		err = setValues(v, ss)
	}
	if err != nil {
		return f.err(tag, err)
	}
	return
}
```

代价在于 `field` 增加 `kind` 与 `bits` 两字节元数据，且 5 类标量 `strconv` 解析分支在 `(*field).set` 与冷路径 `setScalar`（`parse.go:146-180`）中各维护一份；指针、数组、命名切片和 `encoding.TextUnmarshaler` 统一回落 `setValues`（`parse.go:93-142`，其中 `reflect.Slice` 分支同样保留带 `v.CanAddr()` 守卫的 `[]string` 零装箱快路径）。

### 裸媒体常量快路径与 Cookie 扫描

`Ctx.ContentType(true)`（`ctx.go:363-384`）对 10 个已知裸媒体常量（2 种表单 + 8 种内置结构化媒体）用 `switch` 直接命中，跳过总会分配参数 map 的 `mime.ParseMediaType`，且不耦合 `c.app.config.Codecs`；带参数（如 `; charset=utf-8`）、大小写混写或自定义媒体回落 `mime.ParseMediaType`，解析失败置空触发 415（由 `TestContentTypeKnownMediaSkipsParse` 与 `TestContentTypeCodecEntriesAreBareMedia`，`ctx_test.go:56-125` 锁定）。`parseForm`（`form.go:182-192`）对两种裸表单头做同构兜底，服务脱离 `Ctx` 直接调用 `bind.Decode` 的场景。

```go
// ctx.go:368-381
if ct := canonHeader(c.R.Header, HeaderContentType); ct != c.ctRaw {
	c.ctRaw, c.ct = ct, ""
	switch ct {
	case MIMEFormURLEncoded, MIMEMultipartForm,
		MIMEJSON, MIMEXML, MIMETOML, MIMEYAML,
		MIMEMsgpack, MIMEProtobuf, MIMECBOR, MIMEBSON:
		c.ct = ct
	default:
		if mt, _, err := mime.ParseMediaType(ct); err == nil {
			c.ct = mt
		}
	}
}
```

`(*source).bindCookie`（`bind.go:89-154`）在单行 `Cookie` 头长度小于 `maxCookies`（3000）时直接跳过 `strings.Count` 预扫（分号数加 1 数学上不可能越界），并将 `parseValue`（RFC 6265 去双引号与字节校验）与 `scanCookie`（`strings.IndexByte` 切分 `;` 与 `=`）内聚为局部函数，Go 1.27 编译器会将两者内联且单值复用栈上 `var one [1]string` 不逃逸。代价是每个带 `cookie` tag 的字段都会扫一遍 `Cookie` 头（复杂度 $O(C \times K)$，$K$ 受 `maxCookies = 3000` 限制），用极少量字段的线性扫描换取免建 `map[string][]string`。

## 刻意不做的优化与边界

有三处 `pprof` 可见的分配或清零操作被刻意保留，不纳入优化范围。

表单体解析保留 `string(b)` 拷贝（`form.go:209`），不使用 `unsafe.String`。`c.body.buf` 在定长小请求体下随 `Ctx` 跨请求复用（`ctx.go:87`），若将 `b` 零拷贝转为 `string` 写入业务结构体，后续请求复用同一缓冲会覆写前一次请求尚未消费的字符串内容。保留 `string(b)` 付出 1 次与表单体等长的堆分配（四源基准中为 48 B），换取零 `unsafe` 与跨请求内存安全。

响应头 `Vary: Accept`（`send.go:39`）与 `Content-Type`（`ctx.go:357`）每次各自创建独立的 1 元素 `[]string`，不共享包级只读切片。第三方中间件或自定义 `ResponseWriter` 可能就地改写 `h[k][0]`，共享底层数组会导致跨请求响应头污染。两处各付出 16 B / 1 次分配，由 `TestSendIsolatesVarySlice`（`ctx_test.go:605`）与 `TestTypeIsolatesHeaderSlice`（`ctx_test.go:586`）锁定隔离行为。

`Ctx.release`（`ctx.go:82-89`）维持整块字面量重置 `*c = Ctx{...}`，不改为手动逐字段清零。整块字面量在结构体新增字段时自动归零，避免遗漏导致的跨请求状态泄漏；与逐字段原地清零相比，`benchstat` 对比无统计显著差异（几何均值 `+0.03%`，$p \in [0.165, 0.912]$）。

## 关键不变量

修改绑定层代码时必须维持以下三条不变量。

来源覆盖优先级固定为 `body < form < cookie < header < path`（`form` 内按 query 优先于 form body，且文本 `fields` 先于文件 `files` 早退），由 `Ctx.Bind` 先调 `BindBody`、再由 `scan` 按固定顺序压入 `Plan.sources` 并由 `Decode` 顺序遍历共同保证（`ctx.go:120-128`、`plan.go:98`、`bind.go:38-42`）。

类型分类集合由 `classifyField`（`parse.go:206-227`）单一定义。`scalarKind`（`parse.go:197`）在剥离一层切片/数组后复用 `classifyField` 时必须排除 `kindStringSlice`，防止注册期误放行 `[][]string` 等非标量组合类型。

`FormCache` 与 `Ctx` 共享池化生命周期，增删 `FormCache` 字段时必须同步更新 `Reset()`（`form.go:128-135`），确保旧请求引用全部清零且超限缓冲不回池。

## 实测数据与分配归因

以下数据均采集自同一环境：`go1.27.4 linux/amd64`，`Intel Xeon 6985P-C`，观测日期 `2026-12-10`。端到端基准采用 `benchstat` 10 轮统计（`n=10`）。

微基准 `go test -bench=BenchmarkParamBagShortQuery -benchmem ./internal/bind`（`internal/bind/form_test.go:455`）实测为 `44.80 ns/op`，`0 B/op`，`0 allocs/op`，验证短 query 解析与查值全路径零分配。

端到端场景（含 `net/http.ServeMux` 路由、绑定与响应写出）的 `mie` 实测结果与分配归因如下。

| 基准场景 | 耗时（`n=10`） | 内存 / 分配 | 分配构成（`pprof` 实测） |
| :--- | :--- | :--- | :--- |
| `EmbedPtr_NoHeader` | `338.0ns ±1%` | `48 B / 3 allocs` | `internal/bind` 占 `0 B / 0 allocs`（约 22 ns，6.5% CPU）；全部 3 次分配来自 `net/http.ServeMux` 路径匹配（16 B / 1，36.2% CPU）、`send.go:39` `Vary` 切片（16 B / 1）与 `ctx.go:357` `Content-Type` 切片（16 B / 1） |
| `QueryOnly_FourSource` | `638.4ns ±2%` | `80 B / 4 allocs` | 在上述 3 次（48 B）基础上，增加 1 次 `[]string` 字段的 `slices.Clone` 分配（32 B / 1） |
| `PostForm_FourSource` | `743.0ns ±2%` | `128 B / 5 allocs` | 在上述 4 次（80 B）基础上，增加 1 次 `form.go:209` 的 `string(b)` 表单体安全拷贝（48 B / 1） |
