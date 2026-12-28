# mie 基准记录（2026-12-27，Linux）

一次性实测记录，不构成性能保证。环境：Linux（2 vCPU，Intel Xeon 6985P-C）、Go 1.27.5、`GOMAXPROCS=2`、10 轮轮转交错采样（预编译二进制，`benchtime=1s`，关闭访问日志）。

![mie-benchmarks](../assets/benchmark.png)

## 结论

* **动态五场景综合第一**：`Overall Dynamic` 几何均值 **710.1 ns（1.00x）**，快于手写 `stdlib`（1.16x）、`fiber`（1.47x）、`hertz`（1.52x）、`chi`（1.71x）、`huma`（3.19x）与 `gin`（3.23x）。
* **强项在多源绑定与低分配**：`BindQuery`、`BindForm`、`BindFull` 耗时全部第一，6 场景内存几何均值 **84.11 B / 4.21 allocs**；无缓存 `StaticFile` 同样快于裸 `stdlib`、`gin` 与 `chi`。
* **弱项在纯文本路由**：`PlainText`（220.95 ns）慢于 `fiber`、`gin`、`stdlib` 与 `hertz`，开销来自 `http.ServeMux`、内置不可关 recover 与默认 `Accept` 协商（含 `Vary: Accept`）。

## 实测数据

单位为 `ns/op` 或 `µs/op`，括号内为 `B/op / allocs/op`。加粗标出每行不含 `stdlib` 下限的最优框架值。

| 场景 | `stdlib`（下限） | `mie` | `fiber` | `hertz` | `chi` | `gin` | `huma` |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **PlainText**（`GET /text`） | 103.85n (16 / 1) | 220.95n (32 / 2) | **92.20n (0 / 0)** | 189.10n (53 / 2) | 286.70n (384 / 3) | 102.70n (48 / 1) | 301.50n (144 / 5) |
| **JSONBody**（`POST /json`） | 1.331µ (177 / 5) | **1.375µ (97 / 6)** | 1.519µ (177 / 5) | 2.116µ (1072 / 14) | 1.496µ (545 / 7) | 2.531µ (1137 / 20) | 6.710µ (1249 / 44) |
| **BindQuery**（`GET /items/{id}`） | 820.7n (712 / 10) | **540.6n (48 / 2)** | 1.567µ (160 / 3) | 1.078µ (280 / 13) | 1.212µ (1400 / 13) | 4.422µ (1816 / 39) | 2.223µ (1336 / 26) |
| **BindForm**（`POST /items/{id}`） | 1.654µ (1824 / 20) | **636.8n (96 / 3)** | 1.872µ (160 / 3) | 1.107µ (296 / 14) | 2.114µ (2512 / 23) | 5.579µ (2928 / 49) | 1.617µ (936 / 22) |
| **BindFull**（`POST /full/{id}`） | 2.029µ (841 / 13) | **1.728µ (113 / 7)** | 2.972µ (274 / 6) | 3.121µ (1489 / 21) | 2.422µ (1530 / 16) | 9.856µ (3587 / 78) | 8.213µ (1921 / 56) |
| **StaticFile**（`GET /static/app.js`） | 1.322µ (712 / 15) | 1.153µ (219 / 11) | **468.7n (0 / 0)** | 632.6n (24 / 2) | 1.733µ (1368 / 16) | 1.378µ (859 / 14) | N/A |
| **Overall Dynamic**（5 动态场景） | 824.2n (1.16x) | **710.1n (1.00x)** | 1.041µ (1.47x) | 1.083µ (1.52x) | 1.216µ (1.71x) | 2.292µ (3.23x) | 2.266µ (3.19x) |

统计显著性：相对 `mie` 的全部 35 格延迟对比均满足 `p <= 0.004`（`n=10`，unadjusted）；95% CI 区间 `mie` 为 ±2%-±3%，其余框架 ±1%-±14%。

## 口径说明

* **多源绑定领先来源**：`mie` 注册期预编译只读 `*bind.Plan`，请求期用池化扁平 `[]xtype.StrKV` 与零分配 `Cookie` 扫描替代 `url.Values` map 分配，并复用 `<= 4 KiB` 请求体缓冲与 `*IN`。
* **JSON 引擎与校验差异**：`mie`、`stdlib`、`chi` 使用 Go 1.27 `encoding/json/v2`；`gin`、`hertz`（Go 1.27 下 sonic 回退标准库）、`fiber`、`huma` 使用 `encoding/json` v1（剥离引擎差异直接看 `mie` vs `chi`）；`huma` 额外包含默认 OpenAPI schema 校验。
* **Recovery 与循环复位**：`mie` 内置不可关 recover，`chi`、`gin`、`hertz`、`fiber` 均挂载官方 recovery，`stdlib` 与 `huma` 保持裸路由；`net/http` 系列每次重解析原始 `Cookie` 头，`hertz` 与 `fiber` 在部分场景复用 `SetCookie` 缓存。
* **静态文件与综合分**：`mie`、`stdlib`、`chi`、`gin` 基于内存 `fstest.MapFS` 逐请求直出，无响应缓存；`fiber` 与 `hertz`（临时磁盘目录）保留默认 10s 内存缓存；`huma` 无原生静态文件 API。`Overall Dynamic` 排除 `StaticFile`，保证 7 个目标同口径对比。

## 复现

* **被测版本**：`mie`（当前源码）、`stdlib`（Go 1.27.5）、`chi`（`v5.5.0`）、`gin`（`eb4d4b5`）、`hertz`（`e7c6dd1`）、`fiber`（`v3.0.0` / `6c34946`）、`huma`（`v2` / `938f135`）。
* **未覆盖范围**：高核数并发锁竞争（`-cpu=8/32`）、真实 TCP/TLS I/O、第三方 JSON 编码器替换。

```bash
cd ../mie-benchmarks
go run run.go -n 10 -t 1s -cpu 2 mie stdlib chi gin hertz fiber huma
```
