# mie 🦬

基于 Go 1.27.5+ 与 `net/http` 的零依赖、零 `unsafe` HTTP 框架：用强类型处理器签名 `func(*mie.Ctx, IN) OUT` 统一多源输入绑定、内容协商与静态文件服务。当前处于 `v0.x` 活跃迭代期（1.0 前 API 仍可能调整，变更见 [CHANGELOG](CHANGELOG.md)）。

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

## 为什么选 mie（以及何时不选）

* **零依赖、零 `unsafe`**：`go.mod` 只有 `module` 与 `go` 两行；`*App` 实现 `http.Handler`，可直接挂进已有 `http.Server` 或用 `httptest` 测试。
* **签名即契约**：处理器统一为 `func(c *mie.Ctx, in IN) OUT`，按结构体 tag 声明式绑定多源输入、按返回值直接编码，省去重复的 `ShouldBind` 与 `c.JSON`。
* **注册期暴露错误**：启动时预编译绑定计划并校验非法字段类型、多层指针、同层匿名嵌入撞名与中间件输入签名，把本会留到线上请求的绑定错误提前到注册期 `panic`。
* **内置内容协商**：默认内置 Go 1.27 `encoding/json/v2`，可通过 `Config.Codecs` 显式接入 XML/YAML/TOML/Msgpack/Protobuf/CBOR/BSON，按 `Accept` 书写顺序匹配格式（不解析 `q` 权重）并自动维护 `Vary: Accept`。
* **何时不选 `mie`**：需要内置 ORM、模板引擎、任务队列或自动 OpenAPI 文档生成，选 Huma 或全栈框架更省事；只需要极简纯路由、不需要内容协商与声明式绑定，直接用 `net/http` 或 Gin 延迟更低。

## 快速开始

目标：在 1 分钟内启动一个带路径参数绑定与 JSON 响应的本地服务。

前置条件：安装 **Go 1.27.5 或更高版本**，运行以下命令确认工具链版本：

```bash
go version
```

### 1. 创建项目并安装 `mie`

```bash
mkdir mie-demo && cd mie-demo
go mod init mie-demo
go get github.com/baagod/mie
```

### 2. 写入 `main.go` 并启动服务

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

	if err := r.Run(":8080"); err != nil {
		log.Fatal(err)
	}
}
```

启动服务（按 `Ctrl+C` 可触发优雅关停）：

```bash
go run main.go
```

### 3. 请求接口验证输出

另开一个终端发送请求：

```bash
curl -s http://localhost:8080/hello/mie
```

预期返回：

```json
{"message":"hello mie"}
```

排查：若报 `address already in use`，将 `r.Run(":8080")` 换成空闲端口；若 `go get` 报 Go 版本不满足，升级本地 Go 工具链至 `1.27.5+`。

## 性能对比

![mie benchmarks](docs/benchmark.png)

Linux（Intel Xeon 6985P-C / Go 1.27.5 / `GOMAXPROCS=2`），7 个目标（`mie`、手写 `stdlib`、`fiber`、`hertz`、`chi`、`gin`、`huma`）× 6 个场景，关闭访问日志：

* **综合耗时第一**：几何均值 **756.7 ns（84.11B / 4.21）**，快于手写 `stdlib`（1.12x）、`fiber`（1.18x）、`hertz`（1.28x）、`chi`（1.60x）、`gin`（2.72x）与 5 场景 `huma*`（3.21x）。
* **多源绑定与无缓存静态文件反超裸标准库**：`BindQuery`、`BindForm`、`BindFull` 耗时全部第一，内存字节仅为手写 `stdlib` 的 5.3%-13.4%；`JSONBody`（1.357 µs / 97 B）分配字节全组最低；`StaticFile`（1096.0 ns / 219 B）快于裸 `stdlib`（1263.5 ns）、`gin`（1372.5 ns）与 `chi`（1542.0 ns），慢于默认带 10s 内存缓存的 `fiber`/`hertz`。
* **纯文本路由不占优**：`PlainText`（215.0 ns）慢于 `fiber`（90.5 ns）、`gin`（100.2 ns）与裸 `stdlib`（101.4 ns），开销来自 `http.ServeMux`、内置不可关 recover 与默认 `Accept` 协商。

完整 7×6 数据表、缓存与 recovery 口径、95% 置信区间与复现命令见 [基准记录](docs/benchmark.md)。

## 处理器与多源绑定

处理器行为完全由 `IN` 与 `OUT` 的静态类型决定：

| `IN` | `OUT` | 行为 |
| ----- | ----- | ----- |
| `struct{}` | 其他可编码类型 | 跳过绑定，返回值按内容协商编码 |
| 带 tag 的 struct / `*struct` | 其他可编码类型 | 先按来源绑定输入，再编码返回值 |
| 任意 | `error` / `*mie.Error` / 实现 `error` 的接口 | 非 nil 错误交给 `Config.ErrorHandler`，`nil` 与指针型错误的类型化 nil 仅提交状态码 |
| 任意 | `*mie.Result[T]` / `*mie.JSON[T]` 等 | 携带数据、错误与成功态状态码/头，有错走错误通道 |

`*mie.Error` 与实现 `error` 的接口走错误通道；实现了 `error` 的具体类型仍按数据编码。

位置来源只认显式 tag，按信任优先级 **从低到高依次覆盖**（`body < form < cookie < header < path`），防止低信任 URL 参数覆盖高信任 Cookie、网关注入头或路由路径：

```go
type UpdateIn struct {
	ID    int64  `path:"id"`     // 5. 路由 pattern {id}（最高）
	Token string `header:"X-Key"` // 4. 请求头
	Lang  string `cookie:"lang"` // 3. Cookie
	Page  int    `form:"page"`   // 2. 先查 query，未命中再查表单体
	Title string `json:"title"`  // 1. 按 Content-Type 解码请求体（最低）
}
```

支持标量、`time.Duration`、`encoding.TextUnmarshaler`（如 `time.Time`、`netip.Addr`）及其指针/切片/数组；只要结构体直接或经匿名值嵌入含有零值为 nil、且实现 `TextUnmarshaler` 的匿名指针或接口字段，整个类型就在注册期被拒绝，即使外层自行重写了 `UnmarshalText`（自定义包装请改用具名字段）。上传文件用 `*multipart.FileHeader` / `[]*multipart.FileHeader`（仅认 `form`）。非法字段类型、多层指针 `**T` 或同层匿名嵌入撞名在注册期直接 `panic`。

## 路由、中间件与静态文件

底层直接使用标准库 `http.ServeMux`（路径 pattern 语法与 `net/http` 一致），提供 `Get`、`Post`、`Put`、`Patch`、`Delete`、通用 `Handle` 及静态文件/目录路由 `Static`。

```go
// 中间件：不调 c.Next() 即短路；声明具体 IN 时自动校验同层路由签名并缓存绑定结果
r.Use(func(c *mie.Ctx, _ struct{}) error {
	if c.HeaderGet("Authorization") == "" {
		return mie.Status401Unauthorized()
	}
	return c.Next()
})

// TypedRouter：注册期声明强类型上下文，每请求最多构造一次并沿链共享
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

// 静态文件与目录：仅挂载公开资源，推荐传入 embed.FS 或 os.Root.FS
r.Static("/assets", assetsFS, "")                                  // 目录模式（默认关闭目录列表）
r.Static("/favicon.ico", assetsFS, "favicon.ico")                  // 单文件模式
r.Static("/", spaFS, "", mie.StaticConfig{Fallback: "index.html"}) // SPA 回退（按 Accept: text/html 并带 Vary: Accept）
```

* `Group` 捕获创建时的中间件快照，且不继承父层 `IN` 约束，便于在父层挂载横切鉴权/租户中间件、子组自由声明各自 `IN`。
* 跨中间件传值用 `c.Set(key, val)` 与 `c.Get[T](key)`，建议用私有空 `struct{}` 作 key。
* `Static`（含 `TypedRouter.Static`）经 `Get` 注册，原生支持 `GET`/`HEAD`、`405`、同组中间件与 `ErrorHandler` 统一错误处理；目录模式默认对无 `index.html` 的目录返回 `404`，按需通过 `StaticConfig{Browse: true}` 开启目录列表或配置 `Fallback` 开启 SPA 回退，同时拦截 `RawPath` 双视图绕过并将跨平台非法路径归一为 `404`/回退。
* 生产环境仅向 `Static` 挂载公开资源，优先传入 `embed.FS` 或 `os.Root.FS`（避免会跟随越界符号链接的 `os.DirFS`）；`os.Root.FS` 只防越界逃逸、不提供目录内鉴权隔离，勿在目录内存放敏感文件并依赖同级中间件鉴权（大小写不敏感、Windows 尾随点/空格与 8.3 短文件名、macOS Unicode 归一化等文件系统别名均可绕过路径匹配）。

## 响应格式与错误处理

```go
// 1. 显式类型化格式（Format[T, M] 别名）：支持 nil 自愈链式调用，出错时自动丢弃 Status/Headers
r.Post("/users", func(c *mie.Ctx, in CreateIn) (res *mie.JSON[User]) {
	return res.Meta(201).Header("Location", "/users/1").With(db.Create(in))
})

// 2. 扩展编解码器或调整默认协商顺序
r := mie.New(mie.Config{
	Codecs: mie.Codecs{
		YAML:  mie.Codec{Encode: yaml.Marshal, Decode: yaml.Unmarshal},
		Order: []string{mie.MIMEYAML, mie.MIMEJSON},
	},
})
```

* 错误返回 `*mie.Error`（如 `mie.Status401Unauthorized("密码不对")`、`mie.NewError(422, "invalid")`）按对应状态码写出，其余错误默认 `500`。默认错误体为 `text/plain; charset=utf-8` + `nosniff`，自定义 JSON 错误体可在 `Config.ErrorHandler` 中写出后返回 `nil`。
* 需要保留内部根因时调用 `.Wrap(err)`（如 `mie.Status503ServiceUnavailable("服务繁忙").Wrap(err)`）：直接返回时响应体只写 `Text`，访问日志自动记录底层 `cause`，且支持 `errors.Is` 与 `errors.AsType` 穿透。
* 内置不可关闭的 panic 恢复（走 `Config.RecoverHandler`），404/405 接管走 `Config.NoMatchHandler`。

## 生产默认配置

| 项目 | 默认行为 | 调整方式 |
| ----- | ----- | ----- |
| 超时与关停 | `ReadHeader 5s`、`Read 10s`、`Write 15s`、`Idle 90s`；`SIGINT`/`SIGTERM` 最多等待 `8s` 排空 | `Config.Server`；SSE/长响应在处理器开头 `c.W.SetWriteDeadline(time.Time{})` |
| 请求体上限 | 非 multipart 默认 `1 MiB`，超限返回 `413` | `Config.MaxBodyBytes`（负值关闭）；multipart 在中间件用 `http.MaxBytesReader` |
| 客户端 IP | `c.IP()` 默认返回 TCP 直连对端，不信任任何代理头 | `Config.TrustedProxies` 按 `(Header, Proxies)` 成对声明可信 CIDR |
| 访问日志 | 默认 `slog` 文本格式写 stderr（`LevelTrace`），每请求自动记一条访问日志 | `Config.Logger`（关闭日志传 `slog.New(slog.DiscardHandler)`） |

## 文档、测试与许可证

* **设计文档**：[Handler 契约](docs/design-handler.md) · [绑定层设计](docs/design-bind.md) · [错误处理设计](docs/design-error.md) · [客户端 IP 设计](docs/design-ip.md) · [设计决策](docs/decisions.md) · [基准记录](docs/benchmark.md)
* **变更记录**：[CHANGELOG](CHANGELOG.md)
* **运行测试**：`go test -race -shuffle=on -count=1 ./...`
* **许可证**：[MIT](LICENSE)
