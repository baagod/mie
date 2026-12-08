# mie.Error 错误链（Wrap / Unwrap / Is）极简设计草案

- 代码基线：`github.com/baagod/mie`（`993d037`）
- 日期：2026-12-08
- 状态：草案（核心语义已在 Go 1.27.4 独立测试中通过 `-race` 实证，尚未合入代码）

## 一、目标与原则

在 `*mie.Error` 上增加未导出根因字段 `err` 与 `Wrap` / `Unwrap` / `Is` 方法，并让访问日志自动记录 `cause`：
- **对外安全**：客户端只收到 `e.Text`，绝不泄露底层错误；
- **对内留痕**：单条 `access` 日志同时记录 `error` 与 `cause`，并支持标准库 `errors.Is` / `errors.AsType` 穿透；
- **零破坏性变更**：`send.go`（`writeError`）无需改动，现有 `NewError` / `Status*` 构造器完全兼容。

## 二、完整改动清单与插入位置

共改动 2 个文件：`error.go`、`logger.go`（`send.go` 无需改动）。

### 1. `error.go`

**位置 A：顶部 `import` 块（第 3–5 行）新增 `"errors"`**

```go
package mie

import (
	"errors"
	"net/http"
)
```

**位置 B：`type Error struct` 至 `NewError` 之间（第 9–17 行）**
在 `Error` 中新增未导出字段 `err error`，并在 `Error()` 方法之后、`NewError` 之前新增 `Unwrap`、`Is`、`Wrap` 三个方法：

```go
// Error 让 handler 返回指定 HTTP 状态码的错误。
// Text 会原样写给客户端；err 为内部根因，未导出，不参与任何编解码序列化。
type Error struct {
	Status int
	Text   string
	err    error
}

// Error 实现 error 接口，仅返回对外文案 Text。
func (e *Error) Error() string { return e.Text }

// Unwrap 返回包装的底层错误，供标准库 errors.Is / errors.AsType 穿透。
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

// Wrap 挂载底层根因并返回新 *Error（不修改原实例，包级哨兵并发复用安全）。
func (e *Error) Wrap(err error) *Error {
	if e == nil {
		return nil
	}
	if err = nilErr(err); err == nil || err == e {
		return e
	}
	return &Error{Status: e.Status, Text: e.Text, err: err}
}

// NewError 构造 Error；省略 text 时用 http.StatusText(code)。
...
```

### 2. `logger.go`

**位置 A：顶部 `import` 块（第 3–9 行）新增 `"errors"`**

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
```

**位置 B：`logAccess` 方法末尾追加 `error` 属性处（第 55–59 行）**
在写入 `slog.Any("error", err)` 之后、`LogAttrs` 调用之前，若错误链中包含带根因的 `*Error`，追加 `cause` 字段：

```go
func (c *Ctx) logAccess(err error, panicked bool) {
	...
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
		if e, ok := errors.AsType[*Error](err); ok && e != nil && e.err != nil {
			attrs = append(attrs, slog.Any("cause", e.err))
		}
	}

	c.app.config.Logger.LogAttrs(c, level, "access", attrs...)
}
```

## 三、业务写法与标准库穿透

```go
// 1. 直接返回原样错误（按 500 原样写出并记 error）
if err != nil {
	return err
}

// 2. 仅返回状态码与文案（无底层根因）
if token == "" {
	return mie.Status401Unauthorized("请先登录")
}

// 3. 对外友好文案 + 对内保留根因（客户端收 503 服务繁忙，access 日志自动带 cause）
if err != nil {
	return mie.Status503ServiceUnavailable("服务繁忙").Wrap(err)
}

// 4. 在 ErrorHandler / 上层判断与提取（勿对包装错误做直接强转 err.(*MyErr)）
errors.Is(err, mie.Status503ServiceUnavailable("服务繁忙")) // true
errors.Is(err, sql.ErrNoRows)                              // true
if my, ok := errors.AsType[*MyErr](err); ok {
	...
}
```

## 四、边界、并发与安全核验

- **无误判匹配**：`Is` 校验 `t.err == nil || errors.Is(e.err, t.err)`，同 `Status`/`Text` 但不同根因的两个包装错误不会误判相等。
- **不可变与无环并发安全**：`Wrap` 返回新 `*Error` 不改原实例，并发安全且数学上不可能成环。
- **空指针与 typed-nil 防呆**：`(*Error)(nil)` 调用 `Unwrap` / `Wrap` / `Is` 均安全；`Wrap` 入口经 `nilErr(err)` 清洗。
- **零泄露**：`Error()` 恒只返 `e.Text`；`err` 未导出，8 种编解码器序列化 `*mie.Error` 时天然跳过。
- **499 取消联动**：仅当客户端真实断开（`c.IsCanceled()`）且 `errors.Is(err, context.Canceled)` 时记 499，不误判服务端内部取消。
- **零热路径开销**：仅在异常冷路径触发，线上 `Info+` 日志正常请求零开销。

## 五、落地单测清单

- `errors.AsType[*MyErr]`（直接包装 + 外层套 `fmt.Errorf("%w")`）穿透成功，直接强转返回 `false`；
- `errors.Is` 正反用例（哨兵、内层根因、同文案不同根因 `false`、未包装对已包装 `false`）；
- `(*Error)(nil)`、`Wrap(nil)`、`Wrap(typedNil)` 防呆与 32 goroutine 并发 `.Wrap`（`-race`）；
- `writeError` 与 JSON / XML 序列化不泄露 `e.err`；
- `logAccess` 单条日志同时包含 `error` 与 `cause`，客户端取消经 `Wrap` 正确记 499。
