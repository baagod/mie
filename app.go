package mie

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/baagod/mie/internal/xslices"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// defaultMaxBodyBytes 是 MaxBodyBytes 零值时补上的上限：1 MiB。
const defaultMaxBodyBytes = 1 << 20

// Config 零值可用，缺省项在 New 补齐。
type Config struct {
	// ErrorHandler 只处理用户链返回的错误；panic 与 404/405 各有独立出口。
	// 入参保证是真实错误或 nil；返回值必须是 nil 或真实错误，不能返回 typed nil 指针。
	ErrorHandler func(c *Ctx, err error) error

	// RecoverHandler 把恢复到的 panic 转成错误，仍交给 writeError 写出。
	// 缺省记日志并返回 500；响应已提交时不再写，框架直接中止连接。
	// 返回值契约同 ErrorHandler。
	RecoverHandler func(c *Ctx, p *Panic) error

	// NoMatchHandler 在 net/http 写出 404/405 之前接管。
	// 接管时 Content-Type 已是 text/plain，要别的类型自行覆盖；缺省保留 net/http 的 404/405。
	// 返回值契约同 ErrorHandler。
	NoMatchHandler func(c *Ctx) error

	// Logger 是访问日志与框架日志的落点，默认开 LevelTrace。nil 时写 stderr。
	Logger *slog.Logger

	// Codecs 声明可提供的格式与优先级；零值只提供内置 JSON、XML。
	Codecs Codecs

	// MaxBodyBytes 是非 multipart 请求的 body 上限，超出时读 body 返回 413。
	// 零值补 1MiB，负值关闭；multipart 不经过这里，由上传路由用中间件包 http.MaxBytesReader 限制。
	MaxBodyBytes int64

	// Server 在 Server 建好后，开始服务前调用。
	Server func(*http.Server)
}

// App 是注册面与 http.Handler 的合体：内嵌 *Router 提供路由注册，ServeHTTP
// 执行请求；由 New 构造，Run 或 RunListen 负责监听与服务生命周期。
type App struct {
	*Router
	mux    *http.ServeMux
	config Config
	pool   sync.Pool
}

// New 最多接受一个 Config，多传 panic。
func New(cfg ...Config) *App {
	if len(cfg) > 1 {
		panic("mie: New accepts at most one Config")
	}

	c := xslices.First(cfg)

	if c.ErrorHandler == nil {
		c.ErrorHandler = func(_ *Ctx, err error) error {
			return err
		}
	}

	if c.RecoverHandler == nil {
		c.RecoverHandler = func(c *Ctx, p *Panic) error {
			c.LogError("PANIC RECOVERED", "detail", p.Text())
			return Status500InternalServerError()
		}
	}

	if c.Logger == nil {
		c.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: LevelTrace}))
	}

	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = defaultMaxBodyBytes
	}

	c.Codecs.resolve()

	a := &App{mux: http.NewServeMux(), config: c}
	a.Router = &Router{app: a}
	return a
}

// ServeHTTP 执行一个请求：取池化 Ctx、包装请求体上限、跑中间件链、写出响应，
// 最后清理 multipart 临时文件并把 Ctx 归还池。panic 在这里被 recoverer 接住转 500。
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := newCtx(w, r, a)

	if r.Body == nil {
		r.Body = http.NoBody
	}

	// 传原始 w：超出上限时 MaxBytesReader 借它标记连接不可复用。
	// Content-Length 已知且不超限时不包，net/http 已按它截断；multipart 见 Config.MaxBodyBytes。
	if r.Body != http.NoBody && a.config.MaxBodyBytes > 0 && c.ContentType(true) != MIMEMultipartForm {
		if r.ContentLength < 0 || r.ContentLength > a.config.MaxBodyBytes {
			c.R.Body = http.MaxBytesReader(w, c.R.Body, a.config.MaxBodyBytes)
		}
	}

	defer func() {
		// handlePanic 可能重抛（如 ErrAbortHandler），用内层 defer 保证一定归还。
		defer func() { a.pool.Put(c.release()) }()

		// multipart 文件可能落到磁盘，请求结束（含 panic）先删。
		if f := c.R.MultipartForm; f != nil {
			_ = f.RemoveAll()
		}

		if p := recover(); p != nil {
			a.handlePanic(c, p)
		}
	}()

	// ServeMux 自己写的 404/405 在 writer 层被截下交给钩子，默认错误体不再发出。
	if a.config.NoMatchHandler != nil {
		c.W.mux.noMatch = func() {
			c.W.mux.noMatchErr = a.config.NoMatchHandler(c)
		}
	}

	a.mux.ServeHTTP(c.W, c.R)

	c.W.mux.discard = false   // 钩子返回后 discard 使命已结束，不复位会吞掉 RecoverHandler 后续写入。
	err := c.W.mux.noMatchErr // 404/405 的钩子在 mux 内部执行，在这里取出来当本次 err。

	if c.chain = c.W.mux.chain; c.chain != nil {
		if err = c.Next(); err != nil && !c.IsCanceled() {
			err = a.config.ErrorHandler(c, err)
		}
	}

	c.finish(err)
}

// Run 在 addr 上监听，空则 ":8080"。certFiles 传两个路径（cert、key）时走 HTTPS。
//
// 服务默认 ReadTimeout 10s、WriteTimeout 15s；SSE 或长响应在处理器开头
// c.W.SetWriteDeadline(time.Time{}) 清掉本次写超时，慢上传用 c.W.SetReadDeadline 延长，
// 全局调整用 Config.Server。
func (a *App) Run(addr string, certFiles ...string) error {
	if len(certFiles) != 0 && len(certFiles) != 2 {
		return fmt.Errorf("mie: run needs 0 or 2 cert files (cert, key), got %d", len(certFiles))
	}

	l, err := net.Listen("tcp", cmp.Or(addr, ":8080"))
	if err != nil {
		return err // 启动失败在这里就返回，不进 serve。
	}

	// Serve 自己也会关；ServeTLS 在包 listener 前失败时靠这里兜住。
	defer func() { _ = l.Close() }()

	if len(certFiles) == 2 {
		return a.serve(func(s *http.Server) error { return s.ServeTLS(l, certFiles[0], certFiles[1]) })
	}

	return a.RunListen(l)
}

// RunListen 在 l 上服务，收到 Interrupt/SIGTERM 后优雅关停，返回时 l 已关闭。
// TLS 请用 tls.NewListener 包好再传；超时默认值与 Run 相同。
func (a *App) RunListen(l net.Listener) error {
	return a.serve(func(s *http.Server) error { return s.Serve(l) })
}

func (a *App) serve(run func(*http.Server) error) error {
	s := &http.Server{
		Handler:           a,
		ErrorLog:          slog.NewLogLogger(a.config.Logger.Handler(), slog.LevelError),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		// 必须大于前置代理的空闲超时（ALB 与 nginx 后端侧默认都是 60s），
		// 否则代理仍可能把请求发到我们已经关掉的连接上。
		IdleTimeout: 90 * time.Second,
	}

	if c := a.config.Server; c != nil {
		c(s)
	}

	// 先注册信号再开始服务，避免启动瞬间的 SIGTERM 直接杀掉进程。
	sysCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 信号只负责关停；停机结果单独通过 shutdownErr 带回。run 自己报错时以它为准，不再等排空。
	// 缓冲 1：外部关闭时 serve 不等这个结果，无缓冲会让 goroutine 永久阻塞。
	shutdownErr := make(chan error, 1)
	go func() {
		<-sysCtx.Done()
		stop() // 第二次 Ctrl+C 回到默认行为：直接终止

		// 停机最多等 8s。必须小于平台宽限期（docker stop 默认 10s），
		// 否则到点被 SIGKILL，收尾代码和 defer 都来不及执行。
		// 不能用 sysCtx：它此刻已经取消，有在途请求时 Shutdown 会立刻返回。
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()

		// Shutdown 超时只表示不再等，不关活跃连接，这里关闭。
		// Close 也不管 Hijack 出去的连接（WebSocket/SSE），只能靠进程退出或调用方自己关。
		err := s.Shutdown(ctx)
		if err != nil {
			_ = s.Close()
		}

		shutdownErr <- err
	}()

	if err := run(s); err != nil && !errors.Is(err, http.ErrServerClosed) {
		_ = s.Close() // run 自己失败，不会有人再来关连接
		return err
	}

	if sysCtx.Err() != nil {
		// 等它排空完再返回；排空超时算停机失败，不是干净退出。
		if err := <-shutdownErr; err != nil {
			return fmt.Errorf("mie: shutdown: %w", err)
		}
	}

	return nil
}

// handlePanic 是请求边界的最后一道恢复，接住用户链、ErrorHandler 与框架自己逃出的 panic。
// 只能由 defer 直接调用：嵌套调用里的 recover 拿不到 panic。
func (a *App) handlePanic(c *Ctx, p any) {
	// 这里逃出的 panic（含 RecoverHandler 自己崩）也要留访问日志，否则请求会从日志里消失；
	// 记完按原值抛回，交给 net/http 兜底。
	defer func() {
		if err := recover(); err != nil {
			c.logAccess(nil, true)
			panic(err)
		}
	}()

	// 链已终止：游标推到链尾，恢复后再调 Next() 会直接报错。
	if c.index = len(c.chain); p == http.ErrAbortHandler {
		panic(p) // 调用方要求中止连接，不写响应。
	}

	committed := c.W.written || c.W.hijacked
	err := a.config.RecoverHandler(c, NewPanic(c, p))
	if committed {
		// panic 前响应已发出，状态不可信：再写只会污染半截响应，按中止交给 net/http。
		panic(http.ErrAbortHandler)
	}

	c.finish(err)
}
