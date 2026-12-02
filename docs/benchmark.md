# 基准记录

一次性测量记录，不是性能保证。改动热路径后重跑并更新本文件。

## 1. 结论

- 第二十次（2026-12-02，v0.8.0 之后的命名统一；huma 已升 v2.41.0）：mie 三档 593 / 2157 / 3360ns；同轮 huma 1583 / 9500 / 11738ns、fursy 423 / 2884 / 4010ns、fuego 1984 / 6217 / 8084ns（表见 §2）。
- 与第十九次比，四列高 0%–10%，地板 133 / 429 / 185（chi +9%）；`allocs/op` 逐格不变（2 / 6 / 12）。huma 换了版本，它的数字不能与旧表直接相减；其余三列同涨更像当天机器状态，不是框架改动。
- 只有同一张表内的四列可比；跨会话只能看数量级，理由见附录 B。

## 2. 结果

单位 ns/op，括号内为 B/op 与 allocs/op。

| 场景 | mie | huma | fursy | fuego |
|---|---|---|---|---|
| 空 GET | 593（17 / 2） | 1583（280 / 9） | 423（42 / 4） | 1984（641 / 18） |
| JSON body | 2157（321 / 6） | 9500（1137 / 38） | 2884（856 / 13） | 6217（2138 / 35） |
| body + 四种位置来源 | 3360（1001 / 12） | 11738（1810 / 48） | 4010（1537 / 19） | 8084（3019 / 43） |

路由地板（单条路由 + 一次 `WriteString`）：`http.ServeMux` 133（8 / 1）、chi v5.5.0 429（376 / 3）、fursy 185（24 / 2）。

各格极差：mie 4%–8%、huma 5%–6%、fursy 3%–10%、fuego 4%–6%。`allocs/op` 是确定值；`B/op` 有 1 字节级漂移（`BindSources/mie-nolog` 先后出现过 1001 与 1002），跨轮比较只看 `allocs/op`。

## 3. 怎么读

- 减地板（各自耗时减各自路由地板）：mie 461 / 2024 / 3227ns，huma 1450 / 9367 / 11605ns，fursy 238 / 2700 / 3826ns，fuego 1851 / 6084 / 7951ns。框架层上，空 GET 开销是 huma 的 32%、fursy 的 1.94 倍、fuego 的 25%。
- 端到端（含路由）：空 GET 是 huma 的 37%、fursy 的 140%、fuego 的 30%；JSON body 是 23%、75%、35%；四种来源是 29%、84%、42%。来源越多差距越小，空请求的差距集中在 ctx 建立与收尾，不在绑定本身。
- huma 的 JSON 与四来源含每请求 JSON Schema 校验（此前 profile 里 `huma.Validate` 占 12.65%），mie 没有对应能力，这两行不是同一工作量；fuego 无 schema 校验，但每请求要建自己的 `Context` 并走泛型 `Flow`；fursy 的 `Box` 由路由层把 body 交给内部 `binding`，query/header/cookie 仍在处理器里手动取。
- 分配：2 / 6 / 12 次，对 huma 9 / 38 / 48、fursy 4 / 13 / 19、fuego 18 / 35 / 43。字节：空 GET 17B（huma 280B、fursy 42B、fuego 641B），JSON 321B（huma 1137B），四种来源 1001B（huma 1810B、fursy 1537B）。
- 开箱日志档（`LevelTrace` + `TextHandler`，日志真格式化一遍）只在 harness 的 `mie` 变体里跟踪，不进对比表；成本见 §5。

## 4. 差距拆解（JSON 路径）

- 裸 `json.Unmarshal` 到 8 字段 struct：0.85µs / 0 分配（`encoding/json/v2`），约 JSON 场景 2157ns 的 39%。
- 框架侧每请求分配（空 GET，关访问日志，`pprof -sample_index=alloc_objects`）：只剩 `bytes.Clone`（marshal 输出）16B 和约 1B 的零碎分配，共 17B / 2 次。`Ctx.Send` 往 `Vary` 写的是进程内共享切片 `varyAccept`；`Content-Type`、`X-Content-Type-Options` 同样复用预置切片；codec 表内的媒体不带参数时也不走 `mime.ParseMediaType`（它会无条件建参数 map），改查 codec 表。traceid 的 32B 只在真有人读时才付。
- 输入侧（JSON 场景 321B / 6 次，其中 2 次是 harness 伪造 body 的 `bytes.NewReader` 48B 与 `io.NopCloser` 16B）：请求体按 `Content-Length` 预分配容量（96B 的 body 分配 97B，留 1 字节余量）；`Ctx.Body` 把结果存在 `Ctx` 字段里；`mime.ParseMediaType` 约 48B 只对带参数或 codec 表外的媒体付；`http.MaxBytesReader` 约 64B 只在 `Content-Length` 未知（chunked）或声明超限时付，其余情况 net/http 的 body 已按声明长度截断。
- 来源侧：`url.ParseQuery` 约 430B / 4 次（`page`、`sort`），`readCookies` 约 200B / 2 次（单个 cookie）。
- 绑定侧：`Ctx.Bind` 的结果只由链上还有后续环节的那次绑定写进 `bound` 槽（即中间件），处理器自己那次绑定不再装箱；中间件先绑过时处理器仍读到那份值，冻结语义不变。

## 5. 已知取舍

没有待办的性能项，下面这条是有意保留的。

1. 默认访问日志级别是 `LevelTrace`：每个成功请求记一行。这一档每请求约 1.7–2.3µs（空 GET 占 74%）、多 4 次分配与 127B；三档实测 2281 / 4097 / 5649ns。它不会改成 `LevelInfo`，默认要能看到成功请求；需要静默就在 `Config` 里自己给 `Logger`（`slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))`），或直接 `slog.DiscardHandler`。

## 6. 复现

```bash
# 全量：四列 + 路由地板 + 开箱日志档（mie 与 mie-nolog 对照）
cd ../benchcmp
GOPROXY=https://goproxy.cn,direct GOSUMDB=off GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=2s -count=8

# 只量日志档成本
GOMAXPROCS=2 go test -run '^$' -bench 'Benchmark(Plaintext|JSONBody|BindSources)/(mie|mie-nolog)$' -benchmem -benchtime=2s -count=8
```

本轮原始输出是 `../benchcmp/fixtures/bench32.txt`，被污染的第一轮见 `bench31.txt`；解析脚本 `benchparse.mjs`、交叉校验脚本 `verify15.mjs`。

## 附录 A：轮次记录

mie 三档（空 GET / JSON / 四来源），ns。

| 轮次 | 数值 | 说明 |
|---|---|---|
| 第二十次 | 593 / 2157 / 3360 | 全量两轮。第一轮 4 格极差 15%–22%（`bench31`）作废，采用第二轮（`bench32`，各格 3%–10%）。huma 升 v2.41.0，其余对比库已是最新。 |
| 第十九次 | 550 / 2148 / 3326 | 第一轮被污染（fursy 的 JSON 极差 14%、fuego 8%、开日志的 mie 13%），第二轮极差 1%–4%，采用第二轮。v0.7.0–v0.8.0 的载体与 MIME 改动不在请求主路径。 |
| 第十八次 | 616 / 2306 / 3637 | 只跑一轮，极差 1%–6%。错误路由移到注册期，不在数据路径。 |
| 第十七次 | 596 / 2215 / 3423 | 连跑四轮，前三轮被占用污染（最高 110%），采用第四轮。typed nil 归一与 `Next` 关链不碰绑定与编码主路径。 |
| 更早 | 见 `fixtures/bench20.txt`–`bench23.txt` | 第十六次的同日重复一轮为 556 / 2016 / 3103ns。第十五次修掉 harness 三处不公平后，更早的数字作废。 |

历史要点：

- 第十五次修掉三处不公平：huma 旧 handler 只把输入结构的 `Body` 字段当请求体（等于没解码）；mie 没有 `query` tag（`internal/bind/plan.go` 只认 `path`/`header`/`form`/`cookie`），四来源场景从没绑过 query；fuego 的 `WithoutLogger()` 只换了默认 slog handler，访问日志中间件仍在链上，必须用 `WithLoggingMiddleware(DisableRequest, DisableResponse)` 才算真关。
- 现在 `smoke_test.go` 对每个库的三种场景断言 200 + `{"ok":true}`，绑定写错会直接红。
- 第十六次只改 mie 三个 handler 的写法（`(out, error)` → `out`），绑定、编码、日志开关不变。
- fuego 的日志成本（同一 harness，只换它的开关）：空 GET 4465ns / 33 次对 1892 / 18、JSON 9297 / 50 对 5665 / 35、四来源 12795 / 60 对 6936 / 43；只写 `WithoutLogger()` 时差 1.6–2.4 倍。
- 仓库里的 `bench_test.go` 已删除（只测 mie 自己的六个场景，与 harness 重复）。`CHANGELOG.md` 0.4.0 及更早条目里的「仓库 `bench_test.go` 口径」是历史记录，数字沿用当时的输入结构，不能与第十五次之后的直接相减。

## 附录 B：测量方法

- 环境：Windows 11、Intel i7-8700K、Go 1.27.4、`GOMAXPROCS=2`。
- 命令：`go test -run '^$' -bench . -benchmem -benchtime=2s -count=8`，取中位数并丢掉首个预热样本（7 个样本）。第十二次之前是 `-count=10`（每样本 1s）。
- 场景与输入：`GET /hello`（`IN = struct{}`）；`POST /json`（8 字段 body）；`POST /full?page=3&sort=name` + `X-Tag` + `Cookie: sid=abc`（四种来源）。payload 约 120 字节。`JSONBody` 只声明 body 字段，`BindSources` 才带 query/header/cookie。
- 对照组：huma v2.41.0（humago 适配 `http.ServeMux`）、fursy v0.7.0（自研 radix）、fuego v0.21.0（自研 mux，套在 `http.ServeMux` 上）。harness 在仓库外 `../benchcmp`，用 `replace github.com/baagod/mie => ../mux` 测当前代码。
- 日志档：`mie-nolog` 用 `slog.New(slog.DiscardHandler)`；huma 与 fursy 不内置访问日志；fuego 用 `WithLoggingMiddleware(DisableRequest, DisableResponse)`。harness 另有 `fuego-wl`（只 `WithoutLogger()`）与开日志的 `mie` 变体，不进表。
- 地板：同一进程里给每个路由库注册单条路由加一次 `WriteString`，不含绑定与 JSON。
- 写入器：`nopWriter`（复用 header map，避免 `httptest.ResponseRecorder` 的分配）。不含网络、TLS 与真实编码器差异，真实请求中 1µs 量级的差距会被 RTT 摊薄。
- 噪声：12 线程时同机重复跑会漂 ±13–19%；钉到 2 线程后多数会话 ±5%–8%；每样本 1s 时仍见过 13%–35%，拉到 2s 后才回到 7%–10%。同一台机器上 huma 的代码没动，十八次会话的空 GET 中位数在 1218–1611ns 之间。离群样本要丢掉重跑（第十一次 2579ns；第七次的四种来源 4529ns，安静时重测是 3190ns ±8%）。
- `-cpu=1` 只在 Plaintext 试过（mie 546、huma 1466、fursy 471），比 2 线程慢 2%–13%，主表维持 `GOMAXPROCS=2`。
- 显著性：只做 `benchstat` 一次，`6e1c8e2` 与它之后的工作区（16 样本/组，交替 A/B）：`Plaintext/mie-nolog` −6.09%、`JSONBody/mie-nolog` −7.55%、`BindSources/mie-nolog` −6.46%，p=0.000，同 harness 的 huma 为 `~` 与 −1.30%。`a25c1e0` 之后没有再做过，那笔改动只量到分配数（JSON 529B / 7 → 369B / 6、四来源 729B / 9 → 569B / 8），耗时差约 30ns，低于噪声带。
- 未测：`-cpu=8/32`、网络与 TLS、生产编码器差异。
