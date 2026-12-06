package mie

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPanicSourceReadsNeededLines(t *testing.T) {
	file := filepath.Join(t.TempDir(), "src.go")
	var b strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&b, "line%d\n", i)
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got := sourceLines(map[string][]byte{}, file, 5)
	want := []string{"line2", "line3", "line4", "line5", "line6", "line7", "line8"}
	if !slices.Equal(got, want) {
		t.Fatalf("source = %q, want %q", got, want)
	}
}

func TestPanicSourceCachesFilePerPanic(t *testing.T) {
	file := filepath.Join(t.TempDir(), "src.go")
	if err := os.WriteFile(file, []byte("a\nb\nc\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	files := map[string][]byte{}
	first := sourceLines(files, file, 2)
	if err := os.Remove(file); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	second := sourceLines(files, file, 2)
	if !slices.Equal(first, second) || len(second) == 0 {
		t.Fatalf("缓存失效：first=%q second=%q", first, second)
	}
}

func TestPanicSourceSkipsMissingAndLargeFiles(t *testing.T) {
	files := map[string][]byte{}
	if got := sourceLines(files, filepath.Join(t.TempDir(), "missing.go"), 1); got != nil {
		t.Fatalf("missing source = %q, want nil", got)
	}

	big := filepath.Join(t.TempDir(), "big.go")
	if err := os.WriteFile(big, bytes.Repeat([]byte("x\n"), maxSourceFile/2+10), 0o600); err != nil {
		t.Fatalf("WriteFile big: %v", err)
	}
	if got := sourceLines(files, big, 1); got != nil {
		t.Fatalf("large source = %q, want nil", got)
	}
}

func TestPanicSourceDisplayFile(t *testing.T) {
	wd := t.TempDir()
	got := displayFile(wd, filepath.Join(wd, "a", "b.go"))
	want := filepath.Join("a", "b.go")
	if got != want {
		t.Fatalf("displayFile = %q, want %q", got, want)
	}
}
