package mie

type formatter interface {
	format() (string, any)
	sealed()
}

type F[T any] struct {
	Media string
	Value T
}

func (f F[T]) format() (string, any) {
	return f.Media, f.Value
}
func (f *F[T]) isNil() bool { return f == nil }
func (f F[T]) sealed()      {}
