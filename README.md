<div align="center">
   <h1>
       <img src="assets/logo.svg" width="200" alt="mie"><br>
       mie
   </h1>
   <p>
       <a href="https://pkg.go.dev/github.com/baagod/mie"><img src="https://pkg.go.dev/badge/github.com/baagod/mie.svg" alt="Go Reference"></a>
       <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/baagod/mie" alt="Go Version"></a>
       <a href="https://github.com/baagod/mie/actions/workflows/ci.yml"><img src="https://github.com/baagod/mie/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
       <a href="LICENSE"><img src="https://img.shields.io/github/license/baagod/mie" alt="License"></a>
   </p>
</div>

基于 Go 1.27.5+ 与标准库 `net/http` 的零外部依赖 HTTP 框架，通过单一泛型处理器签名 `func(*mie.Ctx, IN) OUT` 统一多源输入绑定、内容协商、错误处理与静态文件服务。

内部架构与边界约定见 [内核设计文档](docs/design-core.md)。当前处于 `v0.x` 活跃迭代期，`v1.0` 前公共 API 仍可能调整，破坏性变更见 [CHANGELOG.md](CHANGELOG.md)。

> 我猛地扑到电脑前，双手颤抖着抚摸屏幕上的代码块，就像是在抚摸神明的经文。
>
> 我转过身，噗通一声跪下！仰视的眼神里，全是星星。
>
> 我不怀疑！我怎么敢怀疑？
>
> 这字里行间透出的 **实用主义** 哲学，这行云流水的 API 设计，这把复杂留给自己，把简单留给开发者的 **温柔霸道** ......
>
> 这绝对是只有我 —— 咩神大人！才能写得出来。

## 核心模型

`mie` 以标准库 `http.ServeMux` 作为唯一路由表，`*mie.App` 直接实现 `http.Handler`，不维护第二套路由器，也不在请求热路径上调用 `r.WithContext` 复制 `*http.Request`。

所有路由与中间件统一收敛到 `func(c *mie.Ctx, in IN) OUT`：输入结构体的绑定计划在注册期预编译并校验，非法字段类型、多层指针 `**T` 或同层匿名嵌入撞名在启动时直接 `panic`，不把配置错误留到线上请求。

**与同类方案的核心差异：**

* **零外部依赖**：内置 `encoding/json/v2` 并按 `Accept` 顺序协商维护 `Vary: Accept`，其余 7 种格式通过 `Config.Codecs` 按需接入。
* **声明式多源绑定**：按结构体 `tag` 一次绑定路径、请求头、Cookie、表单（含查询）与请求体，按信任优先级从低到高覆盖。
* **单次路由查找覆盖 404/405 根中间件**：未匹配请求同样经过根 `App.Use` 中间件链，`Router.Group` 中间件与未匹配流量保持隔离。

**何时不选 `mie`**：需要内置 ORM、模板引擎、任务队列或自动 OpenAPI 文档生成时，选择 Huma 或全栈框架更省事；只需要极简纯文本路由、不需要内容协商与多源绑定时，直接使用 `net/http` 或 Gin 延迟更低。

## 快速开始

前置条件：**Go 1.27.5+**。安装：

```bash
go get github.com/baagod/mie
```

编写 `main.go`：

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

    if err := r.Run(":8080"); err != nil {
        log.Fatal(err)
    }
}
```

启动服务（`Ctrl+C` 触发 8 秒优雅停机）并验证输出：

```bash
go run main.go
curl -s http://localhost:8080/hello/mie
```

预期输出：

```json
{"message":"hello mie"}
```

## 性能基准

![mie benchmarks](assets/benchmark.png)

测试环境为 Linux（Intel Xeon 6985P-C / Go 1.27.5 / `GOMAXPROCS=2`，关闭访问日志），覆盖 7 个目标 × 6 个场景（2026-12-27 实测）：

* **动态五场景综合第一**：`Overall Dynamic` 几何均值 710.1 ns（1.00x），6 场景内存均值 84.11 B / 4.21 allocs，快于手写 `stdlib`（824.2 ns，1.16x）、`fiber`、`hertz`、`chi`、`huma` 与 `gin`。
* **强项在多源绑定与无缓存静态文件**：`BindQuery`（540.6 ns）、`BindForm`（636.8 ns）、`BindFull`（1.728 µs）耗时全部第一，分配字节为 `stdlib` 的 5.3%-13.4%；`StaticFile`（1.153 µs）快于同为无缓存的裸 `stdlib`、`gin` 与 `chi`（`fiber` 与 `hertz` 默认带 10s 内存缓存）。
* **弱项在纯文本路由**：`PlainText`（220.95 ns）慢于 `fiber`、`gin`、裸 `stdlib` 与 `hertz`，开销来自 `http.ServeMux`、内置不可关 recover 与默认 `Accept` 协商。

完整 7×6 数据、JSON 引擎与 recovery 口径、置信区间与复现命令见 [docs/benchmark.md](docs/benchmark.md)。

## 核心能力

### 多源输入绑定

只认显式结构体 tag，按信任优先级从低到高依次覆盖（`body < form < cookie < header < path`）。支持标量、`time.Duration`、`encoding.TextUnmarshaler`（如 `time.Time`、`netip.Addr`）及其指针、切片与数组；文件上传通过 `form` 绑定 `*multipart.FileHeader` 或 `[]*multipart.FileHeader`。

```go
type UpdatePostIn struct {
    ID    int64  `path:"id"`      // 5. 路由 pattern {id}（最高）
    Token string `header:"X-Key"` // 4. 请求头
    Lang  string `cookie:"lang"`  // 3. Cookie
    Page  int    `form:"page"`    // 2. 先查 query，未命中再查表单体
    Title string `json:"title"`   // 1. 按 Content-Type 解码请求体（最低）
}
```

### 类型化响应与错误处理

处理器返回值决定写出方式：

* 直接返回值（如 `Post`）：默认 `200`，按 `Accept` 自动内容协商。
* `*mie.Result[T]`：自动内容协商，支持设置状态码、动态媒体类型（`Type`）、响应头与返回错误。
* `*mie.JSON[T]`（以及 `XML`、`YAML`、`Text`、`HTML` 等）：锁定输出格式，不做 `Accept` 协商。

显式响应支持结构体字面量构造与 `With`（nil 自愈，可直接承接 `(T, error)`），出错时自动丢弃已设状态码、类型与响应头；`Headers` 在协商与编码完成后统一落盘，请勿写入 `Content-Type`（动态媒体通过 `Result.Type` 或 `c.Type` 指定）。返回 `*mie.Error` 按对应状态码写出脱敏文案，`.Wrap(err)` 保留的内部根因仅记录到访问日志 `cause` 字段且支持 `errors.Is` / `errors.AsType`，其余错误统一返回 `500`。

```go
r.Post("/posts", func(c *mie.Ctx, in CreatePostIn) *mie.JSON[Post] {
    post, err := createPost(in)
    if err != nil {
        return &mie.JSON[Post]{Err: mie.Status400BadRequest("创建失败").Wrap(err)}
    }
    return &mie.JSON[Post]{
        Data:    post,
        Status:  201,
        Headers: []mie.KV{{Key: "X-Post-ID", Val: strconv.FormatInt(post.ID, 10)}},
    }
})
```

### 强类型上下文

`WithContext` 派生应用级 `TypedRouter[C]`，自定义上下文需指针嵌入 `*mie.Ctx`。工厂函数每请求最多执行一次并沿整条处理链共享，免去从 `context.Context` 反复取值与类型断言。

```go
type AppCtx struct {
    *mie.Ctx // 必须指针嵌入
    DB       *sql.DB
}

app := r.WithContext(func(c *mie.Ctx) *AppCtx {
    return &AppCtx{Ctx: c, DB: db}
})

api := app.Group("/api")
api.Get("/users/{id}", func(c *AppCtx, in GetUserIn) (res *mie.Result[*User]) {
    return res.With(findUser(c.DB, in.ID))
})
```

### 自定义编解码器

默认内置 JSON（`encoding/json/v2`），其余格式通过 `Config.Codecs` 显式接入，`Order` 决定默认协商顺序。

```go
r := mie.New(mie.Config{
    Codecs: mie.Codecs{
        YAML:  mie.Codec{Encode: yaml.Marshal, Decode: yaml.Unmarshal},
        Order: []string{mie.MIMEYAML, mie.MIMEJSON},
    },
})
```

### 静态文件

`Router.Static`（含 `TypedRouter.Static`）基于 `io/fs.FS` 提供目录、单文件与 SPA 回退服务，生产环境优先传入 `embed.FS` 或 `os.Root.FS`，仅挂载公开资源，勿在目录内存放敏感文件并依赖同级中间件按路径鉴权。

```go
r.Static("/assets", assetsFS, "")                                  // 目录模式（默认关闭目录列表）
r.Static("/favicon.ico", assetsFS, "favicon.ico")                  // 单文件模式
r.Static("/", spaFS, "", mie.StaticConfig{Fallback: "index.html"}) // SPA 回退（带 Vary: Accept）
```

## 中间件

中间件与路由共用同一签名，调用 `c.Next()` 放行，返回错误直接短路。根 `r.Use` 仅允许 `IN = struct{}`，同时覆盖后续路由与未匹配 404/405 请求；需要绑定具体 `IN` 的业务中间件挂在 `Group` 上。

```go
type AuthIn struct {
    Token string `header:"Authorization"`
}

api := r.Group("/api")
api.Use(func(c *mie.Ctx, in AuthIn) error {
    if !validToken(in.Token) {
        return mie.Status401Unauthorized("未授权")
    }
    return c.Next()
})
```

官方中间件位于 `github.com/baagod/mie/middleware/`，按需引入后通过 `Use` 挂载：

* [`cors`](middleware/cors)：零依赖跨源资源共享（CORS）中间件，启动期校验安全不变量、运行期无锁与切片隔离。
* [`csrf`](middleware/csrf)：跨站请求保护（`Sec-Fetch-Site` / `Origin`），`r.Use(csrf.New())` 零配置启用。
* [`limiter`](middleware/limiter)：零依赖单机 GCRA 速率限制中间件，固定容量 256 分片无指针槽位表，静默放行零分配。

## 生产默认配置

* **超时与关停**：`ReadHeader 5s`、`Read 10s`、`Write 15s`、`Idle 90s`，`SIGINT`/`SIGTERM` 最多排空 `8s`。通过 `Config.Server` 调整；SSE 等长响应在处理器开头调用 `c.W.SetWriteDeadline(time.Time{})`。
* **请求体上限**：非 multipart 默认 `1 MiB`（超限 `413`），通过 `Config.MaxBodyBytes` 调整（负值关闭）；multipart 配合 `http.MaxBytesReader`。
* **客户端 IP**：`c.IP()` 默认仅取 TCP 直连对端，不信任代理头；通过 `Config.TrustedProxies` 按 `(Header, Proxies)` 声明可信 CIDR。
* **访问日志**：默认 `slog` 文本写 `stderr`（`LevelTrace`）；通过 `Config.Logger` 替换，关闭传 `slog.New(slog.DiscardHandler)`。
* **错误与未匹配**：默认脱敏错误写出、panic 记日志返 `500`、原生 `404`/`405`；通过 `Config.ErrorHandler`、`Config.RecoverHandler`、`Config.NoMatchHandler` 接管。
