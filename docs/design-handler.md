# Handler 设计

状态：契约文档，跟随实现演进。架构取舍见 [decisions.md](decisions.md)，基准数据见 [benchmark.md](benchmark.md)。

## 1. 目标

处理器写 `func(c *Ctx, in IN) OUT`，路由声明输入输出类型，编译期可检查。

- 无输入写 `struct{}`；不写 body 用 `OUT = error` 并返回 nil；数据加错误用 `Result[T]`，细节见 §4。
- 位置来源只认显式 tag；body 交给 `Content-Type` 对应的解码器，默认 JSON。
- 外部处理器统一适配成 `Handler`（`func(c *Ctx) error`）后入链。

非目标：自动 OpenAPI/schema、反射路由、`any` 形状的默认处理器、`c.JSON` 手动挂载响应的旧模型。

## 2. 注册规则

- 注册方法返回所在组，可链式追加。`*App` 嵌入根 `Router`，`app.Get` 等价于根组注册；组不能 `Run`。
- `Group` 前缀按 `path.Join` 归一。末尾 `/` 保留（ServeMux 靠它表示子树）；缺前导 `/` 时补上；`""` 与 `"/"` 都不加前缀；pattern 为空时落在前缀本身。
- 组的中间件是创建时的快照：父组之后 `Use` 不影响已建组，子组 `Use` 不影响兄弟。
- 中间件的 `IN` 在注册时与本层之后每条路由（含无输入）比对，不一致 panic。子组是新的注册面，不继承这条约束。
- 路由的 `IN` 与 `OUT` 在注册时校验：`IN` 字段类型非法 panic；`IN`、`OUT` 均只允许 `T` 或 `*T`，`**T` 是声明错误；`OUT` 声明表内固定媒体（如 `*TOML[T]`）但未配置 `Encode` 时注册期直接 panic。
- 只写五个动词。`ServeMux` 让 GET 隐式匹配 HEAD（405 的 `Allow` 本身就是 `GET, HEAD`），不需要 `Head`。
- 未注册的 OPTIONS 返回 405 并带 `Allow`，落进 `NoMatchHandler`，CORS 预检在那里接管。其余方法（`PROPFIND` 这类）用 `Handle`。
- 处理器形状 `HandlerFunc[IN, OUT any] func(c *Ctx, in IN) OUT`，中间件同形（`Use[IN, OUT any]`，推荐 `OUT = error`）。
- `OUT` 必须是类型参数。Go 函数类型不协变，写成 `func(c *Ctx, in IN) any` 后 `func(...) string` 赋不进去，推断失效。

## 3. 输入

绑定发生在链上首个声明 IN 的元素处。只有链上还有后续环节的那次绑定写缓存（即中间件）；处理器是最后一环，它那次不缓存：在处理器里对同一 IN 再 `Bind` 会重新读当前请求（body 仍走 `Body` 缓存）；中间件先写过的缓存，后续环节仍读到那份值。缓存按 IN 类型分槽。

### 3.1 来源与顺序

位置来源只认显式 tag：`path:"id"`、`header:"X-Trace-Id"`、`form:"page"`、`cookie:"sid"`。没写 tag 的字段不会被位置来源写入。

| 优先级 | 来源 | 说明 |
|---|---|---|
| 1（最低） | body | 按 `Content-Type` 解码，失败 400 |
| 2 | `form` | 先读 URL 参数，未命中再读表单参数（含 multipart 的值部分）；同名时 URL 参数整体替换 |
| 3 | `cookie` | 压过 `form`：URL 参数顶不掉 HttpOnly 会话 cookie |
| 4 | `header` | 压过 `cookie`：网关注入的身份头、显式 `Authorization` 比浏览器长期驻留的 cookie 更代表当前请求的意图 |
| 5（最高） | `path` | 路由本身 |

- 后写覆盖先写，信任从低到高。
- 来源缺失跳过。空串不特殊处理，能否绑定由目标类型的解析器决定：`?name=` → `""`，`?tags=` → `[""]`；数字、布尔、时间解析失败返回 400。
- `cookie` 直接扫描 `Cookie` 头，按 `net/http` 规则剥离外层成对双引号并过滤 RFC 6265 非法字节；上限按分号分段计（含空段与尾随分号，对齐 `net/http.ParseCookie`），超过 3000 段或目标类型解析失败返回 400。

### 3.2 字段类型

- 未导出字段、空 tag 一律跳过。
- 能绑定：标量，或指针实现 `encoding.TextUnmarshaler` 的类型（`time.Time`、`netip.Addr`、`net.IP` 等）。字符串交给该接口解析，失败 400。结构体直接或经匿名值嵌入包含零值为 nil、实现该接口的匿名指针或接口字段时，整个类型直接拒绝，即使外层自行重写了 `UnmarshalText`；自定义包装请改用具名字段。这避免零值调用提升的方法时 panic。
- 文件字段：`*multipart.FileHeader` / `[]*multipart.FileHeader`，只认 `form`，读同名文件 part。缺失为 nil；单字段收到多个文件 400。
- 注册期 panic 的声明错误：`[]*T` 这类元素层指针；取元素后仍不是标量或 `TextUnmarshaler` 的类型。
- 指针字段（`*int`、`*time.Time`、`*[]int`，可多层）：来源缺失保持 nil；空串按类型解析，字符串得到指向空串的指针，数字、时间解析失败 400 且保持 nil；集合保留空串元素（`?tags=` → `[""]`）。
- 多值：切片写全部；数组按序填充（超出丢弃、不足补零）；标量取第一个。
- 命名切片/数组本身实现 `TextUnmarshaler` 时（如 `net.IP`）整体解析、多余值丢弃（空值也算第一个值，`?ip=&ip=::1` 得到零值）；`[]time.Time`、`[2]time.Time` 逐元素解析。
- 匿名嵌入结构体按层 BFS 提升导出字段（支持值嵌入、未导出值嵌入与导出指针嵌入）；指针匿名嵌入仅在命中非空参数时按需分配，浅层遮蔽深层，同深度重名冲突与未导出指针匿名嵌入含位置 tag 在注册期 panic（详见 [design-bind.md](design-bind.md)）；body 的嵌入按解码器规则处理。

### 3.3 参数解析

- 只有 `form` 字段才解析参数：先查 URL（零 map `kvBag`，含未转义分号、非法转义或超出参数上限时遇错即停并 400），命中不读 body；未命中才解析 body。
- urlencoded 复用 `c.Body()` 缓存的字节解析，不再把 body 读掉，解析后 `c.Body()` 仍能读回原文；multipart 走 `ParseMultipartForm`，缺 boundary、part 损坏都 400。
- 纯 `header`/`path` 的 IN 不解析 URL/form 参数。但 `Bind` 在非 GET/HEAD 且 `ContentLength != 0` 时仍会先走 body 解码（`struct{}` 除外）：有解码器时 body 会被读取，失败 400。
- 解析结果按请求缓存在 `bind.FormCache`，`Bind` 与 `Ctx.Form` 共用；URL 最多解析一次，urlencoded body 字节由 `Ctx.Body` 缓存。

### 3.4 单值读取

`Ctx.Form[T]` 用于不建 IN、只取单个参数。

- URL 参数优先于表单参数（整体替换，含空值）。URL 命中时不读 body；未命中时解析 body：urlencoded 复用 `c.Body()` 缓存，解析后仍能读回原文，multipart 仍会消费 body。
- 缺失或解析失败返回零值。
- `T` 可为标量、`TextUnmarshaler` 或它们的切片/数组/指针；元素层指针按零值返回。
- `T` 为 `*multipart.FileHeader` / `[]*multipart.FileHeader` 时取上传文件，不读 URL 参数；单类型收到多个文件返回零值。

### 3.5 body 解码

- 非 GET/HEAD 且有 body 时，按 `Content-Type` 找解码器。`form-urlencoded` 与 `multipart/form-data` 归参数绑定，两者直接跳过。
- 找不到解码器返回 415 且不读 body；`Content-Type` 缺失、畸形同样 415。
- 内置解码器只有 `application/json` 与 `application/xml`，其余媒体由应用填 `Decode`。
- `+json`/`+xml` 这类结构化后缀（如 `application/vnd.api+json`）回退到同 top-level 的基类型解码器。
- 键名语义由解码器决定。内置 JSON 走 `encoding/json/v2`：无 tag 字段按 Go 字段名参与，键名大小写敏感；未知键默认忽略，需要严格拒绝时替换 `Config.Codecs.JSON.Decode`。
- 找到解码器才读 `c.Body()` 解码。body 默认上限 1 MiB（`Config.MaxBodyBytes`，负值关闭；multipart 不适用，见「上传大小」），超限 413；解码失败 400。解码器收到的字节只在本次调用内有效，自定义 `Decode` 不得让 `in` 保留其切片，需要留存时自行拷贝。
- `c.Body()` 对不超过 4 KiB 的定长请求体会复用池化 `Ctx` 内部缓冲，返回的切片仅在本次请求生命周期内有效；读取成功时跨请求留存或交给异步 goroutine 请传 `c.Body(true)`，读取失败（`err != nil`）时返回的部分字节不保证独立，不要留存。
- multipart 的值与不超过 32 MiB 的文件留在内存，超出部分写到磁盘临时文件，请求结束统一删除（handler 自行解析产生的临时文件也一并删除）。
- `struct{}` 不绑不读 body；`*T` 由框架在解码 body 前分配，handler 拿到非 nil（含 `null` body）；`c.Bind(nil)` 在入口直接返回 400。

### 3.6 绑定缓存与副本

- 中间件写下的绑定结果按值缓存：值类型 IN 的每层拿到独立副本，改字段不影响下游（切片/map 的底层数据仍共享，改元素可见）；`*T` 的各层指向同一对象，改对象内容下游可见。

### 上传大小

multipart 的大小分布太宽（头像 2 MB、视频 2 GB），给不出全局默认值，`MaxBodyBytes` 不管它。上传路由用中间件限制：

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

- 超限时 `Bind` 与 `c.Body()` 返回 413，`c.Form` 按缺失返回零值。
- `ContentLength` 那行不能省：只靠 `MaxBytesReader` 时，上限若切在 multipart 的 part 头中间，标准库先报 `malformed MIME header`，客户端拿到 400 加一句内部解析文案。`Transfer-Encoding: chunked`（长度未知）的请求仍有这个边界。
- 限制只能写在中间件里：`Bind` 在进入 handler 函数体之前就执行完了。

## 4. 输出与错误

### 4.1 OUT 形状

| OUT 静态类型 | 语义 | 典型写法 |
|---|---|---|
| `error` | 非 nil 走错误通道；nil 与 `*Error` 的类型化 nil 都不写 body | `return Status400BadRequest()` / `return c.Send(user)` |
| `Result[T]` / `*Result[T]` | 拆成 `(data, err)`：err 非 nil 走错误通道，否则按 data 渲染；nil `*Result` 与 nil 接口一样不写 body（见 4.2） | 指针：`return res.With(db.Find(in.ID))`；值：`return *res.With(db.Find(in.ID))` |
| `struct{}` | 普通值，编码成 `{}` | `return struct{}{}` |
| 其他 `T` | 数据，交给 `Send` 编码；实现了 `error` 的具体类型（如 `*Error`）也在这里，误写会得到 200 而不是错误响应 | `return "hello " + in.Name`；链式设置用 `return c.Status(201).Out(user)` |

- 无 body 的写法：`OUT = error` 且返回 nil；`OUT = *Result[T]` 且返回 nil（nil 载体，同 nil 接口）。
- `struct{}` 不是「不写 body」：它编码成 `{}`，要空 body 用 `error`。
- nil 接口值（如 `OUT = any` 且返回 nil）不写 body。类型化 nil 指针不算 nil，照常编码，JSON 下写出 `null`。
- 例外只有一条：声明 `OUT = error` 时，任意指针型错误的类型化 nil 由 `nilErr` 归一（`ctxHandler` 返回值与 `With`/`Error` 入参两处），不写 body。作为数据返回的 `*Error` 不走归一，按普通值编码。
- `xtype.Is[OUT, error]` 是精确比较：`type MyErr = error`（别名）走错误通道；`type MyErr error`（定义类型）按数据处理。

### 4.2 `Format[T, M]` 与 `Result[T]`

```go
type Media interface { Media() string }
type Header struct { Key, Value string }

type Format[T any, M Media] struct {
    Data    T
    Err     error
    Status  int
    Headers []Header
}

type Result[T any] = Format[T, fmtAuto]             // 按 Content-Type/Accept 协商
type JSON[T any]   = Format[T, fmtJson]             // 其余 XML/TOML/YAML/Msgpack/Protobuf/CBOR/BSON 同理
type HTML[T ~string | ~[]byte] = Format[T, fmtHtml] // 其余 Text/Markdown 同理
```

公开字段：`Data T`、`Err error`、`Status int`、`Headers []Header`（支持字面量直接构造）。公开链式方法（全指针、nil 自愈且一律返回非 nil `*Format`）：`With(data T, err ...error)`、`Error(err error)`、`Meta(status int, headers ...Header)`、`Header(name, value string)`，另公开只读 `Media() string`。

- `With` 既可单参设数据（保留已有 `Err`），也可双参直接接 `(v, err)`：`return res.Meta(201).Header("Location", loc).With(db.Create(in))`。
- `Status` / `Headers` 仅在 `nilErr(r.Err) == nil` 时写入 `c.W`（覆盖 `c.Status` / `c.Header` 预设），出错自动丢弃，不污染错误响应；`Meta` 在 `status != 0` 时覆盖 `Status`，传入 `headers` 时用 `slices.Clip` 整体替换防写穿外部切片。
- `Media` 接口公开，业务方可自定义具名格式（如 `type CSV[T ~string | ~[]byte] = mie.Format[T, fmtCSV]`）。
- `Format` 仅通过一行 double-dispatch 私有方法 `sendPtr`/`sendValue` 回调 `c.sendFormat(r)`；`sendFormat` 直接回流 `c.sendAny(r.Data, r.Media(), isRaw)`，载体只拆包一次且编码语义与直接返回 `T` 完全一致。
- `Format` 不实现 `error`：接口值不能赋给结构体类型，`return res` 在 `OUT = error` 的函数里编译不过。
- 错误路由在 `ctxHandler` 内按 `OUT` 的静态类型决定（看 `OUT` 是否精确为 `error`），`Send` 只负责数据与 `Format` 拆包。

### 4.3 `Send` 判定顺序

错误在进入 `Send` 之前已经分流：`ctxHandler` 按 `OUT` 的静态类型判断，声明为 `error` 的直接 `return nilErr(err)` 交回链，不经过这里。所以 `Send` 只处理数据。

1. `v == nil`（`c.Send(nil)` 或 nil 接口值）：不写 body。
2. `ptrCarrier` / `carrier` 载体（`*Format`、`Format`）：经 `sendFormat` 先判 `r == nil`；再经 `nilErr(r.Err)` 清洗判错，非 nil 直接交回链（状态码与头丢弃）；确认无错后先写 `Headers` 再设 `Status`，随后直接进入 `sendAny(r.Data, r.Media(), isRaw)`（不再二次拆包），`r.Data` 为无类型 `nil` 时不写 body。
3. 101、204、205、304：跳过编码（`res.Meta(204)` 在第 2 步写入后于此处跳过编码与 `Content-Type`）。
4. `Media()` 非空（如 `*JSON[T]`、`*HTML[T]`）：用该媒体编码，忽略 `Accept`，覆盖已设的 `Content-Type`，不设 `Vary`；缺编码器报错（注册期已先行校验）。
5. 其余：处理器设了 `Content-Type` 以它为准，否则按 `Accept` 协商；无法满足时 406 加 `Vary: Accept`。

拆包细节：未导出方法 `sendPtr`/`sendValue` 让包外类型无法满足 `ptrCarrier`/`carrier`，撞名的 `Media()` 不算。指针载体先走 `ptrCarrier` 避开值接收者解引用 `nil` 指针 panic 与整结构体拷贝；值载体走 `carrier` 兼容。第 3 步排在拆包之后，`Format` 里的错误不会被 204/205/304 吞掉。

- 精确 `string`/`[]byte` 走 `isRaw` 零装箱直入 `sendAny`；普通值不命中载体直接进入 `sendAny`；`ctxHandler` 每请求按静态类型各判定一次 `xtype.Is`，不缓存 `noInput` / `isErr` 布尔字段。
- `OUT = T` 里直接调 `c.Send` 写完再返回值会写两遍 body；一行链式设置用 `return c.Out(v)`，`Out` 只返回该值，发送由 `ctxHandler` 统一完成。直接用 `c.W` 写也一样绕不过重复写。
- 钩子返回值契约：`ErrorHandler`、`RecoverHandler`、`NoMatchHandler` 的返回值由用户写出，框架不替它归一；必须是 nil 或真实错误，typed nil 会在 `writeError` 解引用时 panic。自己写响应时返回 `c.Send(v)` 的结果（成功即 nil）；写后再返错按 4.5 只记日志不再写入响应体。

### 4.4 编码细节

#### 选择顺序

- 显式格式由 `Format[T, M]` 的类型参数 `M` 声明（`JSON[T]`、`HTML[T]` 等别名，或业务自定义 `Media` 实现）。`Send` 拆包后按它编码，忽略 `Accept` 与处理器已设的 `Content-Type`。
- 媒体在 `Codecs` 表里就必须有 `Encode`，没有时路由/中间件注册期即 `panic`，手动 `c.Send` 运行期直接报错（传 string 也不原样写）。表里没有的媒体才按值类型回退。
- 表外媒体：string 与 `[]byte`（含 `type S string` 这类定义类型）原样写出，其余报没有编码器。`HTML[T]`、`Text[T]`、`Markdown[T]` 与自定义 `Media` 靠这条工作。
- 结构化后缀（`application/problem+json`、`application/vnd.api+xml` 等）按同 top-level 的基类型命中媒体表：`[]byte` 会被基类型编解码器改写（如 JSON 编码成 base64）。
- 裸值：处理器事先设了 `Content-Type` 时以它为准、不协商；否则按 `Accept` 选格式。
- 天然类型能覆盖请求时优先：string 是 `text/plain`，`[]byte` 用 `http.DetectContentType` 嗅探。其余裸值没有天然类型，按 `Config.Codecs.Order` 选（未配时即 JSON）。
- `Accept` 的 `+json`/`+xml` 后缀按同 top-level 的基类型匹配（`application/vnd.api+json` → `application/json`），响应仍写基类型而非 vendor 类型。

#### 媒体表

- `Config.Codecs` 是固定 8 个媒体：JSON、XML、TOML、YAML、Msgpack、Protobuf、CBOR、BSON。填 `Encode` 即能产出，填 `Decode` 即能接收 body，两者独立，零值即不提供。
- `New` 给 JSON、XML 各补内置编码与解码，其余保持零值。
- `Order` 决定通配请求（`type/*`、`*/*`、缺失 `Accept`）的优先级：列出的媒体按给定顺序在前，其余按声明序追加。未实现的媒体即使列在 `Order` 里也不参与协商；引用未知媒体或重复媒体时 `New` panic。
- string 与 `[]byte` 的天然类型仍优先于 `Order`。其余裸值把非 JSON 格式排到前面后，`Accept: */*` 也会落到该格式（例如结构体命中 XML 编码器后可能编码失败）。
- `New` 把媒体展开成有序列表，显式格式与 `Accept` 协商共用；`Content-Type` 取协商出的媒体类型。

### 4.5 错误出口

- handler error、bind error 都交给 `Config.ErrorHandler`，最终由 `writeError` 写响应（唯一错误出口）。
- bind 错误：来源绑定失败 400；解码器返回的 `*Error` 原样返回，其余解码失败 400；不支持的 `Content-Type` 415；`http.MaxBytesReader` 超限由 `Ctx.Body()` 映射 413；其它读取错误（连接中断等）500。
- panic 走 `Config.RecoverHandler`；响应未提交时，进入钩子前按头名清除表示层、缓存、Cookie 与重定向等 16 个响应头——不区分设置方，中间件预设的同名头也会清掉；其余头（如 CORS、`Vary`、追踪与安全头）及原状态码保留。
- 404/405 被钩子接管后，响应头归钩子：`http.Error` 预置的 `text/plain; charset=utf-8` 与 `nosniff` 会保留。`NoMatchHandler` 想用 `c.Send` 写 JSON，要先 `c.Type(mie.MIMEJSON)`，否则 `Send` 按 `text/plain` 找不到编码器，转 500（在其后触发 panic 进入 `RecoverHandler` 时，`Content-Type` 已由上条清理）。
- 响应已提交（状态或 body 已写出）后再返回错误属于 handler 违约：状态码与 `Content-Type` 不再改变，也不再把错误文本写进响应体；只记 warning 日志，访问日志记 Error。
- 204 / 205 / 304 错误响应没有 body：只写状态码，不设置 `text/plain` 与 `nosniff`。
- 未提交时，错误体固定为 `text/plain; charset=utf-8` 加 `nosniff`；写错误体前删除可能预设的旧 `Content-Length`、`Content-Encoding`、`Content-Disposition`、`Content-Range`（416 保留 `Content-Range` 以告知资源总长）：旧长度会帧错位，后三者会让未压缩的纯文本错误体被误解压、当附件下载或误判为部分内容（204/205/304 只删长度即返回）。调用方设置的 `Content-Type` 会被覆盖，其余业务或 `ErrorHandler` 设置的头保留。

## 5. 应用上下文（TypedRouter）

`WithContext[C]` 让处理器的第一个参数变为应用上下文 `*C`，绑定、协商、日志、恢复规则完全不变（实现见 `typed.go`）：

- **结构与约束**：`C` 必须是结构体且直接或跨层指针嵌入 `*Ctx`（受 `[C mieCtxCarrier]` 编译期约束，值嵌入、命名字段包装与 `C = Ctx` 无法编译；跨层值嵌入在首次请求校验 `(*tc).mieCtx() == c` 时 panic）。
- **懒执行与层键缓存**：工厂 `func(*Ctx) *C` 在链上首次用到 `C` 的位置执行，每请求最多跑一次，同层 typed 中间件与处理器共享同一实例；每层 `WithContext` 分配独立 `*int` 键，同类型多层派生互不串台。依赖的鉴权等普通中间件必须排在首个用到 `C` 的元素之前。
- **中间件、快照与派生**：`TypedRouter.Use` 同时接受 `func(*Ctx, IN) OUT`（不构造 `C`）与 `func(*C, IN) OUT`（在本位置构造 `C`），其余形状注册期 panic；`WithContext` 与 `Group` 均取快照（复制前缀与中间件，不继承 `r.in` 约束）；`TypedRouter.WithContext[D](func(*C) *D)` 可继续派生更具体的上下文 `*D`，父上下文同请求复用。
- **校验**：`factory == nil`、nil 处理器或非结构体 `C` 在注册期 panic；工厂返回 nil 或携带错误 `*Ctx` 在首次请求 panic。

## 6. 客户端 IP 与反向代理信任

零配置时 `c.IP()` 只返回 TCP 直连对端 `r.RemoteAddr` 的主机部分（默认安全，不信任任何代理头）；配置 `Config.TrustedProxies` 后按 `(Header, Proxies)` 顺序匹配（实现见 `ip.go`）：

- **启动期校验**：`mie.New` 中一次性规范化 `Header` 并解析所有 IP/CIDR 为只读 `netip.Prefix`。头名非法、`Proxies` 为空、或任意 IP/CIDR 非法（含带网卡 zone 或 `"*"`）直接 panic；全放开只允许显式写 `0.0.0.0/0` 与 `::/0`。
- **单值头（如 `X-Real-IP`、`CF-Connecting-IP`）**：严格要求仅一条头且为单个合法 IP，多行或含逗号一律拒绝并回退 `peer`。
- **`X-Forwarded-For`**：从右往左剥离落在 `Proxies` 中的可信代理；遇到非法项或空段立即停止并回退 `peer`（绝不跳过）；整条链均在可信网段内时返回最左侧合法 IP。
- **`Forwarded`（RFC 7239）**：与 `X-Forwarded-For` 相同采用从右往左引号感知剥离（免疫左侧未闭合引号破坏，成功解析路径零堆分配，不含最终 `ip.String()`），仅提取并校验 `for=` 参数（未加引号仅限纯 IPv4，加引号支持 `IPv4`、`[IPv6]` 及其可选数字端口或混淆端口 `obfport`；数字端口按 Go `netip.ParseAddrPort` 语义，0..65535、允许前导零）；遇到 `unknown`、混淆标识、缺失或重复 `for`、未闭合引号时立即 fail-closed 回退 `peer`（设计见 [design-forwarded.md](design-forwarded.md)）。
- **规则匹配与回落**：先校验直连 `peer` 是否命中当前规则的 `Proxies`；命中但头缺失时继续尝试下一条规则，头存在但值非法时直接回退 `peer`。
- **地址规范化**：统一 `.Unmap()`（IPv4-mapped IPv6 转 IPv4）、兼容 `host:port`、拒绝带网卡 zone 的 IPv6；结果按请求懒缓存在 `Ctx` 中，单次请求内重复调用 `c.IP()` 只解析一次。
- **多层代理**：经多跳代理（如 CDN → 本机 Nginx → mie）走 `X-Forwarded-For` 或 `Forwarded` 时，须将整条可信代理链的网段放入同一条 `ProxyRule.Proxies`。

## 7. 延后

body 重放/流式；严格未知字段。
