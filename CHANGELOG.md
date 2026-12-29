# Changelog

mie 的用户可见变更记录。格式参考 [Keep a Changelog](https://keepachangelog.com/)；已发布的条目只追加，不重写。

## [0.25.1] - 2026-12-29

本版本为维护发布，无公开 API 或对外行为变更。

### Changed

- **精简 `internal/bind` 结构体规划与字段布局，并补齐整型全位宽回归测试。** 将 `fieldKind` 移至 `internal/bind/field.go`，重排 `field` 使指针字段置前、标量置尾（总大小维持 48 B）。`internal/bind/plan.go` 的 `scan` 在命中位置 tag 时就地校验并早退，减少中间状态与嵌套层级。`internal/bind/parse_test.go` 补齐 `int16`/`int32`/`int64` 与 `uint`/`uint16`/`uint32`/`uint64` 快速路径的边界、溢出与负数用例，并新增 `TestClassifyType` 锁定类型与位宽分类。
- **同步并精简 `docs/design-bind.md`。** 对齐最新的 `field` 布局、`classifyType` 命名与 `scan` 控制流说明，删去与源码重复的局部变量细节。将分散的池化与刻意保留的分配说明合并至“性能验证与刻意保留的分配”章节。
- **更新项目 Logo 资源。** 替换 `assets/logo-design.png` 与 `assets/logo.svg` 为新版设计稿与矢量文件。

## [0.25.0] - 2026-12-29

**破坏性变更：移除 `Ctx.Out` 及 `Format.Error`、`Format.Meta`、`Format.Header` 链式方法，改以公开字段构造响应载体。** `Format[T, M]` 现通过公开字段 `Data`、`Err`、`Status`、`Type` 与 `Headers` 承载响应元信息，仅保留 `Format.With(data, err...)` 承接 `(T, error)` 多返回值与 `nil` 接收者自愈。迁移：调用 `c.Status(...).Header(...).Out(v)` 处改为先调用 `c.Status(...).Header(...)` 再直接 `return v`（或直接返回 `Format` 结构体字面量）；调用 `res.Error(err)`、`res.Meta(status, headers...)` 与 `res.Header(k, v)` 处改为使用结构体字面量或字段赋值（如 `&mie.JSON[User]{Data: u, Status: 201, Headers: []mie.Header{{"Location", "/users/1"}}}`）。

### Added

- **新增 `Format.Type` 字段，支持在 `Result[T]` 上按响应动态指定媒体类型。** `Format.Media()` 在固定格式载体（如 `JSON`、`XML`、`HTML`、`Text`、`Markdown`）下继续返回类型绑定的媒体并忽略 `Type`，在 `Result[T]` 下返回 `Type`。当 `Result.Type` 非空时，写出路径跳过 `Accept` 内容协商且不追加 `Vary: Accept`：命中已配置编码器时执行编码，未命中时对 `string`、`[]byte` 及其底层自定义类型按该媒体类型原样写出，其他类型返回无编码器错误；当 `Result.Err != nil` 时丢弃 `Type`。

### Changed

- **`Format.Status` 与 `Format.Headers` 延迟至协商与编码完成后统一写入响应，并支持同切片多值头与 `Vary` 追加合并。** 此前载体元信息在进入协商与编码前直接写入响应，导致 406 协商失败或编码报错时将成功态 `Status` 与 `Headers` 泄露到错误响应，且同切片重复头名会被后值覆盖。现在写出路径在编码前校验未提交的非零 `Format.Status`（非法状态码直接 panic，不执行编码也不写头），并在有效状态为 `101`/`204`/`205`/`304` 或 `Data == nil` 时跳过编码与 `Content-Type`、仅写入元信息。其余路径在协商与编码成功后才批量写入 `Headers` 与 `Status`；若响应已提交则跳过写入，保留已提交状态码与头。同一次 `Format.Headers` 切片中，首次出现的规范头名覆盖 `c.W` 既有预设头（`Vary` 除外，已有前置 `Vary` 时追加保留），切片内重复出现的同名头（含大小写差异与非相邻项）按顺序保留为多值头。
- **自定义文本类型写出与多头写入保持零额外装箱与单次头值分配。** 底层为 `string` 或 `[]byte` 的自定义类型经泛型写出路径直达底层 writer，避免接口装箱分配；`Format.Headers` 将整批头值合并为单次切片分配并以栈上规范头名去重（`ctx_send_test.go` 锁定 `Result{Type}` 与 `HTML{Status}` 为 1 次分配，单头与 3 头为 2 次分配）。
- **有意取舍与边界。** `Type` 定义在统一的 `Format[T, M]` 结构体上，在固定格式载体上填写 `Type` 会被静默忽略而不会报错；动态媒体类型须通过 `Result.Type` 或 `c.Type` 指定，写入 `Format.Headers` 不会影响编码器选择。

### Removed

- **移除 `Ctx.Out`、`Format.Error`、`Format.Meta` 与 `Format.Header`。** 对应能力已由直接返回数据与 `Format` 公开字段取代，具体迁移步骤见上方破坏性变更说明。

## [0.24.1] - 2026-12-28

本版本为维护发布，无生产代码或公开 API 变更。

### Changed

- **更新项目 Logo、资源目录与 `README.md` 排版。** 新增 `assets/logo.svg` 与 `assets/logo-design.png`，并将性能基准图从 `docs/benchmark.png` 迁移至 `assets/benchmark.png`，同步更新 `README.md` 与 `docs/benchmark.md` 的图片引用路径。`README.md` 顶部改为居中 Logo 与徽章布局，文末“生产默认配置”由表格改为 5 条列表项。
- **合并全仓测试文件并抽离公共测试辅助函数。** 将 11 个拆分测试文件合并至同模块测试文件，并在根包新增公共辅助文件 `testhelper_test.go`。全仓 `*_test.go` 由 46 个文件（19,850 行）减少至 36 个文件（17,039 行），净减 10 个文件、2,811 行。

## [0.24.0] - 2026-12-27

### Added

- **新增独立子包 `github.com/baagod/mie/middleware/cors`，提供零依赖 CORS 跨域中间件。** 全包仅导出 `Config` 与 `New` 2 个符号，须挂载在根 `App.Use` 上以覆盖未匹配 404/405 与 `OPTIONS` 预检请求（与 `middleware/csrf` 共用时须将 `cors` 挂在 `csrf` 外层）。`AllowOrigins` 与 `AllowOriginFunc` 至少配置其一，空配置或违背凭证安全不变量（`AllowCredentials: true` 时在 `AllowOrigins`、`AllowMethods`、`AllowHeaders`、`ExposeHeaders` 中使用 `"*"`，或将 `"*"` 与其他来源及 `AllowOriginFunc` 混配）在启动期直接 panic。`AllowOrigins` 支持独占 `"*"`（仅非凭证模式，按 Fetch §4.9 放行 `Origin: null`）、精确来源以及 `http(s)://*.` 单级与 `http(s)://**.` 多级子域通配（与 `middleware/csrf` 共用底层来源校验，基础域名须为小写）；静态白名单优先短路，`AllowOriginFunc` 对空 `Origin` 与 `"null"` 不触发。
- **CORS 预检与实际请求按 Fetch 规范严格处理头信息与缓存隔离。** 预检命中后直接返回 `204 No Content`，拒绝多值 `Origin`、多值或空 `Access-Control-Request-Method` 以及超过 64 项的 `Access-Control-Request-Headers`；`AllowMethods` 留空默认放行 7 方法（`GET`、`HEAD`、`POST`、`PUT`、`PATCH`、`DELETE`、`QUERY`）；`AllowHeaders` 为 `"*"` 时默认不放行 `Authorization`，需显式同时列出 `"Authorization"` 才输出 `*, Authorization`；`MaxAge` 为 0 不输出、负数输出 `"0"` 禁止缓存、正数输出对应秒数。静态 `"*"` 来源不写 `Vary: Origin` 以保持 CDN 共享缓存友好；非通配来源对非 `OPTIONS` 请求自动补齐 `Vary: Origin`（避免重复写入，并保留 `AllowOriginFunc` 中追加的 `Vary`），同时采用单次批量切片与三索引切分写入响应头以隔离跨请求共享。
- **CORS 有意取舍与边界。** 启动期仅校验安全不变量、来源通配结构与空串项，不做大小写规范化或 RFC token 字符清洗；不提供运行期可变策略对象或自定义预检拒绝状态码（预检不通过时按 Fetch 规范返回无 CORS 头的 `204`）。
- **新增 RFC 10008 `QUERY` 路由方法与表单体绑定支持。** `Router.Query` 与 `TypedRouter.Query` 可直接注册带请求体的 `QUERY` 路由；`application/x-www-form-urlencoded` 表单绑定在 `QUERY` 请求下支持读取请求体，且仅在 `r.PostForm` 非空时复用预解析结果，避免标准库 `r.ParseForm()` 为非 `POST`/`PUT`/`PATCH` 初始化的空 map 遮蔽实际请求体。

### Changed

- **开源协议从 MIT 切换为 Apache-2.0。** 根目录 `LICENSE` 已替换为 Apache License 2.0，提供明确的专利授权与贡献条款。
- **内置编解码器查找与 Cookie 值字节校验切换为零哈希热路径。** `Codecs` 移除运行期 `map[string]Codec`，改为编译期常量 `switch` 查找（零哈希、零堆分配）；Cookie 值字节合法性校验改用 256 字节查表替代多分支判断。

### Fixed

- **`middleware/csrf` 依 RFC 10008 默认放行安全方法 `QUERY`。** Go 标准库 `http.CrossOriginProtection` 目前仅将 `GET`、`HEAD`、`OPTIONS` 视为安全方法，导致合法的跨源 `QUERY` 请求被拦截返回 403。现在 `csrf.New` 在调用标准库校验前直接放行 `QUERY` 方法。

## [0.23.0] - 2026-12-25

**破坏性变更：根 `App.Use` 禁止声明非 `struct{}` 输入类型，且未匹配 404/405 请求改为经过根 `App.Use` 中间件。** 此前根 `App.Use` 允许绑定具体输入 `IN` 且未匹配请求直接跳过所有中间件。现在在根 `App` 上调用 `App.Use` 传入非 `struct{}` 的 `IN` 时注册期直接 panic，未命中路由的 404/405（含未注册方法的 `OPTIONS` 预检）统一先经过根 `App.Use` 链（若将 `middleware/csrf` 挂在根 `App.Use` 上也会经过，此时 `c.Pattern()` 为空串）。迁移：将依赖强类型 `IN` 绑定或仅面向已匹配业务路由的中间件（如业务鉴权、租户加载）移至 `Router.Group` 上挂载；根 `App.Use` 仅保留 `IN = struct{}` 的应用级横切中间件（如 CORS、限流、安全头、日志与链路追踪）。

### Added

- **未命中路由的 404/405 与预检请求支持执行根 `App.Use` 中间件，并保持 `Group` 隔离与零额外分配。** 每次注册根 `App.Use` 时同步预拼只读未匹配链；未匹配请求进入根中间件前清理 `ServeMux` 预置的 `Content-Type` 与 `X-Content-Type-Options`（仅原始 405 额外暂存并清理 `Allow`，404 保留调用方预设的 `Allow`）并将状态码归零，便于 CORS 预检等中间件直接拦截返回。全部根中间件调用 `c.Next()` 且响应未提交时，链尾 `noMatchTail` 还原 404/405 状态码及未预设的 `Allow` 与默认头，交由 `Config.NoMatchHandler` 或写出原生 404/405。`BenchmarkNoMatchMiddleware` 中 404 与 405 穿透路径相对无根中间件基线保持 +0 B / +0 allocs；`Router.Group` 中间件仅在命中组内路由时触发，不被未匹配流量穿透。
- **未匹配链错误出口与 `Config.ErrorHandler`、`Config.RecoverHandler` 保持物理独立。** 根中间件在 `c.Next()` 前后返回非 nil 错误（含未调用 `c.Next()` 的提前返错）按普通请求进入 `Config.ErrorHandler`（客户端已取消且 `errors.Is(err, context.Canceled)` 除外）；自行写出响应并返回 `nil` 的成功短路不进入 `Config.ErrorHandler`；发生 panic 交由 `Config.RecoverHandler` 恢复。`Config.NoMatchHandler` 返回的非 nil 错误不回流根中间件，经独立通道跳过 `Config.ErrorHandler` 直达 `finish`/`writeError` 写出并记访问日志；若根中间件在 `c.Next()` 后自身返回新错误，则按用户链错误进入 `Config.ErrorHandler`。
- **有意取舍与已知边界。** 实现复用标准库 `http.ServeMux` 与 `ResponseWriter` 交接区，不维护第二套路由表，也不注册无方法通配路由，完整保留标准库原生 405 与 `Allow` 计算。`ServeMux` 原生路径规范化 301/307 重定向（如路径含 `..` 或重复斜杠）在进入根中间件前直接完成；若在 `mie.App` 外层再包装原生 `net/http` 中间件并预设了 `Content-Type` 或 `X-Content-Type-Options`，未匹配请求进入根 `App.Use` 提前截断返回时，这两项头会随 `ServeMux` 清理一并移除。

## [0.22.0] - 2026-12-23

### Added

- **新增独立子包 `github.com/baagod/mie/middleware/csrf`，提供无状态跨源请求（CSRF）防护中间件。** 该子包封装 Go 1.25+ 标准库 `http.CrossOriginProtection`，零外部依赖且不修改 `mie` 根包，零配置调用 `r.Use(csrf.New())` 即可生效。全包仅导出 `Err`、`Config` 与 `New` 3 个符号：跨源拦截统一返回 `Err.Wrap(err)`，对外固定写出 403 文案 `"cross-origin request rejected"`，`mie.Config.ErrorHandler` 与访问日志可通过 `errors.Is(err, csrf.Err)` 和 `errors.Unwrap(err)` 获取标准库根因。`New(cfg ...Config)` 最多接受 1 个 `Config`，传入多个配置或结构非法的 `TrustedOrigins` 时在启动期直接 panic。
- **`csrf.Config.TrustedOrigins` 支持精确来源与受控子域通配，`csrf.Config.Allow` 统一承载静动态豁免。** 不含 `*` 的精确来源直接委托标准库处理，支持 IPv6 端口与 `tauri://` 等自定义协议。通配规则仅允许 `http(s)://*.`（单级子域）与 `http(s)://**.`（多级子域），支持固定端口，不包含裸域，不支持全通配或协议与端口通配，基础域名须为小写。运行期子域匹配仅放行小写 ASCII 字母、数字、连字符与受控 `.`，拒绝子域注入字符、首尾点与连续 `..`。`Allow(c *mie.Ctx) bool` 仅在请求即将被拦截时懒调用；因 `mie` 路由匹配先于中间件执行，调用方可直接基于已规范化的 `c.Pattern()` 做 Webhook 等静态豁免或运行期动态白名单。
- **有意取舍与启动校验边界。** 本包不提供传统 Cookie/Token 双提交方案、独立 `DenyHandler`、运行期可变 `Protection` 结构体或 `BypassPatterns`，动态增删白名单由调用方在 `Allow` 内自行保障并发安全。启动期只校验通配结构，主机与端口格式与标准库同样委托 `url.Parse`；多余点号 `*..`、大写基础域名或不存在的端口等配置手误不会在启动期 panic，对正常浏览器的规范 `Origin` 因后缀无法匹配而在运行期 fail-closed 返回 403。
- **生产部署前提。** 业务代码须确保 `GET`/`HEAD`/`OPTIONS` 无状态修改。基于 Cookie 鉴权的 WebSocket 端点须在升级握手阶段自行校验 `Origin` 白名单，本中间件不保护 `GET` 握手及后续消息。生产环境须启用 HTTPS 与 HSTS，反向代理须透传原始 `Host`（供旧浏览器无 `Sec-Fetch-Site` 时回退比对），同时启用 CORS 时须将 `cors` 挂载在 `csrf` 外层。

## [0.21.1] - 2026-12-22

### Security

- **静态目录路由拒绝含尾随点或空格的路径段，防止 Windows 与 FAT 卷别名绕过。** 此前 `Router.Static`（含 `TypedRouter.Static`）目录模式未拦截路径段末尾的 `.` 与空格，Windows 或 FAT 文件系统打开文件时会静默剥离末尾字符，可能绕过同级鉴权中间件的路径匹配。现在在打开目标文件前拒绝打开路径中残留的尾随点或空格段，统一按不存在处理（返回 404，或在配置 `StaticConfig.Fallback` 时走 SPA 回退并附带 `Vary: Accept`），同时放行根目录 `.` 以及 `.env`、`..hidden`、`a.b.js` 与段内空格等合法路径。

### Changed

- **内容协商、`Ctx.Pattern` 与 Cookie 绑定热路径消除冗余分配并改用单字节扫描。** 多行 `Accept` 协商直接遍历 `c.R.Header[HeaderAccept]` 切片，消除 `strings.Join` 堆分配。`Ctx.Pattern` 与内容协商解析单字节分隔符改用 `strings.IndexByte` 替代 `strings.Cut`，`nextAccept` 对无逗号与无引号输入走快速切分，`suffixMedia` 先查 `+` 跳过无结构化后缀的媒体类型。`internal/bind` 的 Cookie 绑定移除局部闭包与重复分号检查，在单循环内完成 `;`/`=` 切分、值尾部 ASCII 空白裁剪与 RFC 6265 字节校验。

### Fixed

- **多行 `Accept` 请求头中前一行未闭合双引号不再影响后续行解析。** 此前响应协商先用逗号合并所有 `Accept` 请求头再分段，前一行参数含未闭合双引号时会将后续 `Accept` 行一并视为引号内文本，导致合法媒体类型无法匹配并返回 406。现在逐行解析 `c.R.Header[HeaderAccept]`，各行引号状态相互独立。

## [0.21.0] - 2026-12-22

**破坏性变更：`Router.Handle` 与 `TypedRouter.Handle` 禁止空或含空格/Tab 的 `method`，注册期直接 panic。** 此前传入空串或含空格/Tab 的方法名会被 `http.ServeMux` 按空白切分，导致注册成匹配任意 HTTP 方法的路由或错误主机前缀。现在入口在注册期校验 `method`，不合法立即 panic。迁移：若依赖空方法匹配多方法，改为按需显式注册各 HTTP 方法，并确保动态传入的 `method` 非空且不含空格或 Tab。

### Added

- **新增 `Router.Static`、`TypedRouter.Static` 与 `StaticConfig`，支持基于 `fs.FS` 的静态目录与单文件路由。** 签名统一为 `Static(pattern string, fsys fs.FS, file string, cfg ...StaticConfig)`，传入 `nil` 文件系统、超过 1 个 `StaticConfig` 或在单文件模式传入非零 `StaticConfig` 时在注册期 panic。两种模式均经 `Get` 注册（支持 `GET`/`HEAD`、`405` 与同组中间件）且不改写原始 `Ctx.R.URL`。目录模式（`file == ""`）自动补齐末尾 `/` 并禁止前缀含 `{}` 通配符，默认对无 `index.html` 的目录返回 404（放行含 `index.html` 的目录时同步避免 TOCTOU 退化列目录），相对 301 重定向对特殊字符与首段冒号做 URL 编码；单文件模式（`file != ""`）直接返回目标文件，请求路径以 `/index.html` 结尾或含 `..` 时不触发 301 或 400。
- **静态目录支持 `StaticConfig.Fallback`（SPA 回退）与 `StaticConfig.Browse`（目录列表）。** 配置 `Fallback` 后，仅当文件不存在且请求 `Accept` 显式包含 `text/html` 时回退到目标普通文件（按书写顺序匹配、忽略 `q` 权重，拒绝目录）；触发回退判断时统一附带 `Vary: Accept`。开启 `Browse: true` 后，无 `index.html` 的目录返回按名排序的 HTML 列表（链接经 URL 编码与 HTML 双层转义，显式写出 `200`，默认 `Content-Type: text/html; charset=utf-8` 并尊重预设头或 `nil` 抑制）；`GET` 全量加载排序（仅适用于公开且规模受控的目录），`HEAD` 分批枚举校验目录可读性但不构造 HTML；仅在无非空 `If-None-Match` 且目录 `ModTime` 有效时按 `If-Modified-Since` 返回 `304`。
- **静态目录路由拦截 `RawPath` 双视图绕过，并将跨平台非法路径错误归一为 404 或 SPA 回退。** 路径层拦截 `RawPath` 非常规转义造成的双视图绕过（含编码斜杠、`.`、`..` 或空段时按不存在处理），支持编码前缀逐段解码裁剪，并将 `fs.ErrInvalid`、`ENOTDIR`、超长文件名、`os.Root` 越界符号链接（`errPathEscapes`）与 Windows 非法文件名错误归一为 `404` 或 SPA 回退。生产环境仅挂载公开资源目录，建议使用 `embed.FS` 或 `os.Root.FS`（避免会跟随越界符号链接的 `os.DirFS`）。
- **静态错误统一走 `Config.ErrorHandler`，并在写出非成功响应或 301 前清理 14 个预置响应头。** `404`、`403` 与 `500`（含 `index.html` 读错、目录 `ReadDir` 失败与 `http.ServeContent` 内部 `Seek` 失败）均包装为 `*mie.Error` 并在访问日志输出 `cause`：文件系统与流式读写错误通过 `Wrap` 保留原始错误，`ServeContent` 内部 `Seek` 失败受标准库限制保留其错误文案。未提交响应进入 `ErrorHandler`、相对 `301` 重定向，以及标准库写出 `412`、`416` 前，均清理中间件预置的 14 个缓存、验证器、表示层、分片与传输头（`Age`、`Expires`、`Cache-Control`、`ETag`、`Last-Modified`、`Content-Type`、`Content-Length`、`Content-Encoding`、`Content-Language`、`Content-Location`、`Content-Disposition`、`Accept-Ranges`、`Content-Range`、`Transfer-Encoding`），保留 `Set-Cookie`、`Vary`、CORS 与安全头；其中 `416` 仅保留标准库本次写出的 `text/plain; charset=utf-8` 与 `Content-Range`。
- **非 `io.ReadSeeker` 文件自动剥离分片请求，流式发送阶段的读写错误与提前 `EOF` 统一上报。** 对不支持随机定位的 `fs.FS` 文件，路由剥离请求 `Range` 头并清除响应 `Accept-Ranges` 与 `Content-Range`；未知扩展名且未预设 `Content-Type` 时回退 `application/octet-stream`（尊重显式 `nil` 抑制，不触发 512 字节嗅探与倒带，命中 `304`/`412` 或 `HEAD` 不读正文）。文件正文发送阶段的底层读错、响应写错与提前 `io.EOF`（记为 `io.ErrUnexpectedEOF`）均在保留 `*os.File` `sendfile` 零拷贝的前提下捕获，交由 `ErrorHandler` 归为 500 并在访问日志按 `ERROR` 级别记录原始 `cause`，不再清理已提交头或追加错误正文。

### Changed

- **`ResponseWriter` 与 `Ctx` 原始响应写入热路径简化并内联，保持零堆分配。** `ResponseWriter.Write`、`ResponseWriter.WriteString` 与 `Ctx.write` 合并复用泛型内部写入方法并移除 `track` 闭包；`isRawType` 改用空指针类型断言替代 `reflect.TypeFor`，移除对 `internal/xtype` 的依赖。

### Fixed

- **`Accept` 头解析支持参数双引号内的逗号与 `\"` 转义。** 此前按 `,` 直接切分 `Accept` 头，参数双引号内包含逗号或 `\"` 转义（如 `text/plain;foo="a,b", application/json`）时会被误截断，影响内容协商与 `Static` SPA 回退判断。现在改为引号感知分段，仅在双引号外按逗号切分并跳过引号内转义字符。

## [0.20.0] - 2026-12-18

**破坏性变更：默认不再内置 XML 编解码器，改为通过 `Config.Codecs.XML` 显式配置。** `New()` 现在只补齐内置 JSON（`encoding/json/v2`），不再自动注入 `xml.Marshal` 与 `xml.Unmarshal`，同时移除了主包对 `encoding/xml` 的默认依赖。未配置 `Config.Codecs.XML` 时，`Accept: application/xml` 返回 406（浏览器默认 `Accept` 中的 `application/xhtml+xml` 与 `application/xml;q=0.9` 不再触发 `xml.Marshal` 500，改由 `*/*` 落回 JSON），`Content-Type: application/xml` 在读 body 前返回 415，返回 `*mie.XML[T]` 的路由或中间件在注册期 panic。迁移：需要 XML 编解码的服务在 `mie.New(mie.Config{Codecs: mie.Codecs{XML: mie.Codec{Encode: xml.Marshal, Decode: xml.Unmarshal}}})` 中显式传入标准库函数或自定义实现，`Encode` 与 `Decode` 可按需单独配置。

### Fixed

- **`Router.Use` 在注册期拦截非法输入类型 `IN`，不再留到请求期返回 400。** 此前 `Router.Use` 只校验 `IN` 类型一致性，未调用 `bind.PlanFor(in)`。父层挂载带非法字段类型、多层指针、非法 cookie 名或菱形字段冲突的中间件并由 `Group` 派生子组时，注册期不会报错，直到请求期才被静默转为 HTTP 400。现在 `Router.Use`（含 `TypedRouter.Use`）对非 `struct{}` 的 `IN` 在赋值前执行 `bind.PlanFor(in)`，非法签名在启动期直接 panic。
- **`Ctx.Form[T]` 解析含 `nil` 匿名指针或接口 `TextUnmarshaler` 嵌入的结构体不再触发空指针 panic。** 此前这类类型仅在注册期由 `classifyField` 拦截，`Ctx.Form[T]` 直接走 `parseText` 时仍会断言 `encoding.TextUnmarshaler` 并在零值上调用提升方法，导致运行时解引用空指针 panic。现在 `parseText` 在调用 `UnmarshalText` 前执行 `hasNilTextEmbed` 检查，遇到此类类型时安全失败并返回零值，与注册期规则保持一致。

## [0.19.0] - 2026-12-17

### Added

- **`ResponseWriter` 实现 `Unwrap() http.ResponseWriter`，能力转发穿透外层标准中间件。** 新增 `(*ResponseWriter).Unwrap()` 供 `http.ResponseController` 及自定义扩展接口解包穿透，解决 `App` 外层套只实现 `Unwrap()` 的中间件（如 `otelhttp`）时能力断链的问题。`Hijack`、`SetReadDeadline`、`SetWriteDeadline` 与 `EnableFullDuplex` 改由 `http.ResponseController` 转发；`FlushError` 同样沿 `Unwrap` 链查找底层 `Flusher`，不支持时不提前提交响应头。底层不支持时统一返回包装后的 `http.ErrNotSupported`，调用方应使用 `errors.Is` 判断。`Hijack` 后调用 `FlushError` 直接返回 `http.ErrHijacked`（`Flush` 忽略该错误），不再转发底层 writer，避免在真实 `net/http` 下触发空指针 panic。
- **位置参数绑定与 `Ctx.Form` 原生支持 `time.Duration`。** 此前 `time.Duration` 因未实现 `encoding.TextUnmarshaler` 落入 `int64` 分支，传入 `"5s"` 返回 400，传入纯数字反而按纳秒解析。现在位置参数绑定（含指针、切片、数组）与 `Ctx.Form[time.Duration]` 统一按 `time.ParseDuration` 解析。位置参数绑定对非法值（包括除 `"0"` 外的纯数字）返回 400，`Ctx.Form[time.Duration]` 解析失败返回零值。
- **`TrustedProxies` 支持标准 `Forwarded`（RFC 7239）请求头解析。** 此前在 `TrustedProxies` 中配置 `HeaderForwarded` 会落入单值裸 IP 分支，合法的 `Forwarded: for=...` 会解析失败并静默回退到直连对端。现在配置 `HeaderForwarded` 后采用从右向左、引号感知的解析路径，成功路径零堆分配（不含最终 `ip.String()`），且不受左侧未闭合引号干扰。`for` 节点按 RFC 7239 第 6 节校验：未加引号仅限纯 IPv4，加引号支持 IPv4、`[IPv6]` 及可选数字端口或混淆端口 `obfport`（数字端口遵循 `netip.ParseAddrPort` 语义，范围 `0..65535`，允许前导零）。遇到 `unknown`、混淆节点标识、缺失或重复 `for`、或未闭合引号时立即 fail-closed 回退到直连对端。

### Changed

- **位置参数绑定错误文案改报 HTTP 参数键名。** 此前绑定失败返回 `bind: <tag>.<Go字段名>: <err>`（例如 `bind: form.Page:`），对外排错无法直接对应请求参数名。现在统一改报 tag 中的参数键名（例如 `bind: form.page:`、`bind: header.X-Timeout:`），同时移除仅用于报错文案的字段名存储，单条字段元数据从 64 B 降到 48 B。
- **`OUT` 为 `*mie.Error` 或自定义错误接口时直接走错误通道。** 此前只有返回值精确为内置 `error` 接口时才走错误通道，写成 `*mie.Error`、定义类型 `type MyErr error` 或自定义错误接口（如 `interface { error; Code() int }`）会落入数据编码（可编码返回 200，编码失败返回 500）。现在注册期按静态类型将内置 `error`、自定义错误接口与 `*mie.Error` 统一归入错误通道，并将类型化 `nil` 归一为无错误；用户自定义实现了 `error` 的具体结构体仍按普通数据编码。
- **Cookie 头超过 3000 个分号分段时，带 `cookie` 绑定的请求返回 400。** 此前超出上限的 Cookie 头会被整头静默忽略，业务读不到 Cookie 却继续执行。现在解析前预扫超限直接返回 400，仅绑定 `form`、`header`、`path` 或 body 的请求不受影响。计数按分号分段（含空段与尾随分号，对齐 `net/http`），空片段、尾随分号与无 `=` 片段仍按 RFC 6265 规则忽略。

### Fixed

- **`Ctx.Body(true)` 在复用池化缓冲且中途读错时同样克隆脱离。** 此前预热后的小请求复用 `Ctx` 池化缓冲读取到一半报错时，池化标记保持 `false`，导致 `c.Body(true)` 返回的部分字节仍指向池缓冲并在后续请求中被覆写。现在只要未扩容仍共享池缓冲即置位池化标记（命中 `http.MaxBytesError` 清空切片时同步复位），在保留已读字节的同时确保 `Body(true)` 始终脱离池缓冲。
- **数组绑定中途失败不再留下半截脏值。** 此前数组字段先清零再逐元素写入，后续元素解析失败会保留前面已写的值。现在先解析到临时数组，全部成功后再整体写回，失败时原字段保持不变（与标量、指针、切片一致）。

## [0.18.0] - 2026-12-17

**破坏性变更：移除 15 个已废弃或过时的导出 HTTP 头常量。** 已删除 `HeaderPragma`、`HeaderAcceptCharset`、`HeaderXPermittedCrossDomainPolicies`、`HeaderXUrlScheme`、`HeaderXForwardedSsl`、`HeaderXForwardedProtocol`、`HeaderDPR`、`HeaderWidth`、`HeaderContentDPR`、`HeaderViewportWidth`、`HeaderXDownloadOptions`、`HeaderXDNSPrefetchControl`、`HeaderReportTo`、`HeaderXPingback` 与 `HeaderXRequestedWith`。引用了这些常量的调用方需改用对应的字符串字面量或现代替代头（例如以 `HeaderCacheControl` 替代 `HeaderPragma`）。

### Added

- **`*mie.Error` 支持内部根因包装（`Wrap`、`Unwrap`、`Is`），访问日志自动输出底层 `cause`。** 处理器可调用 `mie.Status503ServiceUnavailable("服务繁忙").Wrap(err)` 挂载底层错误。`Wrap` 返回新 `*Error` 实例，原哨兵不变且可并发复用，重复调用会替换旧根因。直接返回 `*Error` 或 `Wrap` 结果时，对外响应只写 `Text`，JSON 与 XML 编解码不序列化内部根因；外层套 `fmt.Errorf` 或 `errors.Join` 时，响应仍按标准库 `Error()` 拼接外层前缀或兄弟错误，但内部根因不泄露。`Ctx.logAccess` 会递归剥离单链与 `errors.Join` 错误树中的 `*Error` 壳，在单条 `access` 日志写入 `cause` 属性，同时支持标准库 `errors.Is` 与 `errors.AsType` 穿透。

### Removed

- **响应未提交时 panic 不再清理 `Pragma` 响应头。** 随 `HeaderPragma` 移除，`handlePanic` 在进入 `RecoverHandler` 前清理的响应头由 17 个缩减为 16 个。若业务仍会设置 `Pragma`，需在 `RecoverHandler` 中自行删除。

## [0.17.1] - 2026-12-17

### Fixed

- **响应未提交时 panic，不再把半截表示层、缓存、Cookie 与重定向头带进错误响应。** 以前处理器或中间件预先设置的旧 `Content-Length`、`Content-Encoding`、`Set-Cookie`、`Cache-Control` 等会原样跟着错误响应发出，可能让客户端按旧长度截断、把纯文本错误体当压缩或附件处理，或让缓存把错误响应当成功响应缓存。现在进入 `RecoverHandler` 前按头名清掉 17 个响应头（不区分设置方，中间件预设的同名头也会清），保留其余头（如 CORS、`Vary`、追踪与安全头）及原状态码；响应已提交时行为不变。
- **写错误体前清除冲突的旧响应头，416 保留 `Content-Range`。** 以前 `writeError` 只覆盖 `Content-Type`，调用方预设的旧 `Content-Length`、`Content-Encoding`、`Content-Disposition`、`Content-Range` 会留在纯文本错误响应上：旧长度导致帧错位（205 不会被 `net/http` 自动删除），后三者让客户端误解压、当附件下载或误判为部分内容。现在写状态码前统一删 `Content-Length`，204、205、304 随即返回；其余错误在写错误体前再删 `Content-Encoding`、`Content-Disposition` 与 `Content-Range`，但 416 保留 `Content-Range` 以告知资源总长。

## [0.17.0] - 2026-12-16

### Changed

- **畸形 query 与 urlencoded 表单改为遇错即停并清空，不再保留半截参数。** 此前 `kvBag.parse` 遇到未转义分号 `;` 或非法 `%` 转义后会继续解析后续片段，导致 `Ctx.Form` 可能读出半截参数。现在遇分号或非法转义立即清空缓存并中止，`FormCache.Get` 与 `Ctx.Bind` 直接返回解析错误，`Ctx.Form` 统一返回零值；query 解析失败时直接返回，不再回退读取请求体。

### Fixed

- **表单体解析失败不再影响同一请求中合法 URL query 的读取。** 此前 `FormCache` 用单个错误字段同时缓存 query 与表单体解析错误，同一请求先触发坏 urlencoded 或损坏 multipart 解析失败后，后续读取合法 URL query 会被跳过或被表单体错误覆盖。现在 query 与表单体各自在 `kvBag` 内独立维护完成标记与错误，两者互不污染。
- **33 到 64 对参数的 `kvBag` 与 `vals` 缓冲现在可正常回池复用。** Go 1.27 的 `growslice` 在切片从 32 扩到 64 期间按 size class 会扩出 `cap = 71`，此前回池上限设在 `64`，导致该区间缓冲每次 `Reset` 都被丢弃重建。现将回池容量上限调整为 `72`（`maxPoolableCap`），同时保留超限丢弃与回池前全容量 `clear`。

## [0.16.0] - 2026-12-16

### Added

- **请求结构体支持匿名嵌入字段绑定。** `IN` 结构体现在支持匿名值嵌入、匿名指针嵌入与未导出值嵌入的 `path`、`header`、`cookie`、`form` 绑定（含上传文件），按 Go 字段提升规则由外层遮蔽内层。指针嵌入按需懒分配，无匹配输入时保持 `nil`。同层菱形同名冲突与未导出指针嵌入在注册期直接报错，不再留到请求期静默覆盖或 panic。

### Changed

- **最低 Go 版本要求升级至 `1.27.5`。** `go.mod` 从 `go 1.27.4` 升至 `go 1.27.5`。
- **`BindQuery` 与 `BindForm` 延迟降低约 50%，内存分配减少 80% 到 92%。** 64 对以内参数改用随 `Ctx` 池化的扁平 `kvBag`（无 `%`/`+` 时跳过 `url.QueryUnescape`，超 64 对退化为 `url.Values`），同时引入字段预分类、首层下标内联、扁平 `Plan` 直发、`Ctx.ContentType(true)` 已知裸媒体快路径与 `Accept` 精确命中快路径。同机对比 `v0.15.0`（Linux amd64，`Intel Xeon 6985P-C`，Go `1.27.5`，`-count=10 -benchtime=500ms -cpu=2`）：`BindQuery` 从 `1004 ns`（`568 B / 10 allocs`）降至 `522 ns`（`48 B / 2 allocs`），`BindForm` 从 `1217 ns`（`712 B / 13 allocs`）降至 `608 ns`（`96 B / 3 allocs`），`BindFull` 从 `2.17 µs`（`561 B / 12 allocs`）降至 `1.69 µs`（`113 B / 7 allocs`），`JSONBody` 与 `PlainText` 内存及分配次数持平。
- **`kvBag` 的 10,000 个 query 参数上限为固定值。** 绑定层固定限制最多解析 10,000 个参数，不读取 `GODEBUG=urlmaxqueryparams=...`。调整该开关时，标准库解析与 mie 绑定可能采用不同上限。

### Fixed

- **绑定不再接受包含零值为 `nil` 的 `TextUnmarshaler` 匿名嵌入指针或接口的结构体。** 以前结构体只要方法集包含 `TextUnmarshaler` 就能通过注册，零值调用提升的方法会在首个文本参数上 panic。现在凡是直接或经匿名值嵌入包含此类 `nil` 指针或接口字段的结构体，注册期一律按不支持的绑定类型拒绝，即使外层自行重写了 `UnmarshalText`。自定义包装需把嵌入改成具名字段；普通指针字段仍按需分配后调用。
- **未提交或写入 2xx/3xx 的错误统一按 `ERROR` 记访问日志。** 处理器或 `ErrorHandler` 返回错误却写入 2xx/3xx 状态，或在响应已提交、连接已 Hijack 后返回错误时，访问日志曾被降到 `Trace` 或静默。现在保留实际状态码（未提交或 Hijack 前未写头时记 `0`），并按 `ERROR` 级别记录错误值。
- **异常收尾的访问日志保留最初的 panic。** 响应已提交后 panic，或 `RecoverHandler` 自身再次 panic 时，访问日志曾丢失根因或记录次生异常。现在访问日志固定记录最初的 panic 值，重新抛出的值不变。
- **`NoMatchHandler` 接管期间 `WriteString` 同样丢弃默认错误体。** 此前 `ResponseWriter.Write` 会在接管 404/405 期间丢弃标准库默认错误体，`WriteString` 漏掉了同一守卫。现已补齐，避免经 `io.WriteString` 写出默认错误文本。

## [0.15.0] - 2026-12-09

**破坏性变更：`Ctx.Body()` 默认返回的切片只在本次请求生命周期内有效。** 为复用不超过 4 KiB 定长请求体的读取缓冲，`Body()` 现在可能返回 `Ctx` 内部池化缓冲；跨请求留存、交给异步 goroutine 或长期缓存请改传新增的 `c.Body(true)`（池化缓冲会被复制，本就独立分配的 body 不重复拷贝）。读取失败（`err != nil`）时返回的部分字节不保证独立，不要留存。

### Changed

- **JSON 与绑定热路径的分配减少。** 请求体缓冲复用、值结构体 `IN` 池化、Cookie 头零分配扫描与 `*route` 预规划传递共同作用：JSONBody 每请求从 289B / 6 次分配降到 49B / 4 次分配，BindSources 从 970B / 12 次分配降到 481B / 8 次分配，Text 与 JSONHello 无回归。

### Fixed

- **`Ctx.Bind(nil)` 与 `Ctx.BindBody(nil)` 返回 400。** 以前目标为 nil 且请求带非空 body 时，读完 body 后会解引用空目标直接 panic；`Bind` 在 GET 或空 body 上只是碰巧被 `Decode` 的 nil 检查拦成 400，直接调 `BindBody` 则静默返回。现在两个入口都先判空，统一返回 400。

## [0.14.0] - 2026-12-08

**破坏性变更：`Format` 改为公开字段的数据载体。** `Format[T, M]` 的 `Data`、`Err`、`Status`、`Headers` 字段全部公开，可直接读写，也支持 `&mie.JSON[User]{Data: u}` 这类字面量构造；`Data()`、`Err()`、`Status()`、`Headers()` 与 `Split()` 方法删除，`With` 改为 `With(data, err ...error)`，并新增 `Meta(status, headers...)`。迁移：`res.Data(v)` 改用 `res.With(v)` 或 `res.Data = v`；`res.Status(code)` 改用 `res.Meta(code)`；`res.Headers(hs)` 改用 `res.Meta(0, hs...)`；`res.Err()` 与 `res.Split()` 分别改为读 `res.Err`、`res.Data`，对 nil 指针先判空。

### Added

- **新增 `Ctx.LogDebug` 与 `Ctx.LogDebugf`。** 补齐 Debug 级别的结构化与格式化日志入口，行为与既有 `LogInfo`、`LogInfof` 一致。

### Changed

- **响应头改为每请求独立分配。** `Content-Type`、`Vary` 与错误响应的 `nosniff` 不再复用进程级共享 `[]string`；此前处理器或中间件就地改写切片元素（如 `h["Vary"][0] = ...`）会污染之后的所有响应。代价是基准中的 Text 与 JSONHello 各多 2 次分配、+32B，数值已按新口径更新。
- **禁用级别下 `Log*f` 不再先格式化。** `LogInfof` 等格式化方法先查 `Logger.Enabled`，级别关闭时直接返回，不再为 `fmt.Sprintf` 付出格式化和分配。

### Removed

- `Format` 的 `Data()`、`Err()`、`Status()`、`Headers()` 与 `Split()` 方法；迁移见上方破坏性变更。

### Fixed

- **`Ctx.Log*` 记录的 `AddSource` 指向调用方。** 以前日志经 `slog.Logger.Log` 写出，开启 `AddSource` 时源码位置是 `logger.go`；现在用 `runtime.Callers` 采集调用方 PC 构造 `slog.Record`，定位到实际写日志的那一行。

## [0.13.0] - 2026-12-06

### Added

- **协议头常量补齐到 114 个。** `const.go` 按认证、缓存、条件请求、内容协商、消息体、范围、连接、Cookie、CORS、代理、安全、WebSocket、观测等分组提供 `Header*` 常量，写中间件不用再手抄字符串；值取 Go 规范的响应头形式（`HeaderETag` 为 `Etag`、`HeaderXRealIP` 为 `X-Real-Ip`）。v0.12.1 已有的 5 个常量与值均未变，继续用 `http.Header.Get` / `http.Header.Set` 读写即可。

### Changed

- **panic 日志的源码读取更省。** 以前每次 panic 都重新取工作目录、整文件切行；现在同一次 panic 只取一次目录，每个源文件最多读一次，且只切出目标 7 行，大文件下 recover 路径不再整文件切分。

### Fixed

- **urlencoded 表单与 `c.Body()` 不再互相消耗。** 以前先读 `c.Body()` 再绑定，后读的一方会拿到空数据；现在 urlencoded 复用 `c.Body()` 缓存的一次性字节，multipart 仍走流式解析，公开 API 不变。
- **204 / 205 / 304 响应不再带响应体。** 这三类状态没有响应体：错误响应现在只写状态码，不再附带 `text/plain` 与 `nosniff`；成功响应也跳过编码，205 不再写出 body。此前错误文本会被写进这些响应，违反协议。
- **响应已提交后出错，不再往已发出的 body 里追加错误文本。** 写失败或响应已提交时，`writeError` 只记日志，SSE 与流式响应不会被塞进一段内部错误；错误本身仍交给 `ErrorHandler`。
- **请求取消不再吞掉处理器的真实错误。** 以前只要请求已取消就跳过 `ErrorHandler`；现在只在错误是 `context.Canceled` 时跳过，其余错误照常交给 `ErrorHandler`。
- **绑定错误不再一律变成 400。** 表单体读取错误与客户端取消原样透传（分别为 500 与 499，取消时跳过 `ErrorHandler`），`*mie.Error` 保留自定义状态码；此前非 `*Error` 的错误一律转 400 并切断错误链。

## [0.12.1] - 2026-12-06

### Changed

- **`OUT` 精确为 `string` 或 `[]byte` 时，响应分配从 1 次降到 0；关闭日志时整个 `Ctx` 路径快约 30% 到 50%。** 按原样写出、不经编码器时，类型化处理器直接写值：运行期构造的字符串省 16B，切片省 24B。本机微基准（i7-8700K，Go 1.27.4，`DiscardHandler`）：`string` 约 190 到 215ns 降到 103ns，`[]byte` 约 445ns 降到 318ns（5 轮中位数）。需要 JSON 等编码器时行为不变，公开 API 不变。
- **关闭访问日志时，每请求少一次 `time.Now` 与一次访问日志判定。** `Config.Logger` 为 `slog.New(slog.DiscardHandler)` 时直接跳过；日志输出内容不变。

## [0.12.0] - 2026-12-05

**破坏性变更：删除 `render` 子包、`Result.As` 及 `Result.Data` 的 `media` 变参。** 显式响应格式已收口到顶包 `mie.Format[T, M]` 与具名别名。迁移：把处理器返回类型从 `*mie.Result[T]` 改为对应格式（如 `*mie.JSON[T]`、`*mie.HTML[string]`），纯数据从 `render.JSON(v)` 改为 `res.Data(v)`，带错误从 `res.With(...).As(mie.MIMEJSON)` 改为直接 `res.With(...)`。

### Added

- **`Format[T, M]` 与具名别名让处理器签名直接固定响应格式。** 顶包提供 `Result[T]`（按 `Accept` 协商）、8 种编解码器别名（`JSON`、`XML`、`TOML`、`YAML`、`Msgpack`、`Protobuf`、`CBOR`、`BSON`）与 3 种文本别名（`HTML`、`Text`、`Markdown`）；公开 `Media` 接口支持业务自定义具名格式。路由与中间件注册期会直接校验 `OUT` 非多重指针，且声明的表内媒体已配置 `Codecs` 编码器，缺失即 `panic`。
- **`Format` 支持成功态 `Status`、`Header` 与 `Headers`，出错时不污染错误响应。** `res.Status(201).Header("Location", loc).With(db.Create(in))` 可一路链式写完；状态码与响应头仅在 `err == nil` 时写入 `c.W`，返回错误时自动丢弃。

### Removed

- **删除 `render` 子包、`Result.As` 与 `Result.Data` 的 `media` 变参。** 显式格式不再分散在子包、载体字段与方法参数三处，统一由类型参数 `M` 声明。

## [0.11.1] - 2026-12-04

### Fixed

- **包装 Reader 返回的 EOF 不再被判成读取失败。** 中间件替换 `c.R.Body` 后，读到末尾可能返回包装了 `io.EOF` 的错误；旧判断用 `==` 只认原值，于是 `Body()` 把它当成真错误，正常请求在 `Bind` 阶段得到 400。现在按 `errors.Is` 判断，包装过的 EOF 与直接返回的 EOF 一样归一为正常结束。

## [0.11.0] - 2026-12-03

**破坏性变更：`Ctx.RemoteIP` 改名为 `Ctx.IP`。** 旧方法已删除，未配置代理时返回值不变，仍是 `RemoteAddr` 的主机部分。迁移：把 `c.RemoteIP()` 改成 `c.IP()`。

### Added

- **`Config.TrustedProxies` 让反代后的请求能取到真实客户端 IP。** 每条 `mie.ProxyRule{Header, Proxies}` 把请求头与可信网段绑定，只有 TCP 直连对端（`r.RemoteAddr`）落在该规则的 `Proxies` 内才采信头值，否则回退直连对端。规则按顺序匹配，头缺失时继续下一条，头存在但值非法时立即回退。`X-Forwarded-For` 合并全部同名行后从右往左剥离可信代理，返回离可信边界最近的合法 IP，全链都可信时返回最左的合法 IP；其它头按单值处理，出现多行或逗号分隔值即拒绝。`Header` 为空或不是合法头名、`Proxies` 为空、IP 或 CIDR 非法（含带网卡 zone）都在 `mie.New` 期 panic。`Ctx.IP()` 在同一请求内只解析一次。

- **`Ctx.Out` 让数据型处理器也能在返回处设置状态码。** `Out[T](v T) T` 只把值原样返回、不写响应，响应仍由框架统一编码，于是 `return c.Status(201).Out(user)` 能在返回处一并设好状态码与头。`OUT` 不是 `error` 时，在处理器里直接调 `c.Send` 再返回值会写两遍 body，链式设置一律用 `Out`。

## [0.10.1] - 2026-12-03

### Fixed

- **显式声明的结构化媒体不再 500。** `c.Type("application/problem+json")` 或 `res.As("application/vnd.api+json")` 过去查不到编码器，返回 500；现在按同 top-level 的结构化后缀回退到基类型（`application/problem+json` 用 JSON 编码器），响应头仍保留声明时的原媒体。`image/svg+xml` 这类不同 top-level 不会借用 `application/xml` 的编码器，`[]byte` 仍按原样写出。
- **通配 `Content-Type` 改为 415，不再随机解码。** 请求头是 `*/*` 或 `application/*` 时，解码器查找会遍历媒体表随机命中一个，同一份 JSON body 可能这次解成功、下次挑到 XML 解码器报 400。查找统一到同一条回退规则后，通配符没有对应条目，直接 415。
- **`NoMatchHandler` 之后的错误处理不再丢响应体。** 钩子返回非法状态码错误时，`writeError` 在写头前 panic，交给 `RecoverHandler` 时 writer 仍停在接管态：它写出的内容被静默丢弃，客户端收到空 body、状态码还停在 404。`ServeMux.ServeHTTP` 返回后立即复位接管标记，`RecoverHandler` 的写入正常提交；panic 前尚未写出任何内容时也不再用 `ErrAbortHandler` 中止连接。注意接管后响应头归钩子，`RecoverHandler` 用 `c.Send` 写 JSON 要先 `c.Type(mie.MIMEJSON)`。

## [0.10.0] - 2026-12-02

**破坏性变更：`MIMEMsgPack` 改名为 `MIMEMsgpack`。** 常量 `mie.MIMEMsgPack`、函数 `render.MsgPack` 与 `Codecs` 的 `MsgPack` 字段统一成一种拼法；值不变，仍是 `application/msgpack`。迁移：把这三个标识符里的 `MsgPack` 改成 `Msgpack`。

**破坏性变更：`MIMEFormUrlencoded` 改名为 `MIMEFormURLEncoded`。** 缩写统一按 Go 惯例大写；值不变，仍是 `application/x-www-form-urlencoded`。迁移：把引用处改成新名字。

**破坏性变更：`Config.ServerConfig` 改名为 `Config.Server`。** 行为不变：仍在 `http.Server` 建好后、开始服务前调用；迁移：字段名跟着改。

### Changed

- **错误串统一带 `mie:` 前缀。** `run` 的证书参数错误、`bind body` 的包装错误、`Next` 在链结束后调用的错误都改成同一前缀与措辞；按旧文本做日志断言或字符串匹配的代码需要同步。

### Removed

- `Status100Continue`、`Status101SwitchingProtocols`、`Status102Processing`、`Status103EarlyHints`。1xx 是中间响应，不能当最终错误返回：现在把 1xx 错误交给 `writeError` 会在写头前 panic，由 `ServeHTTP` 接住转 500。要发 1xx 用 `c.W.SetStatus`。

### Fixed

- **合法的多行 `Accept` 不再被判 406。** 以前只读第一条 `Accept`，客户端把可接受类型写在第二行时，服务器按第一条协商失败返回 406。现在多行按逗号合并后再选。`q` 权重仍不参与协商，`application/json;q=0` 会选中 JSON。

## [0.9.0] - 2026-12-02

### Added

- **`TypedRouter.WithContext` 让一层类型化路由可以换用更具体的上下文。** 之前 `TypedRouter` 只能从根 `Router` 派生一次，`Group` 之后没有换上下文类型的入口。现在 `app.WithContext[AdminCtx](func(a *AppCtx) *AdminCtx { … })` 返回 `*TypedRouter[*AdminCtx]`：`D` 必须直接或经指针链嵌入 `*Ctx`；父上下文在第一个请求里构造，同一请求内各派生层复用；缓存键按层分配，`D` 与 `C` 同型、或与更早的祖先同型，都各算一层。工厂返回 nil 或 `*Ctx` 不对时，在第一个请求 panic，由 recoverer 接住转 500。

### Changed

- **`MIMEMarkdown` 的 `Content-Type` 改用预分配切片。** `mediaHeader` 以前每次为它新建 `[]string`，现在与其它内建媒体一样返回共享切片，每响应少一次分配；头值内容不变。

## [0.8.0] - 2026-12-02

**破坏性变更：MIME 常量统一改名。** `MIMETextHTML`、`MIMETextPlain`、`MIMETextCSS`、`MIMETextCSV`、`MIMETextJavaScript`、`MIMETextEventStream`、`MIMEImagePNG`、`MIMEImageSVG`、`MIMEImageJPEG`、`MIMEImageWebP` 分别改名为 `MIMEHTML`、`MIMEText`、`MIMECSS`、`MIMECSV`、`MIMEJavaScript`、`MIMEEventStream`、`MIMEPNG`、`MIMESVG`、`MIMEJPEG`、`MIMEWebP`；`MIMETextHTMLUTF8`、`MIMETextPlainUTF8` 删除。迁移：名字里的 `Text`/`Image` 段去掉，只留 MIME 主类型；要带 UTF-8 的文本直接用 `MIMEHTML`、`MIMEText`——它们的值已含 `; charset=utf-8`，不要再自己拼（否则会变成 `text/plain; charset=utf-8; charset=utf-8`）。

### Changed

- **`MIMEHTML`、`MIMEText` 的值就是完整的头值。** `c.Type(mie.MIMEHTML)` 直接写出带 `charset=utf-8` 的 `Content-Type`；`c.Type("text/html")` 这类裸字面量仍原样写出，框架不补参数。

### Removed

- `MIMETextHTMLUTF8`、`MIMETextPlainUTF8`，值与 `MIMEHTML`、`MIMEText` 相同。

### Fixed

- **`type S string`、`type B []byte` 不再落空。** `Send` 的原样写出只认内置 `string`/`[]byte`，定义类型声明 `Codecs` 表外媒体（`text/html`、`application/octet-stream` 等）时落到「no encoder」报 500。现在 raw 分支按底层类型判断并原样写出；反射只在无编码器的分支执行，编码器仍拿原始值，自定义 `MarshalJSON` 不受影响。

## [0.7.0] - 2026-12-02

**破坏性变更：显式格式只剩 `Result` 一条载体。** `render.Formatted`、`render.Media*`（`MediaJSON` 等 8 个常量）、`mie.F` 与 `F.Format()` 移除；`render.JSON`、`render.XML` 等构造器改为返回 `*mie.Result[T]`，媒体用 `.As(media)` 声明。迁移：处理器 `OUT` 写成 `*mie.Result[T]`（直接 `return render.JSON(v)` 即可，或用 `With`/`Data` 链式构造）；`render.MediaJSON` 等常量改用 `mie.MIMEJSON`；自定义 `Format()` 类型不再被 `Send` 识别，会按普通数据编码，要声明媒体就用 `Result.As`。

### Added

- **`render.HTML`、`Text`、`Markdown`、`Raw` 四个原样构造器。** 前三个分别声明 `text/html; charset=utf-8`、`text/plain; charset=utf-8`、`text/markdown; charset=utf-8`（新增 `mie.MIMEMarkdown`）；`Raw(media, v)` 只声明媒体、不限媒体名，编码仍按 `Codecs` 表走。它们要求值本身是已序列化文本（`~string | ~[]byte`）：媒体在表外时按原字节写出，在表内时走对应编码器。
- **`Result.Data` 可同时声明媒体。** `new(mie.Result[T]).Data(v, mie.MIMEJSON)` 等价于 `.Data(v).As(mie.MIMEJSON)`；`As` 保留给 `With` 之后的链式声明，因为 `With` 的参数位被 `(T, error)` 多返回值展开占满。

### Changed

- **`Send` 收敛为一条输出路径。** 声明媒体、处理器预设的 `Content-Type`、`Accept` 协商在同一段逻辑里判定：声明媒体优先，其次已设 `Content-Type`，最后协商。编码规则统一为「`Codecs` 表里的媒体必须配 `Encode`，表外媒体才按 string/`[]byte` 原样写」；此前「表外媒体 + string」会报没有编码器，现在原样写出。
- **载体识别改为闭集。** `Send` 只认 `mie.Result[T]`（值与指针都算）：靠未导出的 `sealed()` 封口，包外类型即使恰好有 `Split() (any, error)` 与 `Media() string` 也不会被拆包，会按普通数据编码。nil 载体不写 body。

### Removed

- `render.Formatted`、`render.Media*`、`mie.F`、`F.Format()`，迁移见上方破坏性变更。

## [0.6.1] - 2026-11-30

### Changed

**钩子的返回值不再由框架归一：自定义 `ErrorHandler`、`RecoverHandler`、`NoMatchHandler` 必须返回 `nil` 或真实错误，不能返回 typed nil 指针。** 0.6.0 把这套归一收回到 `handler` 出口——框架只为自己做的 `any(...).(error)` 转换负责，用户表达式的结果按契约处理。返回 `(*mie.Error)(nil)` 这类值时，`writeError` 会先写出 500 头，再在 `err.Error()` 解引用 nil，`handlePanic` 按 `ErrAbortHandler` 中止连接：客户端拿到 500 空 body，日志里也没有“哪个钩子违约”的信息。迁移：钩子内部自己判类型化 nil（`errors.AsType[*mie.Error]` 后看指针是否为 nil，或用 `reflect` 判任意指针型），判到就返回 `nil`，不要把 typed nil 交回框架。

### Fixed

**框架内部 panic 的 `Panic.Stacks` 不再为空，第一帧固定是崩点。** 之前 `captureFrames` 把 mie 目录的帧全部过滤，`writeError` 里的 nil 解引用这类框架自身崩溃会留下空数组。现在 `runtime.gopanic` 之后的第一帧豁免过滤、占 3 帧预算的第一格，其余帧照旧按目录过滤；崩点可能是 `ctx.go`、`error.go` 的框架帧。用户代码 panic 时输出不变，`Stacks` 仍最多 3 帧。

## [0.6.0] - 2026-11-30

**破坏性变更：错误路由改由 `OUT` 的静态类型决定，只有精确声明为 `error` 才走错误通道。** 迁移三条：

- 需要错误响应：`OUT` 写 `error`，`return err`。
- 原来把 `*mie.Error` 当 `OUT` 的处理器：返回值现在按数据编码成 `200` + JSON，不再是错误响应；要保留错误语义就把 `OUT` 改成 `error` 再 `return e`。
- `OUT = any` 且返回 `error` 值：同样按数据编码，不再交给 `ErrorHandler`。

`type MyErr = error`（别名）仍走错误通道；`type MyErr error`（定义类型）按数据处理。

### Changed

**`Ctx.Send` 删掉运行期的 `v.(error)` 分支，错误判定移到 `handler` 注册期。** 注册时算一次 `xtype.Is[OUT, error]()`，`OUT` 精确为 `error` 时走 `return nilErr(err)`，其余值交给 `Send` 编码；`Send` 只处理数据与 `Result` 拆包，每请求少一次接口断言。`Result[T]` 的 `(data, err)` 行为不变。0.5.1 条目里“`Send` 对 `error` 值先做归一”的描述从本版起不适用——`Send` 不再收到错误值。

## [0.5.1] - 2026-11-30

### Fixed

**自定义 `ErrorHandler` 收到 typed nil 时请求仍会变成 500。** 0.5.0 把归一放在 `finish` 与 `Result` 构造里，但 `Ctx.Send` 的 `v.(error)` 分支先把 typed nil 交回链，`App.ServeHTTP` 在 `finish` 之前调用 `ErrorHandler`；`ErrorHandler` 里对 `err` 调 `Error()` 就解引用 nil，被 `handlePanic` 接住变成 500。`Send` 现在对 `error` 值先做同样的归一，typed nil 不进入 `ErrorHandler`，响应恢复成 200 空 body。`%w` 包装过的仍按真实错误链处理。

## [0.5.0] - 2026-11-30

**破坏性变更：处理器签名改为单返回值 `func(c *Ctx, in IN) OUT`；`He`、`Ho` 与 `(OUT, error)` 双返回一起删除。** 迁移按四条走：

- `OUT` 只要数据：`func(c *Ctx, in Greeting) string`，原来的 `return s, nil` 改成 `return s`。
- `OUT` 只要错误：`func(c *Ctx, _ struct{}) error`，原来的 `return nil, err` 改成 `return err`；无错误返回 `nil`。
- 数据与错误都要：`OUT = mie.Result[T]`，构造函数接住 `(T, error)`——`return res.With(db.Find(c, in.ID))`（`OUT` 为指针）或 `return *res.With(...)`（`OUT` 为值）；`Data`、`Error` 分别只改一半，`Err` 读回错误，`Split` 由框架拆包。`*Result` 的零值表示不写 body。
- 中间件与 `TypedHandler` 同步去掉第二个返回值，`TypedRouter.Use` 的 `func(P, IN) (any, error)` 改成单返回值。

### Changed

**`OUT` 承担三种语义，判定集中在 `Send` 里按值的动态类型完成。** `OUT = error` 非 nil 走错误通道；`OUT = Result[T]` 或 `*Result[T]` 先拆成 `(data, err)` 再走同一条路；其他 `T` 直接交给 `Ctx.Send` 编码。`handler` 缩成“跳过 `Bind`（`IN = struct{}`）+ `Send`”两步，`He`、`Ho` 两个适配器删除，注册期与每请求都不再判断有没有第二个返回值。

**`Ctx.Send` 的判定顺序固定为：nil → `v.(error)` → `Result.Split()`（先 `isNil` 认零值指针）→ 101/204/304 → `render.Formatted` → 编码。** 错误判定排在状态码之前，`c.Status(204)` 之后返回的错误仍会覆盖它；裸数据若实现 `error`，会被当成错误交回链，`Result` 拆出的 data 不再二次判定。

**直接装箱的指针型 typed nil 归一成 nil。** `(*mie.Error)(nil)`、自定义 `*MyErr(nil)` 这类“接口非 nil、底层是指针 nil”的错误，在 `finish` 与 `Result.With`/`Error` 里归一：不写 body、不记 ERROR、不调 `Error()`。`%w` 包装过的仍按真实错误链处理，包装动作本身就说明调用方认为它存在。

**`Next` 在链元素返回错误后立即关链。** 之后任何 `Next()` 返回 `mie: Next called after the end of the chain`；panic 恢复窗口同理，`handlePanic` 在调用 `RecoverHandler` 前把游标推到链尾，恢复代码里再调 `Next()` 不会让后面的处理器重跑。

### Fixed

**typed nil 错误曾让请求以 `ErrAbortHandler` 中止。** `func(c *Ctx, _ struct{}) (e *Error) { return }` 把 nil 指针装箱成非 nil 接口，`writeError` 里读 `e.Status`、`e.Error()` 解引用 nil；响应已提交后 panic 只能中止连接。归一到 `finish` 之后按无错误处理：200 空 body。

**`Result` 里的 typed nil 曾静默丢掉数据。** `res.With("data", (*Error)(nil))` 在 `Send` 拆包处先撞上 `err != nil` 直接返回，data 被丢弃。`With`、`Error` 构造时归一，data 照常渲染。

## [0.4.0] - 2026-11-29

**破坏性变更：上下文类型收紧为编译期约束、`Ctx` 与 `ResponseWriter` 改为池化复用、响应头值改为进程内共享切片、`Ctx.Bind` 的缓存只由中间件写。** 升级时逐项处理；完整说明见下面的分类条目。

- **`WithContext[C mieCtxCarrier]`：不满足约束的上下文从注册期 panic 变成编译错误。** 迁移：只嵌 `*Ctx`，或沿指针链嵌入（`type App struct{ *Base }`，`Base` 内嵌 `*Ctx`）；`**Ctx` 这类非结构体仍能编译，但仍在注册期 panic。
- **`Ctx` 与 `ResponseWriter` 池化：不能把 `*Ctx` 带出请求。** 跨请求持有会读到后续请求的状态。迁移：跨请求只保留 `TraceID()`、`RemoteIP()` 这类值，需要上下文时在请求内复制。
- **`Ctx.Log` 失去包级兜底：没有 App 的 `Ctx` 调 `Log` 会 panic。** 以前静默写 stderr，现在 nil deref。迁移：在回调里判空，或保证该 `Ctx` 带有 `App`。
- **`Vary`、`Content-Type`、`X-Content-Type-Options` 的值是进程内共享切片。** 拿到 `Header()` 后只能整键替换。迁移：用 `Set` 或整键赋值；要追加 `Vary`，用三索引切片强制新分配再写回：`h["Vary"] = append(h["Vary"][:len(h["Vary"]):len(h["Vary"])], "Accept-Encoding")`。
- **`Ctx.Bind` 的缓存只由链上非末环写。** 处理器里对同一 IN 再 `Bind` 会重新读当前请求，不再冻结在第一次的结果。迁移：把首次绑定的结果当参数往下传。

### Changed

**`Ctx.Bind` 只由链上非末环写缓存。** 处理器是最后一环，它绑定的 IN 不再存进 `store`：处理器里对同一 IN 再 `Bind` 会重新读请求（body 仍走 `Body` 缓存，不重读）——但只在没有更早的中间件写过缓存时才这样；中间件先绑过的，处理器仍读到那份值，中间件自己的重复 `Bind` 也仍冻结在第一次的结果。每请求少一次装箱：JSON 529B / 7 次 → 369B / 6 次、四种来源 729B / 9 次 → 569B / 8 次，空 GET 不变（`benchcmp` 口径，关访问日志）。`bind_test.go` 的 `TestBindTwiceReusesCachedInput` 随之换成 `TestBindCachesOnlyBeforeLastHandler`（两个子测试分别锁定这两条路径），另加 `TestBindCacheIsPerInputType` 锁定同一请求内不同 IN 类型各用各的缓存槽。这里的数字是 `benchcmp` 口径；下面「请求级缓存与响应头写入各少几次分配」的 1164B / 13 次是仓库 `bench_test.go` 口径，两者不能直接相减。

**请求级缓存与响应头写入各少几次分配。** 三处改动，语义不变：`Ctx.Body` 的缓存从 `store` map 移到 `Ctx` 字段，`reqBody` 的零值（`b` 与 `err` 都为 nil）表示还没读过，省掉一次接口装箱与一次 map 查找；`Ctx.Send` 在响应头还没有 `Vary` 时写入进程内共享切片 `varyAccept`（与内置媒体头同一手法）；`App.ServeHTTP` 只在 `Content-Length` 未知（chunked）或超过 `MaxBodyBytes` 时才包 `http.MaxBytesReader`，其余情况 net/http 的 body 已按声明长度截断，包装的上限触发不到；经 net/http 收发的请求 413 行为不变（自己拼 `ContentLength` 的合成请求不再受这条上限约束）。空 GET 33B/3 次 → 17B/2 次、JSON 562B/10 次 → 434B/7 次、四种来源 1293B/16 次 → 1164B/13 次（仓库 `bench_test.go` 口径，关访问日志）。同一改动在 `benchcmp` 口径上用 `benchstat` 对 HEAD 与改动后各取 16 个样本（交替 A/B、每样本 3s）：`Plaintext/mie-nolog` 557.4n → 523.5n（−6.09%，p=0.000）、`JSONBody/mie-nolog` 2.544µ → 2.352µ（−7.55%，p=0.000）、`BindSources/mie-nolog` 2.879µ → 2.693µ（−6.46%，p=0.000）；同 harness 里代码未动的 huma 三项是 `~`（p=0.060、0.428）与 −1.30%（p=0.003），漂移远小于上述幅度。`Vary` 的值因此也是共享切片，与 `Content-Type`、`X-Content-Type-Options` 同样只能整键替换。

**`WithContext` 的 `C` 改为编译期约束。** 签名从 `WithContext[C any]` 变为 `WithContext[C mieCtxCarrier]`（未导出接口）。值嵌入 `Ctx`、命名字段包装、`C = Ctx` 以前是注册期 panic，现在是编译错误；指针上下文（如 `**Ctx`）能过约束，但 `C` 不是结构体，仍在注册期 panic。通过指针链嵌入的写法不受影响。`factory == nil` 同样在注册期 panic；两处共用消息 `mie: WithContext requires a non-nil factory and a struct context`。

**请求上下文改为复用。** `Ctx` 与 `ResponseWriter` 从 `sync.Pool` 取用，请求结束（含 panic）时清零并放回。处理器不得把 `*Ctx` 或其派生引用带出请求生命周期；跨请求持有会读到后续请求的状态。

**`Ctx.Log` 不再有包级兜底。** 包级 `logger` 变量删除，默认 Logger 在 `New` 里就地构造（`TextHandler(os.Stderr)`，仍开在 `LevelTrace`），零值配置的输出不变。没有 App 的 `Ctx` 调 `Log`，从原来的静默写 stderr 改为 nil deref panic。

**路由派发改由注册进 `ServeMux` 的入口交回。** 注册期把处理器链装进注册给 `ServeMux` 的闭包，它被调用（即命中）时把链写到 writer，`App.ServeHTTP` 据此派发。`Ctx` 因此不再塞进 request context：`Ctx.R` 就是原请求本身，`Request.WithContext` 与 `context.WithValue` 的两笔分配消失（空 GET 465B/8 次 → 81B/5 次）。`ServeMux` 亲自处理的 404/405 与规范化重定向不经过这个入口，仍走原路径。已知限制：`GODEBUG=httpmuxgo121=1` 下旧 mux 不解析「方法 + 路径」写法，全站路由命中不了——这在此改动之前就成立，不是本次引入。

**路由没命中的 404/405 降为 `LevelTrace`，`Info` 档下不再写访问日志。** 这两类以前记在 `LevelInfo`，与失败请求混在一起，路由被扫描器刷时尤其吵。现在与正常请求同档：默认配置（`LevelTrace`）照旧看得到，`Handler` 调到 `Info` 就静默。命中路由后处理器自己返回的 404/405 仍按失败记在 `Info`；客户端中止（499）同理。

**请求的 `Content-Type` 每请求只解析一次。** `Ctx.ContentType` 增加可选参数：`ContentType()` 仍返回原始头，`ContentType(true)` 返回不含参数的媒体类型。解析结果按原始头缓存，中间件改写请求头后会重新解析；`App.ServeHTTP` 的 body 上限判断、`BindBody` 与 `Ctx.Form` 共用这一次解析，JSON 与多来源请求各少一次 `mime.ParseMediaType`（少 48B / 1 次分配），空 GET 不变。

**请求体按 `Content-Length` 预分配容量，读到 EOF 为止。** `Ctx.Body` 以前走 `io.ReadAll`：从 512B 起步、装满就换更大的块，最后再复制到一个正好大小的切片。现在声明长度不超过 4KiB 时按它预分配容量再读到 EOF，JSON 场景 1012B → 627B、四种来源 1742B → 1358B（仓库 `bench_test.go` 口径；`docs/benchmark.md` 的对比表用 `benchcmp` 口径，绝对值不同），分配次数不变。声明的长度只用来预估容量，实际读多少由 EOF 决定——解压类中间件让 body 变长时不会被截断。chunked 请求（`ContentLength` 为 -1）、超过 4KiB 或超过 `MaxBodyBytes` 的请求仍走 `io.ReadAll`，413 行为不变；4KiB 这个上限还兼作放大保护，避免停滞连接仅凭声明的长度就占住大块内存。

**响应头媒体值复用预置切片。** `Ctx.Type` 与错误响应头以前每次写入 `[]string{value}` / `h.Set(...)`，现在复用进程内共享的切片（11 个内置媒体 + `nosniff`），每个响应少一次 16B 分配：空 GET 49B/4 → 33B/3、JSON 626B/12 → 609B/11。`Content-Type` 与 `X-Content-Type-Options` 的值因此是共享切片——拿到 `Header()` 后只能整体替换（`Set` 或整键赋值）；就地改元素或 `append(h[键][:0], …)` 会改到那份共享切片，污染之后所有响应。

### Fixed

**嵌套值嵌入不再静默拷贝上下文。** `type Inner struct{ Ctx }` + `type Outer struct{ *Inner }` 这类写法仍能通过编译，但工厂返回的 `*Outer` 持有的是 `Ctx` 的拷贝。现在首次用到上下文时会校验 `mieCtx()` 是否指回本次请求的 `*Ctx`，不等（包括未填 `Ctx` 字段的 nil 指针）就 panic `mie: WithContext factory returned nil or a *C with wrong *Ctx`，不再让链状态静默分叉。这同时关闭了 0.3.0 的 `Known issues` 里记的同一件事；0.3.0 那一段保留为历史记录。

## [0.3.0] - 2026-11-25

### Added

`WithContext` 接受跨层指针嵌入。 以前只有直接嵌入 `*Ctx` 的结构体能注册，`type App struct{ Base }`（`Base` 内嵌 `*Ctx`）会在注册期 panic，现在这种写法可用。注册期改为检查值 `C` 是否实现了私有接口 `mieCtxCarrier`：指针嵌入把 `*Ctx` 的 `mieCtx()` 提升到值 `C`，值嵌入只提升到 `*C`，两种形态仍能区分。

### Changed

**`WithContext` 的校验从 “扫描顶层匿名字段” 改为 “值类型方法集”。**

### Known issues

跨层嵌入值 `Ctx`，注册仍会通过。例如 `type Inner struct{ Ctx }`、`type Outer struct{ *Inner }`：`Outer` 从 `*Inner` 拿到提升的 `mieCtx()`，注册成功，但它持有的是 `Ctx` 的拷贝。框架只校验最外层；这种写法要求每一层都用指针嵌入。

## [0.2.0] - 2026-11-25

**破坏性变更：响应格式入口移到 `render` 包。** 0.1.0 的 `mie.JSON`、`mie.XML`、`mie.Formatted`、`mie.Media` 与 `Codecs.Order []Media` 不再存在；升级时按下面逐项替换：

- `mie.JSON(v)` → `render.JSON(v)`
- `mie.XML(v)` → `render.XML(v)`
- `mie.Formatted` → `render.Formatted`（自定义格式实现该接口）
- `mie.Media` / `mie.MediaJSON` 等 → `render.MediaJSON` 等常量；`Codecs.Order` 改为 `[]string`

### Changed

**`Codecs.Order` 接受 `[]string`，未知媒体在 `New` 时 panic。** 以前只有 `Media` 常量能赋给 `Order`，拼写错误在编译期被挡住；现在任何字符串都能写进去。`New` 解析时精确匹配媒体名，拼错或带参数（如 `application/json; charset=utf-8`）会 panic，已知但未实现的媒体仍被跳过。

### Removed

**`mie` 不再导出格式入口。** `JSON`、`XML`、`Formatted` 与 `Media` 移到新包 `render`；`mie.MIME*` 保留为 `render.Media*` 的别名，值不变。

## [0.1.0] - 2026-11-24

**API 未冻结。** 0.1.0 是首个公开版本，破坏性改动进入 minor 版本（0.2.0、0.3.0）。

### Added

- **路由与生命周期。** `New` 返回 `*App` 并实现 `http.ServeHTTP`；`Run(addr, certFiles...)` 按证书数量启动 HTTP 或 HTTPS，`RunListen` 交给调用方自己的 listener；`Config.ServerConfig` 在 `http.Server` 建好后调整它。路由模式沿用 `net/http` 的 `{name}` 语法，`c.Param`、`c.Path`、`c.Pattern` 取  当前请求信息。
- **类型化 handler。** `HandlerFunc[IN, OUT]` 声明输入与输出，`Get`/`Post`/`Put`/`Patch`/`Delete`/`Handle` 从实参推断 IN 与 OUT；`He` 适配“只返回 error”的写法。输出经 `Send` 按 `Accept` 协商编码。
- **应用上下文。** `Router.WithContext[C]` 返回 `TypedRouter[*C]`，`TypedHandler[*C, IN, OUT]` 在处理器签名里直接拿到你的上下文；工厂 `func(*Ctx) *C` 在首次用到时构造，同一请求只构造一次，`Group` 继承同一工厂。`Use[P, IN]` 同时接受 `func(*Ctx, IN)` 与 `func(*C, IN)` 两种中间件，其余形状在注册期 panic。
- **请求绑定。** `c.Bind[IN]` 按 `path`、`header`、`cookie`、`form` 标签取值（query 与表单共用 `form`），body 按 Content-Type 用 `json`/`xml` 解码；支持嵌套结构、切片、数组、指针与 `TextUnmarshaler`，同一请求内按 IN 类型缓存；`BindBody` 只解 body；`c.Form[T]` 直接取表单值。`**T` 在注册期拒绝，其余非法输入在绑定时报错并交给错误处理器。
- **multipart 表单。** `Ctx.Form` 同时覆盖普通值与文件；文件切片只复制结构，绑定结果不会反向修改表单；解析内存上限 32 MiB，上传体积由调用方用 `http.MaxBytesReader` 控制。
- **响应与状态。** `Status`、`Header`、`Type`、`StatusCode` 可链式设置；`Send` 对 101/204/304 跳过 body；非 multipart 请求的 body 默认上限 1 MiB，超出返回 413。
- **错误模型。** `Error` 携带状态码与文本，`NewError` 与覆盖 net/http 全部状态码的 `StatusXXX` 构造器可直接返回；`Config.ErrorHandler` 接管用户链返回的错误，默认写出 `text/plain` 与 `nosniff`；响应已提交时只追加错误文本，并记一条 warn。
- **日志与恢复。** 访问日志与框架日志统一走 `slog`（`Config.Logger`），默认在 `LevelTrace` 可见；panic 恢复输出带调用帧的 JSON，依赖包的帧被过滤。
- **零依赖。** 只使用标准库。

### Changed

- **取消请求不再被记成 200。** 只有 `context.Canceled` 改写为 499，其他错误保留真实状态码，避免故障在指标里变成成功。
- **注册期校验替代运行期失败。** IN 冲突、IN 与路由不匹配、nil 中间件、nil 处理器都在注册期 panic，不再等到首个请求才 500。
- **`Pattern` 不再带方法前缀，`TraceID` 不再采纳客户端传入的头。**
- **2xx 响应携带 error 时记错误日志**，不再静默丢弃。

### Fixed

- **停机超时不再当干净退出。** 超时后强制断开连接并返回错误，而不是报告成功。
- **Hijack 之后不转发最终头。** 连接被接管后不再调用 `WriteHeader`，错误处理也不会谎报状态码。
- **空 body 不再被当成非法 JSON。** chunked 的空 body 按零值处理。
- **同名参数不再互相踩。** URL 命中同名值时不再读 body；文件字段只认文件 part，忽略同名 URL 参数。

### Deliberate omissions

**不做 OpenAPI**，这是框架之外的关注点。
