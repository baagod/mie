package xsync

import (
	"errors"
	"sync"
	"testing"
)

func TestMapLoadAndLoadOrStore(t *testing.T) {
	var m Map[string, *int]

	if v, ok := m.Load("missing"); ok || v != nil {
		t.Fatalf("Load(missing) = (%v, %v), want (nil, false)", v, ok)
	}

	x := 42
	if got, loaded := m.LoadOrStore("a", &x); loaded || got != &x {
		t.Fatalf("LoadOrStore(a) = (%v, %v), want (%p, false)", got, loaded, &x)
	}

	y := 99
	if got, loaded := m.LoadOrStore("a", &y); !loaded || got != &x {
		t.Fatalf("LoadOrStore(a existing) = (%v, %v), want (%p, true)", got, loaded, &x)
	}

	if got, ok := m.Load("a"); !ok || got != &x {
		t.Fatalf("Load(a) = (%v, %v), want (%p, true)", got, ok, &x)
	}

	if got, loaded := m.LoadOrStore("nilptr", nil); loaded || got != nil {
		t.Fatalf("LoadOrStore(nilptr) = (%v, %v), want (nil, false)", got, loaded)
	}
	if got, ok := m.Load("nilptr"); !ok || got != nil {
		t.Fatalf("Load(nilptr) = (%v, %v), want (nil, true)", got, ok)
	}
}

func TestMapNilInterfaceValue(t *testing.T) {
	var errMap Map[string, error]

	if got, loaded := errMap.LoadOrStore("k", nil); loaded || got != nil {
		t.Fatalf("LoadOrStore(nil error) = (%v, %v), want (nil, false)", got, loaded)
	}
	if got, ok := errMap.Load("k"); !ok || got != nil {
		t.Fatalf("Load(nil error) = (%v, %v), want (nil, true)", got, ok)
	}

	sentinel := errors.New("boom")
	if got, loaded := errMap.LoadOrStore("k", sentinel); !loaded || got != nil {
		t.Fatalf("LoadOrStore(existing nil error) = (%v, %v), want (nil, true)", got, loaded)
	}

	var anyMap Map[string, any]
	if got, loaded := anyMap.LoadOrStore("k", nil); loaded || got != nil {
		t.Fatalf("LoadOrStore(nil any) = (%v, %v), want (nil, false)", got, loaded)
	}
	if got, ok := anyMap.Load("k"); !ok || got != nil {
		t.Fatalf("Load(nil any) = (%v, %v), want (nil, true)", got, ok)
	}
}

func TestMapConcurrentLoadOrStore(t *testing.T) {
	var m Map[string, int]
	var wg sync.WaitGroup

	const n = 32
	results := make([]int, n)
	loadedFlags := make([]bool, n)

	for i := range n {
		wg.Go(func() {
			results[i], loadedFlags[i] = m.LoadOrStore("shared", i)
		})
	}
	wg.Wait()

	stored, ok := m.Load("shared")
	if !ok {
		t.Fatal("Load(shared) = false, want true")
	}
	winners := 0
	for i := range n {
		if results[i] != stored {
			t.Fatalf("goroutine %d got %d, want %d", i, results[i], stored)
		}
		if !loadedFlags[i] {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("winners = %d, want 1", winners)
	}
}
