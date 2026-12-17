package xtype

import "testing"

func TestIs(t *testing.T) {
	type defined string
	type alias = string

	if !Is[string, string]() {
		t.Fatal("Is[string, string]() = false, want true")
	}
	if !Is[string, alias]() {
		t.Fatal("Is[string, alias]() = false, want true")
	}
	if Is[string, defined]() {
		t.Fatal("Is[string, defined]() = true, want false")
	}
	if Is[string, []byte]() {
		t.Fatal("Is[string, []byte]() = true, want false")
	}
	if Is[error, any]() {
		t.Fatal("Is[error, any]() = true, want false")
	}
}
