package xsync

import "sync"

type Map[K comparable, V any] struct {
	m sync.Map
}

func (m *Map[K, V]) Load(k K) (v V, ok bool) {
	a, ok := m.m.Load(k)
	v, _ = a.(V)
	return
}

func (m *Map[K, V]) LoadOrStore(k K, v V) (actual V, loaded bool) {
	a, loaded := m.m.LoadOrStore(k, v)
	actual, _ = a.(V)
	return
}
