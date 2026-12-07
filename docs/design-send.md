# 响应输出链路收拢设计（`ctxHandler` → `send.go` → `negotiate` / `Codecs`）

状态：**最终定稿**（已对齐 `318847e`，经 `mie` 源码、Go 1.27.4 标准库 `net/http/internal/sniff.go` 与全套基准实测收口；最新 `sendAny` / `sendFormat` 收敛见 [design-send-carrier.md](design-send-carrier.md)）。

> 分配口径：`0 B / 0 allocs` 与 §5 均为 `b6b0cdd` 之前的旧口径（§5 实测于 `28b2305`）；`b6b0cdd` 起默认协商响应每次多 2 次分配（`Vary`、`Content-Type`），见 [design-send-carrier.md](design-send-carrier.md) §3。

前置契约见 [design-handler.md](design-handler.md) 与 [design-format.md](design-format.md)。

## 1. 现状问题：一次响应把同一件事反复猜了 5 遍

改造前链路 `handler.go` → `ctx.go:Send` → `negotiate.go` → `codecs.go:lookup` 在一次普通协商响应（如 `GET /hello` 返回 `string` 或 `User`）中会经历多轮重复判断与查表：

```text
1. handler[IN, OUT]   传入 c.Send(any) 后类型信息丢失并触发 16B/24B 堆装箱
2. v.(carrier)        运行期先猜一遍是不是 Format 载体
3. mediaOf(v)         再猜一遍 v 是 string / []byte / 其它
4. negotiate(...)     从 ownMedia 或 Codecs.parsed 选出 media
5. Codecs.lookup(m)   无条件拿选出的 media 重新查 map（即便胜出的是自然媒体 text/plain）
6. switch v.(type)    表外分支再猜一遍 v 是 string / []byte / reflect
```

直接后果：
- **性能白白流失**：`pprof` 显示空 GET 返回 `string` 时，`Codecs.lookup("text/plain; charset=utf-8")` 一处吃掉 **15.7% CPU**；`string` 传给 `c.Send(any)` 吃掉 **68.3% 堆分配（16B）**。
- **容易滑向打补丁或平行流水线**：在 `lookup` 里硬写 `if media == MIMEText || ...`、把 `Encoder` 塞进 `negotiate`、或者并排维护 `Send` 与 `sendRaw` 两套平行逻辑，都会破坏正交职责边界。

---

## 2. 核心架构：四层正交职责与四条不变量

### 2.1 四层正交职责划分

每个模块只做自己的本职工作，绝不越界参与上下游职责（`negotiate.go`、`codecs.go`、`write.go` **零改动**，直接复用已有 `ResponseWriter.WriteString`；`Vary`/`Content-Type` 改用独立 `[]string{...}` 消除全局共享切片风险）：

| 模块 | 唯一职责 | 绝对不碰 |
| :--- | :--- | :--- |
| **`handler.go` (`ctxHandler`)** | 纯 `IN → h → error / c.send` 唯一包装外壳（闭包仅捕获 `h`） | 不感知 `string` / `[]byte` 快路径，不碰 `*Codecs` / Header / 协商 |
| **`send.go`** | 唯一内部泛型流水线 `send[T any]` + 1 行公开壳 `Send(v any)` + 统一写出出口 `write(v any)` + 请求收尾 `finish` / `writeError` | 不维护 `Send` / `sendRaw` 平行流水线 |
| **`negotiate.go`** | 纯 MIME 协商：`(accept, ownMedia, offers []string) -> string`（零改动） | 不碰 `Codec`、`Encoder`、`Ctx`、Header |
| **`codecs.go`** | 纯编解码注册表（固定 8 种结构化媒体）：`lookup(media) -> (Codec, bool)`（零改动） | 不造协商包装结构，不碰协商逻辑 |

### 2.2 四条不可打破的响应不变量

1. **`101 / 204 / 205 / 304` 无 body 守卫**：
   - 在 `send[T any]` 统一拦截 `101 / 204 / 205 / 304`：204/304 写 body 会被 `net/http` 拒绝（`http.ErrBodyNotAllowed`），205 由 RFC 9110 要求不带内容，三者在编码前跳过。
2. **`Format` 元数据时序与 typed `nil`**：
   - 载体经 `sendFormat` 先判 `r == nil`，再以 `nilErr(r.Err)` 清洗判错，有错直接回链不刷元数据；
   - 无错后先写 `Headers` 再 `SetStatus`（`write.go` 对 `>=200` 只缓存 `w.status` 不落线），随后直接进入 `sendAny(r.Data, r.Media(), isRaw)`（只拆包一次），使 `res.Meta(204)` 能被紧随其后的 `204/205/304` 判定读到并跳过编码；若 `out == nil` 直接返回。
3. **显式 `Content-Type` 优先于内容协商**：
   - 无论是 `Format` 自带媒体还是 handler 内调用 `c.Type(...)`，均跳过 `Accept` 协商与 `Vary: Accept`，直接查表区分表内/表外；走到出口时 `media` 恒为非空，直接 `c.Type(media)` 写出。
4. **自然媒体天然表外 + `[]byte` 按需嗅探（经 Go 1.27.4 `net/http/internal/sniff.go` 实证）**：
   - `Codecs` 仅含 8 个固定结构化字段（`JSON` ~ `BSON`）；核对 Go 1.27.4 标准库 `net/http/internal/sniff.go`，`http.DetectContentType` 能返回的所有 `application/*` 仅为 `octet-stream` / `pdf` / `postscript` / `ogg` / `vnd.ms-fontobject` / `x-gzip` / `zip` / `x-rar-compressed` / `wasm`（无任何 `+json` / `+xml` 后缀），与 `Codecs` 零交集；
   - 因此协商命中 `ownMedia`（`media == ownMedia`）在数学上 **100% 必然是表外**，无需额外布尔标记即可安全跳过 `Codecs.lookup`；反之（未进协商时 `ownMedia == ""`，或协商选中结构化格式），由于走到此处 `media` 必非空，`media != ownMedia` 恒成立，进入查表；
   - `[]byte` 的自然媒体仅在未设 `Content-Type` 进入协商时才经 `mediaOf(v)` 触发 `http.DetectContentType`。

---

## 3. `handler.go`：极简 `ctxHandler`

与 `typed.go` 的 `typedHandler` 对称，`ctxHandler` 不再外提 `noInput` / `isErr` 布尔变量，也不感知 `string` / `[]byte`：

```go
// ctxHandler 把 HandlerFunc 适配成链元素 Handler：绑定输入、调用处理器、按 OUT 静态分流输出。
func ctxHandler[IN, OUT any](h HandlerFunc[IN, OUT]) Handler {
	return func(c *Ctx) error {
		var in IN
		if !xtype.Is[IN, struct{}]() {
			if err := c.Bind(&in); err != nil {
				return err
			}
		}

		if xtype.Is[OUT, error]() {
			err, _ := any(h(c, in)).(error)
			return nilErr(err) // 值交回链前 typed nil 先归零
		}

		return c.send(h(c, in))
	}
}
```

> **Go 1.27.4 实测依据（Intel Xeon 6985P-C，3 次中位数）**：
> - `xtype.Is` 放闭包内 vs 外提捕获 2 个 `bool`：**1.93 ns/op** vs 2.80 ns/op（**快 31%，0 B / 0 allocs**）。
> - 放进闭包内后，闭包仅捕获 `h` 这 1 个指针，编译器直接从泛型字典做静态类型指针比较并配合死分支消除。

---

## 4. `send.go`：唯一泛型流水线 `send[T any]` 与统一出口 `write(v any)`

利用 Go 1.27 泛型方法把原本并排的 `Send` 与 `sendRaw` 收拢为唯一 1 条 `send[T any]` 流水线：用 `isRaw := xtype.Is[T, string]() || xtype.Is[T, []byte]()` 替代 `(*T)(nil)` 断言与 `rawStr`/`rawBytes`，用 `media != ownMedia` 去掉 `fromOwn`，把 `writeString`/`writeBytes` 合并为 `write(v any)`，并将表外 `reflect` 兜底拍平内联至末尾：

```go
func (c *Ctx) Send(v any) error { return c.send(v) }

func (c *Ctx) send[T any](v T) (err error) {
	if xtype.Is[T, string]() || xtype.Is[T, []byte]() {
		return c.sendAny(v, "", true)
	}
	var out any = v
	if out == nil {
		return
	}
	if p, ok := out.(ptrCarrier); ok {
		return p.sendPtr(c)
	}
	if f, ok := out.(carrier); ok {
		return f.sendValue(c)
	}
	return c.sendAny(out, "", false)
}

func (c *Ctx) sendFormat[T any, M Media](r *Format[T, M]) (err error) {
	if r == nil {
		return
	}
	if err = nilErr(r.Err); err != nil {
		return
	}
	if len(r.Headers) > 0 {
		wh := c.W.Header()
		for _, h := range r.Headers {
			wh.Set(h.Key, h.Value)
		}
	}
	if r.Status != 0 {
		c.W.SetStatus(r.Status)
	}
	return c.sendAny(r.Data, r.Media(), xtype.Is[T, string]() || xtype.Is[T, []byte]())
}

func (c *Ctx) sendAny[T any](v T, media string, isRaw bool) (err error) {
	var out any
	var ownMedia string
	if !isRaw {
		if out = v; out == nil {
			return
		}
	}

	// 101 是唯一作为最终响应的 1xx；其余 1xx 只是中间响应，body 属于后续最终状态，不能跳。
	// 204/304 写 body 会被 net/http 拒绝（ErrBodyNotAllowed）；205 由 RFC 9110 要求不带内容。
	// 三者在编码前统一跳过，避免无意义编码、也避免写 body 被 net/http 拦下。
	switch c.W.StatusCode() {
	case http.StatusSwitchingProtocols, http.StatusResetContent, http.StatusNoContent, http.StatusNotModified:
		return
	}

	if media == "" {
		if media = canonHeader(c.W.Header(), HeaderContentType); media == "" {
			// 要在任何 return 之前设：406 也要带，否则缓存会把一次 406 当成对所有 Accept 都成立。
			if wh := c.W.Header(); len(wh[HeaderVary]) == 0 {
				wh[HeaderVary] = []string{HeaderAccept}
			} else { // 走协商时框架自动补 Vary=Accept，外部不写即可。
				wh[HeaderVary] = append(wh[HeaderVary], HeaderAccept)
			}

			if isRaw {
				ownMedia = mediaOf(v)
			} else {
				ownMedia = mediaOf(out)
			}

			accept := strings.Join(c.R.Header[HeaderAccept], ",") // Accept 允许多行，语义等于逗号合并。
			if media = negotiate(accept, ownMedia, c.app.config.Codecs.parsed); media == "" {
				return Status406NotAcceptable()
			}
		}
	}

	// Codecs 仅含 8 种结构化媒体，ownMedia 100% 为表外；走到这里 media 必非空。
	if media != ownMedia {
		if codec, ok := c.app.config.Codecs.lookup(media); ok {
			if codec.Encode == nil {
				return errors.New("mie: no encoder for " + media)
			}

			if isRaw {
				out = v
			}

			b, err := codec.Encode(out)
			if err != nil {
				return err
			}

			return c.Type(media).write(b)
		}
	}

	if isRaw {
		return c.Type(media).write(v)
	}

	switch out.(type) {
	case string, []byte:
		return c.Type(media).write(out)
	}

	// 只在这里看底层类型：编码器分支必须拿到原值，否则自定义 MarshalJSON 会被绕过。
	switch rv := reflect.ValueOf(out); {
	case rv.Kind() == reflect.String:
		return c.Type(media).write(rv.String())
	case rv.Type().AssignableTo(reflect.TypeFor[[]byte]()):
		return c.Type(media).write(rv.Bytes())
	}

	return errors.New("mie: no encoder for " + media)
}

func (c *Ctx) write(v any) (err error) {
	switch v := v.(type) {
	case string:
		_, err = c.W.WriteString(v)
	case []byte:
		_, err = c.W.Write(v)
	default:
		panic("mie: write expects string or []byte")
	}
	return
}
```

### 关键逃逸与零分配边界（Go 1.27.4 `-gcflags="-m"` 实证）
- **不可在主路径无条件执行 `out = v`**：下游 `codec.Encode(out)` 与 `reflect.ValueOf(out)` 会使 `out` 逃逸；若在主路径无条件赋值 `out = v`，`string` / `[]byte` 会立刻退化为 `16 B / 24 B, 1 alloc`。将 `out = v` 隔离在 `!isRaw` 与冷路径 `codec.Encode` 两个分支内，热路径保持 `0 B / 0 allocs`（不含每响应 2 条响应头切片，见文首分配口径）。
- **`mediaOf(v)` 与 `write(v any)` 均零逃逸**：`mediaOf` 内联后不泄露参数，`write` 仅对 `v` 做 `v.(type)` 拆箱后把内部 `string`/`[]byte` 交给底层 `ResponseWriter`，外层 `any` 留在栈上（`v does not escape`）。
- **`write` 的 `default` 必须用静态 `panic` 串**：若写成 `panic(fmt.Sprintf("...%T", v))`，逃逸分析会把整个 `write` 的参数 `v` 染成堆逃逸，热路径直接退化为 `16 B / 1 alloc`；静态字符串则保持 **0 分配**。

---

## 5. 实测基准与验收结果

同机同口径实测（Go 1.27.4、Intel Xeon 6985P-C、`GOMAXPROCS=2`、无日志）：

| 场景 | 改造前 (`594e97a`) | 最终版 (`28b2305`) | 对比 `gin v1.12.0` |
| :--- | :--- | :--- | :--- |
| **空 GET (`Plaintext`)** | 312.2 ns（16 B / 1 alloc） | **189.5 ns（0 B / 0 allocs）** | 90.5 ns（48 B / 1 alloc）——**分配完胜（0 vs 1）** |
| **JSON Body (`POST /json`)** | — | **1560 ns（369 B / 8 allocs）** | 2161 ns（832 B / 13 allocs）——**快 27.8%，内存省 55.6%** |

全量 `go vet ./...` 与 `go test -race -count=1 ./...` 零回归通过，涵盖显式 `c.Type(MIMEHTML)` / `c.Type(MIMEJSON)`、`Accept: application/json` 协商、`[]byte` 嗅探、`101/204/205/304` 跳过 body 与 `OUT = any` 动态返回。
