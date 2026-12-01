# 待定：原样格式（HTML / Markdown）的快捷发送

状态：**未决**，先记录现状与候选，等更好的实现方式。设计定稿后本文件应删除或并入 `design-handler.md`。

## 需求

`render` 提供 `HTML`、`Markdown` 这类快捷方法，让 handler 直接 `return render.HTML(html)` 发送原样字节，替代 `c.Type(MIMETextHTMLUTF8).Send(html)`。

- 不在 `Ctx` 上新增方法（用户决定：上下文方法保持最小，全部放 `render`）。
- 这类媒体没有编码器，编码就是原样写出。

## 现状事实（2026-12 时点）

- `ctx.go` `sendFormat(v, media, raw)`：先找 `Codecs.encoder(media)`；没有编码器时 `raw=true` 才允许 string/`[]byte` 原样写，否则 `errors.New("mie: no encoder for " + media)`。
- `Send` 命中显式格式时调用 `c.sendFormat(value, media, false)`：**false 就是「必须有编码器」**，这是 HTML 现在 500 的直接原因。
- 显式格式现在是 `Result.As(media)`（`render` 的构造器返回 `*mie.Result[T]`）：`Send` 拆包后按 `Media()` 编码，`sendFormat(..., false)` 要求必须有编码器。
- `Codecs` 是固定 8 个字段（JSON/XML/TOML/YAML/MsgPack/Protobuf/CBOR/BSON），HTML/Markdown 不在表里。
- `mie.MIMETextHTML`、`MIMETextHTMLUTF8` 已存在（`const.go`），`text/markdown` 常量还没有。

## 候选方案

### A. 给 `Result` 加未导出的 `raw` 标志

`As(media)` 之外再加一个未导出标志（例如 `res.As(media)` 之后置位，或单独 `Raw(v, media)`），`sendFormat` 透传它；`HTML/Markdown/Text` 构造器返回 `raw=true` 的 `*Result`。

- 约 +15 行；一个载体、一处分支。
- 代价：`Result` 多一个未导出字段；OUT 声明不变（仍是 `*Result`），但要保证 `Split` 之前不丢该标志。

### B. 独立的 `render.Raw[T ~string | ~[]byte]` 类型

`Send` 加第二个断言分支。语义更干净（`F` 仍表示「有编码器」），但多一个类型、接口、分支，约 +40 行。

### 共同待定

1. `text/html` 的 Content-Type 是否带 `; charset=utf-8`（`MediaJSON` 是裸的，两者会不一致）。
2. 清单：只 `HTML`/`Markdown`/`Text`，还是连 `CSS`/`JS`/`CSV`/`SVG` 一起；或只暴露通用 `Raw(media, v)`。
3. 参数约束：编译期 `~string | ~[]byte` 禁止 struct，还是 `any` + 运行期报错。

## 待探索的「更好实现」

- `Codecs` 的固定 8 字段是否该换成有序表/映射，让「新增媒体」不再等于改结构体。
- 「原样输出」是否该是一等概念（例如 `Codecs` 里 identity 编码器），而不是 `Send` 里的 raw 分支。
- `text/*` 的 charset 是否应由 `sendFormat` 统一补齐，而不是每个构造器手工拼。
