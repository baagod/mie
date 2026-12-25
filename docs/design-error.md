# mie 错误模型、出口与恢复设计

`mie` 将请求链路中的 handler 错误、绑定错误与 panic 恢复收敛到单一响应出口 `writeError`：未提交错误默认写 `text/plain; charset=utf-8` 并清理冲突响应头，panic 未提交时按头名清除 16 个响应头，`*mie.Error` 通过未导出根因字段对外脱敏、对内经 `logAccess` 递归剥壳输出 `cause`。实现分布在 `error.go`、`send.go`、`ctx.go` 与 `logger.go`；处理器签名与 `OUT` 分流契约见 [design-handler.md](design-handler.md)，跨模块架构取舍见 [decisions.md](decisions.md)。

## 文件分工

| 文件 | 职责 | 入口符号 |
| :--- | :--- | :--- |
| `error.go` | 定义 `*Error`、58 个 `Status*` 构造器、`Wrap`/`Unwrap`/`Is` 与递归剥壳 | `Error`、`NewError`、`(*Error).Wrap`、`unwrapCause` |
| `send.go` | 请求收尾、499 取消判定、冲突头清理与唯一错误响应写出 | `Ctx.finish`、`Ctx.writeError` |
| `ctx.go` | 绑定错误状态码映射与未提交 panic 16 个响应头清理 | `Ctx.bindErr`、`Ctx.panic` |
| `logger.go` | 访问日志分级并在出错时剥离 `*Error` 壳写入 `cause` | `Ctx.logAccess` |

## 唯一错误出口与响应契约

handler 返回的错误与绑定错误统一交由 `Config.ErrorHandler` 处理，最终由 `send.go` 的 `Ctx.writeError` 写出响应。`ctx.go` 的 `Ctx.bindErr` 负责把绑定阶段错误映射为 HTTP 状态码：来源绑定失败映射 400；解码器返回的 `*Error` 原样透传，其余解码失败映射 400；不支持的 `Content-Type` 映射 415；`http.MaxBytesReader` 超限由 `Ctx.Body()` 映射 413；连接中断等其余读取错误映射 500。

响应未提交时，`writeError` 不走内容协商，固定写出 `Content-Type: text/plain; charset=utf-8` 与 `X-Content-Type-Options: nosniff` 以防止内容嗅探与注入，调用方预设的 `Content-Type` 会被覆盖，其余业务或 `ErrorHandler` 预设头保留。写状态码前 `writeError` 统一删除 `Content-Length`（`205` 不会被 `net/http` 自动删除，由 `app_panic_test.go` 的 `TestWriteErrorDeletesStaleContentLength` 锁定），随后 `204`、`205`、`304` 直接返回、不设 `text/plain` 与 `nosniff`；其余状态码在写错误体前再删除 `Content-Encoding`、`Content-Disposition` 与 `Content-Range`，但 `416` 保留 `Content-Range` 以告知资源总长（由 `TestWriteErrorClearsStaleRepresentationHeaders` 与 `TestWriteErrorPreserves416ContentRange` 锁定）。

响应已提交（状态码或 body 已写出）或连接已 Hijack 后再返回错误属于 handler 违约。`writeError` 不再修改状态码、也不再把错误文本拼进已发出的响应体，仅记一条 warning 日志，同时 `finish` 将该请求的访问日志标记为 `Error` 级（由 `TestWriteErrorAfterHijackLeavesConnectionAlone` 锁定）。

## Panic 恢复与 404/405 接管

panic 由 `ctx.go` 的 `Ctx.panic` 捕获并交给 `Config.RecoverHandler`。响应未提交时，进入钩子前按头名清除 16 个表示层、缓存、Cookie 与重定向响应头（`Age`、`ETag`、`Expires`、`Location`、`Set-Cookie`、`Content-Type`、`Last-Modified`、`Accept-Ranges`、`Content-Range`、`Cache-Control`、`Content-Length`、`Content-Language`、`Content-Location`、`Content-Encoding`、`Transfer-Encoding`、`Content-Disposition`），不区分设置方，中间件预设的同名头也会一并清理；其余头（如 CORS、`Vary`、追踪与安全头）及原状态码保留（由 `TestPanicCleansUncommittedHeadersAndKeepsMiddlewareHeaders` 与 `TestPanicClearsMiddlewareSetCleanedHeaders` 锁定）。响应已提交时不再调用写出流程，直接以 `http.ErrAbortHandler` 中止连接（由 `TestPanicAfterWriteAbortsResponse` 锁定）。

未命中路由的 404/405 若注册了根 `App.Use` 中间件，框架先清理 `Content-Type` 与 `X-Content-Type-Options`（仅当原始状态为 405 时额外暂存并清理 `Allow`，404 保留调用方预设的 `Allow`）、将状态码归零后进入根中间件链（根中间件返回非 nil 错误含提前返错按普通请求走 `ErrorHandler`，自行写响应并返回 `nil` 的成功短路不进入）；仅当全部根中间件调用 `c.Next()` 且响应未提交时，链尾 `noMatchTail` 才还原 404/405 状态码、`Allow` 并为 `NoMatchHandler` 在未预设时补回 `text/plain; charset=utf-8`、`nosniff` 响应头（或交由原生写出）。进入 `NoMatchHandler` 后响应头归钩子控制，钩子内若需用 `c.Send` 写 JSON，须先调用 `c.Type(mie.MIMEJSON)` 或直接返回 `mie.JSON[T]`，否则 `Send` 按 `text/plain` 找不到编码器会转 500；`NoMatchHandler` 返回的错误不回流根中间件，经独立通道跳过 `ErrorHandler` 直接交给 `finish`/`writeError` 写出（若根中间件在 `c.Next()` 后自身返回新错误，则按用户链错误进入 `ErrorHandler`）。

## `mie.Error` 与内部根因链

`error.go` 中的 `Error` 结构体包含公开字段 `Status int`、`Text string` 与未导出字段 `err error`（40 B）。`Error()` 只返回 `Text`，直接返回 `*Error` 或 `.Wrap(err)` 结果时对外响应仅写出 `Text`，内置 JSON 与标准库 XML 编解码器序列化 `*Error` 时也会忽略未导出 `err`（由 `error_test.go` 的 `TestErrorDoesNotLeakCauseInResponseOrCodecs` 锁定）。若外层再套 `fmt.Errorf` 或 `errors.Join`，响应按标准库 `Error()` 拼接外层前缀或兄弟错误原文，内部 `err` 仍不泄露。

`(*Error).Wrap(err)` 采用不可变拷贝语义，分配并返回新的 `*Error` 实例，原接收者保持不变。这一取舍付出单次 40 B 堆分配，换取包级哨兵（如 `var ErrBusy = mie.Status503ServiceUnavailable("服务繁忙")`）在多协程中安全并发调用 `.Wrap(err)` 且杜绝错误链成环（由 `TestErrorWrapEdgeCasesAndConcurrency` 锁定）。接收者已有根因时新入参直接替换旧根因，不做累加，多根因场景由调用方先 `errors.Join` 再传入 `Wrap`；入口经 `nilErr` 清洗，传入 `nil`、typed-nil 指针或接收者自身时直接返回原接收者。

`(*Error).Unwrap()` 返回底层 `e.err`，供标准库 `errors.Is` 与 `errors.AsType` 穿透（由 `TestErrorUnwrapAndAsType` 与 `TestErrorHandlerPenetration` 锁定）。`(*Error).Is(target)` 在 `target` 为 `*Error` 且 `target.err == nil` 时仅比较 `Status` 与 `Text`，使无根因哨兵可以匹配带根因的包装错误；当 `target.err != nil` 时额外要求 `errors.Is(e.err, target.err)`，避免同文案、不同根因的两个错误被误判相等（由 `TestErrorIs` 锁定）。仅按状态码判断时应使用 `errors.AsType[*Error]`。`(*Error)(nil)` 调用 `Unwrap`、`Is`、`Wrap` 均安全返回零值或 `false`，但 `Error()` 仍按既有契约要求真实非 nil 错误。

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

## 访问日志根因剥壳与分级

`logger.go` 的 `Ctx.logAccess` 在 `err != nil` 时先写入 `slog.Any("error", err)`，再调用 `error.go` 的 `unwrapCause` 递归遍历错误树的 3 种标准节点（`*Error`、多链 `Unwrap() []error`、单链 `Unwrap() error`），剥掉所有带根因的 `*Error` 壳并保留其余节点与兄弟分支，仅当至少剥过一层 `*Error` 时追加 `slog.Any("cause", cause)`。内层 `*Error` 未带根因时不剥离，整棵树不含带根因 `*Error` 时不输出重复 `cause`（单链、双层嵌套、夹层 `fmt.Errorf` 与 `errors.Join` 混装均由 `TestAccessLogCauseUnwrapping` 锁定）。

`logAccess` 的 `attrs` 初始容量为 9，保留在栈上不逃逸，正常请求 0 额外堆分配，带根因错误请求避免切片扩容。客户端已取消且 `err == nil || errors.Is(err, context.Canceled)`（含经 `Wrap` 包装）时，`finish` 记录状态码 499 且不写响应体（由 `TestWrapContextCanceled499Behavior` 锁定）；响应已提交/Hijack 后出错或错误最终被写成 2xx/3xx 时，访问日志统一按 `Error` 级输出。

## 代价与边界

`Error` 增加未导出 `err` 接口字段后结构体大小为 40 B，每次 `NewError`、`Status*` 或 `Wrap` 分配 40 B 堆内存。框架有意不在 `writeError` 中引入结构化 JSON 错误信封（需要自定义错误体时在 `Config.ErrorHandler` 中自行编码），也不在 `Error` 上提供多根因累积方法。若外部自定义错误用可变指针人为构造循环 `Unwrap` 环，`unwrapCause` 递归会栈溢出，这一边界与标准库 `errors.Is` 一致。
