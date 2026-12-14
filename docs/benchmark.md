# mie 基准记录（2026-12-14，Linux）

本文件是一次性测量记录，不是性能保证。改动热路径后应在同一工具链与硬件下重跑，并更新数字与日期。

![mie-benchmarks](benchmark.png)

## 结论

在 Linux（2 vCPU，Intel Xeon 6985P-C）、Go 1.27.5、`GOMAXPROCS=2` 下，使用独立多模块套件 `mie-benchmarks` 对 8 个目标（`mie`、`stdlib`、`chi`、`gin`、`hertz`、`fiber`、`huma`、`fuego`）× 5 个统一场景执行 10 轮旋转交错采样（预编译二进制，单轮 `-benchtime=1s`，每格 `n=10`）：

* **五场景综合耗时（几何均值）第一**：`mie` 综合耗时 **684.1 ns（1.00x）**，快于手写 `stdlib` 下限（797.3 ns，1.17x）、`hertz`（1.029 µs，1.50x）、`chi`（1.158 µs，1.69x）、`fiber`（1.179 µs，1.72x）、`gin`（2.202 µs，3.22x）、`huma`（2.220 µs，3.24x）与 `fuego`（4.939 µs，7.22x）。

* **多源绑定全面领先**：`BindQuery`（517.2 ns / 48 B / 2 allocs）、`BindForm`（618.4 ns / 96 B / 3 allocs）与 `BindFull`（1.693 µs / 113 B / 7 allocs）三项耗时全部第一，分别领先裸 `stdlib` 34.9%、60.6% 与 12.4%，同时内存字节数低至裸 `stdlib` 的 5.3%-13.4%。

* **JSON 请求体快于同引擎 `chi` 且分配字节最低**：`JSONBody` 中 `mie`（1.337 µs / 97 B / 6 allocs）仅比裸 `stdlib`（1.286 µs / 177 B / 5 allocs）多 4.0% 耗时，快于同引擎 `chi`（1.459 µs），也快于 `fiber`（1.472 µs），比 `hertz` 快 36.3%、比 `gin` 快 46.8%，内存字节数为全部 8 个目标最低。

* **纯文本路由不占优**：`PlainText` 下 `gin` 为 97.3 ns、`stdlib` 103.9 ns、`hertz` 188.3 ns、`fiber` 196.7 ns，`mie` 为 206.8 ns（32 B / 2 allocs），快于 `chi`（301.9 ns）、`huma`（302.7 ns）与 `fuego`（1429.0 ns）。与 `stdlib` 的差距来自标准库 `http.ServeMux` 路由、内置不可关 recover 与默认 `Accept` 协商（含 `Vary: Accept` 头）；`gin`/`hertz`/`fiber` 的路由与中间件栈不同，上述原因不适用。

* **统计显著性**：相对 `mie` 的全部 35 格延迟对比均满足 `p <= 0.001 (n=10)`（其中 34 格 `p = 0.000`，`JSONBody` 下 `chi` 为 `p = 0.001`）。

## 结果

单位为 `ns/op`（或 `µs/op`），括号内为 `B/op / allocs/op`。加粗标出每行不含 `stdlib` 下限的框架最优值。全部目标关闭访问日志。`mie` 内置不可关闭的 recover；`chi`/`gin`/`hertz`/`fiber` 挂载各自官方 recovery 中间件；`stdlib` 保持裸标准库下限，`huma` 无 recovery 中间件。

| 场景 | `stdlib`（下限） | `mie` | `hertz` | `chi` | `fiber` | `gin` | `huma` | `fuego` |
| ----- | ----- | ----- | ----- | ----- | ----- | ----- | ----- | ----- |
| **PlainText**（`GET /text`） | 103.9n (16 / 1) | 206.8n (32 / 2) | 188.3n (53 / 2) | 301.9n (384 / 3) | 196.7n (0 / 0) | **97.3n (48 / 1)** | 302.7n (144 / 5) | 1429.0n (760 / 24) |
| **JSONBody**（`POST /json`） | 1.286µ (177 / 5) | **1.337µ (97 / 6)** | 2.100µ (1072 / 14) | 1.459µ (545 / 7) | 1.472µ (177 / 5) | 2.515µ (1137 / 20) | 6.596µ (1249 / 44) | 4.793µ (2442 / 40) |
| **BindQuery**（`GET /items/{id}`） | 794.1n (712 / 10) | **517.2n (48 / 2)** | 1047.5n (280 / 13) | 1122.0n (1400 / 13) | 1519.0n (160 / 3) | 4254.5n (1816 / 39) | 2182.5n (1336 / 26) | 5763.0n (1376 / 32) |
| **BindForm**（`POST /items/{id}`） | 1570.5n (1824 / 20) | **618.4n (96 / 3)** | 998.6n (296 / 14) | 1863.5n (2512 / 23) | 1819.5n (160 / 3) | 5313.5n (2928 / 49) | 1565.5n (936 / 22) | 7581.0n (4935 / 99) |
| **BindFull**（`POST /full/{id}`） | 1.933µ (841 / 13) | **1.693µ (113 / 7)** | 2.786µ (1192 / 18) | 2.265µ (1530 / 16) | 2.847µ (274 / 6) | 9.350µ (3587 / 78) | 7.900µ (1921 / 56) | 9.821µ (3300 / 62) |
| **综合均值（Overall）** | 797.3n (1.17x) | **684.1n (1.00x)** | 1.029µ (1.50x) | 1.158µ (1.69x) | 1.179µ (1.72x) | 2.202µ (3.22x) | 2.220µ (3.24x) | 4.939µ (7.22x) |

内存与分配几何均值（`B/op` / `allocs/op`）：`mie` **69.45 B / 3.47**、`stdlib` 314.8 B / 6.65、`hertz` 354.7 B / 9.83、`huma` 845.5 B / 23.42、`gin` 1008.1 B / 19.72、`chi` 1024 B / 10.01、`fuego` 2107 B / 45.19（`fiber` 在 `PlainText` 为 0 B / 0 allocs，几何均值不适用）。

95% 置信区间：`mie` 五格全部在 ±2%-±4%；`stdlib` 在 ±1%-±7%；`hertz` 在 ±2%-±5%；`fiber` 在 ±1%-±3%；`gin` 在 ±4%-±6%；`huma` 在 ±1%-±10%；`chi` 与 `fuego` 在 ±2%-±16%，不影响跨框架量级差距。

## 怎么读

* **为什么多源绑定能反超手写 `stdlib`**：`mie` 在注册期按层 BFS 预编译只读 `*bind.Plan`（顶层字段通过 `index0 int32` 免切片分配），请求期用池化扁平 `[]kv` 参数表替代 `url.Values` map、零分配扫描 `Cookie` 头并复用 `<= 4 KiB` 请求体缓冲与值结构体 `*IN`。手写 `stdlib` 的 `r.URL.Query()`、`r.ParseForm()` 与 `r.Cookie()` 每次请求都会构造新 map 与切片。

* **JSON 引擎差异**：`mie`、`stdlib` 与 `chi` 使用 Go 1.27 原生 `encoding/json/v2`；`gin`、`hertz`（Go 1.27 下 sonic 自动回退标准库）、`fiber`、`huma` 与 `fuego` 使用各自默认的 `encoding/json` v1。剥离 JSON 引擎代差后的纯框架税直接对比 `mie` 与 `chi`（`JSONBody` 1.337 µs vs 1.459 µs，`BindFull` 1.693 µs vs 2.265 µs）。

* **OpenAPI 校验开销**：`huma` 与 `fuego` 在 `JSONBody` 与 `BindFull` 中包含框架默认的 schema/结构体校验；其中 `huma` 会先解到 `map[string]any` 做 OpenAPI 校验再反序列化目标结构体，因此 `JSONBody` 高于 `fuego`。

* **协议与 recovery 口径**：`mie` 内置不可关闭的 panic recover，因此为 `chi`（`middleware.Recoverer`）、`gin`（`gin.Recovery()`）、`hertz`（`recovery.Recovery()`）、`fiber`（`recover.New()`）统一挂载官方 recovery 中间件；`fuego` 额外通过 `WithLoggingMiddleware(DisableRequest: true, DisableResponse: true)` 彻底关闭访问日志。内容协商方面，只有 `mie` 默认写入 `Vary: Accept` 头（占 1 次 16 B 分配）。

* **纯文本路由的内存差距**：`chi` 每请求调用 `r.WithContext` 浅拷贝 `*http.Request`（约 320 B+）；`mie` 不复制请求对象，只池化 `Ctx`，因此全场景内存分配低于 `chi`。

## 方法和复现

* **硬件与工具链**：Linux（2 vCPU 容器）、Intel Xeon 6985P-C、Go 1.27.5、`GOMAXPROCS=2`。

* **被测版本**：
  * `mie`：当前仓库源码（v0.15.0 之后）
  * `stdlib`：Go 1.27.5 `net/http.ServeMux` + `encoding/json/v2`
  * `chi`：`v5.5.0`（`middleware.Recoverer` + `encoding/json/v2`）
  * `gin`：`eb4d4b5`（`ReleaseMode` + `gin.Recovery()` + 原生 `ShouldBind*`）
  * `hertz`：`e7c6dd1`（`DisableDefaultTag=true` + `recovery.Recovery()` + `BindJSON`/`Bind`）
  * `fiber`：`v3.0.0` / `6c34946`（`recover.New()` + 分源显式绑定 `Bind().URI/Header/Cookie/Form|Query|JSON`）
  * `huma`：`v2` / `938f135`（`humago` + `huma.DefaultConfig`，`PlainText` 用官方 `ContentType` + `Body []byte` 响应结构体，`BindForm` 用 `RawBody` + `url.ParseQuery`）
  * `fuego`：`b69ceb2`（`WithoutLogger` + `WithoutStartupMessages` + `WithoutAutoGroupTags` + 禁用请求/响应日志中间件）

* **场景定义**：

  * `PlainText`：`GET /text` -> `200 "hello"`
  * `JSONBody`：`POST /json`（8 字段 131 B JSON）-> `200 {"ok":true}`
  * `BindQuery`：`GET /items/42?page=3&active=true&tags=go&tags=http&q=golang` + Header + Cookie -> `204`
  * `BindForm`：`POST /items/42`（`application/x-www-form-urlencoded`，`page=3&active=true&tags=go&tags=http&q=golang`）+ Header + Cookie -> `204`
  * `BindFull`：`POST /full/42?page=3&debug=true&q=golang` + Header + Cookie + 8 字段 131 B JSON -> `200 {"ok":true}`

* **采样流程与复现命令**：每个目标独立 `go.mod` 隔离依赖，共享零依赖 `harness/` 构造请求与断言；`run.go` 先对 8 个目标执行 `go test -c` 预编译并跑 `TestSanity` 断言响应正确性，再执行 10 轮旋转起始顺序的串行交错采样（`for b.Loop()` + `b.ReportAllocs()`），最后由 `benchstat` 输出统计结果：

```bash
cd ../mie-benchmarks
go run run.go -n 10 -t 1s -cpu 2 mie stdlib chi gin hertz fiber huma fuego
```

* **未覆盖范围**：高核数并发锁竞争（`-cpu=8/32`）、真实 TCP/TLS 网络 I/O、第三方 JSON 编码器替换。
