package atc

import (
	"testing"
)

func TestName833Mapping(t *testing.T) {
	for _, tc := range []struct {
		name    int64
		carrier int64
	}{
		{118_005_000, 118_000_000},
		{118_010_000, 118_008_333},
		{118_015_000, 118_016_667},
		{118_030_000, 118_025_000},
		{118_035_000, 118_033_333},
		{118_040_000, 118_041_667},
		{118_505_000, 118_500_000},
		{118_510_000, 118_508_333},
		{118_515_000, 118_516_667},
		{132_980_000, 132_975_000},
		{136_990_000, 136_991_667},
	} {
		c, ok := Carrier833(tc.name)
		if !ok || c != tc.carrier {
			t.Errorf("Carrier833(%d) = %d,%v want %d", tc.name, c, ok, tc.carrier)
		}
		n, ok := Name833(tc.carrier)
		if !ok || n != tc.name {
			t.Errorf("Name833(%d) = %d,%v want %d", tc.carrier, n, ok, tc.name)
		}
		ch := Chan{FreqHz: tc.carrier, SpacingKHz: Spacing833}
		if want := float64(tc.name) / 1e6; ch.Label() != formatMHz(want) {
			t.Errorf("label %s, want %s", ch.Label(), formatMHz(want))
		}
	}
	// B+20 and 25 kHz points are not 8.33 names
	for _, n := range []int64{118_020_000, 118_045_000, 118_000_000, 118_025_000, 118_507_000} {
		if _, ok := Carrier833(n); ok {
			t.Errorf("Carrier833(%d) accepted an invalid name", n)
		}
	}
}

func formatMHz(v float64) string { return Chan{FreqHz: int64(v*1e6 + 0.5), SpacingKHz: 25}.Label() }

func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		in      float64
		prefer  float64
		freq    int64
		spacing float64
		ok      bool
	}{
		{118_505_000, 0, 118_500_000, Spacing833, true}, // 8.33 name
		{118_500_000, 0, 118_500_000, Spacing25, true},  // 25 kHz point
		{118_500_000, Spacing833, 118_500_000, Spacing833, true},
		{118_508_333, 0, 118_508_333, Spacing833, true}, // true carrier
		{118_508_000, 0, 118_508_333, Spacing833, true}, // snapped
		{121_500_000, 0, 121_500_000, Spacing25, true},
		{121_499_990, 0, 121_500_000, Spacing25, true},
		{112_300_000, 0, 112_300_000, Spacing25, true}, // VOR band: no 8.33 names
		{243_000_000, 0, 243_000_000, Spacing25, true}, // UHF guard
		{100_000_000, 0, 0, 0, false},
		{150_000_000, 0, 0, 0, false},
	} {
		c, ok := Resolve(tc.in, tc.prefer)
		if ok != tc.ok || (ok && (c.FreqHz != tc.freq || c.SpacingKHz != tc.spacing)) {
			t.Errorf("Resolve(%.0f, %v) = %+v,%v want %d/%v,%v", tc.in, tc.prefer, c, ok, tc.freq, tc.spacing, tc.ok)
		}
	}
	if Clamp(100e6) != 108e6 || Clamp(140e6) != 137e6 || Clamp(200e6) != 225e6 || Clamp(500e6) != 400e6 || Clamp(121.5e6) != 121.5e6 {
		t.Error("Clamp")
	}
}

// The UI snaps to the 8.33 carrier grid and sends whole Hz.
func TestResolveRoundedGrid(t *testing.T) {
	for k := 0; k <= 2400; k++ { // 118.000 .. 138.000 in 25/3 kHz steps
		hz := float64(int64(118_000_000 + float64(k)*25000/3 + 0.5))
		if hz > vhfHi {
			break
		}
		c, ok := Resolve(hz, 0)
		want := Spacing833
		if k%3 == 0 {
			want = Spacing25
		}
		if !ok || c.FreqHz != int64(hz) || c.SpacingKHz != want {
			t.Fatalf("Resolve(%.0f) = %+v, want same carrier spacing %v", hz, c, want)
		}
		// round-trips through its label (8.33 name)
		if want == Spacing833 {
			n, _ := Name833(c.FreqHz)
			if c2, _ := Resolve(float64(n), 0); c2 != c {
				t.Fatalf("label %d -> %+v, want %+v", n, c2, c)
			}
		}
	}
}
