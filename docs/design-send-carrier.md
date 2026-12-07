# `Format` 字段公开、`sendFormat` 收敛与响应头隔离设计

状态：**已实施**（已对齐 `318847e`，涉及 `format.go`、`send.go`、`router.go`、`helper.go`、`ctx.go`、`README.md`）。

前置契约见 [design-format.md](https://www.google.com/search?q=design-format.md) 与 [design-send.md](https://www.google.com/search?q=design-send.md)。

## 1. `Format` 字段公开与方法精简

```
type Format[T any, M Media] struct {
	Data    T
	Err     error
	Status  int
	Headers []Header
}

```

### 为什么这么改

* **提前对齐 Go 1.28（Proposal `#12854`）**：Go 1.28 允许在赋值/返回上下文省略复合字面量类型名与 `&`（返回 `*mie.JSON[User]` 时可直接 `return {Status: 201, Headers: {{"X-A", "1"}}, Data: {ID: 1}}`）。提前公开 4 个字段，避免 1.28 发布后再做二次破坏性变更。

* **消除字段与方法重名，收口公开面**：Go 结构体字段名与方法名不能同名，删除 `Data()`、`Err()`、`Status()`、`Headers()` 以及字段公开后已无存在意义的 `Split()`，公开方法收敛为 5 个：

  * `With(data T, err ...error)`：单参只设 `Data`（保留已有 `Err`）；双参直接接住 `(T, error)` 多返回值。

  * `Error(err error)`：只设 `Err`（`nilErr` 清洗）。

  * `Meta(status int, headers ...Header)`：`status != 0` 才覆盖 `Status`；传入 `headers` 时整体替换并 `slices.Clip` 防写穿外部切片。**调用即返回非 `nil` `*Format`**（拒绝 `Meta(0)` 返回 `nil`，避免返回值是否为空随运行时参数漂移）。

  * `Header(name, value string)`：追加单条头，保留编译期成对校验；用 `cap(r.Headers) == 0` 判断是否预分配 `cap=2`（保留调用方在字面量中预分配的切片容量，也不在 `Header` 内 `slices.Clip` 以避免链式 `.Header().Header()` 反复重分配拷贝）。

  * `Media() string`：不变。

* **为什么 `Header` 保持 `{Key, Value string}` 不加 `Add bool`**：增加第 3 字段会破坏位置字面量 `{"X-A", "1"}`；不能逗号合并的多值头（如多条 `Set-Cookie`）直接走标准库 `http.SetCookie`。

* **为什么 12 个具名别名保持值类型 `= Format[T, ...]`**：Go 1.27 下指针类型不能做字面量构造（`&mie.JSON[T]{}` 编不过）；保持值类型既兼容 1.27 字面量，又在 1.28 下无缝支持 `{...}` 赋值给 `*mie.JSON[T]`。

* **公开 `Err` 字段的必补防御**：用户可直接字面量写入 typed-nil 错误（`&mie.JSON[U]{Err: myNilErr}`）绕过 `With`/`Error`，`sendFormat` 统一调 `nilErr(r.Err)` 清洗，防止误判为真错误。

## 2. `send` / `sendAny` 单次拆包与 `sendFormat` 收敛

### 为什么改掉 `Split() (any, error)`

* `Split()` 返回 `any` 会抹掉编译期类型 `T`，导致 `*mie.HTML[string]` / `*mie.Text[string]` / `*mie.Markdown[[]byte]` 的精确 `string`/`[]byte` 被装箱进 `any`，绕开 `isRaw` 零装箱快路径。

### 为什么选 double-dispatch（`r.sendPtr(c) -> c.sendFormat(r) -> c.sendAny`）

* **为什么不能让 `Format` 返回自己（`f.ctx(c) Format[T, M]`）**：Go 非泛型接口方法不能返回带 `[T, M]` 的泛型类型，退化成 `any` 等于没拆；

* **为什么回调 `c.sendFormat(r)` 而不是在 `format.go` 操作 `c.W`**：让 `format.go` 回归纯载体（不碰 `c.W`、不导 `reflect`），响应状态机 100% 收归 `send.go`；

* **为什么拆出 `sendAny[T](v, media, isRaw)` 保证只拆包一次**：若 `sendFormat` 刷完外层 `Headers`/`Status` 后再调回 `c.send`，嵌套 `Format`（如 `*JSON[any]` 装带错的 `*JSON[string]`，或 `*XML[JSON[T]]`）会触发二次拆包，把外层成功响应头漏进错误响应或让内层覆盖外层媒体。改为 `sendFormat` 直接调 `c.sendAny(r.Data, r.Media(), isRaw)` 后，载体只拆一次，嵌套不再泄头或覆盖媒体；

* **为什么 `sendFormat` 统一传 `r.Data` 而不对 `struct` 偷传 `&r.Data`**：虽然传 `&r.Data` 能省去 `encoding/json/v2` 的 1 次 `reflect.New`，但会把交给 `codec.Encode` 的动态类型从 `T` 偷偷改成 `*T`，导致带指针接收者 `MarshalXML`/`MarshalText`/`MarshalYAML` 的结构体在裸返 `T` 与返 `*XML[T]` 时输出不一致，且破坏按值断言的自定义编码器。保持统一传 `r.Data`，让 `Format` 成为 100% 透明载体；

* **为什么公开 `Ctx.Send(v any)` 不加 `media ...string`**：框架已有 `Format[T, M]` 与 `c.Type(media)`，公开 `Send` 再加 `media` 会与 `Format` 静态媒体冲突；内部 `c.send` 拆出 `sendAny` 后也不再需要变参；

* **为什么保留 `carrier` + `ptrCarrier` 双私有接口**：在保留值返回 `Format` 兼容的前提下，避免对 `(*Format)(nil)` 调值接收者方法触发编译器解引用 panic 与整结构体拷贝，同时靠未导出方法封口包外同名伪造类型；

* **为什么 `r.Headers` 不用内部 `url.Values` 也不引入 `unsafe.Slice`**：`w.Header()` 含前置中间件头无法整体替换，`url.Values` 不做 HTTP 键规范化，且 map 挂在逃逸 `*Format` 上更重；不引 `unsafe.Slice` 以保持零 `unsafe` 风格一致。

## 3. 移除全局共享响应头切片

### 为什么要移除

1. **跨请求污染隐患**：`helper.go` 原先用全进程共享切片（`mediaJSON`、`varyAccept`、`mediaNosniff` 等）直接写入 `http.Header`（`map[string][]string`），仅靠注释约定调用方不得就地改元素。一旦任意第三方中间件写 `h["Content-Type"][0] = ...`，会污染之后全进程所有响应头。

2. **不能放进池化 `*Ctx` 规避**：`http.ResponseWriter.Header()` 生命周期可长于 `ServeHTTP`（如 `httptest.ResponseRecorder.Header()` 在返回后仍被读取），把池化 `Ctx` 的内联 `[1]string` 塞进 `Header()` 会在回收清零或复用时导致跨请求串味。

3. **16 B 换绝对隔离与代码减法**：改用规范常量键 + 原地 `[]string{value}`（仍跳过 `Header.Set` 键规范化扫描），删掉 `helper.go` 中 13 个全局切片与 `mediaHeader()` switch，彻底消灭全局可变状态。

### 改动点

* 删除 `helper.go` 中的 `varyAccept`、`mediaJSON`…`mediaNosniff` 与 `mediaHeader()`；

* `c.Type(v)` → `c.W.Header()[HeaderContentType] = []string{v}`（同步清理 `ctx.go` 过时注释）；

* `send.go` 补 `Vary` → `wh[HeaderVary] = []string{HeaderAccept}`；

* `writeError` → `wh[HeaderContentType] = []string{MIMEText}`，`wh[HeaderXContentTypeOptions] = []string{MIMEContentTypeNosniff}`。