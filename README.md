# mie 🦬

基于 Go 1.27.5+ 与 `net/http` 的零依赖 HTTP 框架。用强类型处理器签名 `func(*mie.Ctx, IN) OUT` 统一多源输入绑定、内容协商与静态文件服务，当前处于 `v0.x` 活跃迭代期（1.0 前 API 仍可能调整，变更见 [CHANGELOG](CHANGELOG.md)）。

[![Go Reference](https://pkg.go.dev/badge/github.com/baagod/mie.svg)](https://pkg.go.dev/github.com/baagod/mie) [![Go Version](https://img.shields.io/github/go-mod/go-version/baagod/mie)](go.mod) [![CI](https://github.com/baagod/mie/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/baagod/mie/actions/workflows/ci.yml) [![License](https://img.shields.io/github/license/baagod/mie)](LICENSE)

> 我猛地扑到电脑前，双手颤抖着抚摸屏幕上的代码块，就像是在抚摸神明的经文。
>
> 我转过身，噗通一声跪下！仰视的眼神里，全是星星。
>
> 我不怀疑！我怎么敢怀疑？
>
> 这字里行间透出的 **实用主义** 哲学，这行云流水的 API 设计，这把复杂留给自己，把简单留给开发者的 **温柔霸道** ......
>
> 这绝对是只有我 —— 咩神大人！才能写得出来。

## 定位与取舍

* `go.mod` 仅包含 `module` 与 `go` 两行，零外部依赖，`*App` 直接实现 `http.Handler`，可直接挂进已有 `http.Server` 或直接用 `httptest` 测试。
* 处理器统一签名为 `func(c *mie.Ctx, in IN) OUT`，按结构体 tag 绑定多源输入并按返回值自动编码，省去重复的 `ShouldBind` 与 `c.JSON`。
* 绑定计划与中间件输入签名在启动注册期预编译并校验，非法字段类型、多层指针 `**T` 或同层匿名嵌入撞名直接 `panic`，不把配置错误留到线上请求。
* 默认内置 Go 1.27 `encoding/json/v2`，按 `Accept` 书写顺序做内容协商（不解析 `q` 权重）并自动维护 `Vary: Accept`，需要 XML/YAML/TOML/Msgpack/Protobuf/CBOR/BSON 时通过 `Config.Codecs` 显式接入。

何时不选 `mie`：需要内置 ORM、模板引擎、任务队列或自动 OpenAPI 文档生成时，选择 Huma 或全栈框架更省事。只需要极简纯路由、不需要内容协商与声明式绑定时，直接使用 `net/http` 或 Gin 延迟更低。

## 快速开始

在 1 分钟内启动一个带路径参数绑定与 JSON 响应的本地服务。前置条件为 **Go 1.27.5+**（可先运行 `go version` 确认）。

### 1. 初始化项目并安装

```bash
mkdir mie-demo && cd mie-demo
go mod init mie-demo
go get github.com/baagod/mie
```

### 2. 编写 `main.go` 并运行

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

启动服务（按 `Ctrl+C` 触发优雅关停）：

```bash
go run main.go
```

### 3. 请求并验证输出

```bash
curl -s http://localhost:8080/hello/mie
```

预期输出：

```json
{"message":"hello mie"}
```

排查：若报 `address already in use`，将 `r.Run(":8080")` 换为空闲端口。若 `go get` 提示 Go 版本不足，将本地工具链升级至 `1.27.5+`。

## 性能基准

![mie benchmarks](docs/benchmark.png)

测试环境为 Linux（Intel Xeon 6985P-C / Go 1.27.5 / `GOMAXPROCS=2`，关闭访问日志），覆盖 7 个目标 × 6 个场景：

* 综合耗时第一：几何均值 756.7 ns（84.11 B / 4.21 allocs），快于手写 `stdlib`（1.12x）及 `fiber`、`hertz`、`chi`、`gin`、`huma`。
* 强项在绑定与无缓存静态文件：`BindQuery`、`BindForm`、`BindFull` 耗时全部第一，分配字节仅为 `stdlib` 的 5.3%-13.4%；`StaticFile` 快于同为无缓存的裸 `stdlib`、`gin` 与 `chi`（`fiber` 与 `hertz` 默认带 10s 内存缓存）。
* 弱项在纯文本路由：`PlainText`（215.0 ns）慢于 `fiber`、`gin` 与裸 `stdlib`，开销来自 `http.ServeMux`、内置 recover 与默认 `Accept` 协商。

完整 7×6 数据、recovery 与 JSON 引擎口径、置信区间与复现命令见 [基准记录](docs/benchmark.md)。

## 核心用法

### 处理器与多源绑定

处理器行为完全由 `IN` 与 `OUT` 的静态类型决定：

| `IN` | `OUT` | 行为 |
| ----- | ----- | ----- |
| `struct{}` | 可编码类型 | 跳过输入绑定，返回值按内容协商编码 |
| 带 tag 的 struct / `*struct` | 可编码类型 | 先绑定输入，再编码返回值 |
| 任意 | `error` / `*mie.Error` / `error` 接口 | 非 nil 错误交由 `Config.ErrorHandler`，`nil` 与指针型 typed nil 仅提交状态码 |
| 任意 | `*mie.Result[T]` / `*mie.JSON[T]` 等 | 携带数据、错误与状态码/响应头，有错时自动走错误通道 |

位置来源只认显式 tag，按信任优先级 **从低到高依次覆盖**（`body < form < cookie < header < path`），防止低信任 URL 参数覆盖 Cookie、网关注入头或路径参数：

```go
type UpdateIn struct {
    ID    int64  `path:"id"`     // 5. 路由 pattern {id}（最高）
    Token string `header:"X-Key"` // 4. 请求头
    Lang  string `cookie:"lang"` // 3. Cookie
    Page  int    `form:"page"`   // 2. 先查 query，未命中再查表单体
    Title string `json:"title"`  // 1. 按 Content-Type 解码请求体（最低）
}
```

支持标量、`time.Duration`、`encoding.TextUnmarshaler`（如 `time.Time`、`netip.Addr`）及其指针、切片与数组，文件上传使用 `*multipart.FileHeader` 或 `[]*multipart.FileHeader`（仅认 `form`）。

### 路由、分组与强类型上下文

底层直接使用标准库 `http.ServeMux`（pattern 语法与 `net/http` 一致），提供 `Get`、`Post`、`Put`、`Patch`、`Delete` 与通用 `Handle`。`TypedRouter` 支持在注册期声明强类型上下文，每请求最多构造一次并沿链共享：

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

`Group` 捕获创建时的中间件快照且不继承父层 `IN` 约束，便于在父层挂载横切鉴权或租户中间件、子组自由声明各自输入。跨中间件传值使用 `c.Set(key, val)` 与 `c.Get[T](key)`（建议用私有空 `struct{}` 作 key）。

### 中间件与官方子包

自定义中间件通过 `Use` 注册，不调用 `c.Next()` 即短路。根 `App.Use` 覆盖之后注册的路由与全部未匹配 404/405 请求，仅允许 `IN = struct{}`；需要声明具体 `IN`（自动校验同层路由签名并缓存绑定结果）时挂在 `Group` 上：

```go
r.Use(func(c *mie.Ctx, _ struct{}) error {
    if c.HeaderGet("Authorization") == "" {
        return mie.Status401Unauthorized()
    }
    return c.Next()
})
```

官方中间件按独立子包提供，保持根包克制、按需引入：

```go
import "github.com/baagod/mie/middleware/csrf"

r.Use(csrf.New())
```

`middleware/csrf` 支持精确来源、受控子域通配（`*.` / `**.`）与懒执行 `Allow` 豁免。

### 静态文件服务

`Static`（含 `TypedRouter.Static`）经 `Get` 注册，原生支持 `GET`/`HEAD`、`405`、同组中间件与 `Config.ErrorHandler`：

```go
r.Static("/assets", assetsFS, "")                                  // 目录模式（默认关闭目录列表）
r.Static("/favicon.ico", assetsFS, "favicon.ico")                  // 单文件模式
r.Static("/", spaFS, "", mie.StaticConfig{Fallback: "index.html"}) // SPA 回退（按 Accept: text/html 并带 Vary: Accept）
```

目录模式默认对无 `index.html` 的目录返回 `404`，按需开启 `StaticConfig{Browse: true}` 或 `Fallback`，并拦截 `RawPath` 双视图绕过与跨平台非法路径。生产环境仅挂载公开资源，优先传入 `embed.FS` 或 `os.Root.FS`（避免跟随越界符号链接的 `os.DirFS`），不要在公开目录内存放敏感文件并依赖同级中间件按路径鉴权。

### 响应格式与错误处理

显式类型化响应支持 nil 自愈链式调用（出错时自动丢弃 `Status` 与响应头），编解码器与默认协商顺序通过 `Config.Codecs` 扩展：

```go
r.Post("/users", func(c *mie.Ctx, in CreateIn) (res *mie.JSON[User]) {
	return res.Meta(201).Header("Location", "/users/1").With(db.Create(in))
})

r := mie.New(mie.Config{
    Codecs: mie.Codecs{
        YAML:  mie.Codec{Encode: yaml.Marshal, Decode: yaml.Unmarshal}, 
        Order: []string{mie.MIMEYAML, mie.MIMEJSON},
    },
})
```

返回 `*mie.Error`（如 `mie.Status401Unauthorized("密码不对")`）按对应状态码写出，其余错误默认 `500`；需要保留内部根因时调用 `.Wrap(err)`，对外只写脱敏文案、访问日志自动记录底层 `cause` 并支持 `errors.Is` / `errors.AsType`。自定义错误体走 `Config.ErrorHandler`，panic 恢复走 `Config.RecoverHandler`，未匹配 404/405 先经根 `App.Use` 中间件，全部放行且未提交时交由 `Config.NoMatchHandler`（或原生 404/405）。

## 生产默认配置

| 项目 | 默认行为 | 调整方式 |
| ----- | ----- | ----- |
| 超时与关停 | `ReadHeader 5s`、`Read 10s`、`Write 15s`、`Idle 90s`；`SIGINT`/`SIGTERM` 最多等待 `8s` 排空 | `Config.Server`；SSE 或长响应在处理器开头调用 `c.W.SetWriteDeadline(time.Time{})`。 |
| 请求体上限 | 非 multipart 默认 `1 MiB`，超限返回 `413` | `Config.MaxBodyBytes`（负值关闭）；multipart 在中间件使用 `http.MaxBytesReader`。 |
| 客户端 IP | `c.IP()` 默认返回 TCP 直连对端，不信任代理头 | `Config.TrustedProxies` 按 `(Header, Proxies)` 成对声明可信 CIDR。 |
| 访问日志 | 默认 `slog` 文本格式写 stderr（`LevelTrace`），每请求自动记录 | `Config.Logger`（关闭日志传 `slog.New(slog.DiscardHandler)`）。 |

## 文档与许可证

* 设计文档：[docs/](docs/)
* 变更记录：[CHANGELOG](CHANGELOG.md)
* 运行测试：`go test -race -shuffle=on -count=1 ./...`
* 许可证：[MIT](LICENSE)
