# mie 基准记录（2026-12-06）

本文件是一次性测量记录，不是性能保证。改动热路径后应在同一工具链与硬件下重跑，并更新数字与日期。

> 后续：`b6b0cdd` 起响应头改为每响应新建切片（见 [design-send-carrier.md](design-send-carrier.md) §3），默认协商响应比本记录多 2 次分配（`Vary` + `Content-Type`）；本文件未重跑。

## 结论

本轮基于 mie（`c19132e`）、Go 1.27.4，在 Windows 11 / i7-8700K / `GOMAXPROCS=2` 下，与 stdlib、gin v1.12.0、huma v2.41.0、fuego v0.21.0 对比。每格 10 次采样，去掉首样本后取中位数。

- **分配与 stdlib 同一档**：Text 与 JSONHello 的 `B/op`、`allocs/op` 与 stdlib 完全一致（`b6b0cdd` 之后每响应另加 2 次，见文首注）；JSONBody 与 BindSources 各只多 1 次分配（+128B / +177B，另加响应头 2 次）。
- **真实载荷领先**：JSONBody、BindSources 比 gin 快 33%、27%，比 huma 快 4.6x、3.6x，比 fuego 快 2.9x、2.3x；相对 stdlib 下限只多 23.5%、27.2% 耗时。
- **纯文本不占优**：Text 下 stdlib 121ns、gin 142ns，mie 249ns。gin 用 1 次 48B 分配换到更低延迟；分配数只是成本项之一，瓶颈不在分配。
- 绝对耗时只对本机本轮成立，见「方法和复现」。

## 结果

单位 ns/op，括号内为 `B/op` 与 `allocs/op`。全部为访问日志关闭口径：`mie-nolog` 用 `slog.DiscardHandler`，gin 用 `ReleaseMode + Recovery()`，fuego 关闭请求/响应日志中间件，stdlib 无 recover 与内容协商。

| 场景（路由） | stdlib（下限） | mie-nolog | gin | huma | fuego |
|---|---|---|---|---|---|
| Text（GET /text） | 121（0 / 0） | 249（0 / 0） | 142（48 / 1） | 不适用 | 不适用 |
| JSONHello（GET /hello） | 344（17 / 2） | 493（17 / 2） | 365（33 / 3） | 1249（280 / 9） | 1743（641 / 18） |
| JSONBody（POST /json） | 1471（129 / 3） | 1817（257 / 4） | 2713（817 / 17） | 8384（1073 / 36） | 5309（2074 / 33） |
| BindSources（POST /full） | 2303（761 / 9） | 2929（938 / 10） | 4019（1562 / 27） | 10438（1746 / 46） | 6832（3011 / 44） |

Text 只有三家有对等出口：huma 没有裸 string 输出，fuego 没有对应路由；给它们补路由测到的是 harness 代码，不是框架。

18 格去掉首样本后极差 0.7% 到 6.6%，最差是 `BindSources/stdlib` 的 6.6%，其余不超过 3.3%。`JSONBody/fuego` 是唯一不稳定的格子：整场景两轮极差 17.7% 与 42.3%，隔离单跑后 1.2%，表中用隔离单跑。

## 怎么读

- **工作量不同**：huma 的 JSONBody 与 BindSources 含每请求 schema 校验；gin 与 fuego 的 BindSources 手动读 query、header、cookie（与 mie/huma 的声明式绑定等价）；stdlib 是手写下限，无 recover、无内容协商、无中间件。
- **JSON 引擎不同**：mie 与 stdlib 用 `encoding/json/v2`，gin v1.12.0、huma v2.41.0、fuego v0.21.0 默认用 `encoding/json` v1；JSONBody / BindSources 的耗时与分配差里含引擎代差，不全是框架开销。
- **协议写法不同**：mie、huma、fuego 默认 Accept 协商，但只有 mie 写 `Vary: Accept`（huma/fuego 不写，这也是 mie 每次协商多一条分配的原因）；gin 与 stdlib 用固定写法（`c.JSON` / `c.String` 与固定 `Content-Type`）。
- **panic 口径**：mie 内置不可关闭的 recover，因此给 gin 挂了 `gin.Recovery()`；stdlib 保持裸标准库。
- **Text 的 0 分配没有变成速度优势**：差距在每请求路径，不在分配次数；gin 的手写路由树更快，并用 1 次 48B 分配换到更低延迟。具体归因需要 pprof。
- 开日志的 mie 变体已移出 harness，不再跟踪。

## 方法和复现

- **环境**：Windows 11、Intel i7-8700K、Go 1.27.4、`GOMAXPROCS=2`。
- **采样**：`go test -run '^$' -bench . -benchmem -benchtime=3s -count=10 -timeout 1800s`；丢掉首个预热样本后取中位数（每格 9 个样本）。极差检查：去掉首样本后 ≤15%，Text 只允许三家。
- **场景与输入**：
  - Text：`GET /text`，返回纯文本 `"hello"`。
  - JSONHello：`GET /hello`，返回 `{"ok":true}`；`Plaintext` 是旧名。
  - JSONBody：`POST /json`，8 字段约 120B JSON，校验 `Name != ""`，返回 `{"ok":true}`。
  - BindSources：`POST /full?page=3&sort=name` + `X-Tag: t` + `Cookie: sid=abc` + 8 字段 JSON，校验五项输入，返回 `{"ok":true}`。
- **复现命令**：

```bash
cd ../benchcmp
GOPROXY=https://goproxy.cn,direct GOSUMDB=off GOMAXPROCS=2 go test -run '^$' -bench . -benchmem -benchtime=3s -count=10 -timeout 1800s
```

- **对照组**：stdlib（`net/http.ServeMux` + `encoding/json/v2`，无 recovery、无内容协商，作为下限）、huma v2.41.0（humago 适配 `http.ServeMux`）、gin v1.12.0（无 cookie 绑定）、fuego v0.21.0（用 `http.ServeMux` 注册路由）；harness 在 `../benchcmp`，用 `replace github.com/baagod/mie => ../../mie` 测当前代码，`TestSmoke` 对每个库与场景断言 200 与响应体。
- **旧轮口径**：数据与旧 harness 细节见 `../benchcmp/fixtures/`；bench40 及更早的 POST 数字含 64B / 2 次脚手架，跨轮比较要先扣掉，从 bench42 起请求体复用。
- **噪声**：钉到 2 线程后多数会话 ±5% 到 ±8%，所以用 3s 采样；未测 `-cpu=8/32`、网络与 TLS、生产编码器差异。
