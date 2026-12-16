package mie

import (
	"errors"
	"net/http"
)

// Error 让 handler 返回指定 HTTP 状态码的错误。
// Text 会原样写给客户端；err 为内部根因，未导出，不参与编解码序列化。
type Error struct {
	Status int
	Text   string
	err    error
}

// Error 实现 error 接口，仅返回对外文案 Text。
func (e *Error) Error() string { return e.Text }

// Unwrap 返回包装的底层错误，供标准库 errors.Is 与 errors.AsType 穿透。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

// Is 判断目标是否为同状态码与文案的 *Error；目标自身含根因时，要求根因也匹配。
func (e *Error) Is(target error) bool {
	//goland:noinspection GoTypeAssertionOnErrors
	t, ok := target.(*Error)
	if !ok || e == nil || t == nil {
		return false
	}
	return e.Status == t.Status && e.Text == t.Text && (t.err == nil || errors.Is(e.err, t.err))
}

// Wrap 挂载底层根因并返回新 *Error；不修改原实例，原实例已有根因时会被替换。
func (e *Error) Wrap(err error) *Error {
	if e == nil {
		return nil
	}
	//goland:noinspection GoDirectComparisonOfErrors
	if err = nilErr(err); err == nil || err == e {
		return e
	}
	return &Error{Status: e.Status, Text: e.Text, err: err}
}

// NewError 构造 Error；省略 text 时用 http.StatusText(code)。
func NewError(code int, text ...string) *Error {
	if len(text) > 0 {
		return &Error{Status: code, Text: text[0]}
	}
	return &Error{Status: code, Text: http.StatusText(code)}
}

// unwrapCause 递归剥离错误树中所有带根因的 *Error 壳，返回最底层根因；
// 第二个返回值表示树中至少剥离过一层 *Error。
func unwrapCause(err error) (error, bool) {
	switch e := err.(type) {
	case *Error:
		if e != nil && e.err != nil {
			c, _ := unwrapCause(e.err)
			return c, true
		}
	case interface{ Unwrap() []error }:
		subs := e.Unwrap()
		var out []error
		for i, sub := range subs {
			c, hit := unwrapCause(sub)
			if hit && out == nil {
				out = make([]error, len(subs))
				copy(out, subs[:i])
			}
			if out != nil {
				out[i] = c
			}
		}
		if out != nil {
			return errors.Join(out...), true
		}
	case interface{ Unwrap() error }:
		if c, ok := unwrapCause(e.Unwrap()); ok {
			return c, true
		}
	}
	return err, false
}

// Status* 是各 HTTP 状态码的 Error 快捷构造；text 省略时用 http.StatusText(code)，
// 传了则原样写给客户端。需要非标准状态码时直接用 NewError。

func Status200OK(text ...string) *Error       { return NewError(http.StatusOK, text...) }
func Status201Created(text ...string) *Error  { return NewError(http.StatusCreated, text...) }
func Status202Accepted(text ...string) *Error { return NewError(http.StatusAccepted, text...) }
func Status203NonAuthoritativeInfo(text ...string) *Error {
	return NewError(http.StatusNonAuthoritativeInfo, text...)
}
func Status204NoContent(text ...string) *Error    { return NewError(http.StatusNoContent, text...) }
func Status205ResetContent(text ...string) *Error { return NewError(http.StatusResetContent, text...) }
func Status206PartialContent(text ...string) *Error {
	return NewError(http.StatusPartialContent, text...)
}
func Status207MultiStatus(text ...string) *Error { return NewError(http.StatusMultiStatus, text...) }
func Status208AlreadyReported(text ...string) *Error {
	return NewError(http.StatusAlreadyReported, text...)
}
func Status226IMUsed(text ...string) *Error { return NewError(http.StatusIMUsed, text...) }

func Status300MultipleChoices(text ...string) *Error {
	return NewError(http.StatusMultipleChoices, text...)
}
func Status301MovedPermanently(text ...string) *Error {
	return NewError(http.StatusMovedPermanently, text...)
}
func Status302Found(text ...string) *Error       { return NewError(http.StatusFound, text...) }
func Status303SeeOther(text ...string) *Error    { return NewError(http.StatusSeeOther, text...) }
func Status304NotModified(text ...string) *Error { return NewError(http.StatusNotModified, text...) }
func Status305UseProxy(text ...string) *Error    { return NewError(http.StatusUseProxy, text...) }
func Status307TemporaryRedirect(text ...string) *Error {
	return NewError(http.StatusTemporaryRedirect, text...)
}
func Status308PermanentRedirect(text ...string) *Error {
	return NewError(http.StatusPermanentRedirect, text...)
}

func Status400BadRequest(text ...string) *Error   { return NewError(http.StatusBadRequest, text...) }
func Status401Unauthorized(text ...string) *Error { return NewError(http.StatusUnauthorized, text...) }
func Status402PaymentRequired(text ...string) *Error {
	return NewError(http.StatusPaymentRequired, text...)
}
func Status403Forbidden(text ...string) *Error { return NewError(http.StatusForbidden, text...) }
func Status404NotFound(text ...string) *Error  { return NewError(http.StatusNotFound, text...) }
func Status405MethodNotAllowed(text ...string) *Error {
	return NewError(http.StatusMethodNotAllowed, text...)
}
func Status406NotAcceptable(text ...string) *Error {
	return NewError(http.StatusNotAcceptable, text...)
}
func Status407ProxyAuthRequired(text ...string) *Error {
	return NewError(http.StatusProxyAuthRequired, text...)
}
func Status408RequestTimeout(text ...string) *Error {
	return NewError(http.StatusRequestTimeout, text...)
}
func Status409Conflict(text ...string) *Error { return NewError(http.StatusConflict, text...) }
func Status410Gone(text ...string) *Error     { return NewError(http.StatusGone, text...) }
func Status411LengthRequired(text ...string) *Error {
	return NewError(http.StatusLengthRequired, text...)
}
func Status412PreconditionFailed(text ...string) *Error {
	return NewError(http.StatusPreconditionFailed, text...)
}

func Status413RequestEntityTooLarge(text ...string) *Error {
	return NewError(http.StatusRequestEntityTooLarge, text...)
}

func Status414RequestURITooLong(text ...string) *Error {
	return NewError(http.StatusRequestURITooLong, text...)
}
func Status415UnsupportedMediaType(text ...string) *Error {
	return NewError(http.StatusUnsupportedMediaType, text...)
}

func Status416RequestedRangeNotSatisfiable(text ...string) *Error {
	return NewError(http.StatusRequestedRangeNotSatisfiable, text...)
}

func Status417ExpectationFailed(text ...string) *Error {
	return NewError(http.StatusExpectationFailed, text...)
}
func Status418Teapot(text ...string) *Error { return NewError(http.StatusTeapot, text...) }
func Status421MisdirectedRequest(text ...string) *Error {
	return NewError(http.StatusMisdirectedRequest, text...)
}
func Status422UnprocessableEntity(text ...string) *Error {
	return NewError(http.StatusUnprocessableEntity, text...)
}
func Status423Locked(text ...string) *Error { return NewError(http.StatusLocked, text...) }
func Status424FailedDependency(text ...string) *Error {
	return NewError(http.StatusFailedDependency, text...)
}
func Status425TooEarly(text ...string) *Error { return NewError(http.StatusTooEarly, text...) }
func Status426UpgradeRequired(text ...string) *Error {
	return NewError(http.StatusUpgradeRequired, text...)
}
func Status428PreconditionRequired(text ...string) *Error {
	return NewError(http.StatusPreconditionRequired, text...)
}
func Status429TooManyRequests(text ...string) *Error {
	return NewError(http.StatusTooManyRequests, text...)
}

func Status431RequestHeaderFieldsTooLarge(text ...string) *Error {
	return NewError(http.StatusRequestHeaderFieldsTooLarge, text...)
}

func Status451UnavailableForLegalReasons(text ...string) *Error {
	return NewError(http.StatusUnavailableForLegalReasons, text...)
}

func Status500InternalServerError(text ...string) *Error {
	return NewError(http.StatusInternalServerError, text...)
}
func Status501NotImplemented(text ...string) *Error {
	return NewError(http.StatusNotImplemented, text...)
}
func Status502BadGateway(text ...string) *Error { return NewError(http.StatusBadGateway, text...) }
func Status503ServiceUnavailable(text ...string) *Error {
	return NewError(http.StatusServiceUnavailable, text...)
}
func Status504GatewayTimeout(text ...string) *Error {
	return NewError(http.StatusGatewayTimeout, text...)
}

func Status505HTTPVersionNotSupported(text ...string) *Error {
	return NewError(http.StatusHTTPVersionNotSupported, text...)
}

func Status506VariantAlsoNegotiates(text ...string) *Error {
	return NewError(http.StatusVariantAlsoNegotiates, text...)
}

func Status507InsufficientStorage(text ...string) *Error {
	return NewError(http.StatusInsufficientStorage, text...)
}
func Status508LoopDetected(text ...string) *Error { return NewError(http.StatusLoopDetected, text...) }
func Status510NotExtended(text ...string) *Error  { return NewError(http.StatusNotExtended, text...) }

func Status511NetworkAuthenticationRequired(text ...string) *Error {
	return NewError(http.StatusNetworkAuthenticationRequired, text...)
}
