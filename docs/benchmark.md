# mie 基准记录（2026-12-21，Linux）

本文件是一次性测量记录，不是性能保证。改动热路径后应在同一工具链与硬件下重跑，并更新数字与日期。

![mie-benchmarks](benchmark.png)

## 结论

在 Linux（2 vCPU，Intel Xeon 6985P-C）、Go 1.27.5、`GOMAXPROCS=2` 下，使用独立多模块套件 `mie-benchmarks` 对 7 个目标（`mie`、`stdlib`、`fiber`、`hertz`、`chi`、`gin`、`huma`）× 6 个统一场景执行 10 轮旋转交错采样（预编译二进制，单轮 `-benchtime=1s`，每格 `n=10`）：

* **六场景综合耗时（几何均值）第一**：`mie` 综合耗时 **756.7 ns（1.00x）**，快于手写 `stdlib` 下限（848.7 ns，1.12x）、`fiber`（895.6 ns，1.18x）、`hertz`（971.4 ns，1.28x）、`chi`（1.211 µs，1.60x）、`gin`（2.058 µs，2.72x）与 5 场景 `huma*`（2.255 µs，3.21x，缺 `StaticFile`，不与 6 场景目标直接同口径比较）。

* **多源绑定全面领先**：`BindQuery`（539.1 ns / 48 B / 2 allocs）、`BindForm`（629.4 ns / 96 B / 3 allocs）与 `BindFull`（1.731 µs / 113 B / 7 allocs）三项耗时全部第一，分别领先裸 `stdlib` 30.1%、57.8% 与 11.3%，同时内存字节数低至裸 `stdlib` 的 5.3%-13.4%。

* **JSON 请求体快于同引擎 `chi` 且分配字节最低**：`JSONBody` 中 `mie`（1.357 µs / 97 B / 6 allocs）仅比裸 `stdlib`（1.302 µs / 177 B / 5 allocs）多 4.2% 耗时，快于同引擎 `chi`（1.478 µs，快 8.2%），也快于 `fiber`（1.492 µs，快 9.0%），比 `hertz` 快 34.9%、比 `gin` 快 45.4%，内存字节数为全部 7 个目标最低。

* **无缓存静态文件服务快于裸 `stdlib`**：`StaticFile`（`GET /static/app.js`）下，基于 `fs.FS` 逐请求打开的无缓存阵营中 `mie`（1096.0 ns / 219 B / 11 allocs）第一，快于裸 `stdlib`（1263.5 ns，快 13.3%，内存仅为 `stdlib` 的 30.8%）、`gin`（1372.5 ns，快 20.1%）与 `chi`（1542.0 ns，快 28.9%）；默认开启 10s 内存小文件缓存的 `fiber`（465.2 ns / 0 B / 0 allocs）与 `hertz`（625.1 ns / 24 B / 2 allocs）更快，`huma` 无原生静态文件 API 标为 `N/A`。

* **纯文本路由不占优**：`PlainText` 下 `fiber` 为 90.51 ns、`gin` 100.19 ns、`stdlib` 101.35 ns、`hertz` 187.55 ns，`mie` 为 215.00 ns（32 B / 2 allocs），快于 `chi`（277.10 ns）与 `huma`（307.25 ns）。与 `stdlib` 的差距来自标准库 `http.ServeMux` 路由、内置不可关 recover 与默认 `Accept` 协商（含 `Vary: Accept` 头）；`fiber`/`gin`/`hertz` 的路由与中间件栈不同，上述原因不适用。

* **统计显著性**：相对 `mie` 的全部 35 格延迟对比均满足 `p <= 0.001 (n=10，unadjusted)`（其中 34 格 `p = 0.000`，`JSONBody` 下 `stdlib` 为 `p = 0.001`）。

## 结果

单位为 `ns/op`（或 `µs/op`），括号内为 `B/op / allocs/op`。加粗标出每行不含 `stdlib` 下限的框架最优值。全部目标关闭访问日志。`mie` 内置不可关闭的 recover；`chi`/`gin`/`hertz`/`fiber` 挂载各自官方 recovery 中间件；`stdlib` 保持裸标准库下限，`huma` 无 recovery 中间件。

| 场景 | `stdlib`（下限） | `mie` | `fiber` | `hertz` | `chi` | `gin` | `huma*` |
| ----- | ----- | ----- | ----- | ----- | ----- | ----- | ----- |
| **PlainText**（`GET /text`） | 101.35n (16 / 1) | 215.00n (32 / 2) | **90.51n (0 / 0)** | 187.55n (53 / 2) | 277.10n (384 / 3) | 100.19n (48 / 1) | 307.25n (144 / 5) |
| **JSONBody**（`POST /json`） | 1.302µ (177 / 5) | **1.357µ (97 / 6)** | 1.492µ (177 / 5) | 2.084µ (1072 / 14) | 1.478µ (545 / 7) | 2.485µ (1137 / 20) | 6.524µ (1249 / 44) |
| **BindQuery**（`GET /items/{id}`） | 770.9n (712 / 10) | **539.1n (48 / 2)** | 1541.5n (160 / 3) | 1042.5n (280 / 13) | 1120.0n (1400 / 13) | 4264.5n (1816 / 39) | 2230.0n (1336 / 26) |
| **BindForm**（`POST /items/{id}`） | 1491.5n (1824 / 20) | **629.4n (96 / 3)** | 1837.5n (160 / 3) | 1068.5n (296 / 14) | 1930.5n (2512 / 23) | 5400.5n (2928 / 49) | 1604.0n (936 / 22) |
| **BindFull**（`POST /full/{id}`） | 1.951µ (841 / 13) | **1.731µ (113 / 7)** | 2.901µ (274 / 6) | 3.088µ (1489 / 21) | 2.314µ (1530 / 16) | 9.649µ (3586.5 / 78) | 8.134µ (1921 / 56) |
| **StaticFile**（`GET /static/app.js`） | 1263.5n (712 / 15) | 1096.0n (219 / 11) | **465.2n (0 / 0)** | 625.1n (24 / 2) | 1542.0n (1368 / 16) | 1372.5n (859 / 14) | N/A |
| **综合均值（Overall）** | 848.7n (1.12x) | **756.7n (1.00x)** | 895.6n (1.18x) | 971.4n (1.28x) | 1.211µ (1.60x) | 2.058µ (2.72x) | 2.255µ (3.21x，5 场景) |

内存与分配几何均值（`B/op` / `allocs/op`）：`mie` **84.11 B / 4.21**、`hertz` 235.0 B / 7.73、`stdlib` 360.7 B / 7.62、`huma*` 845.5 B / 23.42（仅 5 场景）、`gin` 981.5 B / 18.62、`chi` 1.049 KiB / 10.82（`fiber` 在 `PlainText` 与 `StaticFile` 为 0 B / 0 allocs，几何均值不适用）。

95% 置信区间：`mie` 六格在 ±3%-±6%；`fiber` 在 ±2%-±3%；`hertz` 在 ±2%-±5%；`gin` 在 ±3%-±9%；`huma*` 在 ±1%-±9%；`stdlib` 在 ±2%-±10%；`chi` 在 ±5%-±13%，不影响跨框架量级差距。

## 怎么读

* **为什么多源绑定能反超手写 `stdlib`**：`mie` 在注册期按层 BFS 预编译只读 `*bind.Plan`（顶层字段通过 `index0 int32` 免切片分配），请求期用池化扁平 `[]kv` 参数表替代 `url.Values` map、零分配扫描 `Cookie` 头并复用 `<= 4 KiB` 请求体缓冲与值结构体 `*IN`。手写 `stdlib` 的 `r.URL.Query()`、`r.ParseForm()` 与 `r.Cookie()` 每次请求都会构造新 map 与切片。

* **JSON 引擎差异**：`mie`、`stdlib` 与 `chi` 使用 Go 1.27 原生 `encoding/json/v2`；`gin`、`hertz`（Go 1.27 下 sonic 自动回退标准库）、`fiber` 与 `huma` 使用各自默认的 `encoding/json` v1。剥离 JSON 引擎代差后的纯框架税直接对比 `mie` 与 `chi`（`JSONBody` 1.357 µs vs 1.478 µs，`BindFull` 1.731 µs vs 2.314 µs）。

* **静态文件缓存口径差异**：`mie`、`stdlib`、`chi`、`gin` 均基于内存 `fstest.MapFS` 逐请求直接 `Open` + `http.ServeContent` 发送，无响应缓存；`fiber`（`fasthttp.FS`）与 `hertz`（`app.FS`，不支持 `fs.FS`，使用临时磁盘目录）默认开启 10s 内存小文件缓存，基准保持各框架默认惯用生产配置。`mie` 快于裸 `stdlib` 来自免 `http.StripPrefix` 分配与零拷贝路径校验。

* **OpenAPI 校验开销**：`huma` 在 `JSONBody` 与 `BindFull` 中包含框架默认的 OpenAPI schema 校验（先解码到通用结构校验再反序列化目标结构体），因此延迟高于非 OpenAPI 框架。

* **协议、recovery 与循环复位口径**：`mie` 内置不可关闭的 panic recover，因此为 `chi`（`middleware.Recoverer`）、`gin`（`gin.Recovery()`）、`hertz`（`recovery.Recovery()`）、`fiber`（`recover.New()`）统一挂载官方 recovery 中间件；内容协商方面，只有 `mie` 默认写入 `Vary: Accept` 头（占 1 次 16 B 分配）。循环内复位上，`net/http` 系列每次重新解析原始 `Cookie` 请求头，`hertz`（`BindQuery`/`BindForm`/`BindFull`）与 `fiber`（`BindQuery`/`BindFull`）复用 `SetCookie` 已解析的 Cookie 缓存，`fiber` 在 `BindForm` 中因 `fasthttp` 未导出 `resetSkipHeader` 调用完整 `Request.Reset()` 并重建请求头。

* **纯文本路由的内存差距**：`chi` 每请求调用 `r.WithContext` 浅拷贝 `*http.Request`（约 320 B+）；`mie` 不复制请求对象，只池化 `Ctx`，因此全场景内存分配低于 `chi`。

## 方法和复现

* **硬件与工具链**：Linux（2 vCPU 容器）、Intel Xeon 6985P-C、Go 1.27.5、`GOMAXPROCS=2`。

* **被测版本**：
  * `mie`：当前仓库源码（`v0.21.0` 静态文件与热路径优化）
  * `stdlib`：Go 1.27.5 `net/http.ServeMux` + `encoding/json/v2`
  * `chi`：`v5.5.0`（`middleware.Recoverer` + `encoding/json/v2`）
  * `gin`：`eb4d4b5`（`ReleaseMode` + `gin.Recovery()` + 原生 `ShouldBind*`）
  * `hertz`：`e7c6dd1`（`DisableDefaultTag=true` + `recovery.Recovery()` + `BindJSON`/`Bind`）
  * `fiber`：`v3.0.0` / `6c34946`（`recover.New()` + 分源显式绑定 `Bind().URI/Header/Cookie/Form|Query|JSON`）
  * `huma`：`v2` / `938f135`（`humago` + `huma.DefaultConfig`，`PlainText` 用官方 `ContentType` + `Body []byte` 响应结构体，`BindForm` 用 `RawBody` + `url.ParseQuery`）

* **场景定义**：

  * `PlainText`：`GET /text` -> `200 "hello"`
  * `JSONBody`：`POST /json`（8 字段 131 B JSON）-> `200 {"ok":true}`
  * `BindQuery`：`GET /items/42?page=3&active=true&tags=go&tags=http&q=golang` + Header + Cookie -> `204`
  * `BindForm`：`POST /items/42`（`application/x-www-form-urlencoded`，`page=3&active=true&tags=go&tags=http&q=golang`）+ Header + Cookie -> `204`
  * `BindFull`：`POST /full/42?page=3&debug=true&q=golang` + Header + Cookie + 8 字段 131 B JSON -> `200 {"ok":true}`
  * `StaticFile`：`GET /static/app.js` -> `200`（141 B JS 静态资源，`huma` 无原生静态文件 API 标为 `N/A`）

* **采样流程与复现命令**：每个目标独立 `go.mod` 隔离依赖，共享零依赖 `harness/` 构造请求与断言；`run.go` 先对 7 个目标执行 `go test -c` 预编译并跑 `TestSanity` 断言响应正确性，再执行 10 轮旋转起始顺序的串行交错采样（`for b.Loop()` + `b.ReportAllocs()`），最后由 `benchstat` 输出统计结果：

```bash
cd ../mie-benchmarks
go run run.go -n 10 -t 1s -cpu 2 mie stdlib chi gin hertz fiber huma
```

* **未覆盖范围**：高核数并发锁竞争（`-cpu=8/32`）、真实 TCP/TLS 网络 I/O、第三方 JSON 编码器替换。
