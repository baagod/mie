# mie.Error 错误链设计

| 项目 | 说明 |
| ----- | ----- |
| 状态 | 已实现 |
| 范围 | `error.go` 与 `logger.go`；不改 `send.go` 与 `Config.ErrorHandler` |
| 关联文档 | [design-handler.md](design-handler.md)、[decisions.md](decisions.md) |

## 1. 摘要

本方案在 `*mie.Error` 上新增未导出字段 `err error` 及 `Wrap`、`Unwrap`、`Is` 三个方法，同时在 `Ctx.logAccess` 中递归剥离错误树内所有带根因的 `*mie.Error` 壳（兼容单链 `fmt.Errorf` 与多链 `errors.Join`），将最底层根因写入 `cause` 属性。改动仅涉及 `error.go` 与 `logger.go` 两个文件，不改变现有构造器签名、错误响应格式与正常请求热路径分配。

当前框架中，处理器返回底层错误会按 500 原样写出给客户端，若改用 `Status503ServiceUnavailable("服务繁忙")` 遮蔽内部细节，访问日志便丢失底层根因。引入错误链后，直接返回 `*Error` 或 `Wrap` 结果时对外响应只写 `Error.Text`（外层再套 `fmt.Errorf` / `errors.Join` 时仍按标准库 `Error()` 拼接，前缀与兄弟错误原文会写出，但内部 `err` 不泄露），对内单条 `access` 日志同时记录 `error` 与底层 `cause`，且支持标准库 `errors.Is` 与 `errors.AsType` 穿透。

## 2. 现状基线与非目标

基线提交：`4d64361`。

| 位置 | 当前行为 | 与本方案的关系 |
| ----- | ----- | ----- |
| `error.go:9-23` | `Error` 仅含 `Status int`、`Text string`（24 B），`Error()` 返回 `e.Text` | 新增未导出 `err error` 及三方法，保留 `Error()` 行为 |
| `logger.go:47-61` | `logAccess` 预分配容量 8 的 `attrs`，写入 7 个固定字段，非空 `err` 追加 `slog.Any("error", err)` | 容量提到 9（栈上不逃逸），在追加 `error` 后递归剥离 `*Error` 壳并追加 `cause` |
| `send.go:150-209` | `finish` 凭 `errors.Is(err, context.Canceled)` 判 499；`writeError` 凭 `errors.AsType[*Error](err)` 取状态码，写 `err.Error()` | 无需改动，自动兼容包装错误且不泄露 `e.err` |
| `helper.go:24-29` | `nilErr` 将装箱的 typed-nil 指针归一为 `nil` | `Wrap` 入口复用 `nilErr` 清洗入参 |
| `codecs.go:9-12` | 框架支持 8 种媒体编解码（内置 JSON 与 XML） | `err` 未导出，编解码器序列化 `*Error` 时均忽略该字段 |

本方案明确不做以下改动：

* 不改动 `send.go` 中的 `writeError` 写出格式，不引入结构化 JSON 错误信封。
* 不改动 `NewError`、`Status*` 构造器与 `Config.ErrorHandler` 签名。
* 不在 `Error` 上提供多根因累积（`errors.Join` 语义），单实例只持有一个底层 `err`。

## 3. 方案设计与核心取舍

### 3.1 `error.go` 改动

顶部 `import` 块（`error.go:3-5`）新增 `"errors"`，在 `type Error struct` 至 `NewError` 之间（`error.go:9-17`）新增 `err` 字段与 `Unwrap`、`Is`、`Wrap` 三个方法：

```go
package mie

import (
	"errors"
	"net/http"
)

// Error 让 handler 返回指定 HTTP 状态码的错误。
// Text 会原样写给客户端；err 为内部根因，未导出，不参与编解码序列化。
type Error struct {
	Status int
	Text   string
	err    error
}

// Error 实现 error 接口，仅返回对外文案 Text。
func (e *Error) Error() string { return e.Text }

// Unwrap 返回包装的底层错误，供标准库 errors.Is 与 errors.AsType 穿透。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// Is 判断目标是否为同状态码与文案的 *Error；目标自身含根因时，要求根因也匹配。
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok || e == nil || t == nil {
		return false
	}
	return e.Status == t.Status && e.Text == t.Text && (t.err == nil || errors.Is(e.err, t.err))
}

// Wrap 挂载底层根因并返回新 *Error；不修改原实例，原实例已有根因时会被替换。
func (e *Error) Wrap(err error) *Error {
	if e == nil {
		return nil
	}
	if err = nilErr(err); err == nil || err == e {
		return e
	}
	return &Error{Status: e.Status, Text: e.Text, err: err}
}

...
```

> **Why & What - `Wrap` 返回新实例并替换旧根因**
>
> **What:** `Wrap` 分配并返回新的 `*Error`，保持原接收者不可变；接收者已有 `err` 时用新入参替换。
>
> **Why:** 业务代码常将 `var ErrBusy = mie.Status503ServiceUnavailable("服务繁忙")` 定义为包级哨兵并在多协程中并发调用 `.Wrap(err)`。不可变拷贝保证并发安全且杜绝错误链成环。该设计不解决单次请求累积多个并发根因的需求，调用方需多根因时应先 `errors.Join` 再传入 `Wrap`。
>
> **Alternatives considered:**
>
> * *原地修改 `e.err` 并返回 `e`*：省去一次 40 B 堆分配，但包级哨兵在并发请求间会触发数据竞态与错误串味。
> * *重复 `Wrap` 时自动 `errors.Join(e.err, err)`*：保留历史根因，但会额外引入切片分配，并让 `Is` 的根因比较语义变复杂。
>
> **Fallback:** 若后续确有多根因需求，可新增独立方法而不破坏 `Wrap` 的单一根因语义。

> **Why & What - `Is` 在 `t.err == nil` 时通配、非空时校验根因**
>
> **What:** 当 `target` 为 `*Error` 且 `t.err == nil` 时，仅比较 `Status` 与 `Text`；当 `t.err != nil` 时，额外要求 `errors.Is(e.err, t.err)`。
>
> **Why:** 既允许调用方用无根因哨兵 `errors.Is(err, Status503ServiceUnavailable("服务繁忙"))` 匹配带根因的错误，又防止两个同文案、不同根因的包装错误被误判相等。该规则不比较两个不同 `Text` 但同状态码的 `*Error`（仅按状态码判断应使用 `errors.AsType[*Error]`）。
>
> **Alternatives considered:**
>
> * *`Is` 忽略 `t.err`，始终只比 `Status` 与 `Text`*：实现更短，但 `errors.Is(errA, errB)` 在两者根因完全不同时仍返回 `true`，违背直觉。
> * *不实现 `Is`，仅靠指针相等*：每次调用 `Status503ServiceUnavailable("服务繁忙")` 都会返回新指针，哨兵匹配全部失效。
>
> **Fallback:** `Is` 只作用于 `errors.Is`，移除或收紧不影响 `Unwrap` 与 `errors.AsType`。

### 3.2 `logger.go` 改动

`logAccess` 将 `attrs` 初始容量由 8 提到 9，在追加 `error` 属性处调用 `error.go` 中的私有辅助函数 `unwrapCause` 剥离所有带根因的 `*Error` 壳并追加 `cause`：

```go
package mie

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"time"
)

...

func (c *Ctx) logAccess(err error, asError bool) {
	...
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
		if cause, ok := unwrapCause(err); ok {
			attrs = append(attrs, slog.Any("cause", cause))
		}
	}

	c.app.config.Logger.LogAttrs(c, level, "access", attrs...)
}

// unwrapCause 递归剥离错误树中所有带根因的 *Error 壳，返回最底层根因；
// 第二个返回值表示树中至少剥离过一层 *Error。
func unwrapCause(err error) (error, bool) {
	switch e := err.(type) {
	case *Error:
		if e != nil && e.err != nil {
			c, _ := unwrapCause(e.err)
			return c, true
		}
	case interface{ Unwrap() []error }:
		subs := e.Unwrap()
		var out []error
		for i, sub := range subs {
			c, hit := unwrapCause(sub)
			if hit && out == nil {
				out = make([]error, len(subs))
				copy(out, subs[:i])
			}
			if out != nil {
				out[i] = c
			}
		}
		if out != nil {
			return errors.Join(out...), true
		}
	case interface{ Unwrap() error }:
		if c, ok := unwrapCause(e.Unwrap()); ok {
			return c, true
		}
	}
	return err, false
}
```

> **Why & What - `logAccess` 用 `unwrapCause` 递归剥离错误树中的 `*Error` 壳**
>
> **What:** 出错时遍历 Go 错误树的 3 种标准节点（`*Error`、多链 `Unwrap() []error`、单链 `Unwrap() error`），剥掉所有带根因的 `*Error` 壳并保留其余节点与兄弟分支，仅当至少剥过一层 `*Error` 时把结果写入 `cause`。
>
> **Why:** `*Error.Error()` 只输出 `Text`。无论是单层包装、夹层 `fmt.Errorf("%w", ...)` 还是 `errors.Join` 混装带根因 `*Error`，不按树结构递归剥壳就会遮住底层根因或静默丢弃兄弟错误。用 `bool` 标记是否剥过壳，既能在不含内层 `*Error` 时保住普通 `fmt.Errorf("rpc: %w", dbErr)` 的上下文前缀，又避免对不可比较 `error` 做接口判等引发 panic。
>
> **Alternatives considered:**
>
> * *用 `errors.AsType[*Error]` 循环剥壳*：少十余行代码，但 `errors.AsType` 深度优先命中首个 `*Error` 即覆盖 `cause`，会静默丢弃 `errors.Join` 中的兄弟错误。
> * *让 `*Error` 实现 `slog.LogValuer`*：无需遍历，但外层一旦套 `fmt.Errorf("%w", ...)` 或 `errors.Join`，`slog` 只调用外层 `Error()`，内层 `LogValue()` 不会被触发。
> * *让 `Error.Error()` 拼接 `e.err`*：无需改 `logger.go`，但 `writeError` 直接写 `err.Error()`，会把底层错误原文泄露给客户端。
>
> **Fallback:** 若内层 `*Error` 未携带根因（`e.err == nil`），不剥离该壳并保留其文案；若整棵错误树不含带根因的 `*Error`，`ok` 为 `false`，不额外输出重复 `cause`。

## 4. 业务用法与穿透行为

以下代码展示 4 种典型调用方式，均兼容现有处理器签名：

```go
// 1. 直接返回底层错误：按 500 原样写出，access 日志记 error
if err != nil {
	return err
}

// 2. 仅返回状态码与文案：无底层根因，access 日志仅记 error
if token == "" {
	return mie.Status401Unauthorized("请先登录")
}

// 3. 对外友好文案 + 对内保留根因：客户端收 503 "服务繁忙"，access 日志同时记 error 与 cause
if err != nil {
	return mie.Status503ServiceUnavailable("服务繁忙").Wrap(err)
}

// 4. 在 ErrorHandler 或调用方做穿透判断（勿直接强转 err.(*MyErr)）
errors.Is(err, mie.Status503ServiceUnavailable("服务繁忙")) // true
errors.Is(err, sql.ErrNoRows)                              // true
if my, ok := errors.AsType[*MyErr](err); ok {
	_ = my
}
```

## 5. 代价与边界

* `Error` 结构体由 24 B 增至 40 B（新增 16 B 接口字段），每次 `NewError`、`Status*` 或 `Wrap` 多占 16 B 堆内存。
* `logAccess` 将 `attrs` 初始容量由 8 提到 9，经 `go build -gcflags="-m"` 实测 `make([]slog.Attr, 0, 9)` 仍留在栈上不逃逸：正常请求 0 额外堆分配，带根因错误请求避免 `growslice` 堆扩容（单次省 704 B / 1 次分配）。
* 对已带根因的 `*Error` 再次调用 `.Wrap(err2)` 会丢弃旧根因，调用方不可将其当作错误累加器使用。
* `(*Error)(nil)` 调用 `Unwrap`、`Is`、`Wrap` 均安全返回零值或 `false`；`Error()` 仍按既有契约解引用（`send.go:166`）。
* `Wrap` 入口经 `nilErr` 清洗，传入 `nil`、typed-nil 指针或接收者自身时直接返回原接收者，不产生无效包装。
* 若自定义错误用可变指针人为制造循环 `Unwrap` 环，递归会栈溢出（与标准库 `errors.Is` 一致）。

## 6. 验收标准与单测清单

合入实现前需新增单元测试并通过 `go test -race ./...`，覆盖以下场景：

1. `errors.AsType[*MyErr]` 在直接 `Wrap` 与外层套 `fmt.Errorf("%w", ...)` 两种场景下均穿透成功，直接类型断言返回 `false`。
2. `errors.Is` 覆盖 4 组正反用例：匹配无根因哨兵（`true`）、穿透匹配内层根因（`true`）、同文案不同根因（`false`）、无根因对带根因（`false`）。
3. `(*Error)(nil)`、`Wrap(nil)`、`Wrap(typedNil)`、`Wrap(e)`、不可比较 `error`（如切片类型实现 `error`）边界防呆，重复 `Wrap` 替换旧根因验证，以及 32 个 goroutine 对同一哨兵并发调用 `Wrap` 通过 `-race`。
4. `writeError` 响应体与内置 JSON、XML 编码输出均不包含 `e.err` 文本。
5. `logAccess` 覆盖单层 `Wrap`、外层 `fmt.Errorf("%w")`、普通内层 `Status500.Wrap(fmt.Errorf("rpc: %w", rootErr))`（保留 `"rpc: "` 前缀）、直接双层嵌套（`Status500.Wrap(Status503.Wrap(rootErr))`）、夹层 `fmt.Errorf` 嵌套（`Status500.Wrap(fmt.Errorf("rpc: %w", Status503.Wrap(rootErr)))`）以及 `errors.Join` 混装（`Status500.Wrap(errors.Join(Status503.Wrap(rootErr), siblingErr))`），验证均在单条 `access` 日志同时输出 `error` 与完整底层 `cause`。
6. 客户端断开时经 `Wrap(context.Canceled)` 正确记录 499，服务端自身取消时不误记 499。
