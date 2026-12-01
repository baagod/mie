package mie

// F 是显式格式响应：Send 用 Media 编码 Value，忽略 Accept。
// Media 必须在 Config.Codecs 里提供，否则 Send 报错。
type F[T any] struct {
	Media string
	Value T
}

func (f F[T]) format() (string, any) {
	return f.Media, f.Value
}
func (f *F[T]) isNil() bool { return f == nil }
