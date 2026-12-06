package mie

// Status499ClientClosedRequest 是客户端在响应完成前断开时记的状态码（nginx 的 499）。
// 由 finish 在请求已取消且未设置状态时补上，随 commit 写出。
const Status499ClientClosedRequest = 499

// 协议头名
const (
	HeaderVary                = "Vary"
	HeaderAccept              = "Accept"
	HeaderAcceptEncoding      = "Accept-Encoding"
	HeaderXRequestID          = "X-Request-Id"
	HeaderContentType         = "Content-Type"
	HeaderXContentTypeOptions = "X-Content-Type-Options"
	HeaderAllow               = "Allow"
	HeaderAuthorization       = "Authorization"
	HeaderCacheControl        = "Cache-Control"
	HeaderETag                = "ETag"
	HeaderLink                = "Link"
	HeaderLocation            = "Location"
	HeaderXForwardedFor       = "X-Forwarded-For"
	HeaderXRealIP             = "X-Real-IP"
)

// MIME 与选项值
const (
	MIMEAny                = "*/*"
	MIMEAppAny             = "application/*"
	MIMEXML                = "application/xml"
	MIMEJSON               = "application/json"
	MIMETOML               = "application/toml"
	MIMEYAML               = "application/yaml"
	MIMECBOR               = "application/cbor"
	MIMEBSON               = "application/bson"
	MIMEMsgpack            = "application/msgpack"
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
	MIMEFormURLEncoded     = "application/x-www-form-urlencoded"
	MIMEOctetStream        = "application/octet-stream"
	MIMEContentTypeNosniff = "nosniff"
)
