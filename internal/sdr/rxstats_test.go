package sdr

import (
	"testing"
	"time"
)

func TestHistoryAggregate(t *testing.T) {
	var h History
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).UnixMilli()
	for i := 0; i < 18; i++ { // 3 minutes of 10 s points
		sig := -20.0
		h.Add(HistPoint{T: base + int64(i)*10000, Rate: float64(i), Count: i, SignalDBFS: &sig})
	}
	m := h.Minutes()
	if len(m) != 3 || m[0].T != base || m[0].Rate != 2.5 || m[0].Count != 5 || *m[0].SignalDBFS != -20 {
		t.Fatalf("%+v", m)
	}
	if f := h.TenSec(); len(f) != 18 || f[17].Rate != 17 {
		t.Fatalf("fine %d", len(f))
	}
}
