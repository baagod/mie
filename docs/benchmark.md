# mie 基准记录（2026-12-08，Linux）

本文件是一次性测量记录，不是性能保证。改动热路径后应在同一工具链与硬件下重跑，并更新数字与日期。

本轮基于 `27f80c0`（已含 `b6b0cdd` 的响应头改动：默认协商响应每请求 +2 次分配、+32B）。2026-12-06 的 Windows/i7 旧记录已被本轮取代（见 git 历史），不与本轮跨机比较。

## 结论

本轮基于 mie `27f80c0`、Go 1.27.4，在 Linux 容器（2 vCPU，Intel Xeon 6985P-C）/ `GOMAXPROCS=2` 下，与 stdlib、gin v1.12.0、huma v2.41.0、fuego v0.21.0 对比。每格 10 个样本，取中位数与 95% 置信区间；不再手算极差。

- **分配接近 stdlib**：Text / JSONHello 比 stdlib 多 32B、2 次分配，JSONBody 多 160B、3 次，BindSources 多 209B、3 次；多出的固定成本是每响应的 `Vary` 与 `Content-Type` 两条 `[]string`（见 [design-send-carrier.md](design-send-carrier.md) §3）。
- **真实载荷领先**：JSONBody 比 gin 快 38.9%，是 fuego 的 3.18 倍、huma 的 4.51 倍；BindSources 比 gin 快 28.5%，是 fuego 的 2.59 倍、huma 的 3.28 倍；相对 stdlib 下限分别多 27.9%、24.2% 耗时。
- **纯文本不占优**：Text 下 stdlib 91.5ns、gin 118.8ns、mie 233.9ns；mie 的 32B / 2 次分配换不到低延迟，差距在每请求路径，不在分配数。
- 绝对耗时只对本环境本轮成立，见「方法和复现」。

## 结果

单位 ns/op；括号内为 `B/op` 与 `allocs/op`。全部为访问日志关闭口径，gin 用 `ReleaseMode + Recovery()`。

| 场景（路由） | stdlib（下限） | mie | gin | huma | fuego |
|---|---|---|---|---|---|
| Text（GET /text） | 91.5 (0 / 0) | 233.9 (32 / 2) | **118.8 (48 / 1)** | 不适用 | 1370.5 (680 / 19) |
| JSONHello（GET /hello） | 279.4 (17 / 2) | 440.1 (49 / 4) | **291.4 (33 / 3)** | 963.9 (280 / 9) | 1592.0 (641 / 18) |
| JSONBody（POST /json） | 1091 (129 / 3) | **1395 (289 / 6)** | 2284 (817 / 17) | 6288 (1073 / 36) | 4431 (2073.5 / 33) |
| BindSources（POST /full） | 1872 (761 / 9) | **2325 (970 / 12)** | 3250 (1449 / 23) | 7630 (1682 / 46) | 6016 (2770 / 44) |

Text 有四家有对等出口：huma 只能返回 `struct{ContentType string; Body []byte}`，没有裸 string 输出；fuego 本轮补了原生 `(string, error)` 出口。给 huma 补 route 测到的是 harness 包装，不是框架。

19 格全部 `n=10`；相对 mie 的对比均 `p=0.000`，没有 `~`。95% CI 多数在 ±1%–±5%，`BindSources` 与 `fuego` 偏宽（±9%–±16%），量级差距不受影响。原始输出由一次 590s 超时的云端跑（8–9 轮）按原旋转顺序补 1 轮拼齐，每格取前 10 个样本，未挑样本。

## 怎么读

- **环境不同**：本轮是 Linux 2 vCPU 容器上的 Xeon 6985P-C，和 2026-12-06 的 Windows/i7 旧记录不是同一台机器；绝对值和跨库倍率都不能与旧表直接比，旧表只作历史存档。
- **工作量不同**：huma 的 JSONBody 与 BindSources 含每请求 schema 校验；gin 与 fuego 的 BindSources 解码 `bodyIn` 后手动读 query、header、cookie（与 mie/huma 的声明式四来源绑定等价）；stdlib 是手写下限，无 recover、无内容协商、无中间件。
- **JSON 引擎不同**：mie 与 stdlib 用 `encoding/json/v2`，gin v1.12.0、huma v2.41.0、fuego v0.21.0 默认用 `encoding/json` v1；JSONBody / BindSources 的耗时与分配差里含引擎代差，不全是框架开销。
- **协议写法不同**：mie、huma、fuego 默认 Accept 协商，但只有 mie 写 `Vary: Accept`（huma/fuego 不写，这也是 mie 每次协商多一条分配的原因）；gin 与 stdlib 用固定写法（`c.JSON` / `c.String` 与固定 `Content-Type`）。
- **panic 口径**：mie 内置不可关闭的 recover，因此给 gin 挂了 `gin.Recovery()`；stdlib 保持裸标准库。
- **Text 仍不占优**：stdlib 91.5ns、gin 118.8ns，mie 233.9ns；差距在每请求路径，gin 的手写路由树更快。具体归因需要 pprof。
- 开日志的 mie 变体已移出 harness，不再跟踪。

## 方法和复现

- **环境**：Linux（2 vCPU 容器）、Intel Xeon 6985P-C、Go 1.27.4、`GOMAXPROCS=2`；云端容器 `/tmp` 不可执行，跑 harness 时把 `TMPDIR` 指到工作区。
- **采样**：benchcmp 的 `scripts/bench-run.mjs` 预编译测试二进制，10 轮 × 3s 交错、每轮旋转库序，每库独立 `-test.count=1`；每格 `n=10`。用 `benchstat` 的 95% CI 与 p 值判定，不再手算极差。本轮因单条命令 590s 超时，实际跑了 8–9 轮，再按原旋转顺序补 1 轮拼齐，每格取前 10 个样本。
- **场景与输入**：
  - Text：`GET /text`，返回纯文本 `"hello"`。
  - JSONHello：`GET /hello`，返回 `{"ok":true}`；`Plaintext` 是旧名。
  - JSONBody：`POST /json`，8 字段约 120B JSON，校验 `Name != ""`，返回 `{"ok":true}`。
  - BindSources：`POST /full?page=3&sort=name` + `X-Tag: t` + `Cookie: sid=abc` + 8 字段 JSON，校验五项输入，返回 `{"ok":true}`。
- **复现命令**：

```bash
cd ../go/benchcmp
GOMAXPROCS=2 node scripts/bench-run.mjs > fixtures/bench-linux-xeon.txt
benchstat -col='/lib@(mie-nolog stdlib gin fuego huma)' -row=.name fixtures/bench-linux-xeon.txt
```

- **对照组**：stdlib（`net/http.ServeMux` + `encoding/json/v2`，无 recovery、无内容协商，作为下限）、huma v2.41.0（humago 适配 `http.ServeMux`）、gin v1.12.0（无 cookie 绑定）、fuego v0.21.0（用 `http.ServeMux` 注册路由）；harness 在 `../go/benchcmp`，用 `replace github.com/baagod/mie => ../../mie` 测当前代码，`TestSmoke` 对每个库与场景断言 200 与响应体。
- **原始数据**：`../go/benchcmp/fixtures/bench-linux-xeon.txt`；旧轮细节见 `../go/benchcmp/fixtures/README.md`，bench40 及更早的 POST 数字含 64B / 2 次脚手架，跨轮比较要先扣掉。
- **噪声**：2 vCPU 容器的 CI 多数 ±1%–±5%，BindSources 与 fuego ±9%–±16%；未测 `-cpu=8/32`、网络与 TLS、生产编码器差异。
