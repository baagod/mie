# 基准记录

状态：一次性测量记录，不是性能保证。改动热路径后重跑并更新本文件。

## 1. 测量条件

- 时间：2026-11-30（第十八次复测，v0.6.0 的错误路由与崩溃帧之后）；Windows 11；Intel i7-8700K；Go 1.27.4；**GOMAXPROCS=2**。
- 命令：`GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=2s -count=8`，取中位数（每个变体 8 个样本，丢首个预热样本，极差写在 §2）。第十二次之前是 `-count=10`（每样本 1s）：第十三次在同样空闲的机器上仍测到 13%–35% 的样本极差，把每样本拉到 2s 后才回到 7%–10%，见 §7。第十四次沿用 2s / 8 样本，连跑三轮才拿到干净的一轮（前两轮竞品行极差 21%–56%，第三轮 7%–12%），采用第三轮。第十五次连跑几轮才拿到干净的一轮（先跑的几轮被机器占用污染，中位数整体偏高 15%–20%、极差 8%–14%），采用的一轮极差 1%–3%；这一轮同时修掉了 harness 的三处不公平，见 §7。第十六次只跑两轮：第一轮被占用污染（BindSources 的 mie 极差 41%、Plaintext 的 fursy 30%），丢弃；第二轮极差 1%–3%，采用。第十七次连跑四轮：前三轮都被占用污染（第一轮 chi 110%、fursy 46%、huma 42%、mie 37%；第二轮 Plaintext/mie 40%、fuego-wl 30%、huma 24%、fursy 21%；第三轮 BindSources/mie-nolog 35%、chi 23%、mie 18%），全部丢弃；第四轮各格极差 2%–7%，采用。第十八次只跑一轮，各格极差 1%–6%，直接采用。
- 为什么钉线程数：12 线程时同机重复跑会漂 ±13–19%（机器被其它任务占用时），固定 2 线程后多数会话降到 ±5–8%（第十三轮用 1s 样本仍到 ±13–35%，把每样本拉到 2s 才回到 7%–10%，见 §7）；对照组 huma / fursy 的中位数不受线程数影响（差 1–3%），只有 mie 在 2 线程下快 3–5%（GC 后台 worker 不抢核）。
- 写入器：`nopWriter`（复用 header map，避免 `httptest.ResponseRecorder` 的分配）；不含网络、TLS 与真实编码器差异。
- 本表四列全部由仓库外 `../benchcmp` 在同一进程、同一 harness 里跑出（`replace github.com/baagod/mie => ../mux`），跨库倍率只在这张表内成立。表里的 `mie` 列在 harness 里叫 `mie-nolog`；另有一个开着日志的 `mie` 变体，不进这张表。
- 四列都关闭访问日志：`mie-nolog` 用 `slog.New(slog.DiscardHandler)`（`Enabled` 恒 false，框架零日志开销），huma 与 fursy 本来就不内置访问日志；fuego 必须用 `WithLoggingMiddleware(LoggingConfig{DisableRequest: true, DisableResponse: true})` 才算真关——只写 `WithoutLogger()` 时它的访问日志中间件仍在链上，每请求照旧把 7 个属性格式化进 `io.Discard`，那版数字见 §7。开箱日志档（`TextHandler(io.Discard)` 开在 `LevelTrace`，日志真格式化一遍再丢字节、不付 `write(2)`）由 harness 的 `mie` 变体跟踪，不进对比表——见 §5。
- 路由地板：同一进程里给每个路由库注册单条路由 + 一次 `WriteString`，不含绑定与 JSON，用来把「路由层」从「框架层」里减出来。
- 三个场景，payload 相同（8 字段 JSON，约 120 字节）：
  1. `GET /hello`，`IN = struct{}`，只测路由 + 收尾。
  2. `POST /json`，JSON body 解到 8 字段 struct。
  3. `POST /full?page=3&sort=name` + `X-Tag` + `Cookie: sid=abc`，同时覆盖 body、query、header、cookie。
- 对照组：huma v2.40.0（humago 适配 `http.ServeMux`）、fursy v0.7.0（自研 radix）、fuego v0.21.0（自研 mux，套在 `http.ServeMux` 上）。跨库对照代码在仓库外 `../benchcmp`，避免把参照库依赖带进本仓库。
- 每个场景用各自的输入结构：`JSONBody` 只声明 8 个 body 字段，`BindSources` 才带上 query/header/cookie。共用一套结构会让「没声明来源的场景」也替来源解析付钱——第十五次修 harness 时一起改掉了，见 §7。

## 2. 结果

单位：ns/op，括号内为 B/op 与 allocs/op。

| 场景 | mie | huma | fursy | fuego |
|---|---|---|---|---|
| 空 GET | 616（17 / 2） | 1611（280 / 9） | 436（42 / 4） | 2052（641 / 18） |
| JSON body | 2306（321 / 6） | 9242（1137 / 38） | 2853（856 / 13） | 6162（2138 / 35） |
| body + 四种位置来源 | 3637（1002 / 12） | 11450（1810 / 48） | 3889（1537 / 19） | 8009（3019 / 43） |

路由地板（单条路由 + 一次 `WriteString`）：`http.ServeMux` 133（8 / 1）、chi v5.5.0 449（376 / 3）、fursy 188（24 / 2）。

四列同一天、同一 harness、都关闭访问日志，可以直接比。括号内的 `allocs/op` 是确定值，`B/op` 有 1 字节级漂移（见本节末）；ns 列是同一会话 8 次采样（每样本 2s）的中位数，丢掉首个预热样本后剩 7 个，本轮极差占中位数：mie 2%–4%、huma 2%–6%、fursy 1%–5%、fuego 2%–5%。**huma 的 JSON 与四来源、mie 的四来源三格与第十四次不可比**：第十五次发现旧 harness 里 huma 根本没接 body（它只认输入结构的 `Body` 字段），mie 也没有 `query` tag（`internal/bind` 只认 `path`/`header`/`form`/`cookie`），两处都在这一次修掉了，fursy 列不受影响，详见 §7。**绝对值和跨库倍率都会漂**：同一台机器上 huma 的代码没动，十七次会话的空 GET 中位数分别是 1315 / 1494 / 1347 / 1544 / 1433 / 1579 / 1218 / 1388 / 1358 / 1339 / 1425 / 1318 / 1363 / 1376 / 1390 / 1422 / 1518 / 1611ns。第十一次会话有个 2579ns 的 huma 空 GET 离群样本（把当轮区间拉到 ±62%），第七次会话的「四种来源 huma 4529ns（±36%）」也是离群值，同一台机器安静下来重测是 3190ns（±8%）——单会话的离群值要丢掉重跑，不能当结论。只有同一张表内的四列可比，跨会话只能看数量级。这张表只给中位数与极差，没有做显著性检验（第十五次至第十七次也没做）；本仓库唯一做过 `benchstat` 的比较是 `6e1c8e2` 与它之后的工作区（三处微优化，即后来的 `27e8a5b`；`benchcmp` 口径，16 样本/组，交替 A/B）：`Plaintext/mie-nolog` −6.09%、`JSONBody/mie-nolog` −7.55%、`BindSources/mie-nolog` −6.46%，全部 p=0.000，而同 harness 里代码未动的 huma 为 `~` 与 −1.30%。`a25c1e0`（`Ctx.Bind` 缓存只在非末环写）之后没有再做过 `benchstat`：那笔改动的收益只有分配数（当时口径 JSON 529B/7 → 369B/6、四源 729B/9 → 569B/8，确定值），耗时差预计 30ns 量级，低于本节写的噪声带。同日按同一命令连跑四轮（`fixtures/bench24.txt`–`bench27.txt`）：前三轮被占用污染（极差见 §1），第四轮空 GET 596、JSON 2215、四来源 3423ns；同轮 huma 1518 / 9010 / 11223ns、fursy 441 / 2809 / 3760ns、fuego 1966 / 6060 / 7773ns，四列与地板（138 / 346 / 183 → 148 / 400 / 202）都比第十六次高 4%–16%——同涨说明是机器整体变慢，不是 mie 的回归；分配数四轮逐格相同（2 / 6 / 12）。另：`B/op` 不是逐字节确定值，`BindSources/mie-nolog` 在 `bench24`/`bench25` 是 1001、`bench26`/`bench27` 是 1002，同一轮内也有 1001 与 1002 混合，跨轮比较只看 `allocs/op`。第十八次只跑一轮（`fixtures/bench28.txt`）：空 GET 616、JSON 2306、四来源 3637ns；同轮 huma 1611 / 9242 / 11450ns、fursy 436 / 2853 / 3889ns、fuego 2052 / 6162 / 8009ns，地板 133 / 449 / 188。四列比第十七次同涨 2%–6%（fursy 空 GET 反而低 1%），仍是机器漂移；分配数逐格不变（2 / 6 / 12）。

## 3. 怎么读

- 先减地板（各自耗时 − 各自路由地板）：mie 483 / 2173 / 3504ns，huma 1478 / 9109 / 11317ns，fursy 248 / 2665 / 3701ns，fuego 1919 / 6029 / 7876ns。这组数才是「框架层」的对比：空 GET 的框架开销只有 huma 的 33%、是 fursy 的 1.95 倍、是 fuego 的 25%。
- 端到端（含路由）：空 GET 的耗时是 huma 的 38%、fursy 的 141%、fuego 的 30%；JSON body 是 huma 的 25%、fursy 的 81%、fuego 的 37%；四种来源是 huma 的 32%、fursy 的 94%、fuego 的 45%。来源越多差距越小——空请求的差距集中在 ctx 建立与收尾的固定开销，不在绑定本身。
- huma 的 JSON 与四来源包含了每请求的 JSON Schema 校验（profile 里 `huma.Validate` 占 12.65%），mie 没有对应能力，这两行的差距不是同一个工作量；fuego 没有 schema 校验，但每请求要建自己的 `Context` 并走泛型 `Flow`。
- 分配：2 / 6 / 12 次对 huma 9 / 38 / 48、fursy 4 / 13 / 19、fuego 18 / 35 / 43。字节：空 GET 17B，低于 huma 的 280B、fursy 的 42B、fuego 的 641B（不复制请求，traceid 也只在真读它时才生成，Content-Type 与 Vary 都复用预置切片）；JSON 321B 对 huma 的 1137B；四种来源 1002B，低于 huma 的 1810B 与 fursy 的 1537B（请求体按声明长度一次分配，来源解析也复用同一份）。
- 开箱档（`LevelTrace` + `TextHandler`，日志真格式化一遍）只在同一 `benchcmp` 的 `mie` 变体里跟踪（与表里的 `mie-nolog` 同进程对照），不进对比列——表里其余三列没有这一档（fuego 的访问日志必须显式关掉才公平，见 §7）。默认级别为什么定在 `LevelTrace` 见 §5。

## 4. 差距拆解（JSON 路径）

- 裸 `json.Unmarshal` 到 8 字段 struct：0.85µs / 0 分配（`encoding/json/v2`），约 JSON 场景 2306ns 的 37%。
- 框架侧每请求分配（空 GET，关访问日志，`pprof -sample_index=alloc_objects`）：只剩 `bytes.Clone`（marshal 输出）16B 和约 1B 的零碎分配，共 17B / 2 次。`Ctx.Send` 往 `Vary` 写的是进程内共享切片 `varyAccept`，不再每次 `append` 新切片；`Content-Type`、`X-Content-Type-Options` 同样复用预置切片；codec 表内的媒体不带参数时也不再走 `mime.ParseMediaType`（它无条件建一个参数 map），改查 codec 表。traceid 的 32B 只在真有人读时才付：`TraceID()` 首次调用生成，开访问日志时即会读。
- 输入侧（JSON 场景共 321B / 6 次，其中 2 次是 harness 自己伪造 body 的 `bytes.NewReader` 48B 与 `io.NopCloser` 16B）：请求体按 `Content-Length` 预分配容量（96B 的 body 分配 97B，留 1 字节余量），`Ctx.Body` 把结果存在 `Ctx` 字段里（改前缓存在 `store` map，每请求多一次接口装箱与一次 map 写入），`mime.ParseMediaType` 约 48B（只对带参数或 codec 表外的媒体付，纯 `application/json` 已不付）。`http.MaxBytesReader` 约 64B 只在 `Content-Length` 未知（chunked）或声明超限时才付：其余情况 net/http 的 body 已按声明长度截断，包上去上限也触发不到。改前走 `io.ReadAll`，96B 的 body 要 512B、更大 body 还要多付几次扩容与一次收尾拷贝。
- 来源侧：`url.ParseQuery` 约 430B / 4 次（`page`、`sort` 两个参数）、`readCookies` 约 200B / 2 次（单个 cookie）。
- 绑定侧：`Ctx.Bind` 的结果只由链上还有后续环节的那次绑定写进 `store`（即中间件），处理器自己那次绑定不再装箱；中间件先绑过时处理器仍读到那份值，冻结语义不变。这项改动当年量到 JSON 529B / 7 次 → 369B / 6 次、四来源 729B / 9 次 → 569B / 8 次（当时的 harness 用同一套输入结构），第十五次把两个场景拆开输入后基数变了（JSON 321B / 6 次、四来源 1001B / 12 次），两组数不能相减。

## 5. 已知取舍

没有待办的性能项了，下面这条是有意保留的：

1. 默认访问日志级别是 `LevelTrace`：每个成功请求都记一行。这一档每请求约 1.7µs（空 GET 的 75%）、多 4 次分配与 127B。它不会改成 `LevelInfo`——默认要能看到成功请求；需要静默就在 `Config` 里自己给 `Logger`（`slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))`），或直接 `slog.DiscardHandler`。

## 6. 复现

```bash
# 全量：四列 + 路由地板 + 开箱日志档（mie 与 mie-nolog 对照）
cd ../benchcmp
GOPROXY=https://goproxy.cn,direct GOSUMDB=off GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=2s -count=8

# 只量日志档成本
GOMAXPROCS=2 go test -run '^$' -bench 'Benchmark(Plaintext|JSONBody|BindSources)/(mie|mie-nolog)$' -benchmem -benchtime=2s -count=8
```

## 7. 边界与未测

- 全程 `nopWriter`，没有网络与 TLS；真实请求中这 1µs 量级的差距会被 RTT 摊薄（约占 1ms 总耗时的 0.1%）。
- 未跑完整的 `-cpu=8/32`；`-cpu=1` 只在 Plaintext 组试过（空 GET 中位数 mie 546、huma 1466、fursy 471，比 2 线程慢 2%–13%，两档时钟的抖动一样在），所以主表维持 `GOMAXPROCS=2`。同机噪声较大：12 线程时同一基准重复跑可差 13–19%，钉到 2 线程后同一场景连跑两轮仍可能差到 10% 以上（第十一次与第十次：空 GET 538 vs 588、四源 2737 vs 2855；第十二次换到机器空闲时跑，10 个样本极差回到 2%–9%；第十三次同样在空闲时段，每样本 1s 的 10 个样本仍有 13%–35% 的极差，且样本在两档时钟间交替、不是单个离群值，把每样本拉到 2s、8 个样本后回到 7%–10%，本文件自此按 2s 记录；第十四次同样按 2s / 8 样本连跑三轮，前两轮 mie 侧极差最高 57%（第一轮 JSON 39%、四源 57%），竞品行最高 36%，第三轮 7%–12%，表里用的是第三轮）；分配数与字节不受这个漂移影响，可跨轮直接比。第七次会话 huma 的四种来源中位数一度带 ±36%（4529ns），安静环境重测降到 3190ns ±8%——离群样本要丢掉重跑，不要写进结论。第十五次一轮跑完，极差 1%–3%，没有再出现两档时钟。
- fursy 用发布 tag v0.7.0（radix 自研路由）。它的 `Box` 由路由层自动把 body 交给内部 `binding`（`handler_generic.go` 会调 `ctx.Bind()`）。四列断言覆盖了同样的四个来源（`page`、`X-Tag`、`sid`、body），但绑定工作量并不相同：mie 与 huma 由 struct tag 驱动，fursy 与 fuego 的 Context 只接 body，query/header/cookie 在处理器里手动取。
- fursy 的 `GET /hello` 不绑定任何来源；它的路由地板 183ns 比 `http.ServeMux` 的 138ns 更高，空 GET 的差距被这两点放大。
- 第十五次修掉 harness 的三处不公平，旧数字随之作废：①huma 只把输入结构的 `Body` 字段当请求体，旧 handler 直接收 `*in`，等于没解码 body（旧的 2139 / 3183 是空绑定）；②mie 没有 `query` tag（`internal/bind/plan.go` 只认 `path`/`header`/`form`/`cookie`），旧的四种来源从没绑过 query；③fuego 的 `WithoutLogger()` 只把默认 slog handler 换成 `TextHandler(io.Discard)`，访问日志中间件仍在链上、`Enabled` 为 true，每请求仍把 7 个属性格式化一遍再丢弃——表里的 fuego 用 `WithLoggingMiddleware(DisableRequest, DisableResponse)` 真关。现在 `../benchcmp` 的 `smoke_test.go` 会对每个库的三种场景断言 200 + `{"ok":true}`，再写错绑定会直接红。
- fuego 的日志成本（同一 harness，只换它那行的日志开关）：空 GET 4465ns / 33 次对 1892 / 18、JSON body 9297 / 50 对 5665 / 35、四种来源 12795 / 60 对 6936 / 43。按官方最简写法（只 `WithoutLogger()`）跑出来的 fuego 数字要再差 1.6–2.4 倍。
- 第十六次只改了 `../benchcmp` 里 mie 三个 handler 的写法（`(out, error)` → `out`，即 v0.5.0 单返回值），绑定、编码、日志开关与第十五次完全一致；分配数逐格相同（2 / 6 / 12），ns 差在噪声带内。
- 第十七次之前，`Ctx.Send` 会把 `*Result` 拆出的 typed nil 错误当成真错误（丢数据），`Next` 也不在元素出错时关链；这次把 typed nil 在 `With`/`Error`/`finish` 归一（v0.6.0 之后收紧为只在 `handler` 出口与 `With`/`Error` 两处，见 `design-handler.md`），并让 `Next` 出错即把游标推到链尾。行为改动不碰绑定与编码主路径，分配数逐格仍是 2 / 6 / 12；四轮里前三轮被机器占用污染（极差最高 110%），采用的一轮四列与地板同涨 4%–16%，说明当天整机比第十六次慢，不能直接减。
- 第十八次之前，0.6.0 把错误路由从 `Send` 移到 handler 注册期（`xtype.Is[OUT, error]`），数据路径每请求少一次 `v.(error)` 断言；崩溃帧与 `mieDir` 改动只在 panic 路径。分配数逐格不变（2 / 6 / 12），ns 与第十七次同涨 2%–6%，在噪声带内。
- 仓库里的 `bench_test.go` 已删除（原文件只测 mie 自己的六个场景，与这份 harness 重复）：开箱日志档现在由上面的 `mie` 变体承担，关日志档是 `mie-nolog`。`CHANGELOG.md` 0.4.0 及更早条目里写的「仓库 `bench_test.go` 口径」是历史记录，数字沿用当时的输入结构，不能与第十五次、第十六次直接相减。
