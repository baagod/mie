# 类型化响应与 `Format[T, M]` 设计

状态：**已实施**（已对齐 `318847e`：`format.go` / `send.go` / `router.go` / `format_test.go`；字段公开与 `sendFormat` 演进见 [design-send-carrier.md](design-send-carrier.md)）。

处理器契约（绑定、`OUT`、`Send`、错误出口）见 [design-handler.md](design-handler.md)。

## 1. 意图

此前 `mie` 显式声明响应格式散落在三处：`c.Type(...)`、`res.As(...)` 与独立子包 `render.<Format>(v)`，带来四个问题：

1. **链式断裂**：同时设状态码/响应头与显式格式时，必须把 `render` 套进 `Out`：`c.Status(201).Header(...).Out(render.JSON(user))`。
2. **签名失真**：无论是否锁死格式，返回值清一色是 `*mie.Result[T]`，仅看处理器签名看不出路由是按 `Accept` 协商还是固定格式。
3. **带错误场景用不上 `render`**：`render.JSON(v)` 接不住 `(T, error)`，仍需退回 `res.With(...).As(mie.MIMEJSON)`。
4. **成功态响应头污染错误响应**：`c.Header("Cache-Control", "public, max-age=60").Out(res.With(db.Find(in.ID)))` 在判错前已写入 `c.W.Header()`；一旦 `db.Find` 返回错误，`writeError` 不会清除 `Cache-Control`。

本设计删除 `render/` 子包，将显式格式收口为 `mie` 顶包的公开双参数底座 `Format[T, M]` 与一组一行泛型类型别名，并把成功态的 `Status` / `Header` / `Headers` 收进载体本身：

- **一路链到底**：`res.Meta(201).Header("Location", "/users/1").With(db.Create(in))`，无需嵌套 `c.Out(...)`，顺序任意。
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
- `carrier` / `ptrCarrier` 靠未导出方法 `sendValue` / `sendPtr` 天然封口，无需额外 `sealed()` 方法，包外类型无法靠同名 `Media()` 冒充载体。
- 头存储不在 `Format` 结构体常驻 `inline` 数组字段（保持无头请求结构体最瘦）：
  - 四个字段（`Data` / `Err` / `Status` / `Headers`）全部公开，支持字面量直接构造（Go 1.28+ 可直接省略类型名与 `&`）；
  - `Header(name, value)` 首次调用按容量 2 预分配（`nil` 接收者用 `headers := [2]Header{{name, value}}; headers[:1]`；非 `nil` 按 `cap(r.Headers) == 0` 才 `make([]Header, 0, 2)`，保留外部字面量预分配容量）；
  - `Meta(status, headers...)` 在 `status != 0` 时覆盖 `Status`，传入 `headers` 时采用 `slices.Clip(headers)` 整体替换防写穿外部切片，且无论 `r` 是否为 `nil` 一律返回非 `nil` `*Format`。

### 3.2 与 `Ctx` 的职责边界

| 能力 | `Ctx`（请求级 / 中间件级） | `Format`（成功响应级） |
| :--- | :--- | :--- |
| 生效时机 | 立即写入 `c.W`，无论成功失败都生效 | 仅在 `err == nil` 时于 `Send` 阶段写入 `c.W` |
| 典型场景 | `X-Request-Id`、CORS、安全头、`ErrorHandler`、SSE/流式写 | `201 Created`、`Location`、`Cache-Control`、`ETag` |
| 覆盖规则 | 先写入的预设值 | 后写入，覆盖 `Ctx` 的预设状态码与同名头 |
| 请求级容器 | `c.Set` / `c.Get`（仅在 `Ctx`） | 不提供 |

### 3.3 `Send` 拆包与刷头顺序（5 步闭环）

1. 判 `v == nil`：直接返回，不写 body。
2. 拆 `Format` 载体（经 `ptrCarrier`/`carrier` 回调 `c.sendFormat(r)`）：先判 `r == nil`；再以 `nilErr(r.Err)` 清洗判错，非 `nil` 直接返回错误；此时 `r.Status` 与 `r.Headers` 全部丢弃，绝不污染错误响应。
3. 确认无错后立即在 `sendFormat` 内刷入元信息，再直接调用 `c.sendAny(r.Data, r.Media(), isRaw)`（载体只拆一次，不再二次拆包）：
   - 必须排在 `out == nil` 与 `204/205/304` 判定之前：无 body 的成功响应（如 `res.Meta(204)`，或数据为 nil 的 `res.Meta(201)`）也要写入状态码与响应头，同时让后续 `204/205/304` 分支读到刚设置的状态码。
   - **先写 `r.Headers`，再调 `c.W.SetStatus(r.Status)`**：因为 `write.go` 对 `1xx` 状态码（如 `103 Early Hints`、`101 Switching Protocols`）会立刻 `WriteHeader`，先写头才能避免 `1xx` 漏头。
4. 若 `out == nil` 或状态码为 `101` / `204` / `205` / `304`：直接返回、跳过编码（`return res.Meta(204)` 连 `Content-Type` 都不写，也不编码零值 `r.Data`）。
5. 确定编码格式：`Media()` 非空则按该媒体编码并忽略 `Accept`；否则按已设 `Content-Type` 或 `Accept` 协商编码。

### 3.4 注册期静态校验

在 `Router.Handle[IN, OUT]`（`TypedRouter.Handle` 复用之）与 `Router.Use[IN, OUT]` 中调用 `(*Router).checkStaticMedia[OUT]`：

- `OUT` 剥离一层指针后若仍为指针（`**T`）→ 注册期直接 `panic`（与 `IN` 规则对称）。
- `reflect.Zero(t).Interface().(carrier)` 命中后调 `s.Media()`：
  - 若 `M` 为接口类型 → 直接触发清晰 `panic`；
  - 若媒体在 8 种 `Codecs` 表内且 `Encode == nil` → 注册期直接 `panic`。

## 4. 实现参考

### 4.1 `format.go`（核心接口与方法）

```go
type carrier interface {
	Media() string
	sendValue(*Ctx) error
}

type ptrCarrier interface {
	sendPtr(*Ctx) error
}

type Format[T any, M Media] struct {
	Data    T
	Err     error
	Status  int
	Headers []Header
}

func (r *Format[T, M]) With(data T, err ...error) *Format[T, M]        // 设 Data 与可选 Err
func (r *Format[T, M]) Error(err error) *Format[T, M]                  // 只设 Err
func (r *Format[T, M]) Meta(status int, headers ...Header) *Format[T, M] // 设 Status 与可选批量 Headers
func (r *Format[T, M]) Header(name, value string) *Format[T, M]        // 追加单条头（cap==0 时预分配 2）
func (Format[T, M]) Media() string                                     // 返回绑定媒体

func (r *Format[T, M]) sendPtr(c *Ctx) error  { return c.sendFormat(r) }
func (r Format[T, M]) sendValue(c *Ctx) error { return c.sendFormat(&r) }
```

### 4.2 `send.go`（单次拆包与 `sendFormat`）

```go
func (c *Ctx) send[T any](v T) (err error) {
	if xtype.Is[T, string]() || xtype.Is[T, []byte]() {
		return c.sendAny(v, "", true)
	}
	var out any = v
	if out == nil {
		return
	}
	if p, ok := out.(ptrCarrier); ok {
		return p.sendPtr(c)
	}
	if f, ok := out.(carrier); ok {
		return f.sendValue(c)
	}
	return c.sendAny(out, "", false)
}

func (c *Ctx) sendFormat[T any, M Media](r *Format[T, M]) (err error) {
	if r == nil {
		return
	}
	if err = nilErr(r.Err); err != nil {
		return
	}
	if len(r.Headers) > 0 {
		wh := c.W.Header()
		for _, h := range r.Headers {
			wh.Set(h.Key, h.Value)
		}
	}
	if r.Status != 0 {
		c.W.SetStatus(r.Status)
	}
	return c.sendAny(r.Data, r.Media(), xtype.Is[T, string]() || xtype.Is[T, []byte]())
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
	if s, ok := reflect.Zero(t).Interface().(carrier); ok {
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
	return res.Meta(201).Header("Location", "/users/1").With(db.Create(in))
})

// 3. 锁格式 + 纯数据
r.Get("/page", func(c *mie.Ctx, _ struct{}) (res *mie.HTML[string]) {
	return res.Header("Cache-Control", "public, max-age=60").With("<h1>hello</h1>")
})

// 4. 批量预设响应头（复用零分配）
var noCache = []mie.Header{
	{Key: "Cache-Control", Value: "no-store"},
	{Key: "Pragma", Value: "no-cache"},
}
r.Get("/secret", func(c *mie.Ctx, _ struct{}) (res *mie.JSON[Secret]) {
	return res.Meta(0, noCache...).With(loadSecret())
})

// 5. 仅状态码、无 body（自动跳过编码与 Content-Type）
r.Delete("/users/{id}", func(c *mie.Ctx, in DelIn) (res *mie.JSON[User]) {
	if err := db.Delete(in.ID); err != nil {
		return res.Error(err)
	}
	return res.Meta(204)
})

// 6. 业务自定义格式
type fmtCSV struct{}
func (fmtCSV) Media() string { return "text/csv; charset=utf-8" }
type CSV[T ~string | ~[]byte] = mie.Format[T, fmtCSV]

r.Get("/export", func(c *mie.Ctx, _ struct{}) (res *CSV[string]) {
	return res.Header("Content-Disposition", `attachment; filename="data.csv"`).With("a,b\n1,2\n")
})
```
