package xtype

import "reflect"

// KV 表示通用键值对，用于替代各包内重复定义的双字段键/值小结构。
type KV[K, V any] struct {
	Key K
	Val V
}

type StrKV = KV[string, string]

func Is[A, B any]() bool {
	return reflect.TypeFor[A]() == reflect.TypeFor[B]()
}
