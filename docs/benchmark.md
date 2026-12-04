# 基准记录

本文件是一次性测量记录，不是性能保证。改动热路径后重跑，并更新这里的数字与日期。

## 结论

本轮 2026-12-04，原始输出在 `../benchcmp/fixtures/bench40.txt`。

- mie 三档 519 / 1994 / 3277ns；同轮 huma 1355 / 9063 / 11182ns、gin 337 / 3002 / 4952ns、fuego 1750 / 5483 / 7206ns。
- 分配数是结构事实：mie 三档 2 / 6 / 12 次，不随负载变化。
- 绝对耗时只对本机本轮成立，换一天或换一台机器可能差 10% 以上，见「方法」。

## 结果

单位 ns/op，括号内是 B/op 与 allocs/op。四种来源指 body 加 query、header、cookie。四列均为访问日志关闭的口径。只报端到端，不比路由层：各家自己的空载荷开销无法拉平，相减会把假设当事实。

| 场景 | mie | huma | gin | fuego |
|---|---|---|---|---|
| 空 GET | 519（17 / 2） | 1355（280 / 9） | 337（33 / 3） | 1750（641 / 18） |
| JSON body | 1994（321 / 6） | 9063（1137 / 38） | 3002（881 / 19） | 5483（2138 / 35） |
| 四种来源 | 3277（1002 / 12） | 11182（1810 / 48） | 4952（1626 / 29） | 7206（3019 / 43） |

极差按（最大样本 − 最小样本）/ 中位数算：mie 1.5% 到 8.7%，huma 1.3% 到 3.0%，gin 1.4% 到 19%，fuego 2.0% 到 5.3%。

两处要单独说明：

- `JSONBody/mie-nolog` 最后 3 个样本比前 6 个高 3% 到 8%。
- `BindSources/gin` 同一轮内分成约 4.3µs 与约 5.0µs 两簇，表里取中位数；只跑该基准的隔离复测中位数是 4.96µs。

`B/op` 有 1 字节级漂移（`BindSources/mie-nolog` 为 1002B），不同次运行之间只比 `allocs/op`。

## 怎么读

- 三行不是同一工作量：
  - huma 的 JSON 与四种来源含每请求 schema 校验（profile 里 `huma.Validate` 占 12.65%），mie 没有对应能力。
  - fuego 无 schema 校验，但每请求新建自己的 `Context` 并走泛型 `Flow`。
  - gin 无 cookie 绑定，query/header/cookie 由处理器自己取；空 GET 最快（337ns）也是因为不走类型化绑定、不做编码协商。
- 开箱日志档只在 harness 的 `mie` 变体里跟踪，不进对比表，成本见下节。

## 差距拆解（JSON 场景）

- 裸 `json.Unmarshal` 到 8 字段 struct：0.85µs / 0 分配（`encoding/json/v2`），占 1994ns 的 43%。
- 框架侧每请求分配（空 GET，关日志，`pprof -sample_index=alloc_objects`）只剩 `bytes.Clone` 的 16B 与约 1B 零碎，共 17B / 2 次。
- 三个响应头用进程内预置切片：`Vary` 用 `varyAccept`，`Content-Type` 与 `X-Content-Type-Options` 同理。codec 表内媒体不带参数时查表，不走会建参数 map 的 `mime.ParseMediaType`。
- 输入侧 321B / 6 次，其中 2 次来自 harness 伪造的 body（`bytes.NewReader` 48B、`io.NopCloser` 16B）。请求体按 `Content-Length` 预分配容量（96B 的 body 给 97B），`Ctx.Body` 把结果存在 `Ctx` 字段。
- 媒体解析约 48B 只对带参数的媒体付；`http.MaxBytesReader` 约 64B 只在长度未知（chunked）或声明超限时付。
- 来源侧：`url.ParseQuery` 约 430B / 4 次（`page`、`sort`），`readCookies` 约 200B / 2 次（单个 cookie）。
- 绑定侧：链上还有后续环节的那次绑定（中间件）把结果写进 `bound` 槽，处理器再读不重新装箱；冻结语义不变。
- traceid 的 32B 只在处理器真读它时才付。
- 写入器 `nopWriter` 复用 header map，不含网络、TLS 与真实编码器差异；真实请求里 1µs 量级的差距会被 RTT 摊薄。

## 日志档成本

默认访问日志级别是 `LevelTrace`，每个成功请求记一行。这一档每请求约 1.6 到 2.1µs、多 4 次分配与 127B：三档 2090 / 3718 / 5414ns，同轮关日志是 519 / 1994 / 3277ns；空 GET 的日志开销占 75%，尾部也更毛（10 个样本有 3 个在 2.3 到 3.3µs）。

它不会改成 `LevelInfo`：默认要能看到成功请求。要静默就在 `Config` 里换 `Logger`：`slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))`，或直接 `slog.DiscardHandler`。

## 复现

```bash
# 全量：四列 + 开箱日志档（mie 与 mie-nolog 对照）
cd ../benchcmp
GOPROXY=https://goproxy.cn,direct GOSUMDB=off GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=3s -count=10

# 只量日志档成本
GOMAXPROCS=2 go test -run '^$' -bench 'Benchmark(Plaintext|JSONBody|BindSources)/(mie|mie-nolog)$' -benchmem -benchtime=3s -count=10
```

表格来自 `../benchcmp/fixtures/bench40.txt`，`bench40-bind-isolated.txt` 是 `BindSources/gin` 的隔离复测。解析脚本 `benchparse.mjs`，校验脚本 `verify15.mjs`。

## 方法

- 环境：Windows 11、Intel i7-8700K、Go 1.27.4、`GOMAXPROCS=2`。
- 命令与样本：`go test -run '^$' -bench . -benchmem -benchtime=3s -count=10`，丢掉首个预热样本后取中位数（9 个样本）。
- 场景与输入：`GET /hello`（`IN = struct{}`）、`POST /json`（8 字段 body）、`POST /full?page=3&sort=name` 加 `X-Tag` 与 `Cookie: sid=abc`（四种来源），payload 约 120 字节。
- `JSONBody` 只声明 body，`BindSources` 才带 query/header/cookie。
- 对照组：huma v2.41.0（humago 适配 `http.ServeMux`）、gin v1.12.0（无 cookie 绑定）、fuego v0.21.0（用 `http.ServeMux` 注册路由）。harness 在 `../benchcmp`，用 `replace github.com/baagod/mie => ../../mie` 测当前代码。
- 日志档：`mie-nolog` 用 `slog.New(slog.DiscardHandler)`；huma 与 gin 不内置访问日志；fuego 用 `WithLoggingMiddleware(DisableRequest, DisableResponse)`。harness 另有 `fuego-wl`（只 `WithoutLogger()`），不进表。
- 一致性：`smoke_test.go` 对每个库的三种场景断言 200 与 `{"ok":true}`，绑定写错会直接红。
- 噪声：钉到 2 线程后多数会话 ±5% 到 ±8%；每样本 1s 时见过 13% 到 35%，拉到 2s 才回到 7% 到 10%，所以用 3s。`-cpu=1` 试过，比 2 线程慢 2% 到 13%，主表维持 `GOMAXPROCS=2`。
- 未测：`-cpu=8/32`、网络与 TLS、生产编码器差异。
