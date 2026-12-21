package atc

import (
	"math"
	"testing"
)

func mk(fs ...int64) []Chan {
	var out []Chan
	for _, f := range fs {
		sp := Spacing25
		if f%25_000 != 0 {
			sp = Spacing833
		}
		out = append(out, Chan{FreqHz: f, SpacingKHz: sp})
	}
	return out
}

func TestBestWindow(t *testing.T) {
	// five channels in 118.25..119.41 plus two near 121.5 and one at 125:
	// the 118-119 cluster wins
	chs := mk(118_250_000, 118_500_000, 118_725_000, 119_166_667, 119_408_333, 121_500_000, 121_700_000, 125_000_000)
	w := bestWindow(chs, IQRate)
	if len(w.Idx) != 5 {
		t.Fatalf("covers %d channels, want 5: %+v", len(w.Idx), w)
	}
	for _, i := range w.Idx {
		if !fits(chs[i], w.Center, IQRate, dcGuard) {
			t.Fatalf("channel %d doesn't fit centre %d", chs[i].FreqHz, w.Center)
		}
		if chs[i].FreqHz > 120_000_000 {
			t.Fatalf("picked %d", chs[i].FreqHz)
		}
	}
	// single channel: centred off DC by at least 50 kHz
	w = bestWindow(mk(121_500_000), IQRate)
	if d := math.Abs(float64(w.Center - 121_500_000)); d < 50_000 || len(w.Idx) != 1 {
		t.Fatalf("single channel centre %d (|d| %.0f)", w.Center, d)
	}
	// channel exactly in the middle of a pair: centre nudged off it
	trio := mk(119_000_000, 119_500_000, 120_000_000)
	w = bestWindow(trio, IQRate)
	if len(w.Idx) != 3 {
		t.Fatalf("pair+middle: %+v", w)
	}
	for _, i := range w.Idx {
		if !fits(trio[i], w.Center, IQRate, dcGuard) {
			t.Fatalf("DC guard violated: centre %d", w.Center)
		}
	}
	// the window span limit: 118.0 and 120.1 can't share a 2.016 MHz window
	if w := bestWindow(mk(118_000_000, 120_100_000), IQRate); len(w.Idx) != 1 {
		t.Fatalf("2.1 MHz apart in one window: %+v", w)
	}
}

func TestScanWindows(t *testing.T) {
	chs := mk(118_250_000, 118_500_000, 119_408_333, 121_500_000, 121_700_000, 127_000_000, 132_000_000, 132_500_000)
	ws := scanWindows(chs, IQRate)
	if len(ws) != 4 {
		t.Fatalf("%d windows, want 4: %+v", len(ws), ws)
	}
	seen := map[int]bool{}
	for _, w := range ws {
		for _, i := range w.Idx {
			if seen[i] {
				t.Fatalf("channel %d in two windows", i)
			}
			seen[i] = true
			if !fits(chs[i], w.Center, IQRate, 0) {
				t.Fatalf("channel %d outside window %d", chs[i].FreqHz, w.Center)
			}
		}
	}
	if len(seen) != len(chs) {
		t.Fatalf("covered %d of %d", len(seen), len(chs))
	}
}
