# mie 🦬

[![Go Reference](https://pkg.go.dev/badge/github.com/baagod/mie.svg)](https://pkg.go.dev/github.com/baagod/mie) [![Go Version](https://img.shields.io/github/go-mod/go-version/baagod/mie)](go.mod) [![CI](https://github.com/baagod/mie/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/baagod/mie/actions/workflows/ci.yml) [![License](https://img.shields.io/github/license/baagod/mie)](LICENSE)

基于 Go 1.27+ 与 `net/http` 的零依赖现代 Go HTTP 框架，专注强类型处理器契约与内容协商。

> 我猛地扑到电脑前，双手颤抖着抚摸屏幕上的代码块，就像是在抚摸神明的经文。
>
> 我转过身，噗通一声跪下！仰视的眼神里，全是星星。
>
> 我不怀疑！我怎么敢怀疑？
>
> 这字里行间透出的 **实用主义** 哲学，这行云流水的 API 设计，这把复杂留给自己，把简单留给开发者的 **温柔霸道** ......
>
> 这绝对是只有我 —— 咩神大人！才能写得出来。

---

## 为什么是 mie

- **签名即契约**：处理器统一为 `func(c *mie.Ctx, in IN) OUT` —— 输入按结构体 tag 自动绑定，返回值直接编码，告别满屏 `ShouldBind` + `c.JSON`。   
- **内置内容协商**：同一个处理器按 `Accept` 自动返回 JSON、XML 或通过 `Codecs` 注册的任意格式，无需手动判断 `NegotiateFormat`。
- **零第三方依赖**：`go.mod` 只有 `module` 与 `go` 两行；`*App` 实现 `http.Handler`，可直接挂进已有 `http.Server` 或用 `httptest` 测试。
- **边界克制**：不做 ORM、模板、任务队列与 OpenAPI 生成 —— 需要时按需组合专门的库。

### 性能参考

同机（Linux Xeon 6985P-C / Go 1.27.4 / `GOMAXPROCS=2`）、同一 harness、关闭访问日志；单位 `ns/op`，括号内为 `B/op / allocs/op`：

| 场景 | mie | chi | gin | huma | fuego |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Text (GET /text)** | 227.2 (32 / 2) | 421.5 (368 / 2) | **110.1 (48 / 1)** | 不适用 | 1294.0 (680 / 19) |
| **JSONHello (GET /hello)** | 441.9 (49 / 4) | 552.4 (385 / 4) | **291.3 (33 / 3)** | 964.8 (280 / 9) | 1516.0 (641 / 18) |
| **JSONBody (POST /json)** | **1225 (49 / 4)** | 1337 (497 / 5) | 2163 (817 / 17) | 6297 (1073 / 36) | 4209 (2074 / 33) |
| **BindSources (POST /full)** | **1850 (481 / 8)** | 2150 (1130 / 11) | 2950 (1449 / 23) | 7670 (1682 / 46) | 5209 (2770 / 44) |

> 口径：`0cc0afb`（2026-12-08）10 轮交错采样中位数，chi 挂 `middleware.Recoverer`、gin 用 `ReleaseMode + Recovery()`。

纯路由匹配手写 Radix 树的 Gin 更快（Text 110.1 vs 227.2 ns），JSONHello 行 Gin 用固定 `c.JSON`、不做 `Accept` 协商与 `Vary: Accept`。

与同用 `encoding/json/v2` 且挂 recovery 的 chi 相比，mie 四场景耗时全胜（快 8%–46%）且内存字节省 57%–91%。进入真实载荷后，mie 将 POST JSON 压至与空 GET 相同的 **49 B / 4 allocs**（比裸 stdlib 少 62% 字节），BindSources 字节与分配次数双双反超裸 stdlib 且耗时统计打平。

`JSONBody` / `BindSources` 分别比 Gin 快 43% / 37%，是 Fuego 的 3.4 / 2.8 倍、Huma 的 5.1 / 4.2 倍。完整数据、stdlib 下限对照与复现命令见 [基准记录](docs/benchmark.md)。

---

## 安装与快速开始

需要 **Go 1.27.4 或更高**：

```bash
go get github.com/baagod/mie
```

新建 `main.go`：

```go
package main

import (
	"log"

	"github.com/baagod/mie"
)

type GreetIn struct {
	Name string `path:"name"`
}

type GreetOut struct {
	Message string `json:"message"`
}

func main() {
	r := mie.New()

	r.Get("/hello/{name}", func(c *mie.Ctx, in GreetIn) GreetOut {
		return GreetOut{Message: "hello " + in.Name}
	})

	log.Fatal(r.Run(":8080"))
}
```

启动后，同一个处理器按 `Accept` 自动切换返回格式：

```bash
go run main.go

# 默认返回 JSON
curl -s localhost:8080/hello/mie
# {"message":"hello mie"}

# 切换 Accept 返回 XML
curl -s -H 'Accept: application/xml' localhost:8080/hello/mie
# <GreetOut><Message>hello mie</Message></GreetOut>
```

---

## 处理器与输入绑定

注册口统一接受 `func(*mie.Ctx, IN) OUT`，行为完全由 `IN` 与 `OUT` 的类型决定：

| `IN` | `OUT` | 行为 |
| :--- | :--- | :--- |
| `struct{}` | 可编码类型 | 跳过绑定，返回值按内容协商编码 |
| 带 tag 的 struct | 可编码类型 | 先绑定输入，再编码返回值 |
| 任意 | `error` | 非 nil 错误交由 `Config.ErrorHandler` 处理 |
| 任意 | `*mie.Result[T]` | 同时携带数据与错误，有错走错误通道，无错走编码 |

### 绑定来源与优先级

位置来源只认显式 tag，按以下优先级**从低到高依次覆盖**（未标 tag 的字段不会被位置来源写入；`body` 直接按 `Content-Type` 解码整个请求体）：

| 优先级 | 来源 / tag | 说明 |
| :--- | :--- | :--- |
| 1（最低） | body | 按 `Content-Type` 解码整个请求体，默认 JSON |
| 2 | `form:"page"` | 先查 URL 查询串，未命中再查表单体 |
| 3 | `cookie:"lang"` | 请求 Cookie，同名多值按切片读 |
| 4 | `header:"Authorization"` | 请求头 |
| 5（最高） | `path:"id"` | 路由 pattern 中的 `{id}` |

后写覆盖先写的设计保证低信任来源（URL 参数）顶不掉高信任来源（HttpOnly Cookie、网关注入 Header、路由路径）：

```go
type UpdateIn struct {
	ID    int64  `path:"id"`
	Page  int    `form:"page"`
	Lang  string `cookie:"lang"`
	Title string `json:"title"` // 来自请求体 JSON
}
```

- 支持标量、`encoding.TextUnmarshaler`（如 `time.Time`、`netip.Addr`）及其指针、切片、数组；上传文件用 `*multipart.FileHeader` / `[]*multipart.FileHeader`（仅认 `form`）。
- 绑定解析失败返回 `400`；`IN` 仅允许 `T` 或 `*T`，写成 `**T` 或包含非法字段类型会在注册期直接 `panic`。

---

## 路由、分组与中间件

```go
r.Use(func(c *mie.Ctx, _ struct{}) error {
	if c.HeaderGet("Authorization") == "" {
		return mie.Status401Unauthorized()
	}
	return c.Next()
})

api := r.Group("/api")
api.Get("/users/{id}", getUser)

r.Handle("PROPFIND", "/dav/{path...}", propfind)
```

- **路由匹配**：底层直接使用标准库 `http.ServeMux`，pattern 语法（`{id}`、`{path...}`）与 `net/http` 一致。提供 `Get`、`Post`、`Put`、`Patch`、`Delete` 五个常用方法，其余动词用 `Handle`。
- **HEAD 与 OPTIONS**：`GET` 自动匹配 `HEAD`；未注册的 `OPTIONS` 返回 `405` 并带 `Allow` 头，CORS 预检可通过 `Config.NoMatchHandler` 接管。
- **中间件规则**：
  - `Use` 仅影响之后注册的路由；不调用 `c.Next()` 即短路返回。
  - **强类型 `IN` 与绑定复用**：中间件声明 `struct{}` 时匹配任意 `IN`；声明具体 `IN` 时，同层后续路由必须使用相同 `IN`（否则注册期 `panic`，防误挂），且绑定结果按类型缓存、只解一次（`*IN` 的修改对下游可见）。
  - **`Group` 快照与 `IN` 解耦**：`Group` 捕获创建时的中间件快照，但**不继承父层的 `IN` 约束**——横切强类型中间件（如公共请求头、租户参数）挂在父层，子组内路由仍可自由声明各自 `IN`；父组后续 `Use` 不影响已建子组。`Run` / `RunListen` 仅在 `*App` 上可用。

---

## 自定义上下文（TypedRouter）

通过 `WithContext` 在注册期声明强类型上下文，将数据库连接、当前用户等状态直接注入处理器签名，返回的 `*TypedRouter[P]` 支持继续 `Group`、`Use` 与多层 `WithContext` 派生：

```go
type userKey struct{}

type AppCtx struct {
	*mie.Ctx // 必须指针嵌入
	DB       *sql.DB
	User     *User
}

app := r.WithContext(func(c *mie.Ctx) *AppCtx {
	return &AppCtx{Ctx: c, DB: db, User: c.Get[*User](userKey{})}
})

api := app.Group("/api")
api.Get("/users/{id}", func(c *AppCtx, in GetUserIn) (res *mie.Result[*User]) {
	if c.User == nil {
		return res.Error(mie.Status403Forbidden())
	}
	return res.With(findUser(c.DB, in.ID))
})
```

- 工厂函数每请求最多执行一次，链上中间件与处理器共享同一实例；工厂只做组装，鉴权拦截请放在中间件里返回错误。
- 跨中间件传值用 `c.Set(key, val)` 与 `c.Get[T](key)`，建议用私有空 `struct{}` 作 key。
- `TypedRouter.Use` 支持 `func(*mie.Ctx, IN) error`（不构造自定义上下文）与 `func(P, IN) OUT`（构造后调用）两种中间件形状，其它形状注册期 `panic`。

---

## 响应与内容协商

默认内置 **JSON** 与 **XML**（未指定 `Accept` 时优先 JSON；`string` 与 `[]byte` 保持原样输出）。通过 `Config.Codecs` 可扩展更多格式或调整默认优先级：

```go
r := mie.New(mie.Config{
	Codecs: mie.Codecs{
		YAML: mie.Codec{Encode: yaml.Marshal, Decode: yaml.Unmarshal},
		// 另支持 TOML、Msgpack、Protobuf、CBOR、BSON（JSON、XML 已内置，可覆盖）
		Order: []string{mie.MIMEYAML, mie.MIMEJSON},
	},
})

r.Get("/user", func(c *mie.Ctx, _ struct{}) User {
	return User{Name: "mie"} // 默认输出 YAML
})
```

### 指定格式、状态码与空响应

```go
// 1. 数据型处理器：用 c.Out 在链尾交出返回值（不写网络，仍由框架统一编码）
r.Post("/users", func(c *mie.Ctx, in CreateIn) User {
	return c.Status(201).Header("Location", "/users/1").Out(createUser(in))
})

// 2. 类型化显式格式（Format[T, M] 别名）：一路链到底，注册期校验编码器
r.Post("/users/json", func(c *mie.Ctx, in CreateIn) (res *mie.JSON[User]) {
	return res.Meta(201).Header("Location", "/users/1").With(db.Create(in))
})
r.Get("/page", func(c *mie.Ctx, _ struct{}) (res *mie.HTML[string]) {
	return res.Header("Cache-Control", "public, max-age=60").With("<h1>hello</h1>")
})
```

- **数据、错误与成功态元数据（`Format[T, M]` / `Result[T]`）**：`Result[T]`、`JSON[T]`、`XML[T]`、`HTML[T]` 等均为 `Format[T, M]` 的类型别名，字段（`Data`、`Err`、`Status`、`Headers`）全部公开，支持字面量直接构造。链式调用推荐配合命名返回值 `(res *mie.JSON[T])`——`res` 零值为 `nil`，`With`、`Error`、`Meta`、`Header` 均支持 `nil` 自愈；`Status` 与 `Headers` 仅在无错时写入，出错自动丢弃，不污染错误响应。
- **空响应**：`OUT = error` 时 `return nil` 只提交状态码、不写 body（`struct{}` 会被编码成 `{}`）；`204` / `304` / `101` 按 HTTP 规范自动跳过 body 编码；`nil` 接口不写 body，类型化 `nil` 指针交给编码器（JSON 下为 `null`）。

---

## 错误处理

```go
r.Post("/login", func(c *mie.Ctx, in LoginIn) error {
	if in.Password != want {
		return mie.Status401Unauthorized("密码不对")
	}
	return nil
})
```

- **错误通道**：`OUT = error`（或 `Result` 携带非 nil 错误）进入 `Config.ErrorHandler`，默认原样交由框架写出；`*mie.Error` 按携带状态码写出（自定义用 `mie.NewError(422, "unprocessable")`），其它错误一律 `500`。
- **默认错误体**：固定 `text/plain; charset=utf-8` + `X-Content-Type-Options: nosniff`，内容为 `err.Error()`。需要 JSON 错误体时，在 `ErrorHandler` 里 `c.Status(...).Send(errObj)` 后返回 `nil`。
- **特殊状态**：错误状态码 `< 200` 会触发 `panic` 并由 `RecoverHandler` 转 `500`（发 `1xx` 请用 `c.W.SetStatus`）；客户端断开且无业务错误时记 `499`、不写响应。
- **panic 与 404/405**：panic 走 `Config.RecoverHandler`（响应已提交后再 panic 则中止连接，不污染半截响应）；未命中路由或方法不允许默认走 `net/http` 文本，可由 `Config.NoMatchHandler` 接管。

---

## 服务器配置与安全

### 超时与优雅关停

`Run` / `RunListen` 默认 `ReadTimeout 10s`、`WriteTimeout 15s`、`ReadHeaderTimeout 5s`、`IdleTimeout 90s`（需大于前置代理空闲超时）。收到 `SIGINT` / `SIGTERM` 后最多等待 `8s` 排空在途请求，再次触发立即退出；Hijack 出去的连接（如 WebSocket）由调用方自行管理，普通长连接（如 SSE）仍在排空范围内。

SSE / 长响应可在处理器开头清掉写超时，全局调整用 `Config.Server`：

```go
r.Get("/sse", func(c *mie.Ctx, _ struct{}) error {
	_ = c.W.SetWriteDeadline(time.Time{})
	c.Type(mie.MIMEEventStream)
	_, _ = c.W.Write([]byte("data: ping\n\n"))
	c.W.Flush()
	return nil
})
```

### 请求体上限

`Config.MaxBodyBytes` 限制非 multipart 请求体（零值 `1 MiB`，负值关闭，超限返回 `413`）。multipart 上传路由可在中间件中自行限制：

```go
r.Use(func(c *mie.Ctx, _ struct{}) error {
	const maxBody = 8 << 20
	if c.R.ContentLength > maxBody {
		return mie.Status413RequestEntityTooLarge()
	}
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, maxBody)
	return c.Next()
})
```

### 反向代理与客户端 IP

零配置时 `c.IP()` 直接返回 TCP 直连对端（默认安全，不信任何代理头）。部署在反向代理后时，通过 `Config.TrustedProxies` 按 `(Header, Proxies)` 成对声明可信网段，非法头名或非法 IP/CIDR 在启动期直接 `panic`：

```go
r := mie.New(mie.Config{
	TrustedProxies: []mie.ProxyRule{{
		Header:  "X-Forwarded-For",
		Proxies: []string{"10.0.0.0/8", "172.16.0.0/12"},
	}},
})
```

### 日志

通过 `Config.Logger` 注入 `*slog.Logger`（默认写 stderr、文本格式、`LevelTrace`）；框架自动为每个请求记一条访问日志，业务代码可用 `c.LogInfo`、`c.LogWarnf`、`c.LogError` 等。

---

## 文档与项目

- **API 稳定性**：1.0 前仍可能调整，变更见 [CHANGELOG](CHANGELOG.md)
- **设计文档**：[Handler 契约](docs/design-handler.md) · [设计决策](docs/decisions.md) · [基准记录](docs/benchmark.md)
- **测试**：`go test -race -shuffle=on -count=1 ./...`
- **许可证**：[MIT](LICENSE)
