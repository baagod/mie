package mie

import "github.com/baagod/mie/internal/xslices"

type splitter interface {
	Split() (any, error)
	Media() string
	sealed()
}

// Result 同时携带响应数据、错误与显式媒体；零值即「零值数据 + 无错误 + 按 Accept 协商」。
type Result[T any] struct {
	data  T
	media string
	err   error
}

// With 同时设置数据与错误，用于接住 (T, error) 多返回值。
func (r *Result[T]) With(data T, err error) *Result[T] {
	if err = nilErr(err); r == nil {
		return &Result[T]{data: data, err: err}
	}
	r.data, r.err = data, err
	return r
}

// Data 设置数据，已有错误保持不变；传入 media 时同时声明显式媒体（只取第一个）。
func (r *Result[T]) Data(data T, media ...string) *Result[T] {
	if r == nil {
		return &Result[T]{data: data, media: xslices.First(media)}
	}
	if r.data = data; len(media) > 0 {
		r.media = media[0]
	}
	return r
}

// As 声明显式媒体：Send 用它编码，忽略 Accept。
func (r *Result[T]) As(media string) *Result[T] {
	if r == nil {
		return &Result[T]{media: media}
	}
	r.media = media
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

// Media 返回显式媒体；空串表示未声明，交给 Content-Type/Accept 协商。
// 值接收者让 Result[T] 值同样满足 splitter；nil 指针由 Send 的 isNil 守卫先拦下。
func (r Result[T]) Media() string { return r.media }

// Split 返回数据与错误；值接收者让 Result[T] 值满足 Send 里的 Split 断言。
func (r Result[T]) Split() (any, error) {
	return r.data, r.err
}
func (r *Result[T]) isNil() bool { return r == nil }
func (Result[T]) sealed()        {}
