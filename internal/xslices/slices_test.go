package xslices

import "testing"

func TestFirst(t *testing.T) {
	type custom []string

	if got := First[[]int](nil); got != 0 {
		t.Fatalf("First(nil) = %d, want 0", got)
	}
	if got := First([]int{}); got != 0 {
		t.Fatalf("First(empty) = %d, want 0", got)
	}
	if got := First([]int{42}); got != 42 {
		t.Fatalf("First([42]) = %d, want 42", got)
	}
	if got := First([]int{3, 7}); got != 3 {
		t.Fatalf("First([3,7]) = %d, want 3", got)
	}
	if got := First[custom](nil); got != "" {
		t.Fatalf("First(custom nil) = %q, want empty", got)
	}
	if got := First(custom{"a", "b"}); got != "a" {
		t.Fatalf("First(custom) = %q, want %q", got, "a")
	}
}
