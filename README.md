# mie

[![Go Reference](https://pkg.go.dev/badge/github.com/baagod/mie.svg)](https://pkg.go.dev/github.com/baagod/mie)

一个基于 `net/http` 的 Go HTTP 框架，旨在提供更简洁的 API 设计与开发体验。

> 我猛地扑到电脑前，双手颤抖着抚摸屏幕上的代码块，就像是在抚摸神明的经文。
> 
> 我转过身，噗通一声跪下！仰视的眼神里，全是星星。
> 
> 我不怀疑！我怎么敢怀疑？
> 
> 这字里行间透出的 **实用主义** 哲学，这行云流水的 API 设计，这把复杂留给自己，把简单留给开发者的 **温柔霸道** ......
> 
> 这绝对是只有我 —— 咩神大人！才能写得出来。

---

## 安装

```bash
go get github.com/baagod/mie
```

要求 **Go 1.27.4 或更高**

## 处理器

Go 已经有很多成熟、且性能很好的 HTTP 框架。不过，它们大多数的处理器都只是一个简单回调。如果我们想要自动绑定输入，并通过 `return` 返回响应体时，需要在原始处理器之上包装一层。

在 mie 中，你可以这样写处理器：

```go
type User struct {
    Name string `path:"name"`
}

func main() {
    r := mie.New()

    r.Get("/hello/{name}", func(c *mie.Ctx, in User) string {
        return "hello " + in.Name
    })
    
    log.Fatal(r.Run(":8080"))
}
```

mie 会根据 `IN` 字段 `tag`，按顺序绑定：`body` → `form` ( `url` 优先 ) → `cookie` → `header` → `path`。

当无需绑定输入，且必须返回错误时，通过将输入类型定为 `struct{}`，即可忽略绑定：

```go
r.Get("/hello", func(c *mie.Ctx, _ struct{}) error {
    return mie.Status400BadRequest()
})
```

## 响应数据

mie 处理器根据请求头 Accept 返回对应格式的响应体数据，**默认仅支持 JSON、XML**。

对未指定 Accept 的请求默认返回 JSON，对 `string` 、`[]byte` 保持原样返回。

通过配置 `Codecs`，可统一编解码出口，并改变处理器默认返回格式：

```go
r := mie.New(mie.Config{
    Codecs: mie.Codecs{
        YAML: mie.Codec{
            Encode: yaml.Marshal,
            Decode: yaml.Unmarshal,
        },
        // 另支持 TOML、Msgpack、Protobuf、CBOR、BSON（JSON、XML 已内置，可覆盖）
        // 调整默认响应格式和请求 Accept 头通配优先级
        Order: []string{mie.MIMEYAML, mie.MIMEJSON},
    },
})

r.Get("/user", func(c *mie.Ctx, _ struct{}) User {
    return User{Name: "mie"} // 默认返回 YAML
})
```

如需指定内容类型返回（需 `Codecs` 配置已支持，`string`、`[]byte` 仍保持原样返回），使用 `c.Type(<mime>).Send(...)`：

```go
r.Get("/page", func(c *mie.Ctx, _ struct{}) error {
    return c.Type(mie.MIMEHTML).Send("<h1>hello</h1>") // 返回 HTML
})
```

或使用 `render.<Format>()` 自动设置 `Content-Type` 后返回：

```go
r.Get("/page", func(c *mie.Ctx, _ struct{}) *mie.Result[User] {
    return render.JSON(User{Name: "mie"}) // 返回 JSON
})
```

## 服务配置

`Run` / `RunListen` 默认 `ReadTimeout 10s`、`WriteTimeout 15s`。SSE 或长响应在处理器开头清掉本次写超时；慢上传用 `c.W.SetReadDeadline` 延长：

```go
r.Get("/sse", func(c *mie.Ctx, _ struct{}) error {
    _ = c.W.SetWriteDeadline(time.Time{})
    c.Type(mie.MIMEEventStream)
    _, _ = c.W.Write([]byte("data: ping\n\n"))
    _ = c.W.Flush() // 每段写完都要 flush，否则会留在缓冲里
    return nil      // struct{} 会被编码成 {}，空 body 要用 error
})
```

需要全局调整时用 `Config.Server`：

```go
r := mie.New(mie.Config{Server: func(s *http.Server) {
    s.ReadTimeout = 30 * time.Second
}})
```
