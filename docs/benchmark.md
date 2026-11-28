# 基准记录

状态：一次性测量记录，不是性能保证。改动热路径后重跑并更新本文件。

## 1. 测量条件

- 时间：2026-11-29（第十四次复测）；Windows 11；Intel i7-8700K；Go 1.27.4；**GOMAXPROCS=2**。
- 命令：`GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=2s -count=8`，取中位数（每个变体 8 个样本，丢首个预热样本，极差写在 §2）。第十二次之前是 `-count=10`（每样本 1s）：第十三次在同样空闲的机器上仍测到 13%–35% 的样本极差，把每样本拉到 2s 后才回到 7%–10%，见 §7。第十四次沿用 2s / 8 样本，连跑三轮才拿到干净的一轮（前两轮竞品行极差 21%–56%，第三轮 7%–12%），采用第三轮。
- 为什么钉线程数：12 线程时同机重复跑会漂 ±13–19%（机器被其它任务占用时），固定 2 线程后多数会话降到 ±5–8%（第十三轮用 1s 样本仍到 ±13–35%，把每样本拉到 2s 才回到 7%–10%，见 §7）；对照组 huma / fursy 的中位数不受线程数影响（差 1–3%），只有 mie 在 2 线程下快 3–5%（GC 后台 worker 不抢核）。
- 写入器：`nopWriter`（复用 header map，避免 `httptest.ResponseRecorder` 的分配）；不含网络、TLS 与真实编码器差异。
- 本表三列全部由仓库外 `../benchcmp` 在同一进程、同一 harness 里跑出（`replace github.com/baagod/mie => ../mux`），跨库倍率只在这张表内成立。仓库根目录的 `bench_test.go` 跑同样的 mie 两档，请求构造与 writer 不同，绝对数不能跨表比，只用于本仓库的回归跟踪。
- 三列都关闭访问日志：`mie` 用 `slog.New(slog.DiscardHandler)`（`Enabled` 恒 false，框架零日志开销），huma 与 fursy 本来就不内置访问日志。mie 开箱配置（`TextHandler(io.Discard)` 开在 `LevelTrace`，日志真格式化一遍再丢字节、不付 `write(2)`）只在 `bench_test.go` 里跟踪，不进对比表——见 §5。
- 路由地板：同一进程里给每个路由库注册单条路由 + 一次 `WriteString`，不含绑定与 JSON，用来把「路由层」从「框架层」里减出来。
- 三个场景，payload 相同（8 字段 JSON，约 120 字节）：
  1. `GET /hello`，`IN = struct{}`，只测路由 + 收尾。
  2. `POST /json`，JSON body 解到 8 字段 struct。
  3. `POST /full?page=3&sort=name` + `X-Tag` + `Cookie: sid=abc`，同时覆盖 body、query、header、cookie。
- 对照组：huma v2.40.0（humago 适配 `http.ServeMux`）、fursy v0.7.0（自研 radix）。跨库对照代码在仓库外 `../benchcmp`，避免把参照库依赖带进本仓库。

## 2. 结果

单位：ns/op，括号内为 B/op 与 allocs/op。

| 场景 | mie | huma | fursy |
|---|---|---|---|
| 空 GET | 566（17 / 2） | 1376（280 / 9） | 422（42 / 4） |
| JSON body | 2283（369 / 6） | 2139（592 / 15） | 2697（904 / 13） |
| body + 四种位置来源 | 2600（569 / 8） | 3183（1064 / 22） | 3427（1537 / 19） |

路由地板（单条路由 + 一次 `WriteString`）：`http.ServeMux` 137（8 / 1）、chi v5.5.0 325（376 / 3）、fursy 186（24 / 2）。

三列同一天、同一 harness、都关闭访问日志，可以直接比。括号内的 B/op 与 allocs/op 是确定值；ns 列是同一会话 8 次采样（每样本 2s）的中位数，丢掉首个预热样本后剩 7 个，本轮极差占中位数：mie 9%–11%、huma 8%–11%、fursy 7%–8%。JSON 与 fursy 的差距在这个量级里翻动（多轮 ±10%），别把单轮的 ±5% 当结论。**绝对值和跨库倍率都会漂**：同一台机器上 huma 的代码没动，十四次会话的空 GET 中位数分别是 1315 / 1494 / 1347 / 1544 / 1433 / 1579 / 1218 / 1388 / 1358 / 1339 / 1425 / 1318 / 1363 / 1376ns。第十一次会话有个 2579ns 的 huma 空 GET 离群样本（把当轮区间拉到 ±62%），第七次会话的「四种来源 huma 4529ns（±36%）」也是离群值，同一台机器安静下来重测是 3190ns（±8%）——单会话的离群值要丢掉重跑，不能当结论。只有同一张表内的三列可比，跨会话只能看数量级。这张表只给中位数与极差，没有做显著性检验；本仓库唯一做过 `benchstat` 的比较是 `6e1c8e2` 与它之后的工作区（三处微优化，即后来的 `27e8a5b`；`benchcmp` 口径，16 样本/组，交替 A/B）：`Plaintext/mie-nolog` −6.09%、`JSONBody/mie-nolog` −7.55%、`BindSources/mie-nolog` −6.46%，全部 p=0.000，而同 harness 里代码未动的 huma 为 `~` 与 −1.30%。`a25c1e0`（`Ctx.Bind` 缓存只在非末环写）之后没有再做过 `benchstat`：那笔改动的收益只有分配数（JSON 529B/7 → 369B/6、四源 729B/9 → 569B/8，确定值），耗时差预计 30ns 量级，低于本节写的噪声带。

## 3. 怎么读

- 先减地板（各自耗时 − 各自路由地板）：mie 429 / 2146 / 2463ns，huma 1239 / 2002 / 3046ns，fursy 236 / 2511 / 3241ns。这组数才是「框架层」的对比：空 GET 的框架开销只有 huma 的 35%，fursy 的 1.82 倍。
- 端到端（含路由）：空 GET 比 huma 快 2.43 倍、比 fursy 慢 1.34 倍；JSON body 慢 huma 1.07 倍、比 fursy 快 18%（多轮在 ±10% 内翻方向）；四种来源比 huma 快 1.22 倍、比 fursy 快 1.32 倍。来源越多差距越小——空请求的差距集中在 ctx 建立与收尾的固定开销，不在绑定本身。
- 分配：2 / 6 / 8 次对 huma 9 / 15 / 22、fursy 4 / 13 / 19。字节：空 GET 17B，低于 huma 的 280B（不复制请求，traceid 也只在真读它时才生成，Content-Type 与 Vary 都复用预置切片）；JSON 369B 对 huma 的 592B；四种来源 569B，低于 huma 的 1064B 与 fursy 的 1537B（请求体按声明长度一次分配，来源解析也复用同一份）。
- 开箱档（`LevelTrace` + `TextHandler`，日志真格式化一遍）只在仓库 `bench_test.go` 里跟踪，不进对比列——huma 与 fursy 都不内置访问日志。默认级别为什么定在 `LevelTrace` 见 §5。

## 4. 差距拆解（JSON 路径）

- 裸 `json.Unmarshal` 到 8 字段 struct：0.85µs / 0 分配（`encoding/json/v2`），约 JSON 场景 2283ns 的 37%。
- 框架侧每请求分配（空 GET，关访问日志，`pprof -sample_index=alloc_objects`）：只剩 `bytes.Clone`（marshal 输出）16B 和约 1B 的零碎分配，共 17B / 2 次。`Ctx.Send` 往 `Vary` 写的是进程内共享切片 `varyAccept`，不再每次 `append` 新切片；`Content-Type`、`X-Content-Type-Options` 同样复用预置切片；codec 表内的媒体不带参数时也不再走 `mime.ParseMediaType`（它无条件建一个参数 map），改查 codec 表。traceid 的 32B 只在真有人读时才付：`TraceID()` 首次调用生成，开访问日志时即会读。
- 输入侧：请求体按 `Content-Length` 预分配容量（96B 的 body 分配 97B，留 1 字节余量），`Ctx.Body` 把结果存在 `Ctx` 字段里（改前缓存在 `store` map，每请求多一次接口装箱与一次 map 写入），`mime.ParseMediaType` 约 48B（只对带参数或 codec 表外的媒体付，纯 `application/json` 已不付）。`http.MaxBytesReader` 约 64B 只在 `Content-Length` 未知（chunked）或声明超限时才付：其余情况 net/http 的 body 已按声明长度截断，包上去上限也触发不到。改前走 `io.ReadAll`，96B 的 body 要 512B、更大 body 还要多付几次扩容与一次收尾拷贝。
- 来源侧：`url.ParseQuery` 约 430B / 4 次（`page`、`sort` 两个参数）、`readCookies` 约 200B / 2 次（单个 cookie）。
- 绑定侧：`Ctx.Bind` 的结果只由链上还有后续环节的那次绑定写进 `store`（即中间件），处理器自己那次绑定不再装箱：JSON 529B / 7 次 → 369B / 6 次、四种来源 729B / 9 次 → 569B / 8 次。中间件先绑过时处理器仍读到那份值，冻结语义不变。

## 5. 已知取舍

没有待办的性能项了，下面这条是有意保留的：

1. 默认访问日志级别是 `LevelTrace`：每个成功请求都记一行。这一档每请求约 1.7µs（空 GET 的 75%）、多 4 次分配与 127B。它不会改成 `LevelInfo`——默认要能看到成功请求；需要静默就在 `Config` 里自己给 `Logger`（`slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))`），或直接 `slog.DiscardHandler`。

## 6. 复现

```bash
# 本仓库：三段负载 × 两档 Logger（开箱 / 无访问日志），共六个基准
GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=2s -count=8 .

# 跨库对照：三列 + 路由地板
cd ../benchcmp
GOPROXY=https://goproxy.cn,direct GOSUMDB=off GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=2s -count=8
```

## 7. 边界与未测

- 全程 `nopWriter`，没有网络与 TLS；真实请求中这 1µs 量级的差距会被 RTT 摊薄（约占 1ms 总耗时的 0.1%）。
- 未跑完整的 `-cpu=8/32`；`-cpu=1` 只在 Plaintext 组试过（空 GET 中位数 mie 546、huma 1466、fursy 471，比 2 线程慢 2%–13%，两档时钟的抖动一样在），所以主表维持 `GOMAXPROCS=2`。同机噪声较大：12 线程时同一基准重复跑可差 13–19%，钉到 2 线程后同一场景连跑两轮仍可能差到 10% 以上（第十一次与第十次：空 GET 538 vs 588、四源 2737 vs 2855；第十二次换到机器空闲时跑，10 个样本极差回到 2%–9%；第十三次同样在空闲时段，每样本 1s 的 10 个样本仍有 13%–35% 的极差，且样本在两档时钟间交替、不是单个离群值，把每样本拉到 2s、8 个样本后回到 7%–10%，本文件自此按 2s 记录；第十四次同样按 2s / 8 样本连跑三轮，前两轮 mie 侧极差最高 57%（第一轮 JSON 39%、四源 57%），竞品行最高 36%，第三轮 7%–12%，表里用的是第三轮）；分配数与字节不受这个漂移影响，可跨轮直接比。第七次会话 huma 的四种来源中位数一度带 ±36%（4529ns），安静环境重测降到 3190ns ±8%——离群样本要丢掉重跑，不要写进结论。
- fursy 用发布 tag v0.7.0（radix 自研路由）。它的 `Box` 由路由层自动把 body 交给内部 `binding`（`handler_generic.go` 会调 `ctx.Bind()`），query/header/cookie 要在处理器里手读；mie 与 huma 由 struct tag 驱动。三列断言覆盖了同样的四个来源（`page`、`X-Tag`、`sid`、body），但 fursy 的绑定工作量略低——它不做 struct tag 到查询参数的映射。
- fursy 的 `GET /hello` 不绑定任何来源；它的路由地板 186ns 比 `http.ServeMux` 的 137ns 更高，空 GET 的差距被这两点放大。
