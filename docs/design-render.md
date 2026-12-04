# 类型化响应与 `Format[T, M]` 设计

状态：**已实施**（`format.go` / `ctx.go` / `router.go` / `format_test.go`）。

处理器契约（绑定、`OUT`、`Send`、错误出口）见 [design-handler.md](design-handler.md)。

## 1. 意图

此前 `mie` 显式声明响应格式散落在三处：`c.Type(...)`、`res.As(...)` 与独立子包 `render.<Format>(v)`，带来四个问题：

1. **链式断裂**：同时设状态码/响应头与显式格式时，必须把 `render` 套进 `Out`：`c.Status(201).Header(...).Out(render.JSON(user))`。
2. **签名失真**：无论是否锁死格式，返回值清一色是 `*mie.Result[T]`，仅看处理器签名看不出路由是按 `Accept` 协商还是固定格式。
3. **带错误场景用不上 `render`**：`render.JSON(v)` 接不住 `(T, error)`，仍需退回 `res.With(...).As(mie.MIMEJSON)`。
4. **成功态响应头污染错误响应**：`c.Header("Cache-Control", "public, max-age=60").Out(res.With(db.Find(in.ID)))` 在判错前已写入 `c.W.Header()`；一旦 `db.Find` 返回错误，`writeError` 不会清除 `Cache-Control`。

本设计删除 `render/` 子包，将显式格式收口为 `mie` 顶包的公开双参数底座 `Format[T, M]` 与一组一行泛型类型别名，并把成功态的 `Status` / `Header` / `Headers` 收进载体本身：

- **一路链到底**：`res.Status(201).Header("Location", "/users/1").With(db.Create(in))`，无需嵌套 `c.Out(...)`，顺序任意。
- **出错零污染**：`Status` / `Header` / `Headers` 仅在 `Send` 确认 `err == nil` 后写入 `c.W`，出错自动丢弃。
- **`Ctx` 零膨胀**：不在 `*Ctx` 上增加格式方法，保持 `Ctx` 极简。
- **注册期静态校验**：禁止 `OUT` 为多重指针 `**T`（与 `IN` 对称）；8 种表内编解码器格式在路由/中间件注册期即校验 `Config.Codecs` 的 `Encode` 是否已配置，缺失直接 `panic`。
- **支持自定义格式**：公开 `Media` 约束接口（`Media() string`），业务方可自行定义媒体 tag 并用 `mie.Format[T, myTag]` 构造自定义具名格式。

## 2. 非目标

- 不在 `*Ctx` 上新增 `c.JSON` / `c.XML` / `c.HTML` 等格式方法。
- 不把请求级键值容器 `Set` 搬进 `Format`（`Set` 属于请求期上下文）。
- 不因类型化引入 OpenAPI/schema 反射，也不封装 `Redirect` / `File` 等 `net/http` 原语。
- 不引入 `go:generate` 代码生成，保持纯手写极简内核。

## 3. 核心机制

### 3.1 公开底座 `Format[T, M]`、`Media` 与 `Header`

- 公开约束接口 `type Media interface { Media() string }`、头结构 `type Header struct { Key, Value string }` 与双参数底座 `Format[T any, M Media]`。
- 内置 12 个 tag 统一加 `fmt` 前缀（`fmtAuto`、`fmtJson`、...、`fmtMarkdown`），均为零大小 `struct{}`，`var m M; return m.Media()` 编译期零开销内联为常量返回。
- 若误将接口类型（如 `mie.Media` 本身）作为 `M` 传入，`Format.Media()` 通过 `if any(m) == nil` 给出明确 `panic`（`"mie: Format requires a concrete Media type"`），避免裸 `nil` 解引用崩溃。
- `splitter` 靠未导出方法 `applyMeta(c *Ctx)` 天然封口，无需额外 `sealed()` 方法，包外类型无法靠同名 `Split()` / `Media()` 冒充载体。
- 头存储不在 `Format` 结构体常驻 `inline` 数组字段（保持无头请求结构体最瘦）：
  - `Header(name, value)` 首次调用按容量 2 预分配（`nil` 接收者用 `headers := [2]Header{{name, value}}; headers[:1]`；非 `nil` 空头用 `make([]Header, 0, 2)`），覆盖 1~2 个头仅 1 次分配；
  - `Headers(h []Header)` 采用 `slices.Clip(h)` 整体替换，传入预设切片零拷贝零分配，且后续 `Header()` 追加不会篡改外部切片底层数组（传入空切片时保持原头不变）。

### 3.2 与 `Ctx` 的职责边界

| 能力 | `Ctx`（请求级 / 中间件级） | `Format`（成功响应级） |
| :--- | :--- | :--- |
| 生效时机 | 立即写入 `c.W`，无论成功失败都生效 | 仅在 `err == nil` 时于 `Send` 阶段写入 `c.W` |
| 典型场景 | `X-Request-Id`、CORS、安全头、`ErrorHandler`、SSE/流式写 | `201 Created`、`Location`、`Cache-Control`、`ETag` |
| 覆盖规则 | 先写入的预设值 | 后写入，覆盖 `Ctx` 的预设状态码与同名头 |
| 请求级容器 | `c.Set` / `c.Get`（仅在 `Ctx`） | 不提供 |

### 3.3 `Send` 拆包与刷头顺序（5 步闭环）

1. 判 `v == nil`：直接返回，不写 body。
2. 拆 `Format` 载体（先过 `isNil()` 拦住 `nil` 指针）：若 `r.err != nil`，直接返回 `r.err`；此时 `r.status` 与 `r.headers` 全部丢弃，绝不污染错误响应。
3. 确认 `err == nil` 后立即执行 `r.applyMeta(c)`：
   - 必须排在 `v == nil` 与 `204/304` 判定之前：无 body 的成功响应（如 `res.Status(201)` 或 `res.Status(204)`）也要写入状态码与响应头，同时让后续 `204/304` 分支读到刚设置的状态码。
   - `applyMeta` 内部**先写 `r.headers`，再调 `c.W.SetStatus(r.status)`**：因为 `write.go` 对 `1xx` 状态码（如 `103 Early Hints`、`101 Switching Protocols`）会立刻 `WriteHeader`，先写头才能避免 `1xx` 漏头。
4. 若 `v == nil` 或状态码为 `101` / `204` / `304`：直接返回、跳过编码（`return res.Status(204)` 连 `Content-Type` 都不写，也不编码零值 `r.data`）。
5. 确定编码格式：`Media()` 非空则按该媒体编码并忽略 `Accept`；否则按已设 `Content-Type` 或 `Accept` 协商编码。

### 3.4 注册期静态校验

在 `Router.Handle[IN, OUT]`（`TypedRouter.Handle` 复用之）与 `Router.Use[IN, OUT]` 中调用 `(*Router).checkStaticMedia[OUT]`：

- `OUT` 剥离一层指针后若仍为指针（`**T`）→ 注册期直接 `panic`（与 `IN` 规则对称）。
- `reflect.Zero(t).Interface().(splitter)` 命中后调 `s.Media()`：
  - 若 `M` 为接口类型 → 直接触发清晰 `panic`；
  - 若媒体在 8 种 `Codecs` 表内且 `Encode == nil` → 注册期直接 `panic`。

## 4. 实现参考

### 4.1 `format.go`

```go
package mie

import "slices"

type splitter interface {
	Split() (any, error)
	Media() string
	applyMeta(c *Ctx)
}

// Header 表示一条响应头键值对，供 Format.Headers 批量传入。
type Header struct {
	Key, Value string
}

// Media 声明 Format 的固定响应媒体类型；返回空串表示按 Content-Type/Accept 协商。
// 业务方可通过实现该接口自定义具名响应格式，如 type CSV[T ~string | ~[]byte] = mie.Format[T, fmtCSV]。
type Media interface {
	Media() string
}

type (
	fmtAuto     struct{}
	fmtJson     struct{}
	fmtXml      struct{}
	fmtToml     struct{}
	fmtYaml     struct{}
	fmtMsgpack  struct{}
	fmtProtobuf struct{}
	fmtCbor     struct{}
	fmtBson     struct{}
	fmtHtml     struct{}
	fmtText     struct{}
	fmtMarkdown struct{}
)

func (fmtAuto) Media() string     { return "" }
func (fmtJson) Media() string     { return MIMEJSON }
func (fmtXml) Media() string      { return MIMEXML }
func (fmtToml) Media() string     { return MIMETOML }
func (fmtYaml) Media() string     { return MIMEYAML }
func (fmtMsgpack) Media() string  { return MIMEMsgpack }
func (fmtProtobuf) Media() string { return MIMEProtobuf }
func (fmtCbor) Media() string     { return MIMECBOR }
func (fmtBson) Media() string     { return MIMEBSON }
func (fmtHtml) Media() string     { return MIMEHTML }
func (fmtText) Media() string     { return MIMEText }
func (fmtMarkdown) Media() string { return MIMEMarkdown }

// Format 同时携带响应数据、错误、成功态状态码与响应头；M 在类型层固定媒体格式。
// 零值即「零值数据 + 无错误 + 未设状态码/头」。
type Format[T any, M Media] struct {
	data    T
	err     error
	status  int
	headers []Header
}

type (
	Result[T any] = Format[T, fmtAuto]

	JSON[T any]     = Format[T, fmtJson]
	XML[T any]      = Format[T, fmtXml]
	TOML[T any]     = Format[T, fmtToml]
	YAML[T any]     = Format[T, fmtYaml]
	Msgpack[T any]  = Format[T, fmtMsgpack]
	Protobuf[T any] = Format[T, fmtProtobuf]
	CBOR[T any]     = Format[T, fmtCbor]
	BSON[T any]     = Format[T, fmtBson]

	HTML[T ~string | ~[]byte]     = Format[T, fmtHtml]
	Text[T ~string | ~[]byte]     = Format[T, fmtText]
	Markdown[T ~string | ~[]byte] = Format[T, fmtMarkdown]
)

func (r *Format[T, M]) With(data T, err error) *Format[T, M] {
	if err = nilErr(err); r == nil {
		return &Format[T, M]{data: data, err: err}
	}
	r.data, r.err = data, err
	return r
}

func (r *Format[T, M]) Data(data T) *Format[T, M] {
	if r == nil {
		return &Format[T, M]{data: data}
	}
	r.data = data
	return r
}

func (r *Format[T, M]) Error(err error) *Format[T, M] {
	if err = nilErr(err); r == nil {
		return &Format[T, M]{err: err}
	}
	r.err = err
	return r
}

func (r *Format[T, M]) Err() error {
	if r == nil {
		return nil
	}
	return r.err
}

func (r *Format[T, M]) Status(code int) *Format[T, M] {
	if r == nil {
		return &Format[T, M]{status: code}
	}
	r.status = code
	return r
}

func (r *Format[T, M]) Header(name, value string) *Format[T, M] {
	if r == nil {
		headers := [2]Header{{name, value}}
		return &Format[T, M]{headers: headers[:1]}
	}
	if len(r.headers) == 0 {
		r.headers = make([]Header, 0, 2)
	}
	r.headers = append(r.headers, Header{name, value})
	return r
}

func (r *Format[T, M]) Headers(h []Header) *Format[T, M] {
	if len(h) == 0 {
		return r
	}
	if r == nil {
		return &Format[T, M]{headers: slices.Clip(h)}
	}
	r.headers = slices.Clip(h)
	return r
}

func (r Format[T, M]) Split() (any, error) { return r.data, r.err }

func (Format[T, M]) Media() string {
	var m M
	if any(m) == nil {
		panic("mie: Format requires a concrete Media type")
	}
	return m.Media()
}

// applyMeta 在确认无错后将响应头与状态码刷入 c.W；先写头再写状态码，避免 1xx 立即 WriteHeader 漏头。
func (r Format[T, M]) applyMeta(c *Ctx) {
	if len(r.headers) > 0 {
		wh := c.W.Header()
		for _, h := range r.headers {
			wh.Set(h.Key, h.Value)
		}
	}
	if r.status != 0 {
		c.W.SetStatus(r.status)
	}
}

func (r *Format[T, M]) isNil() bool { return r == nil }
```

### 4.2 `ctx.go`（`Send` 拆包段）

```go
	// Format 在状态码判定前拆包：错误先回链（状态码与响应头丢弃），确认无错后再刷元数据。
	// 未导出的 applyMeta 本身即封口，包外类型无法靠同名 Split 冒充载体；isNil 只拦 nil 指针。
	var media string
	if r, ok := v.(splitter); ok {
		if n, ok := r.(interface{ isNil() bool }); ok && n.isNil() {
			return
		}
		if v, err = r.Split(); err != nil {
			return
		}
		// 排在 v == nil 与 204/304 判定之前：无 body 的成功响应（如 res.Status(201) 或 res.Status(204)）
		// 也要写入状态码与响应头，同时让后续 204/304 分支能读到刚设置的状态码。
		r.applyMeta(c)
		if v == nil {
			return
		}
		media = r.Media()
	}
```

### 4.3 `router.go`（注册期静态校验）

```go
func (r *Router) checkStaticMedia[OUT any](label string) {
	t := reflect.TypeFor[OUT]()
	if t.Kind() == reflect.Pointer {
		if t = t.Elem(); t.Kind() == reflect.Pointer {
			panic("mie: " + label + " output " + reflect.TypeFor[OUT]().String() + " must not be a multi-level pointer")
		}
	}
	if s, ok := reflect.Zero(t).Interface().(splitter); ok {
		if m := s.Media(); m != "" {
			if codec, ok := r.app.config.Codecs.lookup(m); ok && codec.Encode == nil {
				panic("mie: " + label + " requires encoder for " + m)
			}
		}
	}
}
```

## 5. 典型写法

```go
// 1. 默认内容协商
r.Get("/users/{id}", func(c *mie.Ctx, in GetIn) User {
	return findUser(in.ID)
})

// 2. 锁格式 + 带错误 + 状态码/响应头（一路链到底，顺序任意）
r.Post("/users", func(c *mie.Ctx, in CreateIn) (res *mie.JSON[User]) {
	return res.Status(201).Header("Location", "/users/1").With(db.Create(in))
})

// 3. 锁格式 + 纯数据
r.Get("/page", func(c *mie.Ctx, _ struct{}) (res *mie.HTML[string]) {
	return res.Header("Cache-Control", "public, max-age=60").Data("<h1>hello</h1>")
})

// 4. 批量预设响应头（复用零分配）
var noCache = []mie.Header{
	{Key: "Cache-Control", Value: "no-store"},
	{Key: "Pragma", Value: "no-cache"},
}
r.Get("/secret", func(c *mie.Ctx, _ struct{}) (res *mie.JSON[Secret]) {
	return res.Headers(noCache).With(loadSecret())
})

// 5. 仅状态码、无 body（自动跳过编码与 Content-Type）
r.Delete("/users/{id}", func(c *mie.Ctx, in DelIn) (res *mie.JSON[User]) {
	if err := db.Delete(in.ID); err != nil {
		return res.Error(err)
	}
	return res.Status(204)
})

// 6. 业务自定义格式
type fmtCSV struct{}
func (fmtCSV) Media() string { return "text/csv; charset=utf-8" }
type CSV[T ~string | ~[]byte] = mie.Format[T, fmtCSV]

r.Get("/export", func(c *mie.Ctx, _ struct{}) (res *CSV[string]) {
	return res.Header("Content-Disposition", `attachment; filename="data.csv"`).Data("a,b\n1,2\n")
})
```
