package mie

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"time"
)

// LevelTrace 是访问日志的级别，比 Debug 低一档。
const LevelTrace = slog.LevelDebug - 4

// logAccess 每个请求调用一次，按最终状态码与 asError 分级写访问日志。
// 未提交（仅 panic 逃出）或 Hijack 后未写头时状态记 0；
// asError 用于 panic 逃出、响应已提交/已 Hijack 后报错，以及被写成 2xx/3xx 的非取消错误，直接按 Error 记。
func (c *Ctx) logAccess(err error, asError bool) {
	if c.start.IsZero() {
		return
	}

	level, status := LevelTrace, 0
	if c.W.committed() {
		status = c.StatusCode()
	}

	switch {
	case asError || status >= 500:
		// panic 逃出、5xx、已提交/已 Hijack 后报错，以及被写成 2xx/3xx 的错误都按 Error 记；
		// 不能被后续的 4xx/0/2xx 分支降级。
		level = slog.LevelError
	case status == 0, status == Status499ClientClosedRequest:
		level = slog.LevelInfo
	case status == http.StatusNotFound, status == http.StatusMethodNotAllowed:
		// 命中路由的 404/405 是处理器自己判的失败，升到 Info；没命中的留在 LevelTrace。
		if c.Pattern() != "" {
			level = slog.LevelInfo
		}
	case status >= 400:
		level = slog.LevelWarn
	}

	if !c.app.config.Logger.Enabled(c, level) {
		return
	}

	attrs := append(make([]slog.Attr, 0, 8),
		slog.String("method", c.R.Method),
		slog.Int("status", status),
		slog.String("path", c.Path()),
		slog.String("pattern", c.Pattern()),
		slog.Duration("latency", time.Since(c.start)),
		slog.String("traceid", c.TraceID()),
		slog.String("ip", c.IP()),
	)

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

// emit 采集调用方 PC 并写入 slog.Handler，避免 AddSource 指到本文件。
// 调用链恒为 Log*/Log*f -> log/logf -> emit -> Callers，skip 固定为 4。
func (c *Ctx) emit(level slog.Level, msg string, args ...any) {
	var pcs [1]uintptr
	runtime.Callers(4, pcs[:])
	r := slog.NewRecord(time.Now(), level, msg, pcs[0])
	r.Add(args...)
	_ = c.app.config.Logger.Handler().Handle(c, r)
}

func (c *Ctx) log(level slog.Level, msg string, args ...any) {
	if !c.app.config.Logger.Enabled(c, level) {
		return
	}
	c.emit(level, msg, args...)
}

// logf 在调用 fmt.Sprintf 前先判启用，避免禁用级别下白做格式化分配，同时保留 go vet 格式检查。
func (c *Ctx) logf(level slog.Level, format string, args ...any) {
	if !c.app.config.Logger.Enabled(c, level) {
		return
	}
	c.emit(level, fmt.Sprintf(format, args...))
}

// Log 是框架日志的统一出口，落到 Config.Logger。
func (c *Ctx) Log(level slog.Level, msg string, args ...any) { c.log(level, msg, args...) }

// LogDebug 写一条 Debug 级别日志。
func (c *Ctx) LogDebug(msg string, args ...any) { c.log(slog.LevelDebug, msg, args...) }

// LogInfo 写一条 Info 级别日志。
func (c *Ctx) LogInfo(msg string, args ...any) { c.log(slog.LevelInfo, msg, args...) }

// LogWarn 写一条 Warn 级别日志。
func (c *Ctx) LogWarn(msg string, args ...any) { c.log(slog.LevelWarn, msg, args...) }

// LogError 写一条 Error 级别日志。
func (c *Ctx) LogError(msg string, args ...any) { c.log(slog.LevelError, msg, args...) }

// LogDebugf 按格式写一条 Debug 级别日志，不附加结构化字段。
func (c *Ctx) LogDebugf(format string, args ...any) { c.logf(slog.LevelDebug, format, args...) }

// LogInfof 按格式写一条 Info 级别日志，不附加结构化字段。
func (c *Ctx) LogInfof(format string, args ...any) { c.logf(slog.LevelInfo, format, args...) }

// LogWarnf 按格式写一条 Warn 级别日志，不附加结构化字段。
func (c *Ctx) LogWarnf(format string, args ...any) { c.logf(slog.LevelWarn, format, args...) }

// LogErrorf 按格式写一条 Error 级别日志，不附加结构化字段。
func (c *Ctx) LogErrorf(format string, args ...any) { c.logf(slog.LevelError, format, args...) }
