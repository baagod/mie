package mie

// Result 同时携带响应数据与错误；零值即 “零值数据 + 无错误”。
type Result[T any] struct {
	data T
	err  error
}

// With 同时设置数据与错误，用于接住 (T, error) 多返回值。
func (r *Result[T]) With(data T, err error) *Result[T] {
	if err = nilErr(err); r == nil {
		return &Result[T]{data, err}
	}
	r.data, r.err = data, err
	return r
}

// Data 只设置数据，已有错误保持不变。
func (r *Result[T]) Data(data T) *Result[T] {
	if r == nil {
		return &Result[T]{data: data}
	}
	r.data = data
	return r
}

// Error 只设置错误，已有数据保持不变。
func (r *Result[T]) Error(err error) *Result[T] {
	if err = nilErr(err); r == nil {
		return &Result[T]{err: err}
	}
	r.err = err
	return r
}

// Err 返回携带的错误
func (r *Result[T]) Err() error {
	if r == nil {
		return nil
	}
	return r.err
}

// Split 返回数据与错误；值接收者让 Result[T] 值满足 Send 的拆包接口。
func (r Result[T]) Split() (any, error) {
	return r.data, r.err
}

// isNil 让 Send 在拆包前认出零值指针；未导出，只有本包类型能实现。
func (r *Result[T]) isNil() bool {
	return r == nil
}
