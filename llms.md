# mie

> mie 是建立在 net/http 上的类型化 Go HTTP 框架，零外部依赖。处理器在注册期声明输入输出类型：输入按 Content-Type 解码并被路径、查询、请求头上的 tag 覆盖，输出按显式媒体或 Accept 协商编码。

- 模块：`github.com/baagod/mie`（Go 1.27.4）
- 核心类型：`App`（实现 `http.Handler`）、`Router`、`Ctx`、`Config`、`Format[T, M]`（`Result[T]`/`JSON[T]`/`HTML[T]` 等别名）、`Media`、`Header`
- 设计文档：`docs/design-handler.md`、`docs/design-render.md`、`docs/design-typed-router.md`、`docs/design-ip.md`
- 变更记录：`CHANGELOG.md`

## Go 系列 Agent Skills 与使用时机

状态：**现行**。19 个 `golang-*` 技能装在全局 `~/.agents/skills/`，不随仓库分发；本节只记录「有哪些、什么时候该叫、什么时候不该叫」。

## 调用方式

- 显式：调用 `skill` 工具，`name` 传技能名（如 `golang-testing`）。
- 隐式：任务描述命中技能 `description` 时，DSH 会自动加载。
- 名字必须是 kebab-case（`[a-z0-9]+(-[a-z0-9]+)*`），**不允许点号**——`go1.27-changes` 会报 `invalid skill name`，必须改名成 `go1-27-changes` 才能被扫描到。
- 技能正文是英文，回复仍按 `AGENTS.md` 用中文。

## 总表

| 技能 | 什么时候用 | 什么时候别用 |
|---|---|---|
| `golang-code-style` | 写/审 Go 代码、定项目风格、判断注释该不该留 | 起名用 `golang-naming`；lint 配置用 `golang-lint`；文档注释用 `golang-documentation` |
| `golang-naming` | 新增公开 API、纠结 `New`/`NewXxx`、`ErrXxx`、布尔名、包名、测试名 | 纯格式问题用 `golang-code-style` |
| `golang-documentation` | 写 godoc、README、CONTRIBUTING、Example 测试、文档站 | 只是改注释措辞时不必，`golang-code-style` 够用 |
| `golang-structs-interfaces` | 设计类型、接口、嵌入、类型断言/switch、字段 tag、指针 vs 值接收者 | 并发安全用 `golang-concurrency`；错误类型用 `golang-error-handling` |
| `golang-error-handling` | 造 error、`%w` 包装、`errors.Is/As`、`errors.Join`、自定义错误、panic/recover、slog 日志 | 只是判断「要不要返回 error」属于 API 设计，见 `golang-structs-interfaces` |
| `golang-concurrency` | goroutine 生命周期、channel 所有权与方向、`sync.Mutex/Map/Once`、errgroup、worker pool、fan-out/fan-in | 单请求内的分配问题用 `golang-performance` |
| `golang-context` | ctx 跨层传播、取消/超时、`context.WithoutCancel`、request-scoped 值 | 别用它存业务依赖——依赖走构造器或 `TypedRouter` |
| `golang-data-structures` | 选 slice/map、预分配、`slices`/`maps` 包、`container/*`、泛型集合、`unsafe`/`weak` | 「怎么让这段更快」先看 `golang-performance` |
| `golang-design-patterns` | 函数选项、构造器 API、`init`/全局状态、枚举、panic vs error、资源生命周期、优雅关闭、重试、架构风格 | DI 容器不适用（见下节）；本仓库也不需要 |
| `golang-performance` | **已经定位到瓶颈**后的优化：减少分配、CPU、内存布局、池化、GC 调优、热路径 | 还没测就用 `golang-benchmark`，否则是在猜 |
| `golang-benchmark` | 写/跑 benchmark、pprof、benchstat 对比、CI 基准回归、Prometheus 运行时指标 | 只是「感觉慢」不等于有瓶颈，先 profile |
| `golang-testing` | 表驱动、并行测试、fuzz、fixture、goleak、快照、覆盖率、集成测试、测试命名 | 排查线上/运行期故障用 `golang-troubleshooting` |
| `golang-troubleshooting` | 崩溃、死锁、race、行为诡异时的系统排查；pprof、Delve、GODEBUG | 已知根因后的修复用 `golang-safety`/`golang-concurrency` |
| `golang-safety` | nil panic、typed-nil、`append` 共享底层数组、int64→int32 截断、float `==`、循环里的 `defer`、防御性拷贝、零值可用 | 安全漏洞（注入/加密/SSRF）用 `golang-security` |
| `golang-security` | 注入、加密、路径穿越、SSRF、安全响应头、cookie、密钥、日志 PII、gosec、race、fuzz | 非安全性的防御式代码用 `golang-safety` |
| `golang-refactoring` | 函数/类型过大、改名字、抽函数/接口、跨包移动、import cycle、覆盖率兜底、stacked PR | 只是升级语言特性用 `golang-modernize` |
| `golang-modernize` | 用新语言特性、弃用告警、Go 版本升级、CI/tooling 刷新、`go fix` | 结构性重构用 `golang-refactoring` |
| `golang-lint` | 配 `.golangci.yml`、选 linter、`nolint` 抑制、解读 lint 输出 | 把 lint 接进流水线用 `golang-continuous-integration` |
| `golang-continuous-integration` | 写/改 `.github/workflows/*.yml`、加 lint/SAST/覆盖率/漏洞扫描、Dependabot/Renovate、GoReleaser、Docker 发布、PR 自动审查 | 本地单次跑 lint 用 `golang-lint` |

## 按任务组合

**新增或修改公开 API**：先按 `AGENTS.md` 的「方案前置检查」写前提清单，再让 `golang-structs-interfaces` 定形状、`golang-naming` 定名字、`golang-documentation` 写注释与 Example，最后 `golang-testing` 补契约测试。

**性能问题**：`golang-benchmark` 先建立可复现的基线 → 用 pprof 定位 → `golang-performance` 选优化模式 → 需要时下沉到 `golang-data-structures` / `golang-concurrency`。没有基线不动手。

**修 bug**：`golang-troubleshooting` 找根因 → `golang-safety`（或 `golang-concurrency`）确认修复方向 → `golang-testing` 先写能稳定复现的用例，再改实现。

**重构**：`golang-refactoring` 管安全网与变换手段，`golang-testing` 保证行为不变；改完再决定要不要 `golang-modernize`。

**升级 Go 版本**：`golang-modernize` 负责 `go fix` 与弃用项，`golang-continuous-integration` 同步 CI 的 Go 版本；`docs/go-http-changes.md` 记录 net/http 行为变化。

**安全审查**：`golang-security`；涉及依赖注入/第三方库选型时它也会给判断。

## 与仓库约束的冲突

这些技能面向通用 Go 项目，落到本仓库要按下面的规则裁剪：

- **零外部依赖**：`golang-testing` 里的 testify/mock、`golang-error-handling` 里的 `samber/oops`、`golang-design-patterns` 里的 samber/fx、cobra/viper 示例都只当方法参考，不引入依赖。
- **不装 DI 容器**：`golang-design-patterns` 的 wire/dig/fx 部分不适用；依赖走构造器或 `TypedRouter`。
- **goleak 是第三方**：本仓库用原生 `testing` + `go test -race` 覆盖泄漏，不新增 `go.uber.org/goleak`。
- **CI 现状只有 `go vet` + `go test -race`**：`golang-continuous-integration` 的完整流水线建议要先确认再落地，不要一次性加满。
- **`go fix` 会直接改文件**：`golang-modernize` 的 `go fix ./...` 应在临时副本里跑，`git diff` 审过再手工应用。
- **golangci-lint 必须用当前 toolchain 重编**：旧版本会因 export data 版本不匹配报假绿。装完先跑一次确认 `0 issues` 是真结果。

## 维护

```bash
# 装到全局，避免污染仓库
cd ~ && npx skills add https://github.com/samber/cc-skills-golang --skill <name> -g -y
# 查看
ls ~/.agents/skills | grep golang
```

锁文件是 `~/.agents/.skill-lock.json`（version 3）。删除技能时目录和锁文件里的条目要一起删，否则 `npx skills` 仍认为它存在。

`add --dry-run` 对 `skills` CLI 不生效，仍会真装；`-y` 在项目目录下会把技能装进项目，务必先 `cd ~`。
