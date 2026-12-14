package mie

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"time"
)

// LevelTrace 是访问日志的级别，比 Debug 低一档。
const LevelTrace = slog.LevelDebug - 4

// logAccess 每个请求调用一次，按状态码、错误与响应是否已提交分级写访问日志。
// Hijack 后 StatusCode 为 0；panicked 表示 panic 逃出了请求边界，响应可能已发出，未提交时状态记 0。
// lateError 表示响应已提交或已 Hijack 后才返回的非取消失败，此时访问日志按 Error 记。
func (c *Ctx) logAccess(err error, panicked, lateError bool) {
	if c.start.IsZero() {
		return
	}

	level, status := LevelTrace, c.StatusCode()
	// 未提交的 panic 兜底日志没有最终状态；StatusCode() 默认给 200，这里显式记 0。
	if panicked && !c.W.committed() {
		status = 0
	}

	switch {
	case panicked || status >= 500 || lateError:
		// 5xx、panic，以及响应已提交/已 Hijack 后才报错属于服务端侧问题；
		// 后者的 status 可能是 404、其他 4xx 或 Hijack 后的 0，不能被降级成 Info/Warn。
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
	case err != nil:
		// 状态已是 2xx/3xx 却带 error：handler 自己写成功又报错，属服务端缺陷。
		level = slog.LevelError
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
	}

	c.app.config.Logger.LogAttrs(c, level, "access", attrs...)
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
