//go:build preview

package main

import "testing"

func TestConfiguredSeedCanReproduce(t *testing.T) {
	got, err := chooseSeed("42")
	if err != nil || got != 42 {
		t.Fatalf("seed = %d, error %v, want 42", got, err)
	}
	if _, err := chooseSeed("invalid"); err == nil {
		t.Fatal("accepted an invalid seed")
	}
}
