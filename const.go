package mie

// Status499ClientClosedRequest 是客户端在响应完成前断开时记的状态码（nginx 的 499）。
// 由 finish 在请求已取消且未设置状态时补上，随 commit 写出。
const Status499ClientClosedRequest = 499

// 协议头名
const (
	HeaderVary                = "Vary"
	HeaderAccept              = "Accept"
	HeaderXRequestID          = "X-Request-Id"
	HeaderContentType         = "Content-Type"
	HeaderXContentTypeOptions = "X-Content-Type-Options"
)

// MIME 与选项值；MIMEHTML、MIMEText 直接就是响应头值（含 charset=utf-8），其余是媒体类型本身。
const (
	MIMEAny                = "*/*"
	MIMEAppAny             = "application/*"
	MIMEXML                = "application/xml"
	MIMEJSON               = "application/json"
	MIMETOML               = "application/toml"
	MIMEYAML               = "application/yaml"
	MIMECBOR               = "application/cbor"
	MIMEBSON               = "application/bson"
	MIMEMsgPack            = "application/msgpack"
	MIMEProtobuf           = "application/x-protobuf"
	MIMECSS                = "text/css"
	MIMECSV                = "text/csv"
	MIMEHTML               = "text/html; charset=utf-8"
	MIMEText               = "text/plain; charset=utf-8"
	MIMEMarkdown           = "text/markdown; charset=utf-8"
	MIMEJavaScript         = "text/javascript"
	MIMEEventStream        = "text/event-stream"
	MIMEPNG                = "image/png"
	MIMESVG                = "image/svg+xml"
	MIMEJPEG               = "image/jpeg"
	MIMEWebP               = "image/webp"
	MIMEMultipartForm      = "multipart/form-data"
	MIMEFormUrlencoded     = "application/x-www-form-urlencoded"
	MIMEOctetStream        = "application/octet-stream"
	MIMEContentTypeNosniff = "nosniff"
)
