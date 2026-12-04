# mie

[![Go Reference](https://pkg.go.dev/badge/github.com/baagod/mie.svg)](https://pkg.go.dev/github.com/baagod/mie) [![Go Version](https://img.shields.io/github/go-mod/go-version/baagod/mie)](go.mod) [![CI](https://github.com/baagod/mie/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/baagod/mie/actions/workflows/ci.yml) [![License](https://img.shields.io/github/license/baagod/mie)](LICENSE)

一个基于 `net/http` 的 Go HTTP 框架，提供更简洁的 API 设计与开发体验。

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

## 和 Gin、Echo、Chi 的差别

**处理器签名就是输入输出。** `func(c *mie.Ctx, in User) User`：输入按 tag 绑定，返回值直接编码。不用先 `ShouldBind` 再 `c.JSON`，那两步在 mie 里是同一个签名的组成部分。

**内容协商是框架职责。** 同一个处理器按 `Accept` 返回 JSON、XML，或你用 `Codecs` 注册的任意格式；`Order` 决定 `Accept: */*` 时的顺序。Gin 里要自己拿 `c.NegotiateFormat` 判断再写响应，Echo 同理。

**零第三方依赖。** `go.mod` 只有 `module` 与 `go` 两条指令。`*App` 实现 `http.Handler`，可以挂进已有的 `http.Server`、嵌进别的路由器，或用 `httptest.NewServer(app)` 直接测。Chi 只做路由，没有绑定与协商；Gin、Echo 的生态与中间件更多。

**快多少有数。** 同一 harness、同机、关访问日志；数字是 ns，括号内是 B/op 与 allocs/op：

| 场景 | mie | huma | gin | fuego |
|---|---|---|---|---|
| 空 GET | 519（17 / 2） | 1355（280 / 9） | 337（33 / 3） | 1750（641 / 18） |
| JSON body | 1994（321 / 6） | 9063（1137 / 38） | 3002（881 / 19） | 5483（2138 / 35） |
| 四种来源 | 3277（1002 / 12） | 11182（1810 / 48） | 4952（1626 / 29） | 7206（3019 / 43） |

JSON 比 huma 快 4.5 倍、比 fuego 快 2.7 倍，分配 6 次对 38 次与 35 次；纯路由 gin 更快（337 对 519）。一次性测量，方法与原始输出见 [基准记录](docs/benchmark.md)。

mie 不做的事分两类，需要时就地手写或换专门的库：

- 周边设施：ORM、模板、任务队列。
- 契约生成：参数校验、OpenAPI 生成。

## 安装

先确认工具链，需要 **Go 1.27.4 或更高**（与 `go.mod` 一致）：

```bash
go version
```

输出形如 `go version go1.27.4 windows/amd64`，低于 `1.27.4` 请先升级。

```bash
go get github.com/baagod/mie
```

## 快速开始

目标：两分钟，从空目录到一个按 `Accept` 返回 JSON 或 XML 的服务。首次要下载模块，视网络多几十秒。

### 第 1 步：建一个模块

```bash
mkdir hello && cd hello
go mod init hello
go get github.com/baagod/mie
```

预期输出：

```text
go: creating new go.mod: module hello
go: downloading github.com/baagod/mie v0.11.1
go: added github.com/baagod/mie v0.11.1
```

模块已缓存时不会出现 `downloading` 那行。版本号以 `go list -m github.com/baagod/mie` 的输出为准：模块索引可能比最新 tag 慢一拍，刚发布的版本要过一阵才能 `go get` 到。

失败分支：打印 `not found` 或 `i/o timeout` 时，检查 `go env GOPROXY` 与网络。

### 第 2 步：写一个服务

新建 `main.go`，内容如下：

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

### 第 3 步：启动服务

```bash
go run main.go
```

预期输出：没有输出，进程在前台阻塞。启动本身不打日志；每处理一个请求，stderr 会多一行 `msg=access` 访问日志。

失败分支：`bind: address already in use` 或 `Only one usage of each socket address` 表示 8080 被占用，把 `r.Run(":8080")` 换成别的端口再跑。

### 第 4 步：请求 JSON

新开一个终端：

```bash
curl -s localhost:8080/hello/mie
```

预期输出：

```text
{"message":"hello mie"}
```

### 第 5 步：换成 XML

同一个处理器，只改 `Accept`：

```bash
curl -s -H 'Accept: application/xml' localhost:8080/hello/mie
```

预期输出：

```text
<GreetOut><Message>hello mie</Message></GreetOut>
```

失败分支：`connection refused` 或 `Could not connect` 表示第 3 步的进程已经不在了，重新启动并确认端口一致。

到这里你已经有一个跑起来的 mie 服务：`path` tag 把 `{name}` 绑定进 `GreetIn`，返回值直接编码，`Accept` 决定格式。`r.Run` 阻塞到进程收到 SIGINT / SIGTERM，然后优雅关停。接下来可以看：

1. [处理器](#处理器) 与 [绑定来源](#绑定来源)
2. [错误](#错误) 与 [服务器与限制](#服务器与限制)
3. [响应](#响应)

## 处理器

Go 已经有很多成熟、且性能很好的 HTTP 框架。不过，它们大多数的处理器都只是一个简单回调。如果我们想要自动绑定输入，并通过 `return` 返回响应体时，需要在原始处理器之上包装一层。

mie 的注册口只接受一种形状：`func(*mie.Ctx, IN) OUT`。合法组合由 `IN` 和 `OUT` 决定：

| `IN` | `OUT` | 行为 |
| --- | --- | --- |
| `struct{}` | 可编码类型 | 不绑定，返回值按内容协商编码 |
| 带 tag 的 struct | 可编码类型 | 先绑定再编码，规则见下面的「绑定来源」 |
| 任意 | `error` | 绑定后把错误交给 `Config.ErrorHandler` |
| 任意 | `*mie.Result[T]` | 数据与错误一起返回，err 非 nil 走错误通道 |

不需要输入、只返回错误时，把 `IN` 写成 `struct{}`：

```go
r.Get("/hello", func(c *mie.Ctx, _ struct{}) error {
    return mie.Status400BadRequest()
})
```

### 绑定来源

位置来源只认显式 tag：`path`、`form`、`cookie`、`header` 按表的顺序依次覆盖，没有 tag 的字段不会被写。`body` 是例外：它解码整个请求体，不靠字段 tag。

| 优先级 | tag | 取值 |
| --- | --- | --- |
| 1（最低） | body | 按 `Content-Type` 解码整个请求体，默认 JSON |
| 2 | `form:"page"` | 先查 URL 查询串，未命中再查表单体 |
| 3 | `cookie:"lang"` | 请求 Cookie；同名多值按切片读 |
| 4 | `header:"Authorization"` | 请求头 |
| 5（最高） | `path:"id"` | 路由 pattern 里的 `{id}` |

后写覆盖先写：URL 参数顶不掉 HttpOnly 的会话 cookie，cookie 也顶不掉网关注入的身份头。解析失败（数字、布尔、时间）返回 400。

```go
type UpdateIn struct {
    ID   int64  `path:"id"`
    Page int    `form:"page"`
    Lang string `cookie:"lang"`

    Title string `json:"title"` // body 解码进同一个 struct，键名由 json tag 决定
}
```

字段可以是标量、实现了 `encoding.TextUnmarshaler` 的类型（`time.Time`、`netip.Addr`）、它们的指针、切片或数组；文件用 `*multipart.FileHeader` 或 `[]*multipart.FileHeader`，只认 `form`。`IN` 只能是 `T` 或 `*T`，写成 `**T` 会在注册期 panic。

### 中间件

```go
r.Use(func(c *mie.Ctx, _ struct{}) error {
    if c.HeaderGet("Authorization") == "" {
        return mie.Status401Unauthorized()
    }
    return c.Next()
})
```

- `Use` 只影响之后注册的路由；不调 `c.Next()`，链就停在这里。
- 中间件声明 `struct{}` 输入时，对所有 IN 的路由生效；一旦声明具体 IN，本层之后的路由必须用同一个 IN，否则注册期 panic。
- `Group` 取的是创建时的中间件快照：父组之后再 `Use` 不影响已建子组。

## 路由与分组

```go
api := r.Group("/api")
api.Get("/users/{id}", getUser)

r.Handle("PROPFIND", "/dav/{path...}", propfind)
```

- 五个动词 `Get`、`Post`、`Put`、`Patch`、`Delete`，其余方法用 `Handle`。
- 注册面就是标准库 `ServeMux`，pattern 语法（`{id}`、`{path...}`、方法前缀）与 `net/http` 完全一致。
- `GET` 模式同时匹配 `HEAD`，不需要单独的 `Head`。
- 未注册的 `OPTIONS` 返回 405 带 `Allow`；想让 CORS 预检接管，用 `Config.NoMatchHandler`。
- `Group` 只影响注册；`Run`、`RunListen` 只在 `App` 上。

## 自定义上下文

应用状态（DB 句柄、当前用户、租户）可以在注册期声明一次，之后处理器直接收自己的上下文类型：

```go
type userKey struct{} // 中间件用 c.Set(userKey{}, u) 写入

type AppCtx struct {
    *mie.Ctx
    DB   *sql.DB
    User *User // 由中间件写入，见 c.Set / c.Get
}

type GetUserIn struct {
    ID int64 `path:"id"`
}

app := r.WithContext(func(c *mie.Ctx) *AppCtx {
    return &AppCtx{Ctx: c, DB: db, User: c.Get[*User](userKey{})}
})

app.Get("/users/{id}", func(c *AppCtx, in GetUserIn) (res *mie.Result[*User]) {
    if c.User == nil {
        return res.Error(mie.Status403Forbidden())
    }
    return res.With(findUser(c.DB, in.ID))
})
```

- 工厂每请求最多跑一次，链上与处理器共享同一个实例；还能从 `*AppCtx` 继续 `WithContext` 派生更具体的上下文。
- 命名返回值 `res` 的零值是 nil；`res.Error(...)`、`res.With(...)` 在 nil 上会自动初始化并返回新指针，所以多分支返回时不用先 `new(mie.Result[T])`。
- 跨中间件传值用 `c.Set(key, value)` 与 `c.Get[T](key)`，要按类型取回就用 `c.Get[*User](userKey{})`，key 用私有空 struct 避免撞车。
- `AppCtx` 必须**指针嵌入** `*mie.Ctx`：值嵌入编译不过，因为 `mieCtx()` 只提升到指针。
- 工厂只做组装。要拒绝请求，在中间件里返回错误、不调 `c.Next()`。

### TypedRouter

`r.WithContext(factory)` 的返回值是 `*TypedRouter[*AppCtx]`：注册方法与 `*Router` 一致，处理器签名换成 `func(c *AppCtx, in IN) OUT`，可以继续 `Group`、`Use`、`WithContext` 派生更具体的上下文。

```go
app := r.WithContext(func(c *mie.Ctx) *AppCtx { return &AppCtx{Ctx: c, DB: db} })
api := app.Group("/api")

api.Get("/users/{id}", func(c *AppCtx, in GetUserIn) *User {
    return findUser(c.DB, in.ID)
})
```

- `Use` 的中间件有两种形状：`func(*Ctx, IN) error` 直接进链、不构造上下文，`func(P, IN) OUT` 在当前位置构造上下文再调用；其它形状注册期 panic。
- 带上下文的中间件同样要调 `c.Next()` 才会继续，`c` 上的 `Next` 由嵌入的 `*mie.Ctx` 提供。

## 响应

mie 处理器根据请求头 Accept 返回对应格式的响应体数据，**默认仅支持 JSON、XML**。

对未指定 Accept 的请求默认返回 JSON，对 `string`、`[]byte` 保持原样返回。

通过配置 `Codecs`，可统一编解码出口，并改变处理器默认返回格式：

```go
r := mie.New(mie.Config{
    Codecs: mie.Codecs{
        YAML: mie.Codec{
            Encode: yaml.Marshal,
            Decode: yaml.Unmarshal,
        },
        // 另支持 TOML、Msgpack、Protobuf、CBOR、BSON（JSON、XML 已内置，可覆盖）
        // 调整默认响应格式和请求 Accept 头通配优先级
        Order: []string{mie.MIMEYAML, mie.MIMEJSON},
    },
})

r.Get("/user", func(c *mie.Ctx, _ struct{}) User {
    return User{Name: "mie"} // 默认返回 YAML
})
```

如需指定内容类型返回（需 `Codecs` 配置已支持，`string`、`[]byte` 仍保持原样返回），使用 `c.Type(<mime>).Send(...)`：

```go
r.Get("/page", func(c *mie.Ctx, _ struct{}) error {
    return c.Type(mie.MIMEHTML).Send("<h1>hello</h1>") // 返回 HTML
})
```

或使用 `render.<Format>()` 自动设置 `Content-Type` 后返回：

```go
r.Get("/page", func(c *mie.Ctx, _ struct{}) *mie.Result[User] {
    return render.JSON(User{Name: "mie"}) // 返回 JSON
})
```

### Result：数据与错误一起返回

```go
r.Get("/users/{id}", func(c *mie.Ctx, in GetUserIn) (res *mie.Result[*User]) {
    if in.ID <= 0 {
        return res.Error(mie.Status400BadRequest("id 不合法"))
    }
    return res.With(findUser(db, in.ID))
})
```

`With` 的两个入参正好接 `(v, err)`：err 非 nil 走错误通道，否则按 data 与声明的媒体渲染。

示例用命名返回值 `res`：它的零值是 nil，`res.Error(...)` 与 `res.With(...)` 在 nil 上自愈、返回新指针，所以多分支不需要先 `new(mie.Result[T])`。

构造捷径是 `render.<Format>(v)`。一次带上数据和媒体用 `res.Data(v, mie.MIMEJSON)`；`.With` 之后改媒体用 `.As(media)`。

### 空响应与状态码

```go
// 只提交状态码，不写 body（前提 OUT = error）
return nil

// 201 + 数据
return c.Status(201).Out(user)
```

- `struct{}` 会编码成 `{}`，不是「不写」。
- 204、304、101 按 HTTP 规范不写 body，框架跳过编码。
- nil 接口值不写 body；类型化 nil 指针照常编码（JSON 下是 `null`）。

## 错误

```go
r.Get("/login", func(c *mie.Ctx, in LoginIn) error {
    if in.Password != want {
        return mie.Status401Unauthorized("密码不对")
    }
    return nil
})
```

- `OUT` 精确为 `error` 时，非 nil 返回值交给 `Config.ErrorHandler`（默认原样返回），再由框架写出；`*mie.Error` 带状态码，其它错误一律 500。自定义状态码用 `mie.NewError(422, "unprocessable")`。
- 错误响应固定 `text/plain; charset=utf-8` 加 `X-Content-Type-Options: nosniff`，body 是 `err.Error()`。要 JSON 错误体，在 `ErrorHandler` 里自己 `Send` 后返回 nil。
- 状态码小于 200（比如 1xx）会让写错误的过程 panic，由 `RecoverHandler` 接住转 500；要发 1xx 用 `c.W.SetStatus`。
- panic 走 `RecoverHandler`（默认记日志、返回 500）。响应已写出后再 panic，框架中止连接，不往半截响应里追加内容。
- 客户端断开、且处理器没返回其他错误时（`err` 为 nil 或 `context.Canceled`），框架不写错误响应，访问日志记 499；返回真实错误时照常写响应并记录该错误。
- 404 / 405 默认交给 `net/http` 的文本；配了 `Config.NoMatchHandler` 就先接管，接管时 `Content-Type` 已是 `text/plain`，要改类型自己设。

## 服务器与限制

`Run` / `RunListen` 默认 `ReadTimeout 10s`、`WriteTimeout 15s`。SSE 或长响应在处理器开头清掉本次写超时；慢上传用 `c.W.SetReadDeadline` 延长：

```go
r.Get("/sse", func(c *mie.Ctx, _ struct{}) error {
    _ = c.W.SetWriteDeadline(time.Time{})
    c.Type(mie.MIMEEventStream)
    _, _ = c.W.Write([]byte("data: ping\n\n"))
    c.W.Flush() // 每段写完都要 flush，否则会留在缓冲里
    return nil // struct{} 会被编码成 {}，空 body 要用 error
})
```

需要全局调整时用 `Config.Server`：

```go
r := mie.New(mie.Config{Server: func(s *http.Server) {
    s.ReadTimeout = 30 * time.Second
}})
```

另外 `ReadHeaderTimeout 5s`、`IdleTimeout 90s`；`IdleTimeout` 必须大于前置代理的空闲超时，否则代理会在空闲连接上先断。收到 SIGINT / SIGTERM 后最多等 8s 排空在途请求，第二次 Ctrl+C 直接退出；Hijack 出去的连接（如 WebSocket）框架不再管，SSE 走普通长连接、属于在途请求，排空期会等它。

`Config.MaxBodyBytes` 限制非 multipart 请求体，零值 1 MiB，负值关闭；超限读 body 返回 413。multipart 不受它约束，上传路由用中间件自己限：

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

反向代理后要拿真实客户端 IP，按规则声明可信网段；没配置时 `c.IP()` 直接返回直连对端：

```go
r := mie.New(mie.Config{
    TrustedProxies: []mie.ProxyRule{{
        Header:  "X-Forwarded-For",
        Proxies: []string{"10.0.0.0/8", "172.16.0.0/12"},
    }},
})
```

日志用 `Config.Logger`（`*slog.Logger`，默认 stderr 文本、`LevelTrace`）；处理器里用 `c.LogInfo`、`c.LogWarnf`、`c.LogError` 等。框架对每个请求记一条访问日志。

## 项目

- 最新发布 `v0.11.1`（2026-12-04），API 仍会随设计调整，版本到达 1.0 前不保证兼容，变更见 [CHANGELOG](CHANGELOG.md)。
- 设计文档：[Handler 契约](docs/design-handler.md)、[TypedRouter](docs/design-typed-router.md)、[客户端 IP](docs/design-ip.md)、[基准记录](docs/benchmark.md)。
- 测试：`go test -race ./...`；CI 跑 `go vet ./...` 与 `go test -race -shuffle=on -count=1 ./...`。
- 许可证：[MIT](LICENSE)。
