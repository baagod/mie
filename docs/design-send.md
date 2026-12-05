# 响应输出链路收拢设计（`ctxHandler` → `send.go` → `negotiate` / `Codecs`）

状态：**最终定稿**（已对照 `mie` 源码、Go 1.27.4 标准库 `net/http/internal/sniff.go` 与全套基准实测收口）。

前置契约见 [design-handler.md](design-handler.md) 与 [design-format.md](design-format.md)。

## 1. 现状问题：一次响应把同一件事反复猜了 5 遍

改造前链路 `handler.go` → `ctx.go:Send` → `negotiate.go` → `codecs.go:lookup` 在一次普通协商响应（如 `GET /hello` 返回 `string` 或 `User`）中会经历多轮重复判断与查表：

```text
1. handler[IN, OUT]   传入 c.Send(any) 后类型信息丢失并触发 16B/24B 堆装箱
2. v.(splitter)       运行期先猜一遍是不是 Format 载体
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

每个模块只做自己的本职工作，绝不越界参与上下游职责（`negotiate.go`、`codecs.go`、`write.go`、`helper.go` **零改动**，直接复用已有 `ResponseWriter.WriteString` 与 `varyAccept`）：

| 模块 | 唯一职责 | 绝对不碰 |
| :--- | :--- | :--- |
| **`handler.go` (`ctxHandler`)** | 纯 `IN → h → error / c.send` 唯一包装外壳（闭包仅捕获 `h`） | 不感知 `string` / `[]byte` 快路径，不碰 `*Codecs` / Header / 协商 |
| **`send.go`** | 唯一内部泛型流水线 `send[T any]` + 1 行公开壳 `Send(v any)` + 表外反射 `writeRaw` + 请求收尾 `finish` / `writeError` | 不维护 `Send` / `sendRaw` 平行流水线 |
| **`negotiate.go`** | 纯 MIME 协商：`(accept, ownMedia, offers []string) -> string`（零改动） | 不碰 `Codec`、`Encoder`、`Ctx`、Header |
| **`codecs.go`** | 纯编解码注册表（固定 8 种结构化媒体）：`lookup(media) -> (Codec, bool)`（零改动） | 不造协商包装结构，不碰协商逻辑 |

### 2.2 四条不可打破的响应不变量

1. **`101 / 204 / 304` 无 body 守卫**：
   - 在 `send[T any]` 统一拦截 `101 / 204 / 304`，防止 `net/http` 报 `http.ErrBodyNotAllowed`。
2. **`Format` 元数据时序与 typed `nil`**：
   - 指针载体先走 `isNil() bool` 拦截；`r.Split()` 返错时直接回链不刷元数据；
   - 无错后先 `r.applyMeta(c)`（`write.go:51-62` 对 `>=200` 只缓存 `w.status` 不落线），使 `res.Status(204)` 能被紧随其后的 `204/304` 判定读到并跳过编码；若 `val == nil` 直接返回。
3. **显式 `Content-Type` 优先于内容协商**：
   - 无论是 `Format` 自带媒体还是 handler 内调用 `c.Type(...)`，均跳过 `Accept` 协商与 `Vary: Accept`，直接查表区分表内/表外；走到出口时 `media` 恒为非空，直接 `c.Type(media)` 写出。
4. **自然媒体天然表外 + `[]byte` 按需嗅探（经 Go 1.27.4 `net/http/internal/sniff.go` 实证）**：
   - `Codecs` 仅含 8 个固定结构化字段（`JSON` ~ `BSON`）；核对 Go 1.27.4 标准库 `net/http/internal/sniff.go`，`http.DetectContentType` 能返回的所有 `application/*` 仅为 `octet-stream` / `pdf` / `postscript` / `ogg` / `vnd.ms-fontobject` / `x-gzip` / `zip` / `x-rar-compressed` / `wasm`（无任何 `+json` / `+xml` 后缀），与 `Codecs` 零交集；
   - 因此协商命中 `ownMedia`（`fromOwn == true`）在数学上 **100% 必然是表外**，无需任何额外标记即可安全跳过 `Codecs.lookup`；
   - `[]byte` 的自然媒体仅在未设 `Content-Type` 进入协商时才调用 `http.DetectContentType(rawBytes)`。

---

## 3. `handler.go`：极简 `ctxHandler`

与 `typed.go` 的 `typedHandler` 对称，`ctxHandler` 不再外提 `noInput` / `isErr` 布尔变量，也不感知 `string` / `[]byte`：

```go
// ctxHandler 把 HandlerFunc 适配成链元素 Handler：绑定输入、调用处理器、渲染输出。
func ctxHandler[IN, OUT any](h HandlerFunc[IN, OUT]) Handler {
	return func(c *Ctx) error {
		var in IN
		if !xtype.Is[IN, struct{}]() {
			if err := c.Bind(&in); err != nil {
				return err
			}
		}

		if xtype.Is[OUT, error]() {
			// OUT 精确为 error：值交回链，typed nil 先归零。
			err, _ := any(h(c, in)).(error)
			return nilErr(err)
		}

		return c.send(h(c, in))
	}
}
```

> **Go 1.27.4 实测依据（Intel Xeon 6985P-C，3 次中位数）**：
> - `xtype.Is` 放闭包内 vs 外提捕获 2 个 `bool`：**1.93 ns/op** vs 2.80 ns/op（**快 31%，0 B / 0 allocs**）。
> - 放进闭包内后，闭包仅捕获 `h` 这 1 个指针，编译器直接从泛型字典做静态类型指针比较并配合死分支消除。

---

## 4. `send.go`：唯一泛型流水线 `send[T any]`

利用 Go 1.27 泛型方法把原本并排的 `Send` 与 `sendRaw` 合为唯一 1 条 `send[T any]` 流水线，内联单次调用的 `noBody` / `negotiate` / `emitEncoded`，公开 `Send(v any)` 仅留 1 行转发以兼容 `c.Send(nil)`：

```go
func (c *Ctx) Send(v any) error { return c.send(v) }

func (c *Ctx) send[T any](v T) (err error) {
	var (
		val      any
		rawStr   string
		rawBytes []byte
		isStr    bool
		isBytes  bool
		media    string
	)

	// 用 (*T)(nil) 静态识别精确 string / []byte（零装箱、跳过 splitter）；
	// 其余类型按常规路径判 nil 与拆 Format（错误先回链、确认无错后再刷元数据）。
	switch any((*T)(nil)).(type) {
	case *string:
		rawStr, isStr = any(v).(string), true
	case *[]byte:
		rawBytes, isBytes = any(v).([]byte), true
	default:
		val = v
		if val == nil {
			return
		}

		if r, ok := val.(splitter); ok {
			if n, ok := r.(interface{ isNil() bool }); ok && n.isNil() {
				return
			}
			if val, err = r.Split(); err != nil {
				return
			}
			if r.applyMeta(c); val == nil {
				return
			}
			media = r.Media()
		}
	}

	switch c.W.StatusCode() {
	case http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusNotModified:
		return
	}

	fromOwn := false
	if media == "" {
		if media = canonHeader(c.W.Header(), HeaderContentType); media == "" {
			if wh := c.W.Header(); len(wh[HeaderVary]) == 0 {
				wh[HeaderVary] = varyAccept
			} else if !slices.Contains(wh[HeaderVary], HeaderAccept) {
				wh[HeaderVary] = append(wh[HeaderVary], HeaderAccept)
			}

			var ownMedia string
			switch {
			case isStr:
				ownMedia = MIMEText
			case isBytes:
				ownMedia = http.DetectContentType(rawBytes)
			default:
				ownMedia = mediaOf(val)
			}

			accept := strings.Join(c.R.Header[HeaderAccept], ",")
			if media = negotiate(accept, ownMedia, c.app.config.Codecs.parsed); media == "" {
				return Status406NotAcceptable()
			}
			fromOwn = ownMedia != "" && media == ownMedia
		}
	}

	if !fromOwn {
		if codec, ok := c.app.config.Codecs.lookup(media); ok {
			if codec.Encode == nil {
				return errors.New("mie: no encoder for " + media)
			}
			if isStr {
				val = rawStr
			} else if isBytes {
				val = rawBytes
			}
			b, err := codec.Encode(val)
			if err != nil {
				return err
			}
			return c.Type(media).writeBytes(b)
		}
	}

	if isStr {
		return c.Type(media).writeString(rawStr)
	}
	if isBytes {
		return c.Type(media).writeBytes(rawBytes)
	}
	return c.writeRaw(media, media != "", val)
}
```

表外动态值（`any` 装的 `string`/`[]byte`、`Format` 拆出的文本、定义型 `~string`/`~[]byte`）统一收口在独立的 `writeRaw`，避免把 `reflect.ValueOf` 反射冷路径塞进 `send` 主干。

---

## 5. 实测基准与验收结果

同机同口径实测（Go 1.27.4、Intel Xeon 6985P-C、`GOMAXPROCS=2`、`count=5` 中位数、无日志）：

| 场景 | 改造前 (`594e97a`) | 最终版 (`send[T any]`) | 对比 `gin v1.12.0` |
| :--- | :--- | :--- | :--- |
| **空 GET (`Plaintext`)** | 312.2 ns（16 B / 1 alloc） | **186.8 ns（0 B / 0 allocs）** | 90.5 ns（48 B / 1 alloc）——**分配完胜（0 vs 1）** |
| **JSON Body (`POST /json`)** | — | **1526 ns（369 B / 8 allocs）** | 2161 ns（832 B / 13 allocs）——**快 29.4%，内存省 55.6%** |

全量 `go test -race -count=1 ./...` 零回归通过，涵盖显式 `c.Type(MIMEHTML)` / `c.Type(MIMEJSON)`、`Accept: application/json` 协商、`[]byte` 嗅探、`101/204/304` 跳过 body、`Vary: Accept` 去重与 `OUT = any` 动态返回。
