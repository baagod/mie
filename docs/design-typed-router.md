# TypedRouter[C] 设计

状态：**已实施**（`typed.go` / `typed_test.go`）。

处理器契约（绑定、`OUT`、`Send`、错误出口）见 [design-handler.md](design-handler.md)。

## 意图

今天所有处理器都收 `*Ctx`。应用要把自己的东西带进处理器（DB 句柄、当前用户、租户），只有两条路：

```go
app := c.Get[*AppCtx](userKey{})   // 运行期，要自己约定 key
// 或者每个处理器开头断言一次
```

`WithContext[C]` 让应用在**注册期**声明一次「怎么从 `*Ctx` 造出 `*C`」，之后处理器直接收 `*C`，类型在编译期确定。

```go
app := r.WithContext(func(c *mie.Ctx) *AppCtx {
    return &AppCtx{Ctx: c, DB: globalDB, User: c.Get[*User](userKey)}
})

app.Get("/me", func(c *AppCtx, _ struct{}) *User {
    return c.User
})
```

## 非目标

- 不做 per-route 元数据、OpenAPI、路由字符串解析。
- 不让 `C` 替换 `*Ctx`。`C` 必须从 `*Ctx` 构造，绑定、协商、日志、恢复不变。
- 不做包级全局注册表。`d6879a4` 已把 `bind.Register` 与 `Encoders map[string]Encoder` 换成固定槽位。手写注册要承担归一化、去重、排序、与内置冲突判定六类维护，这里不倒退。
- 不做第二套 IN 校验，也不让 API 变成 16 个方法（`Get` / `GetBind` 各一套）。前者会让两条注册面规则不一致，后者会让 `Router` 分裂、同一个处理器写法不能通用。

## 方案

选中 A：与 `Router` 同形，只把第一个参数从 `*Ctx` 换成 `C`。无输入路由写 `func(c *AppCtx, struct{})`，`IN` 靠类型推断，不需要第二个方法名。

落选 B（收窄 `OUT`，`Get` / `GetBind` 各一套）：方法数翻倍，`OUT` 退化成 `any`，`He` 适配器要再造一套。A 让 `ctxHandler` 原样复用，同一个处理器写法在两种 Router 上通用。

## 已确认的决定

| # | 决定 | 要点 |
|---|---|---|
| D1 | 工厂懒执行 | 路由首次处理请求时才执行，没人用 `C` 的路由不执行。工厂内 panic 落在链内，`c.index` 能反映停在哪个中间件。 |
| D2 | `Use` 同时收 `func(*Ctx, IN)` 与 `func(C, IN)` | 前者直接进链，不构造 `C`。后者在本位置构造 `C` 后调用，靠 `C` 上的 `Next()` 推进链（由嵌入 `*mie.Ctx` 提升而来）。其他形状在注册期 panic。 |
| D3 | `WithContext` 返回快照 | 复制 `prefix` 与 `middlewares`，与 `Group` 共用 `Router.snapshot`，`in` 不继承。typed 面 `Use` 不外溢，两个 `WithContext` 互不影响。 |
| D4 | 工厂签名 `func(*Ctx) C`，不返回 error | 拒绝请求只发生在中间件（不调 `Next` 即可）。工厂只做组装，`typedHandler` 没有新的错误分支。 |
| D5 | `TypedRouter.WithContext` 派生更具体的上下文 | 签名 `WithContext[D mieCtxCarrier](factory func(C) *D) *TypedRouter[*D]`。`D` 必须是结构体类型，写指针类型会让工厂变成 `func(C) **D`。父上下文惰性构造、同请求复用，所以 `D` 持有的 `C` 与链上收 `C` 的中间件是同一实例。实现委托 `r.r.WithContext`，快照、前缀与 `*Ctx` 校验集中在 `Router.WithContext`，本方法另加 nil 工厂检查。 |

`Use` 的 `P` 无法用约束限定为 `C` 或 `*Ctx`，union 又不允许类型参数，所以 D2 只能靠 type switch。`WithContext` 的 `C` 另有私有接口约束 `[C mieCtxCarrier]`，值嵌入与命名字段包装在编译期就过不去。

## 已知代价

两套注册面：`Router` 与 `TypedRouter[C]`，处理器签名不同（`func(*Ctx, IN)` 与 `func(C, IN)`）。typed 面覆盖五个动词与 `Handle`，自定义方法不必退回 `Router`。

也评估过更彻底的形态：让 `Router` 自己带 `C`（`type Router[C any] struct`，`App` 内嵌 `Router[*Ctx]`，`WithContext[D]` 换 `C`），已实测可编译。放弃的理由是类型参数会扩散到导出的 `HandlerFunc`，要么泛型化成 `HandlerFunc[C, IN, OUT]`，要么保留两套处理器类型，爆炸半径比新增 `typed.go` 大。重复面的规模又由 HTTP 方法集封闭（五个动词加一个 `Handle`），不会随迭代增长。

## 设计

### 实现要点

`TypedRouter` 的五个动词与 `Handle` 各一行委托给 `Router`。`Use` 的 typed 分支走 `typedHandler`，把 `TypedHandler[C, IN, OUT]` 包成 `HandlerFunc[IN, OUT]`；普通分支直接交给 `Router.Use`。`Group` 只换底层 `Router`，工厂跟随。签名与函数体以 `typed.go` 为准，不在此处复制。

### 机制：层键缓存

`typedContext` 用每层 `TypedRouter` 独有的 `key *int` 把工厂结果写进 `c.typed`。`typedHandler` 与 `TypedRouter.WithContext`（解析父上下文）都走它，四条性质都来自这一处：

- 工厂每请求最多跑一次：链上任意多个中间件与处理器共享同一个值。
- 整链共享同一份 `C`：`C` 恒为指针，任何一处的写入对下游可见。
- 层与层互不干扰：键是层身份而不是类型，同类型派生（含派生回祖先类型）不会命中对方缓存。
- 不经过 `c.Value`：`Value` 会回退到 `req.Context()`，把框架内部键暴露进 context 查找路径。

### 校验

- `Router.Use` 与 `Router.Handle` 的 nil 中间件、nil 处理器都在注册期 panic（`mie: Use requires a non-nil middleware` / `mie: HandlerFunc must not be nil`），不留到首个请求。
- typed 入口的 nil 由 `typedHandler` 统一判定。`Use` 的 typed 分支与 `TypedRouter.Handle` 会先包成非 nil 闭包，`Router` 侧检查看不到，panic `mie: TypedHandler must not be nil`。
- 工厂返回 nil 或错误的 `*Ctx` 在请求期 panic。注册期无法预跑工厂，伪造 `*Ctx` 会改变只读传入的语义。错误为 `mie: WithContext factory returned nil or a *<具体类型> with wrong *Ctx`，类型名由 `reflect.TypeFor[*C]()` 给出，派生链上报 `*D`。
- IN 与中间件 IN 的一致性沿用 `Router.Use` 的 `r.in` 校验，TypedRouter 不新增规则。
- `factory == nil` 或 `C` 不是结构体时，注册期 panic `mie: WithContext requires a non-nil factory and a struct context`。
- `C` 的形态主要由约束 `[C mieCtxCarrier]` 在编译期拒绝：值嵌入 `Ctx`、命名字段包装、`C = Ctx` 都过不了编译。`**Ctx` 能过约束（`*Ctx` 自身有 `mieCtx`），但 `Kind()` 不是结构体，被同一个注册期检查拦下。判定依据是指针嵌入把 `*Ctx` 的 `mieCtx()` 提升到值 `C`，值嵌入只提升到 `*C`。
- 跨层指针嵌入允许。链上任何一层值嵌入 `Ctx` 也能编译，但工厂返回时 `mieCtx()` 指不回本次请求的 `*Ctx`，首个请求就会 panic。
- `TypedRouter.WithContext` 另有一条注册期 panic：工厂为 nil 报 `mie: WithContext requires a non-nil factory`。

### 成本

- 用了 `WithContext` 的路由：每请求多一次切片扫描 + 一次类型断言，量级与 `Bind` 相同。
- 没用 `WithContext` 的应用：零改动、零成本（`c.typed` 仍为 nil）。

### 边界

- 同一个 `Router` 调两次 `WithContext`、不同 `C`：两个独立键。
- 派生链 `C → D → E` 可任意长。每层只解析上一层的缓存值，父上下文每请求至多构造一次。
- 工厂看到的是首次被调用那一刻的 `store`。D1 懒执行下工厂在链上首次使用 `C` 的位置运行，依赖的中间件（如写入 `*User` 的鉴权）必须排在首个用到 `C` 的元素之前，否则工厂读到空值。
- 处理器上下文恒为 `*C`，`C` 必须通过指针嵌入拿到 `*Ctx`（直接嵌或跨层嵌）。`C = Ctx` 不放行（`Ctx` 没有嵌入自己），要直接用 `*Ctx` 就用 `Router`。跨层时编译期只认方法集，链上值嵌入 `Ctx` 会在首个请求 panic，不会静默分叉。
- `Ctx` 不跨请求，`store` 随请求结束，不存在跨请求串值。

## 组合

`C` 之间靠 Go 的结构体嵌入组合，框架不做特殊处理。`type AppCtx struct { *authctx.AuthCtx; DB *sql.DB }` 自动获得内层的方法与 `Next()`，工厂写 `&AppCtx{AuthCtx: authctx.New(base), DB: db}` 即可。`*AuthCtx` 与 `*AppCtx` 是两个不同的上下文类型，各自的 typed 中间件不能互换。

第三方包应当成对提供「中间件 + 工厂」：中间件把 `User` 这类请求态写进 `store` 并用错误拒绝，工厂只做组装。工厂没有错误通道，且它在链上早于 typed 中间件执行。让工厂承担拒绝，会跳过本该运行的用户中间件。

## 已定的实现选择

- 不加 `HeC[C, IN]`：typed 处理器自己写 `(any, error)` 即可，真用到再议。
- `typed.go` 单独成文件；`Router` 只多一个 `snapshot`，`Group` 与 `WithContext` 共用它。

## 测试

行为用例在 `typed_test.go`，这里只记不显然的几点：

- `C` 没有通过指针嵌入拿到 `*Ctx`（值嵌入、命名字段）时编译失败。
- 链上某层值嵌入 `Ctx` 能编译，但首个请求 panic（工厂返回值校验 `mieCtx() == c`）。
- typed 中间件与处理器共享同一份绑定缓存。
- typed 面是快照，父层之后再 `Use` 不进 typed 面。
