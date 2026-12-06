package mie

// Status499ClientClosedRequest 是客户端在响应完成前断开时记的状态码（nginx 的 499）。
// 由 finish 在请求已取消且未设置状态时补上，随 commit 写出。
const Status499ClientClosedRequest = 499

// 协议头名
const (
	// 认证与授权
	HeaderAuthorization      = "Authorization"
	HeaderWWWAuthenticate    = "Www-Authenticate"
	HeaderProxyAuthenticate  = "Proxy-Authenticate"
	HeaderProxyAuthorization = "Proxy-Authorization"

	// 缓存
	HeaderAge           = "Age"
	HeaderPragma        = "Pragma"
	HeaderExpires       = "Expires"
	HeaderWarning       = "Warning"
	HeaderCacheControl  = "Cache-Control"
	HeaderClearSiteData = "Clear-Site-Data"

	// 条件请求
	HeaderETag              = "Etag"
	HeaderVary              = "Vary"
	HeaderIfMatch           = "If-Match"
	HeaderIfNoneMatch       = "If-None-Match"
	HeaderLastModified      = "Last-Modified"
	HeaderIfModifiedSince   = "If-Modified-Since"
	HeaderIfUnmodifiedSince = "If-Unmodified-Since"

	// 内容协商
	HeaderAccept         = "Accept"
	HeaderAcceptPatch    = "Accept-Patch"
	HeaderAcceptCharset  = "Accept-Charset"
	HeaderAcceptEncoding = "Accept-Encoding"
	HeaderAcceptLanguage = "Accept-Language"

	// 消息体信息
	HeaderContentType        = "Content-Type"
	HeaderContentLength      = "Content-Length"
	HeaderContentEncoding    = "Content-Encoding"
	HeaderContentLanguage    = "Content-Language"
	HeaderContentLocation    = "Content-Location"
	HeaderContentDisposition = "Content-Disposition"

	// 范围请求
	HeaderRange        = "Range"
	HeaderIfRange      = "If-Range"
	HeaderAcceptRanges = "Accept-Ranges"
	HeaderContentRange = "Content-Range"

	// 连接与传输
	HeaderTE               = "Te"
	HeaderTrailer          = "Trailer"
	HeaderUpgrade          = "Upgrade"
	HeaderKeepAlive        = "Keep-Alive"
	HeaderConnection       = "Connection"
	HeaderTransferEncoding = "Transfer-Encoding"

	// Cookie
	HeaderCookie     = "Cookie"
	HeaderSetCookie  = "Set-Cookie"
	HeaderSetCookie2 = "Set-Cookie2"

	// CORS 与跨域
	HeaderOrigin                             = "Origin"
	HeaderTimingAllowOrigin                  = "Timing-Allow-Origin"
	HeaderAccessControlMaxAge                = "Access-Control-Max-Age"
	HeaderAccessControlAllowOrigin           = "Access-Control-Allow-Origin"
	HeaderAccessControlAllowHeaders          = "Access-Control-Allow-Headers"
	HeaderAccessControlAllowMethods          = "Access-Control-Allow-Methods"
	HeaderCrossOriginResourcePolicy          = "Cross-Origin-Resource-Policy"
	HeaderAccessControlExposeHeaders         = "Access-Control-Expose-Headers"
	HeaderAccessControlRequestMethod         = "Access-Control-Request-Method"
	HeaderAccessControlRequestHeaders        = "Access-Control-Request-Headers"
	HeaderAccessControlAllowCredentials      = "Access-Control-Allow-Credentials"
	HeaderXPermittedCrossDomainPolicies      = "X-Permitted-Cross-Domain-Policies"
	HeaderAccessControlAllowPrivateNetwork   = "Access-Control-Allow-Private-Network"
	HeaderAccessControlRequestPrivateNetwork = "Access-Control-Request-Private-Network"

	// 代理与转发
	HeaderVia                = "Via"
	HeaderXRealIP            = "X-Real-Ip"
	HeaderForwarded          = "Forwarded"
	HeaderXUrlScheme         = "X-Url-Scheme"
	HeaderXForwardedFor      = "X-Forwarded-For"
	HeaderXForwardedSsl      = "X-Forwarded-Ssl"
	HeaderXForwardedHost     = "X-Forwarded-Host"
	HeaderXForwardedProto    = "X-Forwarded-Proto"
	HeaderXForwardedProtocol = "X-Forwarded-Protocol"

	// 请求上下文与控制
	HeaderFrom           = "From"
	HeaderHost           = "Host"
	HeaderLink           = "Link"
	HeaderAllow          = "Allow"
	HeaderExpect         = "Expect"
	HeaderServer         = "Server"
	HeaderReferer        = "Referer"
	HeaderLocation       = "Location"
	HeaderUserAgent      = "User-Agent"
	HeaderRetryAfter     = "Retry-After"
	HeaderMaxForwards    = "Max-Forwards"
	HeaderReferrerPolicy = "Referrer-Policy"

	// 客户端提示（Client Hints）
	HeaderDPR              = "Dpr"
	HeaderWidth            = "Width"
	HeaderAcceptCH         = "Accept-Ch"
	HeaderSaveData         = "Save-Data"
	HeaderEarlyData        = "Early-Data"
	HeaderContentDPR       = "Content-Dpr"
	HeaderViewportWidth    = "Viewport-Width"
	HeaderAcceptCHLifetime = "Accept-Ch-Lifetime"

	// 安全与隐私
	HeaderTk                              = "Tk"
	HeaderDNT                             = "Dnt"
	HeaderExpectCT                        = "Expect-Ct"
	HeaderSecFetchSite                    = "Sec-Fetch-Site"
	HeaderPublicKeyPins                   = "Public-Key-Pins"
	HeaderXFrameOptions                   = "X-Frame-Options"
	HeaderXXSSProtection                  = "X-Xss-Protection"
	HeaderXDownloadOptions                = "X-Download-Options"
	HeaderPermissionsPolicy               = "Permissions-Policy"
	HeaderXContentTypeOptions             = "X-Content-Type-Options"
	HeaderXDNSPrefetchControl             = "X-Dns-Prefetch-Control"
	HeaderContentSecurityPolicy           = "Content-Security-Policy"
	HeaderStrictTransportSecurity         = "Strict-Transport-Security"
	HeaderUpgradeInsecureRequests         = "Upgrade-Insecure-Requests"
	HeaderPublicKeyPinsReportOnly         = "Public-Key-Pins-Report-Only"
	HeaderContentSecurityPolicyReportOnly = "Content-Security-Policy-Report-Only"

	// WebSocket
	HeaderSecWebSocketKey        = "Sec-Websocket-Key"
	HeaderSecWebSocketAccept     = "Sec-Websocket-Accept"
	HeaderSecWebSocketVersion    = "Sec-Websocket-Version"
	HeaderSecWebSocketProtocol   = "Sec-Websocket-Protocol"
	HeaderSecWebSocketExtensions = "Sec-Websocket-Extensions"

	// 观测、事件与签名
	HeaderNEL             = "Nel"
	HeaderPingTo          = "Ping-To"
	HeaderPingFrom        = "Ping-From"
	HeaderReportTo        = "Report-To"
	HeaderSignature       = "Signature"
	HeaderSourceMap       = "Sourcemap"
	HeaderXRequestID      = "X-Request-Id"
	HeaderLastEventID     = "Last-Event-Id"
	HeaderServerTiming    = "Server-Timing"
	HeaderSignedHeaders   = "Signed-Headers"
	HeaderXResponseTime   = "X-Response-Time"
	HeaderAcceptSignature = "Accept-Signature"

	// 其他与扩展
	HeaderDate             = "Date"
	HeaderIndex            = "Index"
	HeaderAltSvc           = "Alt-Svc"
	HeaderXPingback        = "X-Pingback"
	HeaderPushPolicy       = "Push-Policy"
	HeaderXPoweredBy       = "X-Powered-By"
	HeaderXRobotsTag       = "X-Robots-Tag"
	HeaderXUACompatible    = "X-Ua-Compatible"
	HeaderXRequestedWith   = "X-Requested-With"
	HeaderLargeAllocation  = "Large-Allocation"
	HeaderAcceptPushPolicy = "Accept-Push-Policy"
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
