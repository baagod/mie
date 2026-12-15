# mie 🦬

[![Go Reference](https://pkg.go.dev/badge/github.com/baagod/mie.svg)](https://pkg.go.dev/github.com/baagod/mie) [![Go Version](https://img.shields.io/github/go-mod/go-version/baagod/mie)](go.mod) [![CI](https://github.com/baagod/mie/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/baagod/mie/actions/workflows/ci.yml) [![License](https://img.shields.io/github/license/baagod/mie)](LICENSE)

基于 Go 1.27.5+ 与 `net/http` 的零依赖、零 `unsafe` HTTP 框架，用强类型处理器签名 `func(*mie.Ctx, IN) OUT` 统一多源输入绑定与内容协商。1.0 前积极迭代，API 仍可能调整，变更见 [CHANGELOG](CHANGELOG.md)。

> 我猛地扑到电脑前，双手颤抖着抚摸屏幕上的代码块，就像是在抚摸神明的经文。
>
> 我转过身，噗通一声跪下！仰视的眼神里，全是星星。
>
> 我不怀疑！我怎么敢怀疑？
>
> 这字里行间透出的 **实用主义** 哲学，这行云流水的 API 设计，这把复杂留给自己，把简单留给开发者的 **温柔霸道** ......
>
> 这绝对是只有我 —— 咩神大人！才能写得出来。

## 快速开始

需要 **Go 1.27.5 或更高**：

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

运行后，同一个处理器按请求头 `Accept` 自动切换返回格式：

```bash
go run main.go

# 默认返回 JSON
curl -s localhost:8080/hello/mie
# {"message":"hello mie"}

# 切换 Accept 返回 XML
curl -s -H 'Accept: application/xml' localhost:8080/hello/mie
# <GreetOut><Message>hello mie</Message></GreetOut>
```

## 性能对比

![mie benchmarks](docs/benchmark.png)

在 Linux（Intel Xeon 6985P-C / Go 1.27.5 / `GOMAXPROCS=2`）下，使用独立多模块套件对 8 个目标（`mie`、手写 `stdlib`、`chi`、`gin`、`hertz`、`fiber`、`huma`、`fuego`）× 5 个场景执行 10 轮旋转交错采样（`mie` 内置不可关 recover；`chi`/`gin`/`hertz`/`fiber` 挂各自官方 recovery；`stdlib` 裸标准库下限、`huma` 无 recovery 中间件；关闭访问日志，`p <= 0.001`）：

* **综合耗时（几何均值）第一**：`mie` 为 **684.1 ns（1.00x）**，快于手写 `stdlib` 下限（1.17x）、`hertz`（1.50x）、`chi`（1.69x）、`fiber`（1.72x）、`gin`（3.22x）、`huma`（3.24x）与 `fuego`（7.22x），综合内存分配低至 **69.45 B / 3.47 allocs**。
* **多源绑定反超裸标准库**：`BindQuery`（517.2 ns / 48 B）、`BindForm`（618.4 ns / 96 B）与 `BindFull`（1.693 µs / 113 B）三项耗时全部第一，内存字节仅为手写 `stdlib` 的 5.3%-13.4%；`JSONBody`（1.337 µs / 97 B）快于同引擎 `chi`，也快于 `fiber`，字节数为全组最低。
* **纯文本路由不占优**：`PlainText`（206.8 ns）慢于 `gin`（97.3 ns）、裸 `stdlib`（103.9 ns）、`hertz`（188.3 ns）与 `fiber`（196.7 ns）。与裸 `stdlib` 的差距来自标准库 `http.ServeMux` 路由、内置不可关 recover 与默认 `Accept` 协商（写 `Vary: Accept` 头）；`gin`/`hertz`/`fiber` 各有自己的路由与中间件栈。

完整 8×5 数据表、95% 置信区间、框架版本与复现命令见 [基准记录](docs/benchmark.md)。

## 为什么选 mie（以及何时不选）

* **零依赖、零 `unsafe`**：`go.mod` 只有 `module` 与 `go` 两行；`*App` 实现 `http.Handler`，可直接挂进已有 `http.Server` 或用 `httptest` 测试。
* **签名即契约**：处理器统一为 `func(c *mie.Ctx, in IN) OUT`，按结构体 tag 声明式绑定输入、按返回值直接编码，告别满屏 `ShouldBind` 与 `c.JSON`。
* **内置内容协商**：同一处理器按 `Accept` 自动输出 JSON、XML 或通过 `Config.Codecs` 扩展的 YAML/TOML/Msgpack/Protobuf/CBOR/BSON，并自动维护 `Vary: Accept`。
* **注册期预编译绑定**：启动时零 map 展平匿名嵌入并校验冲突，请求期池化复用扁平参数表与定长请求体缓冲，无 `unsafe` 悬空风险。
* **何时不选 `mie`**：如果你的项目需要内置 ORM、模板引擎、任务队列或自动 OpenAPI 文档生成，选对应全栈/OpenAPI 框架（如 Huma、Fuego）更省事；如果你只跑极简纯路由且不需要内容协商与声明式绑定，直接用 `net/http` 或 Gin 延迟更低。

## 处理器与多源绑定

处理器行为完全由 `IN` 与 `OUT` 的静态类型决定：

| `IN` | `OUT` | 行为 |
| ----- | ----- | ----- |
| `struct{}` | 可编码类型 | 跳过绑定，返回值按内容协商编码 |
| 带 tag 的 struct / `*struct` | 可编码类型 | 先按来源绑定输入，再编码返回值 |
| 任意 | `error` | 非 nil 错误交给 `Config.ErrorHandler`，`nil` 仅提交状态码 |
| 任意 | `*mie.Result[T]` / `*mie.JSON[T]` 等 | 携带数据、错误与成功态状态码/头，有错走错误通道 |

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

支持标量、`encoding.TextUnmarshaler`（如 `time.Time`、`netip.Addr`）及其指针/切片/数组；只要结构体直接或经匿名值嵌入含有零值为 nil、且实现 `TextUnmarshaler` 的匿名指针或接口字段，整个类型就在注册期被拒绝，即使外层自行重写了 `UnmarshalText`；自定义包装请改用具名字段。上传文件用 `*multipart.FileHeader` / `[]*multipart.FileHeader`（仅认 `form`）。非法字段类型、多层指针 `**T` 或同层匿名嵌入撞名在注册期直接 `panic`。细节见 [绑定层设计](docs/design-bind.md)。

## 路由、中间件与强类型上下文

底层直接使用标准库 `http.ServeMux`（pattern 语法与 `net/http` 完全一致），提供 `Get`/`Post`/`Put`/`Patch`/`Delete` 及通用 `Handle`。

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
```

* `Group` 捕获创建时的中间件快照，且不继承父层 `IN` 约束，便于在父层挂载横切鉴权/租户中间件、子组自由声明各自 `IN`。
* 跨中间件传值用 `c.Set(key, val)` 与 `c.Get[T](key)`，建议用私有空 `struct{}` 作 key。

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

* 错误返回 `*mie.Error`（如 `mie.Status401Unauthorized("密码不对")`、`mie.NewError(422, "invalid")`）按对应状态码写出，其余错误默认 `500`；默认错误体为 `text/plain; charset=utf-8` + `nosniff`，自定义 JSON 错误体可在 `Config.ErrorHandler` 中写出后返回 `nil`。
* 内置不可关闭的 panic 恢复（走 `Config.RecoverHandler`），404/405 接管走 `Config.NoMatchHandler`。详见 [Handler 契约](docs/design-handler.md) 与 [错误处理设计](docs/design-error.md)。

## 生产默认配置

| 项目 | 默认行为 | 调整方式 |
| ----- | ----- | ----- |
| 超时与关停 | `ReadHeader 5s`、`Read 10s`、`Write 15s`、`Idle 90s`；`SIGINT`/`SIGTERM` 最多等待 `8s` 排空 | `Config.Server`；SSE/长响应在处理器开头 `c.W.SetWriteDeadline(time.Time{})` |
| 请求体上限 | 非 multipart 默认 `1 MiB`，超限返回 `413` | `Config.MaxBodyBytes`（负值关闭）；multipart 在中间件用 `http.MaxBytesReader` |
| 客户端 IP | `c.IP()` 默认返回 TCP 直连对端，不信任任何代理头 | `Config.TrustedProxies` 按 `(Header, Proxies)` 成对声明可信 CIDR |
| 访问日志 | 默认 `slog` 文本格式写 stderr（`LevelTrace`），每请求自动记一条访问日志 | `Config.Logger`（关闭日志传 `slog.New(slog.DiscardHandler)`） |

## 文档与项目

* **设计文档**：[Handler 契约](docs/design-handler.md) · [绑定层设计](docs/design-bind.md) · [错误处理设计](docs/design-error.md) · [设计决策](docs/decisions.md) · [基准记录](docs/benchmark.md)
* **变更记录**：[CHANGELOG](CHANGELOG.md)
* **运行测试**：`go test -race -shuffle=on -count=1 ./...`
* **许可证**：[MIT](LICENSE)
