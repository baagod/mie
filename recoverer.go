package mie

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// 日志中捕获的帧上限、每帧源码的上下行数与单文件读取上限。
const (
	maxPanicFrames = 3
	sourceRadius   = 3
	maxSourceFile  = 1 << 20
)

// mieDir 是 mie 源码目录，用于识别框架自身的帧。
var mieDir = func() string {
	if _, file, _, ok := runtime.Caller(0); ok {
		return filepath.Dir(file)
	}
	return ""
}()

// Panic 记录一次 panic 的请求上下文、错误值与调用栈；只供日志和 RecoverHandler 使用，
// 框架不会自动把它写给客户端。
type Panic struct {
	Time        time.Time `json:"time"`
	Method      string    `json:"method"`
	Host        string    `json:"host"`
	Path        string    `json:"path"`
	ContentType string    `json:"content_type"`
	IP          string    `json:"ip"`
	TraceID     string    `json:"traceid"`
	Error       string    `json:"error"`
	Value       any       `json:"-"`     // Error 的原始值
	Stacks      []Frame   `json:"stack"` // 第一帧不参与过滤，可能是框架自身的帧
}

// Frame 是调用栈的一帧；Source 保存 panic 行附近的源码，文件读不到时为空。
type Frame struct {
	File   string   `json:"file"`
	Line   int      `json:"line"`
	Func   string   `json:"func"`
	Source []string `json:"source,omitempty"`
}

// NewPanic 记录 c 的请求信息与 err（recover 原值），并抓取调用栈。
func NewPanic(c *Ctx, err any) *Panic {
	return &Panic{
		Time:        time.Now(),
		Method:      c.R.Method,
		Host:        c.R.Host,
		Path:        c.R.URL.Path,
		ContentType: canonHeader(c.R.Header, HeaderContentType),
		IP:          c.IP(),
		TraceID:     c.TraceID(),
		Error:       fmt.Sprint(err),
		Value:       err,
		Stacks:      captureFrames(),
	}
}

// Text 返回给人看的块状日志：请求信息、错误、调用栈与源码片段。
func (p *Panic) Text() string {
	var b strings.Builder
	b.WriteString("PANIC RECOVERED\n")

	panicLabel(&b, "Time", p.Time.Format(time.DateTime))
	panicLabel(&b, "Request", p.Method+" "+p.Path)
	panicLabel(&b, "Host", p.Host)
	panicLabel(&b, "ContentType", cmp.Or(p.ContentType, "-"))
	panicLabel(&b, "IP", p.IP)
	panicLabel(&b, "TraceID", cmp.Or(p.TraceID, "-"))
	panicLabel(&b, "Error", p.Error)

	for _, f := range p.Stacks {
		_, _ = fmt.Fprintf(&b, "\nFile: %s:%d %s()\n", f.File, f.Line, f.Func)
		writeSource(&b, f)
	}

	return b.String()
}

// JSON 返回单行 JSON；AllowInvalidUTF8 把非法 UTF-8 换成 U+FFFD，
// 不会像默认 v2 那样整段编码失败。字段只有字符串、时间和整数，编码不会出错。
func (p *Panic) JSON() string {
	b, _ := json.Marshal(p, jsontext.AllowInvalidUTF8(true))
	return string(b)
}

// captureFrames 从 recover 点向上收集帧：第一帧固定是崩点，不参与过滤（可能是框架自己的帧，
// 例如 writeError 里的 nil 解引用），其余按 skipPanicFrame 过滤，总数不超过 maxPanicFrames。
func captureFrames() []Frame {
	wd, _ := os.Getwd()
	files := map[string][]byte{}

	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	iter := runtime.CallersFrames(pcs[:n])

	after, crash := false, false
	out := make([]Frame, 0, maxPanicFrames)

	for len(out) < maxPanicFrames {
		f, _ := iter.Next()
		if f.Function == "" {
			break
		}
		if strings.HasSuffix(f.Function, "runtime.gopanic") {
			after = true
		} else if after && !strings.HasPrefix(f.Function, "runtime.") {
			if !crash || !skipPanicFrame(f.Function, f.File, mieDir) {
				out = append(out, Frame{
					File:   displayFile(wd, f.File),
					Line:   f.Line,
					Func:   shortFunc(f.Function),
					Source: sourceLines(files, f.File, f.Line),
				})
			}
			crash = true
		}
	}

	return out
}

// skipPanicFrame 判断一帧是否属于运行时、net/http、测试或框架自身。
func skipPanicFrame(fn, file, dir string) bool {
	for _, prefix := range []string{"runtime.", "net/http.", "testing."} {
		if strings.HasPrefix(fn, prefix) {
			return true
		}
	}
	// 同目录的非测试文件即 mie 自身；不按函数名判断，避免 rename 后失效。
	return filepath.Dir(file) == dir && !strings.HasSuffix(file, "_test.go")
}

// sourceLines 读取 panic 行附近的源码；同一次 panic 内每个文件最多读一次。
func sourceLines(files map[string][]byte, file string, line int) []string {
	if file == "" || line <= 0 {
		return nil
	}

	data, ok := files[file]
	if !ok {
		if info, err := os.Stat(file); err == nil && info.Size() <= maxSourceFile {
			data, _ = os.ReadFile(file)
		}
		files[file] = data
	}

	if data == nil {
		return nil
	}

	n, lines := 0, []string(nil)
	start, end := sourceStart(line), line+sourceRadius

	for ln := range bytes.Lines(data) {
		n++
		if n >= start {
			lines = append(lines, strings.TrimRight(string(ln), "\r\n"))
		}
		if n >= end {
			break
		}
	}

	return lines
}

// writeSource 把一帧源码写入日志，panic 行前用 > 标记。
func writeSource(b *strings.Builder, f Frame) {
	start := sourceStart(f.Line)
	for i, line := range f.Source {
		n := start + i
		line = strings.ReplaceAll(line, "\t", "    ")
		marker := " "
		if n == f.Line {
			marker = ">"
		}
		// 栈里只有 file:line 没有列号，所以用 > 标记整行：长行也不会把标记挤出可视区。
		_, _ = fmt.Fprintf(b, "%s%4d  %s\n", marker, n, line)
	}
}

// displayFile 尽量把绝对路径转成相对工作目录的路径。
func displayFile(wd, file string) string {
	if wd == "" {
		return file
	}
	rel, err := filepath.Rel(wd, file)
	if err != nil || !filepath.IsLocal(rel) {
		return file
	}
	return rel
}

// shortFunc 去掉包路径与方法接收者，只保留函数名。
func shortFunc(fn string) string {
	if _, after, ok := strings.CutLast(fn, "/"); ok {
		fn = after
	}
	if _, after, ok := strings.Cut(fn, "."); ok {
		fn = after
	}
	return fn
}

// sourceStart 返回源码片段的起始行，最小为 1。
func sourceStart(line int) int {
	return max(line-sourceRadius, 1)
}

// panicLabel 输出一行对齐的 key: value。
func panicLabel(b *strings.Builder, k, v string) {
	_, _ = fmt.Fprintf(b, "%-13s%s\n", k+":", v)
}
