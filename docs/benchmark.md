# mie 基准记录（2026-12-08，Linux）

本文件是一次性测量记录，不是性能保证。改动热路径后应在同一工具链与硬件下重跑，并更新数字与日期。

本轮基于 `0cc0afb`（含 `b6b0cdd` 响应头改动与热路径池化优化：请求体缓冲复用、`*route` 预规划 `*bind.Plan`、零分配 Cookie 扫描、值结构体 `IN` 池化）。2026-12-06 的 Windows/i7 旧记录已被本轮取代（见 git 历史），不与本轮跨机比较。

## 结论

本轮基于 mie `0cc0afb`、Go 1.27.4，在 Linux 容器（2 vCPU，Intel Xeon 6985P-C）/ `GOMAXPROCS=2` 下，与 stdlib、chi v5.5.0、gin v1.12.0、huma v2.41.0、fuego v0.21.0 同轮交错对比。每格 10 个样本，取中位数与 95% 置信区间；不再手算极差。

- **POST JSON 做到与空 GET 同分配（比 stdlib 少 62% 字节）**：**JSONBody（8 字段 JSON 绑定）仅分配 49B / 4 allocs，与空 GET（JSONHello，49B / 4 allocs）完全一致，比裸 stdlib（129B / 3 allocs）少 62% 字节**；BindSources（481B / 8 allocs）字节与分配次数双双反超裸 stdlib（761B / 9 allocs），且耗时统计打平（`~`）。
- **同引擎同 recovery 下全场景压过 chi**：与同用 `encoding/json/v2` 且挂 `middleware.Recoverer` 的 chi 相比，四个场景耗时全胜（Text 快 46.1%、JSONHello 快 20.0%、JSONBody 快 8.4%、BindSources 快 14.0%），且内存字节省 57%–91%。
- **真实载荷大幅领先**：JSONBody 比 gin 快 43.4%，是 fuego 的 3.44 倍、huma 的 5.14 倍；BindSources 比 gin 快 37.3%，是 fuego 的 2.82 倍、huma 的 4.15 倍；相对裸 stdlib 下限，JSONBody 只多 14.2% 耗时，BindSources 统计无显著差异。
- **相对 v0.14.0 的优化收益**：JSONBody 耗时 -9.86%、字节 -83.04%（289B → 49B）、分配 -33.33%（6 → 4）；BindSources 耗时 -14.95%、字节 -50.41%（970B → 481B）、分配 -33.33%（12 → 8）；Text 与 JSONHello 无回归（`~`）。
- **纯文本不占优**：Text 下 stdlib 90.5ns、gin 110.1ns、mie 227.2ns；差距在标准库 `http.ServeMux` 路由、内置 recover 与默认 Accept 协商，不在分配数。
- 绝对耗时只对本环境本轮成立，见「方法和复现」。

## 结果

单位 ns/op；括号内为 `B/op` 与 `allocs/op`，加粗标出每行不含 stdlib 下限的最优值。全部为访问日志关闭口径，chi 挂 `middleware.Recoverer`，gin 用 `ReleaseMode + Recovery()`。

| 场景（路由） | stdlib（下限） | chi | mie | gin | huma | fuego |
|---|---|---|---|---|---|---|
| Text（GET /text） | 90.5 (0 / 0) | 421.5 (368 / 2) | 227.2 (32 / 2) | **110.1 (48 / 1)** | 不适用 | 1294.0 (680 / 19) |
| JSONHello（GET /hello） | 277.2 (17 / 2) | 552.4 (385 / 4) | 441.9 (49 / 4) | **291.3 (33 / 3)** | 964.8 (280 / 9) | 1516.0 (641 / 18) |
| JSONBody（POST /json） | 1073 (129 / 3) | 1337 (497 / 5) | **1225 (49 / 4)** | 2163 (817 / 17) | 6297 (1073 / 36) | 4209 (2074 / 33) |
| BindSources（POST /full） | 1684 (761 / 9) | 2150 (1130 / 11) | **1850 (481 / 8)** | 2950 (1449 / 23) | 7670 (1682 / 46) | 5209 (2770 / 44) |

Text 有五家有对等出口：huma 只能返回 `struct{ContentType string; Body []byte}`，没有裸 string 输出；fuego 走原生 `(string, error)` 出口。给 huma 补 route 测到的是 harness 包装，不是框架。

23 格全部 `n=10`；相对 mie 的对比除 BindSources 下 stdlib 为统计无显著差异（`~`，`p=0.165`）外，其余均 `p=0.000`。95% CI：mie 四格全部在 ±1%–±3%，`stdlib` / `huma` 在 ±1%–±13%，`gin` 在 ±2%–±13%，`chi` / `fuego` 在 ±6%–±23%，量级差距不受影响。原始输出由同一预编译二进制分两批各 5 轮（共 10 轮旋转交错）连续跑齐，未挑样本。

## 怎么读

- **为什么 POST 分配能低于裸 stdlib**：mie 池化复用了 `<= 4 KiB` 定长请求体缓冲（`Ctx.Body()` 仅在本次请求生命周期内有效，跨请求留存传 `c.Body(true)`）与值结构体 `*IN`，并零分配扫描 `Cookie` 头；而手写 stdlib 的 `json.UnmarshalRead` 与 `r.Cookie` 每次请求都走独立分配。
- **环境不同**：本轮是 Linux 2 vCPU 容器上的 Xeon 6985P-C，和 2026-12-06 的 Windows/i7 旧记录不是同一台机器；绝对值和跨库倍率都不能与旧表直接比，旧表只作历史存档。
- **工作量不同**：huma 的 JSONBody 与 BindSources 含每请求 schema 校验；chi、gin 与 fuego 的 BindSources 解码 `bodyIn` 后手动读 query、header、cookie（与 mie/huma 的声明式四来源绑定等价）；stdlib 是手写下限，无 recover、无内容协商、无中间件。
- **JSON 引擎不同**：mie、stdlib 与 chi 用 `encoding/json/v2`，gin v1.12.0、huma v2.41.0、fuego v0.21.0 默认用 `encoding/json` v1；与 gin / huma / fuego 的耗时与分配差里含引擎代差，不全是框架开销。剥离引擎代差后的纯框架税直接看 chi vs mie。
- **协议写法不同**：mie、huma、fuego 默认 Accept 协商，但只有 mie 写 `Vary: Accept`（huma/fuego 不写，这也是 mie 每次协商多一条分配的原因）；stdlib、chi 与 gin 用固定写法（固定 `Content-Type` / `c.JSON` / `c.String`）。
- **panic 口径**：mie 内置不可关闭的 recover，因此给 chi 挂了 `middleware.Recoverer`、给 gin 挂了 `gin.Recovery()`；stdlib 保持裸标准库。
- **内存字节差距**：chi 每请求需 `r.WithContext(...)` 浅拷贝 `*http.Request` 挂载路由上下文（约 320B+），而 mie 不复制请求对象、只池化 `Ctx`，因此四场景字节数 mie 全部低于 chi。
- 开日志的 mie 变体已移出 harness，不再跟踪。

## 方法和复现

- **环境**：Linux（2 vCPU 容器）、Intel Xeon 6985P-C、Go 1.27.4、`GOMAXPROCS=2`；云端容器 `/tmp` 不可执行，跑 harness 时把 `TMPDIR` 指到工作区。
- **采样**：benchcmp 的 `scripts/bench-run.mjs` 预编译测试二进制，10 轮 × 3s 交错、每轮旋转库序，每库独立 `-test.count=1`；每格 `n=10`。用 `benchstat` 的 95% CI 与 p 值判定，不再手算极差。本轮因单条命令 590s 超时限制，使用同一预编译二进制分两批各 5 轮按原旋转顺序连续跑齐。
- **场景与输入**：
  - Text：`GET /text`，返回纯文本 `"hello"`。
  - JSONHello：`GET /hello`，返回 `{"ok":true}`；`Plaintext` 是旧名。
  - JSONBody：`POST /json`，8 字段约 120B JSON，校验 `Name != ""`，返回 `{"ok":true}`。
  - BindSources：`POST /full?page=3&sort=name` + `X-Tag: t` + `Cookie: sid=abc` + 8 字段 JSON，校验五项输入，返回 `{"ok":true}`。
- **复现命令**：

```bash
cd ../go/benchcmp
GOMAXPROCS=2 node scripts/bench-run.mjs > fixtures/bench-6libs-0cc0afb.txt
benchstat -col='/lib@(mie-nolog stdlib chi gin fuego huma)' -row=.name fixtures/bench-6libs-0cc0afb.txt
```

- **对照组**：stdlib（`net/http.ServeMux` + `encoding/json/v2`，无 recovery、无内容协商，作为下限）、chi v5.5.0（`middleware.Recoverer` + `encoding/json/v2`，同引擎同 recovery 轻量对照）、huma v2.41.0（humago 适配 `http.ServeMux`）、gin v1.12.0（无 cookie 绑定）、fuego v0.21.0（用 `http.ServeMux` 注册路由）；harness 在 `../go/benchcmp`，用 `replace github.com/baagod/mie => ../../mie` 测当前代码，`TestSmoke` 对每个库与场景断言 200 与响应体。
- **原始数据**：6 库原始输出未入库，上方复现命令会在 `../go/benchcmp/fixtures/` 下生成 `bench-6libs-0cc0afb.txt`；历史轮见 `../go/benchcmp/fixtures/README.md`（其中 `bench-linux-xeon.txt` 是上一轮 5 库数据，不含 chi，不能直接对照本表），bench40 及更早的 POST 数字含 64B / 2 次脚手架，跨轮比较要先扣掉。
- **未覆盖**：`-cpu=8/32`、网络与 TLS、生产编码器差异；CI 宽窄见上文。
