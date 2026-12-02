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

// MIME 与选项值；text 族带 UTF8 的常量用于响应头，不带的是类型本身。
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
	MIMETextCSS            = "text/css"
	MIMETextCSV            = "text/csv"
	MIMEImagePNG           = "image/png"
	MIMEImageSVG           = "image/svg+xml"
	MIMEImageJPEG          = "image/jpeg"
	MIMEImageWebP          = "image/webp"
	MIMETextHTML           = "text/html"
	MIMETextPlain          = "text/plain"
	MIMETextHTMLUTF8       = MIMETextHTML + "; charset=utf-8"
	MIMETextPlainUTF8      = MIMETextPlain + "; charset=utf-8"
	MIMETextJavaScript     = "text/javascript"
	MIMETextEventStream    = "text/event-stream"
	MIMEMarkdown           = "text/markdown; charset=utf-8"
	MIMEMultipartForm      = "multipart/form-data"
	MIMEFormUrlencoded     = "application/x-www-form-urlencoded"
	MIMEOctetStream        = "application/octet-stream"
	MIMEContentTypeNosniff = "nosniff"
)
