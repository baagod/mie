# mie.Error 错误链（Wrap / Unwrap / Is）极简设计草案

- 代码基线：`github.com/baagod/mie`（`993d037`）
- 日期：2026-12-08
- 状态：草案（核心语义已在 Go 1.27.4 独立测试中通过 `-race` 实证，尚未合入代码）

## 一、要解决什么问题

业务出错时通常同时需要两件事：

1. **对外安全**：给客户端返回简洁、无敏感细节的 HTTP 状态码和文案（例如 `503 服务繁忙`），不泄露内网 IP、SQL 或上游报错；
2. **对内留痕**：服务端访问日志和 `ErrorHandler` 仍能看到底层真实错误，并支持 Go 标准库 `errors.Is` / `errors.AsType` 穿透排查。

现状下 `*mie.Error` 只有 `Status` 和 `Text` 两个字段：不包装底层错会丢失线索，手动拼进 `Text` 又会泄露给客户端；若业务自行另起 `BizError`，又会被 `Bind` / `BindBody` 改写成 400 且导致访问日志割裂。

本方案在 `*mie.Error` 上增加未导出根因字段与 `Wrap` / `Unwrap` / `Is` 三个方法，并让访问日志自动记录 `cause`，实现零破坏性变更的一体化闭环。

## 二、最小改动代码

仅改动 `error.go` 与 `logger.go` 两个文件，`send.go`（`writeError`）无需改动。

### 1. `error.go`

```go
...
type Error struct {
	Status int
	Text   string
	err    error // 未导出：8 种编解码器均不可见，防序列化泄露内部根因
}

func (e *Error) Error() string { return e.Text }

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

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
...
```

### 2. `logger.go`（`logAccess`）

```go
...
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
		if e, ok := errors.AsType[*Error](err); ok && e != nil && e.err != nil {
			attrs = append(attrs, slog.Any("cause", e.err))
		}
	}
...
```

## 三、业务写法与标准库穿透

1. **直接返回原样错误**（按 500 原样写出并记 `error`）：

```go
if err != nil {
	return err
}
```

2. **仅返回状态码与文案**（无底层根因，如鉴权/参数校验）：

```go
if token == "" {
	return mie.Status401Unauthorized("请先登录")
}
```

3. **对外友好文案 + 对内保留根因**（客户端收 `503 服务繁忙`，访问日志自动附带 `cause=err`）：

```go
if err != nil {
	return mie.Status503ServiceUnavailable("服务繁忙").Wrap(err)
}
```

4. **在 `ErrorHandler` 或上层判断与提取**（不要对包装错误做直接强转 `err.(*MyErr)`）：

```go
// 判断外层 mie.Error 或内层根因
errors.Is(err, mie.Status503ServiceUnavailable("服务繁忙")) // true
errors.Is(err, sql.ErrNoRows)                              // true

// 穿透提取内层自定义错误类型
if my, ok := errors.AsType[*MyErr](err); ok {
	...
}
```

## 四、边界、并发与安全核验

- **无误判匹配**：`Is` 校验 `t.err == nil || errors.Is(e.err, t.err)`，确保同 `Status`/`Text` 但不同根因的两个包装错误不会互相误判为相等。
- **不可变与无环并发安全**：`Wrap` 始终返回新 `*Error` 不改写原实例，包级哨兵多 goroutine 并发调用零竞争；未导出 `err` + 不可变构造在数学上杜绝错误链成环。
- **空指针与 typed-nil 防呆**：`(*Error)(nil)` 调用 `Unwrap` / `Wrap` / `Is` 均安全不 panic；`Wrap` 入口经 `nilErr(err)` 清洗，防止塞入 typed-nil。
- **零泄露保证**：`Error()` 恒只返回 `e.Text`，默认 `writeError` 与外层 `fmt.Errorf("%w", e)` 均不泄露 `e.err`；`err` 为未导出字段，8 种编解码器序列化 `*mie.Error` 时天然跳过。
- **499 取消联动**：`app.go` / `send.go` 仅在客户端确实断开（`c.IsCanceled()`）且 `errors.Is(err, context.Canceled)` 时记 499，不会把服务端内部超时误判为 499。
- **零热路径开销**：仅在异常冷路径触发，且线上常规 `Info+` 日志只记录异常请求，对正常 2xx 请求零影响。

## 五、落地单测清单

- `errors.AsType[*MyErr]`（直接包装 + 外层再套 `fmt.Errorf("%w")`）穿透成功，直接强转返回 `false`；
- `errors.Is` 正反用例（哨兵、内层根因、同文案不同根因必须 `false`、未包装对已包装必须 `false`）；
- `(*Error)(nil)`、`Wrap(nil)`、`Wrap(typedNil)` 防呆与 32 goroutine 并发 `.Wrap`（`-race`）；
- `writeError` 与 JSON / XML 序列化不泄露 `e.err`；
- `logAccess` 单条日志同时包含 `error` 与 `cause`，客户端取消时经 `Wrap` 正确记 499。
