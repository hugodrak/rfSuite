package fm

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

func TestDeemphasisResponse(t *testing.T) {
	// 50 µs: corner at 3183 Hz (-3 dB), ~-10 dB at 10 kHz, ~0 dB at 100 Hz
	for _, c := range []struct{ f, want, tol float64 }{
		{100, 0, 0.1}, {3183, -3.0, 0.3}, {10000, -10.4, 1.0},
	} {
		d := newDeemph(50e-6, AudioRate)
		var peak float64
		n := AudioRate // 1 s
		for i := range n {
			y := d.step(float32(math.Sin(2 * math.Pi * c.f * float64(i) / AudioRate)))
			if i > n/2 {
				peak = math.Max(peak, math.Abs(float64(y)))
			}
		}
		got := 20 * math.Log10(peak)
		if math.Abs(got-c.want) > c.tol {
			t.Errorf("%v Hz: %.2f dB, want %.1f±%.1f", c.f, got, c.want, c.tol)
		}
	}
}

func TestPilotPLLLock(t *testing.T) {
	// MPX: pilot (9%, arbitrary phase, +3 Hz off) + loud audio + noise
	r := rand.New(rand.NewPCG(3, 4))
	var p pilotPLL
	p.reset()
	ph := 1.234
	var errSum float64
	var errN int
	for i := range 2 * MPXRate {
		tp := 2*math.Pi*19003*float64(i)/MPXRate + ph
		x := 0.09*math.Sin(tp) + 0.6*math.Sin(2*math.Pi*1000*float64(i)/MPXRate) + 0.05*r.NormFloat64()
		if i > MPXRate { // after 1 s, measure phase error (θ used for this sample)
			e := math.Remainder(p.theta-tp, 2*math.Pi)
			errSum += e * e
			errN++
		}
		p.step(float32(x))
	}
	rms := math.Sqrt(errSum / float64(errN))
	if rms > 0.05 {
		t.Fatalf("PLL phase error rms %.3f rad", rms)
	}
	if amp := 2 * p.iLP; math.Abs(amp-0.09) > 0.01 {
		t.Fatalf("pilot amplitude %.3f, want 0.09", amp)
	}
}

func TestFIRDecimMatchesDirect(t *testing.T) {
	taps := kaiserLowpass(31, 10_000, 100_000, 60)
	in := make([]float32, 1000)
	for i := range in {
		in[i] = float32(math.Sin(float64(i) * 0.37))
	}
	f := newFIRDecim(taps, 3)
	var out []float32
	for i := 0; i < len(in); i += 77 { // odd chunking
		out = f.process(in[i:min(len(in), i+77)], out)
	}
	// direct: output k covers padded input [3k, 3k+31)
	pad := append(make([]float32, len(taps)-1), in...)
	for k := range out {
		var s float32
		for j := range taps {
			s += taps[j] * pad[3*k+j]
		}
		if math.Abs(float64(s-out[k])) > 1e-5 {
			t.Fatalf("out[%d] = %v, want %v", k, out[k], s)
		}
	}
}

func TestRDSSyndromeAndSync(t *testing.T) {
	// a valid block's syndrome is its offset word
	for off := range offsetWords {
		for _, data := range []uint16{0, 0xE001, 0xFFFF, 0x1234} {
			if s := rdsSyndrome(rdsBlock(data, off)); s != offsetWords[off] {
				t.Fatalf("syndrome %03X, want %03X", s, offsetWords[off])
			}
		}
	}
	// every single-bit error is correctable (unique syndromes)
	seen := map[uint16]bool{}
	for i := range 26 {
		s := rdsSyndrome(1 << i)
		if s == 0 || seen[s] {
			t.Fatalf("bit %d syndrome %03X not unique", i, s)
		}
		seen[s] = true
	}

	// sync on a bit stream starting mid-block, with one corrupted bit
	enc := &rdsEncoder{PI: 0xE123, PTY: 1, PS: "SYNCTEST", RT: "Hello RDS", now: time.Now}
	var groups int
	var lastPI uint16
	s := rdsSync{onGroup: func(g [4]uint16, ok [4]bool, _ bool) {
		groups++
		if ok[0] {
			lastPI = g[0]
		}
	}}
	for range 13 { // garbage prefix
		s.push(1)
	}
	for i := range 26 * 4 * 20 {
		b := enc.nextBit()
		if i == 26*4*10+5 {
			b ^= 1
		}
		s.push(b)
	}
	if !s.synced || groups < 17 || lastPI != 0xE123 {
		t.Fatalf("synced=%v groups=%d pi=%04X", s.synced, groups, lastPI)
	}
	if s.corrected != 1 {
		t.Fatalf("corrected = %d, want 1", s.corrected)
	}
}

// feedGroups runs encoder groups straight into the decoder state.
func feedGroups(st *rdsState, enc *rdsEncoder, n int) {
	for range n {
		g, cp := enc.nextGroup()
		st.group(g, [4]bool{true, true, true, true}, cp)
	}
}

func TestPSRTAssembly(t *testing.T) {
	enc := &rdsEncoder{PI: 0xE3A5, PTY: 10, PS: "MIX MEGA", RT: "Låt: Ärlig – Öst", TA: true, TP: true,
		AF: []int64{99_300_000, 104_300_000}, ECC: 0xE3, now: time.Now}
	st := newRDSState()
	feedGroups(st, enc, 60)
	r := st.info()
	if r.PS != "MIX MEGA" || r.RT != "Låt: Ärlig   Öst" && r.RT != "Låt: Ärlig – Öst" {
		t.Fatalf("PS=%q RT=%q", r.PS, r.RT)
	}
	if r.PI == nil || *r.PI != "E3A5" || r.PTYText != "Pop Music" || !r.TA || !r.TP {
		t.Fatalf("info %+v", r)
	}
	if len(r.AF) != 2 || r.AF[1] != 104_300_000 {
		t.Fatalf("AF %v", r.AF)
	}
	if r.CT == nil || r.Country != "SE" {
		t.Fatalf("CT %v country %q", r.CT, r.Country)
	}
	// CT matches the current minute
	ct, err := time.Parse(time.RFC3339, *r.CT)
	if err != nil || time.Since(ct) > 2*time.Minute || time.Since(ct) < -time.Minute {
		t.Fatalf("CT %v (%v)", *r.CT, err)
	}

	// RT A/B toggle clears the old text
	enc.RT, enc.rtAB = "Second text", 1
	feedGroups(st, enc, 40)
	if r := st.info(); r.RT != "Second text" {
		t.Fatalf("RT after A/B = %q", r.RT)
	}
}

func TestMJD(t *testing.T) {
	y, m, d := mjdToDate(61387) // 2026-12-13
	if y != 2026 || m != 12 || d != 13 {
		t.Fatalf("%d-%d-%d", y, m, d)
	}
}

func TestFindPeaks(t *testing.T) {
	noise := 1e-6
	db := map[int64]float64{ // dB above noise
		88_000_000: 30, 88_100_000: 20, 88_200_000: 5, // strong + skirt
		90_000_000: 14, 90_100_000: 14.5, // tie region: one peak at 90.1
		95_000_000:  8,                   // below threshold
		100_000_000: 25, 100_200_000: 25, // two stations 200 kHz apart
		100_100_000: 15,
	}
	var pts []scanPoint
	for f := int64(87_500_000); f <= 108_000_000; f += gridHz {
		v := 0.0
		if x, ok := db[f]; ok {
			v = x
		}
		pts = append(pts, scanPoint{FreqHz: f, Pow: noise * math.Pow(10, v/10)})
	}
	got := findPeaks(pts, noise, 12)
	want := []int64{88_000_000, 90_100_000, 100_000_000, 100_200_000}
	if len(got) != len(want) {
		t.Fatalf("peaks %v", got)
	}
	for i := range want {
		if got[i].FreqHz != want[i] {
			t.Fatalf("peaks %v, want %v", got, want)
		}
	}
}

func TestClampFreq(t *testing.T) {
	for in, want := range map[int64]int64{80e6: 87.5e6, 120e6: 108e6, 99_324_000: 99_300_000, 99_326_000: 99_350_000} {
		if got := clampFreq(in); got != want {
			t.Errorf("clamp(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestStuckPattern(t *testing.T) {
	b := make([]byte, 5*stuckPeriod)
	for i := range b {
		b[i] = byte(i % stuckPeriod * 7)
	}
	if !isStuckPattern(b) {
		t.Fatal("repeating stream not detected")
	}
	r := rand.New(rand.NewPCG(1, 1))
	for i := range b {
		b[i] = byte(r.IntN(256))
	}
	if isStuckPattern(b) {
		t.Fatal("noise flagged as stuck")
	}
}
