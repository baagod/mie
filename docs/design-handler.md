# Handler 设计

状态：契约文档，跟随实现演进。

## 1. 目标

- 类型化：路由声明输入/输出类型，编译期可检查。
- 默认处理器 `func(c *Ctx, in IN) OUT`；无输入写 `struct{}`；不写 body 写 `OUT = error` 并返回 nil；只报错写 `error`；数据+错误写 `*Result[T]`（`return res.With(...)`）或 `Result[T]`（`return *res.With(...)`）。
- 位置来源只认显式 tag；body 交给 Content-Type 对应的解码器（默认 JSON）。
- 外部处理器统一适配成 `Handler`（`func(c *Ctx) error`）后入链。

非目标：自动 OpenAPI/schema、反射路由、`any` 形状的默认处理器、`c.JSON` 手动挂载响应的旧模型。

## 2. 注册规则

- 注册方法返回所在组，可链式追加；`*App` 嵌入根 `Router`，`app.Get` 等价于在根组注册；组不能 `Run`。
- `Group` 的前缀按 `path.Join` 归一，pattern 末尾的 `/` 保留（ServeMux 靠它表示子树）；前缀缺前导 `/` 时补上，`""` 与 `"/"` 都不加前缀；pattern 为空时落在前缀本身。
- 组的中间件是创建时的快照：父组之后再 `Use` 不影响已建组，子组 `Use` 不影响兄弟。
- 中间件声明的 `IN` 在注册时（启动期）与本层之后注册的每条路由的 `IN` 比对（含无输入路由），不一致 panic；子组是新的注册面，不继承这条约束。
- 路由与中间件的 `IN` 在注册时校验：字段类型非法 panic；`IN` 本身只能是 `T` 或 `*T`，`**T` 是声明错误。
- 只写五个动词就够：`ServeMux` 让 `GET` 隐式匹配 `HEAD`（405 的 `Allow` 头本身就是 `GET, HEAD`），不需要 `Head`；未注册的 `OPTIONS` 返回 405 且带 `Allow`，会落进 `NoMatchHandler`，CORS 预检在那里接管。其余方法（`PROPFIND` 这类）用 `Handle` 注册。
- 处理器形状 `HandlerFunc[IN, OUT any] func(c *Ctx, in IN) OUT`；中间件同形（`Use[IN, OUT any]`，推荐 `OUT = error`）。`OUT` 必须是类型参数，不能写成 `func(c *Ctx, in IN) any`：Go 函数类型不协变，`func(...) string` 赋不进去，推断失效。

## 3. 输入（IN 绑定与单值读取）

绑定发生在链上首个声明 IN 的元素处；结果只由链上还有后续环节的那次绑定写进缓存（即中间件），处理器是最后一环，它那次不缓存——处理器里对同一 IN 再 `Bind` 会重新读当前请求（body 仍走 `Body` 缓存），中间件先写过缓存的，后续环节仍读到那份值。缓存按 IN 类型分槽。

- 位置来源只认显式 tag：`path:"id"`、`header:"X-Trace-Id"`、`form:"page"`、`cookie:"sid"`。`form` 先读 URL 参数，未命中再读表单参数（含 multipart 的值部分）；同名时 URL 参数优先（整体替换，含空值），未命中才解析 body。字段声明为 `*multipart.FileHeader` / `[]*multipart.FileHeader` 时改读同名文件 part（只认 `form`）。没写 tag 的字段不会被位置来源写入。
- 顺序：body（按 `Content-Type` 解码，权重最低，见下）→ `form` → `cookie` → `header` → `path`，后写覆盖先写，即信任等级从低到高；`cookie` 压过 `form` 是为了让 URL 参数顶不掉 HttpOnly 会话 cookie，`header` 再压过 `cookie` 是因为网关注入的身份头、显式 `Authorization` 比浏览器长期驻留的 cookie 更代表当前请求的意图。来源缺失跳过；空串不特殊处理，能否绑定由目标类型的解析器决定：字符串合法（`?name=` → `""`，`?tags=` → `[""]`），数字、布尔、时间等解析失败返回 400。
- `cookie` 只按字符串读，非法值 400；cookie 头本身格式坏掉时 `net/http` 静默丢弃，不会 400。
- 未导出字段、空 tag 一律跳过；标量，或指针实现 `encoding.TextUnmarshaler` 的类型（`time.Time`、`netip.Addr`、`net.IP` 等）才能绑定，字符串交给该接口解析、解析失败 400；`*multipart.FileHeader` / `[]*multipart.FileHeader` 走文件通道（缺失 nil，单字段收到多个文件 400）；`[]*T` 这类元素层指针、以及取元素后仍不是标量/TextUnmarshaler 的类型，是声明错误，注册时报 panic。
- 字段可加指针（`*int`、`*time.Time`、`*[]int`，多层亦可）：来源缺失保持 nil；值为空串时按类型解析，字符串得到指向空串的指针，数字、时间等解析失败返回 400 且保持 nil（集合类型保留空串元素，如 `?tags=` → `[""]`）。
- 多值来源：切片写全部、数组按序填充（超出丢弃、不足补零）、标量只取第一个；命名切片/数组本身实现 `TextUnmarshaler` 时（如 `net.IP`）按一个值整体解析、多余值丢弃（空值也算第一个值，不会被跳过，如 `?ip=&ip=::1` 得到零值），`[]time.Time`、`[2]time.Time` 这类则逐元素解析。
- 只有 `form` 字段才解析参数：先查 URL（`url.ParseQuery`，非法转义 400），命中不读 body；未命中才解析 body（urlencoded 走 `ParseForm`，会因此读掉 body，框架不还原 `c.R.Body`；multipart 走 `ParseMultipartForm`，缺 boundary、part 损坏都 400）。纯 `header`/`path` 的 IN 不解析 URL/form 参数；但 `Bind` 在非 GET/HEAD 且 `ContentLength != 0` 时仍会先走 body 解码（`struct{}` 除外）：有对应解码器（如 JSON/XML）时 body 会被读取，解码失败照常 400。解析结果按请求缓存在 `bind.FormCache`，`Bind` 与 `Ctx.Form` 共用，URL 与 body 各最多解析一次。
- 不建 IN 而只取单个参数时用 `Ctx.Form[T]`：同名 URL 参数优先于表单参数（整体替换，含空值），URL 命中时不读 body，未命中时读取并消费 body（框架不还原 `c.R.Body`）；缺失或解析失败返回零值。`T` 可为标量、`TextUnmarshaler` 或它们的切片/数组/指针，元素层指针按零值返回；`T` 为 `*multipart.FileHeader` / `[]*multipart.FileHeader` 时取上传文件（不读 URL 参数，单类型收到多个文件返回零值）。
- body：非 GET/HEAD 且有 body 时，先按 `Content-Type` 找解码器：`form-urlencoded` 与 `multipart/form-data` 都归参数绑定，两者直接跳过；找不到解码器返回 415 且不读 body，`Content-Type` 缺失、畸形同样 415。
- 内置解码器只有 `application/json` 与 `application/xml`，其余媒体由应用填 `Decode`；`+json`/`+xml` 这类结构化后缀（如 `application/vnd.api+json`）回退到同 top-level 的基类型解码器。
- body 的键名语义由解码器决定：内置 JSON 走 `encoding/json/v2`，无 tag 字段按 Go 字段名参与，键名精确匹配（大小写敏感）；未知键默认忽略，需要严格拒绝时替换 `Config.Codecs.JSON.Decode`。
- 找到解码器才读 `c.Body()` 解码；body 默认上限 1 MiB（`Config.MaxBodyBytes`，负值关闭；multipart 不适用，见「上传大小」），超限 413；解码失败 400。multipart 的值与不超过 32 MiB 的文件留在内存，超出部分写到磁盘临时文件，请求结束统一删除（handler 自行解析产生的临时文件也一并删除）。
- `struct{}` 不绑不读 body；`*T` 由框架在解码 body 前分配，handler 拿到非 nil（含 `null` body）。
- 中间件写下的绑定结果按值缓存：值类型 IN 的每层拿到独立副本，改字段不影响下游（切片/map 的底层数据仍共享，改元素可见）；`*T` 的各层指向同一对象，改对象内容下游可见。
- 参数/头部只扫顶层字段，不展开匿名嵌入；body 的嵌入按解码器规则处理。

### 上传大小

multipart 的大小分布太宽（头像 2 MB、视频 2 GB），给不出全局默认值，`MaxBodyBytes` 不管它。上传路由自己用中间件限制：

```go
r.Use(func(c *Ctx, _ struct{}) error {
    const maxBody = 8 << 20
    if c.R.ContentLength > maxBody { // 先判长度：直接 413，不用读完 body
        return Status413RequestEntityTooLarge()
    }
    c.R.Body = http.MaxBytesReader(c.W, c.R.Body, maxBody)
    return c.Next()
})
```

超限时 `Bind` 与 `c.Body()` 返回 413，`c.Form` 按缺失返回零值。`ContentLength` 那行不能省：只靠 `MaxBytesReader` 时，若上限正好切在 multipart 的 part 头中间，标准库先报 `malformed MIME header`，客户端拿到的是 400 加一句内部解析文案；`Transfer-Encoding: chunked`（长度未知）的请求仍有这个边界。

限制只能写在中间件里：`Bind` 在进入 handler 函数体之前就执行完了，写进 handler 已经晚了。

## 4. 输出与错误

### 4.1 OUT 形状

| OUT 静态类型 | 语义 | 典型写法 |
|---|---|---|
| `error` | 非 nil 走错误通道；nil 与 `*Error` 的类型化 nil 都不写 body | `return Status400BadRequest()` / `return c.Send(user)` |
| `Result[T]` / `*Result[T]` | 拆成 `(data, err)`：err 非 nil 走错误通道，否则按 data 渲染；nil `*Result` 与 nil 接口一样不写 body（见 4.2） | 指针：`return res.With(db.Find(in.ID))`；值：`return *res.With(db.Find(in.ID))` |
| `struct{}` | 普通值，编码成 `{}` | `return struct{}{}` |
| 其他 `T` | 数据，交给 `Send` 编码；实现了 `error` 的具体类型（如 `*Error`）也在这里，误写会得到 200 而不是错误响应 | `return "hello " + in.Name` |

- 无 body 的写法：`OUT = error` 且返回 nil；`OUT = *Result[T]` 且返回 nil（nil 载体，同 nil 接口）。
- `struct{}` 不是「不写 body」：要空 body 用 `error`。
- `nil` 接口值（如 `OUT = any` 且返回 nil）不写 body；类型化 nil 指针不算 nil，照常编码，JSON 下写出 `null`。例外只有一个：声明 `OUT = error` 时，任意指针型错误的类型化 nil 由 `nilErr` 归一（`handler` 返回值与 `With`/`Error` 入参两处），不写 body。作为数据返回的 `*Error` 不走归一，按普通值编码。
- `xtype.Is[OUT, error]` 是精确比较：`type MyErr = error`（别名）走错误通道，`type MyErr error`（定义类型）按数据处理。

### 4.2 `Result[T]`

```go
type Result[T any] struct{ data T; media string; err error }

func (r Result[T]) Split() (any, error)                 // 值接收者，满足 Send 里的 Split 断言
func (r Result[T]) Media() string                       // 显式媒体；空串表示按 Content-Type/Accept 协商
func (r *Result[T]) With(data T, err error) *Result[T]  // nil 自愈：返回新指针
func (r *Result[T]) Data(data T, media ...string) *Result[T]  // media 可省略；传入时同时声明
func (r *Result[T]) As(media string) *Result[T]         // 声明显式媒体，忽略 Accept
func (r *Result[T]) Error(err error) *Result[T]
func (r *Result[T]) Err() error
```

- `With` 的两个参数正好接 `(v, err)`：`return res.With(db.Find(c, in.ID))`。
- `Data` 的第二参是构造时的捷径：`new(Result[T]).Data(v, MIMEJSON)`；`As` 留给 `With` 之后的链式声明——`With` 的参数位被多返回值展开占满，带不了 media。
- 构造方法全指针且 nil 自愈：`var res *Result[T]` 上 `res.With(...)` 直接拿到新指针，不必先初始化。
- `Split` 必须值接收者：这样 `Result[T]` 值与 `*Result[T]` 都满足 `Send` 里的 `Split() (any, error)` 断言。`isNil` 挂指针接收者，只用来在 nil 指针上提前返回；值载体没有这个方法，本来也不可能为 nil。换成指针接收者后值不再满足，`Send` 会把它当普通结构体编码（JSON v2 直接报 “no exported fields” 500）。
- `*Result[T]` 零值（nil）不写 body，与 nil 接口同一语义：值接收者方法在 nil 上会 panic，`Send` 在拆包前先认出，不再交给 `handlePanic`。
- `Result` 不实现 `error`：接口值不能赋给结构体类型，`return res` 在 `OUT = error` 的函数里编译不过。
- 二选一：自己写 body 用 `OUT = error` + `return c.Send(...)`；数据+错误用 `Result`，处理器里不调 `Send`。写了 body 又返回非 error 值会让 body 写两遍（见 4.3）。
- 错误路由在 `handler` 注册期决定（看 `OUT` 是否精确为 `error`），`Send` 只负责数据与 `Result` 拆包：两处判断各自独立，`Send` 不再运行期猜「这个值算不算错误」。

### 4.3 `Send` 判定顺序

错误在进入 `Send` 之前已经分流：`handler` 按 `OUT` 的静态类型判断，声明为 `error` 的直接 `return nilErr(err)` 交回链，不经过这里。所以 `Send` 只处理数据。

1. `v == nil`（`c.Send(nil)` 或 nil 接口值）→ 不写 body。
2. `splitter`（`Split() (any, error)`、`Media() string` 加未导出 `sealed()`）的载体（`Result`、`*Result`）→ 先拆出 `(data, err)`：err 非 nil 交回链，data 为 nil 不写 body；否则读 `Media()`（空串即未声明）。`sealed()` 让包外类型无法满足接口：只有 `Result` 会被拆包，撞名的 `Split()` 不算。nil 指针不写 body：`Split` 之前再用一次可选断言 `interface{ isNil() bool }`（只有指针接收者实现它），nil 指针在调用 `Split` 前被拦下，值载体没有这个方法、照常拆包。
3. 101/204/304 → 跳过编码（101 是唯一作为最终响应的 1xx；其余 1xx 有后续 body）。排在 `Split` 之后，所以 `Result` 里的错误不会被 204/304 吞掉。
4. `Media()` 非空（`render.JSON(v)` 等构造器或 `res.As(media)` 设置）→ 用该媒体编码：忽略 `Accept`、覆盖已设的 `Content-Type`、不设 `Vary`；缺编码器报错。
5. 处理器设了 `Content-Type` 以它为准，否则按 `Accept` 协商；无法满足 406 + `Vary: Accept`。

- 普通值零次接口断言；命中 `Result` 时一次（`Split` 与 `Media` 在同一个接口里）。`handler` 只在注册期算一次 `noInput` 与 `isErr`。
- 处理器自己写过 body 又返回非 nil OUT：body 写两遍，属于违约，不加守卫。
- 钩子返回值契约：`ErrorHandler`、`RecoverHandler`、`NoMatchHandler` 的返回值由用户写出，框架不替它归一；必须是 nil 或真实错误，typed nil 会在 `writeError` 解引用时 panic。

### 4.4 编码细节

- 显式格式由 `Result.As(media)` 声明（`render.JSON(v)` 等构造器就是 `new(Result[T]).Data(v).As(MIMEJSON)`）：`Media` 只是 `Result` 的一个字段，`Send` 拆包后按它编码，忽略 `Accept` 与处理器已设的 `Content-Type`。媒体在 `Codecs` 表里就必须有 `Encode`，没有直接报错（`As(MIMETOML)` 传 string 也不原样写）；表里没有的媒体才按值类型回退——string/`[]byte`（含 `type S string` 这类定义类型）原样写出、其余报没有编码器（`render.HTML`、`render.Raw` 靠这条工作）。JSON、XML 默认内置。nil 指针由可选断言 `isNil()`（指针接收者）提前拦下。
- `render` 的构造器只是常量包装：`JSON`…`BSON` 对应 `Codecs` 里的 8 个媒体；`HTML`、`Text`、`Markdown` 分别声明 `text/html; charset=utf-8`、`text/plain; charset=utf-8`、`text/markdown; charset=utf-8`，`Raw(media, v)` 只声明媒体、不限媒体名：编码仍按 `Codecs` 表走，表内媒体用对应编码器，表外媒体才靠上面那条「表里没有的媒体按 string/`[]byte`（含定义类型）原样写」工作。
- 裸值：处理器事先设了 `Content-Type` 时以它为准、不协商；否则按 `Accept` 选格式。只有 string 与 `[]byte` 有天然类型（`text/plain`、嗅探结果），天然类型能覆盖请求时优先；其余裸值没有天然类型，按 `Config.Codecs.Order` 选（未配时即 JSON）。`Accept` 里的 `+json`/`+xml` 后缀按同 top-level 的基类型匹配（`application/vnd.api+json` → `application/json`），响应仍写基类型而非 vendor 类型。有编码器就编码，没有编码器时 string/`[]byte` 按原字节写、其余报错。
- 媒体集合：`Config.Codecs` 是固定的媒体表（`JSON`、`XML`、`TOML`、`YAML`、`MsgPack`、`Protobuf`、`CBOR`、`BSON`），填 `Encode` 即能产出、填 `Decode` 即能接收 body，两者独立；字段为零值即不提供该媒体。`New` 给 `JSON`、`XML` 各补内置编码与解码，其余保持零值。`Config.Codecs.Order` 决定通配请求（`type/*`、`*/*`、缺失 `Accept`）的优先级：列出的媒体按给定顺序在前，其余按声明序（JSON、XML、TOML、YAML、MsgPack、Protobuf、CBOR、BSON）追加；未实现的媒体即使列在 `Order` 里也不参与协商，引用未知媒体或重复媒体时 `New` panic。注意 string/`[]byte` 的天然类型仍优先于 `Order`；其余裸值把非 JSON 格式排到前面后，`Accept: */*` 也会落到该格式（例如结构体命中 XML 编码器后可能编码失败）。`New` 把媒体展开成有序列表供显式格式与 `Accept` 协商共用，`Content-Type` 取协商出的媒体类型。

### 4.5 错误出口

- handler error、bind error 都交给 `Config.ErrorHandler`，最终由 `writeError` 写响应（唯一错误出口）。
- bind 错误：来源绑定与解码失败 400；不支持的 `Content-Type` 415；`http.MaxBytesReader` 超限由 `Ctx.Body()` 映射 413；其它读取错误（连接中断等）500。
- panic 走 `Config.RecoverHandler`。
- 响应已提交（状态或 body 已写出）后再返回错误属于 handler 违约：状态码与 `Content-Type` 不再改变，错误文本原样追加到 body 末尾，访问日志记 Error；框架不转义、不保证该路径的安全性。
- 错误响应未提交时，错误体固定为 `text/plain; charset=utf-8` + `nosniff`；调用方设置的 `Content-Type` 会被覆盖，避免错误文本按 HTML/JSON 等类型解释。

## 5. 应用上下文（TypedRouter）

`WithContext[C]` 让处理器的第一个参数变成应用自己的 `C`，绑定、协商、日志、恢复不变。`C` 由工厂从 `*Ctx` 构造，每请求一次，typed 中间件与处理器共享同一份；工厂在首次用到 `C` 的位置执行。完整规格见 [design-typed-router.md](design-typed-router.md)，实现见 `typed.go`。

## 6. 延后

body 重放/流式；严格未知字段。


