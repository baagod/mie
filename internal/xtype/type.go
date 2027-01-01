package xtype

import "reflect"

// Pair 表示通用键值对，用于替代各包内重复定义的双字段键/值小结构。
type Pair[K, V any] struct {
	Key K
	Val V
}

type KV = Pair[string, string]

func Is[A, B any]() bool {
	return reflect.TypeFor[A]() == reflect.TypeFor[B]()
}
