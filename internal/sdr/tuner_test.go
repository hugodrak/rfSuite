package sdr

import (
	"math/rand/v2"
	"testing"
)

func TestStuckPattern(t *testing.T) {
	b := make([]byte, 5*StuckPeriod)
	for i := range b {
		b[i] = byte(i % StuckPeriod * 7)
	}
	if !IsStuckPattern(b) {
		t.Fatal("repeating stream not detected")
	}
	r := rand.New(rand.NewPCG(1, 1))
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	if IsStuckPattern(b) {
		t.Fatal("noise flagged as stuck")
	}
}
