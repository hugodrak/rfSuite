package atc

import (
	"math"
	"testing"
)

// run feeds levels (one per 10 ms block) and returns open/close block indices.
func runSq(s *squelch, levels []float64, cap float64) (opens, closes []int) {
	for i, l := range levels {
		o, c := s.step(l, cap, 0.01, int64(i*10))
		if o {
			opens = append(opens, i)
		}
		if c {
			closes = append(closes, i)
		}
	}
	return
}

func repeat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func cat(parts ...[]float64) []float64 {
	var out []float64
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestSquelchHysteresisAndHang(t *testing.T) {
	var s squelch
	// 1 s noise at -80, then 2 s at -70 (+10 dB: opens), then 1 s at
	// -75.5 (+4.5: below open, but... below close (+6) -> hang), then noise
	lv := cat(repeat(-80, 100), repeat(-70, 200), repeat(-73, 100), repeat(-80, 300))
	opens, closes := runSq(&s, lv, math.NaN())
	if len(opens) != 1 || opens[0] != 101 {
		t.Fatalf("opens %v, want [101] (2 blocks above threshold)", opens)
	}
	// -73 is +7 dB: above the close threshold (+6) -> stays open, last
	// active at block 399; closes 1.5 s later
	if len(closes) != 1 || closes[0] < 399+150 || closes[0] > 399+152 {
		t.Fatalf("closes %v, want ~%d", closes, 399+151)
	}
	if s.last != 3990 || s.since != 1000 {
		t.Fatalf("since %d last %d", s.since, s.last)
	}

	// a level between close and open thresholds never opens a closed squelch
	var s2 squelch
	opens, _ = runSq(&s2, cat(repeat(-80, 100), repeat(-72.5, 300)), math.NaN())
	if len(opens) != 0 {
		t.Fatalf("opened at +7.5 dB (below +9 open threshold): %v", opens)
	}

	// single-block spikes don't open
	var s3 squelch
	spiky := repeat(-80, 300)
	for i := 120; i < 300; i += 7 {
		spiky[i] = -60
	}
	if opens, _ = runSq(&s3, spiky, math.NaN()); len(opens) != 0 {
		t.Fatalf("opened on single-block spikes: %v", opens)
	}

	// manual threshold: open at -60, close below -63
	m := -60.0
	s4 := squelch{manual: &m}
	opens, closes = runSq(&s4, cat(repeat(-80, 50), repeat(-59, 100), repeat(-62, 100), repeat(-64, 200)), math.NaN())
	if len(opens) != 1 || len(closes) != 1 || closes[0] < 249+150 || closes[0] > 249+152 {
		t.Fatalf("manual: opens %v closes %v", opens, closes)
	}
}

func TestSquelchNoiseCap(t *testing.T) {
	// a carrier present from the start is learned as noise without a cap,
	// but the wideband cap pulls the floor down so it opens
	var s squelch
	opens, _ := runSq(&s, repeat(-50, 200), math.NaN())
	if len(opens) != 0 {
		t.Fatal("opened without reference")
	}
	opens, _ = runSq(&s, repeat(-50, 50), -75)
	if len(opens) != 1 {
		t.Fatalf("continuous carrier with cap: opens %v noise %.1f", opens, s.noise)
	}
	// noise follows a gain decrease quickly
	var s2 squelch
	runSq(&s2, repeat(-70, 100), math.NaN())
	runSq(&s2, repeat(-76, 300), math.NaN())
	if math.Abs(s2.noise+76) > 0.5 {
		t.Fatalf("noise %.1f after 3 s at -76", s2.noise)
	}
}
