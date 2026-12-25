package mie

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

type muxState struct {
	route      *route   // 命中路由时由注册闭包写入，App.ServeHTTP 据此派发
	allow      []string // 未匹配进中间件前暂存 405 原生 Allow 切片；空即 404，非空即 405
	ct         []string // 未匹配进中间件前暂存原生 Content-Type 切片，避免落底重建分配
	nosniff    []string // 未匹配进中间件前暂存原生 X-Content-Type-Options 切片，避免落底重建分配
	noMatchErr error    // 链尾 NoMatchHandler 返回的错误，独立直达 finish，不经过 ErrorHandler
	intercept  bool     // 进 ServeMux 前置位，指示 WriteHeader 截下原生 404/405
	noMatch    bool     // WriteHeader 截下 404/405 后置位：吞掉默认错误体，退出 ServeMux 后交 App 派发
}

// ResponseWriter 包装底层 http.ResponseWriter：跟踪状态码与提交状态，并承载 NoMatch 接管。
type ResponseWriter struct {
	w        http.ResponseWriter
	status   int  // 最近设置的状态码；0 表示未设置（默认 200）
	written  bool // 最终状态是否已写出
	hijacked bool // 连接是否已交给调用方

	// mux 是穿过 ServeMux 边界的交接区：它只把 writer 交给自己注册的处理器，
	// 命中的路由与 404/405 的接管状态都只能从这里过。命中时注册的闭包写入 route，
	// App.ServeHTTP 读它派发；404/405 与规范化重定向不会被写入，route 保持 nil。
	mux muxState
}

// StatusCode 返回本次响应最终会写出的状态码；没有最终响应时为 0。
// 已写出最终头（含 101）如实返回；未写头就被 Hijack，说明不会有 HTTP 响应，返回 0。
func (w *ResponseWriter) StatusCode() int {
	if w.written {
		return w.status
	}

	if w.hijacked {
		return 0
	}

	if w.status != 0 {
		return w.status
	}

	return http.StatusOK
}

// SetStatus 设置状态码。1xx 立即经 WriteHeader 写出（仅 101 锁成最终状态）；
// 其余码先记下，等写 body、Flush 或 ReadFrom 时提交。已出最终头或已 Hijack 后无效。
func (w *ResponseWriter) SetStatus(code int) {
	if w.committed() {
		return
	}

	if checkStatus(code); code < 200 {
		w.WriteHeader(code)
		return
	}

	w.status = code
}

// Header 返回响应头，可直接修改。
func (w *ResponseWriter) Header() http.Header { return w.w.Header() }

// WriteHeader 写出状态码：101 与 200–999 是最终状态，其余 1xx 不算提交。
// 最终状态只认第一次，但重复调用仍转发给 net/http（由它记噪音日志）；Hijack 后直接返回。
func (w *ResponseWriter) WriteHeader(code int) {
	if w.hijacked {
		return
	}

	// ServeMux 写 404/405 时只记录状态并开启 noMatch 吞掉默认文本，钩子留到退出 ServeMux 后派发；
	// http.Error 预置的 Content-Type/nosniff 与 405 的 Allow 保留，接管后响应头归钩子。
	if m := &w.mux; m.intercept && (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) {
		m.intercept, m.noMatch = false, true
		w.status = code
		return
	}

	if !w.written {
		checkStatus(code)
		if w.status = code; code >= 200 || code == http.StatusSwitchingProtocols {
			w.written = true
		}
	}

	w.w.WriteHeader(code)
}

// Write 写响应体；接管期间丢弃默认错误体。
func (w *ResponseWriter) Write(p []byte) (int, error) {
	return w.write(p)
}

// WriteString 写字符串响应体；接管期间丢弃默认错误体。
func (w *ResponseWriter) WriteString(s string) (int, error) {
	return w.write(s)
}

// ReadFrom 优先用底层 ReaderFrom（sendfile）；否则回退 io.Copy。
// 即使源为空也先提交最终状态（未预设时 200），保证头先于 body 发出。
func (w *ResponseWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.hijacked {
		return 0, http.ErrHijacked
	}

	w.commit()
	if rf, ok := w.w.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}

	return io.Copy(struct{ io.Writer }{w}, src)
}

// FlushError 先提交最终头再 Flush，供 http.ResponseController 使用；
// 穿透外层 Unwrap 包装器寻找底层 Flusher，不支持时不提前提交头；
// Hijack 后返回 http.ErrHijacked，不再碰底层连接（连接已归调用方）。
func (w *ResponseWriter) FlushError() error {
	if w.hijacked {
		return http.ErrHijacked
	}
	for rw := w.w; ; {
		switch f := rw.(type) {
		case interface{ FlushError() error }:
			w.commit()
			return f.FlushError()
		case http.Flusher:
			w.commit()
			f.Flush()
			return nil
		case interface{ Unwrap() http.ResponseWriter }:
			rw = f.Unwrap()
		default:
			return fmt.Errorf("%w", http.ErrNotSupported)
		}
	}
}

// Hijack 把连接交给调用方（WebSocket、CONNECT 隧道等），此后响应不再有 HTTP 语义。
// 返回的 rw 可能含 net/http 已读入的缓冲字节：必须从 rw 读，直接读 conn 会丢数据。
func (w *ResponseWriter) Hijack() (conn net.Conn, rw *bufio.ReadWriter, err error) {
	if conn, rw, err = http.NewResponseController(w.w).Hijack(); err == nil {
		w.hijacked = true
	}
	return
}

// SetReadDeadline 转发底层连接的读超时。
func (w *ResponseWriter) SetReadDeadline(t time.Time) error {
	return http.NewResponseController(w.w).SetReadDeadline(t)
}

// SetWriteDeadline 转发底层连接的写超时。
func (w *ResponseWriter) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(w.w).SetWriteDeadline(t)
}

// EnableFullDuplex 允许 HTTP/1 连接上同时读写（例如边读请求体边写响应）。
func (w *ResponseWriter) EnableFullDuplex() error {
	return http.NewResponseController(w.w).EnableFullDuplex()
}

// Flush 忽略底层错误；要拿到错误请用 FlushError。
func (w *ResponseWriter) Flush() {
	_ = w.FlushError()
}

// Unwrap 返回底层 http.ResponseWriter，供 http.ResponseController 及扩展接口穿透。
func (w *ResponseWriter) Unwrap() http.ResponseWriter {
	return w.w
}

func (w *ResponseWriter) write[T any](p T) (int, error) {
	var b []byte
	s, strOK := any(p).(string)

	if !strOK {
		b = any(p).([]byte)
	}

	if w.mux.noMatch {
		return len(s) + len(b), nil
	}

	if w.hijacked {
		return 0, http.ErrHijacked
	}

	if w.commit(); strOK {
		return io.WriteString(w.w, s)
	}

	return w.w.Write(b)
}

// commit 保证写 body/Flush 前先出最终头（0 或 1xx 补 200）；Hijack 后不再写头。
// 101 已由 WriteHeader 锁成最终状态，不会走到这里。
func (w *ResponseWriter) commit() {
	if w.committed() {
		return
	}

	code := w.status
	if code < 200 {
		code = http.StatusOK
	}

	w.WriteHeader(code)
}

// committed 报告响应是否已经不可再写：最终头已写出，或连接已被调用方 Hijack。
func (w *ResponseWriter) committed() bool {
	return w.written || w.hijacked
}

// checkStatus 在状态码越界（<100 或 >999）时 panic，不做静默纠正。
func checkStatus(code int) {
	if code < 100 || code > 999 {
		panic(fmt.Sprintf("mie: invalid status code %v", code))
	}
}
