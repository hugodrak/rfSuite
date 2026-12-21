package tv

import (
	"math"
	"sort"
	"sync"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// DVB-T2 P1 detection and S1/S2 decoding (EN 302 755 §7.2.1).
//
// P1 is a 1K symbol A (1024T) framed as C-A-B: C repeats the first 542T
// of A and B the last 482T, both shifted up by fSH = 1/(1024T). Time
// correlation finds it on a slice (the relation holds per carrier):
// after 2× upsampling (sample = 2T) the lags are 271 and 241 samples.
// The sum of the C and B correlation phases gives the CFO modulo fSH.
//
// The 384 active carriers carry MSS = S1(64) S2(256) S1(64), DBPSK across
// carriers and scrambled. The product of two consecutive active carriers,
// descrambled, is +1 for an MSS bit 0 and -1 for 1, so every carrier pair
// inside a slice gives one soft bit at a known MSS index. Slices at
// -2.86, 0 and +2.86 MHz cover S1 (outer carriers) and S2 (inner ones);
// the soft bits are summed over every P1 seen and correlated with the 8
// S1 and 16 S2 sequences.

const (
	p1Lag1 = 271 // C ↔ A (542T at 2T per sample)
	p1Lag2 = 241 // A ↔ B (482T)
	p1Len  = 1024
	p1Thr  = 0.3 // minimum normalised P1 correlation
)

var p1Scr = func() (r [384]float32) {
	sr := 0x4e46
	for i := range r {
		b := (sr ^ sr>>1) & 1
		r[i] = 1 - 2*float32(b)
		sr >>= 1
		if b != 0 {
			sr |= 0x4000
		}
	}
	return
}()

// mssBit is bit i (0..383) of the MSS for S1 = s1, S2 = s2.
func mssBit(s1, s2, i int) byte {
	switch {
	case i < 64:
		return s1Patterns[s1][i/8] >> (7 - i%8) & 1
	case i < 320:
		j := i - 64
		return s2Patterns[s2][j/8] >> (7 - j%8) & 1
	default:
		j := i - 320
		return s1Patterns[s1][j/8] >> (7 - j%8) & 1
	}
}

// p1Symbols returns the 384 P1 carrier values (±1) for S1/S2 (DBPSK over
// the carriers, then scrambled).
func p1Symbols(s1, s2 int) [384]float32 {
	var out [384]float32
	d := float32(1)
	for i := range 384 {
		if mssBit(s1, s2, i) == 1 {
			d = -d
		}
		out[i] = d * p1Scr[i]
	}
	return out
}

// upsampler doubles the rate of a capture by FFT zero-padding (exact for
// the band-limited slice). The FFTs are cached per size.
type upsampler struct {
	mu   sync.Mutex
	f, g map[int]*dsp.CFFT
}

var ups = &upsampler{f: map[int]*dsp.CFFT{}, g: map[int]*dsp.CFFT{}}

func (u *upsampler) fft(n int) (*dsp.CFFT, *dsp.CFFT) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.f[n] == nil {
		u.f[n], u.g[n] = dsp.NewCFFT(n), dsp.NewCFFT(2*n)
	}
	return u.f[n], u.g[n]
}

func upsample2(x []complex64) []complex64 {
	n := 1
	for n < len(x) {
		n <<= 1
	}
	f, g := ups.fft(n)
	a := make([]complex64, n)
	copy(a, x)
	f.Forward(a)
	b := make([]complex64, 2*n)
	h := n / 2
	copy(b[:h], a[:h])
	copy(b[2*n-h:], a[h:])
	g.Inverse(b)
	sc := complex(float32(1)/float32(n), 0)
	for i := range b {
		b[i] *= sc
	}
	return b[:2*len(x)]
}

type p1Hit struct {
	At  int     // P1 start (2T samples)
	Rho float64 // normalised correlation
	CFO float64 // Hz, modulo fSH (±fSH/2)
}

// findP1 locates P1 symbols in y (2T samples).
func findP1(y []complex64) []p1Hit {
	n := len(y)
	if n < 4*p1Len {
		return nil
	}
	// prefix sums of the lag products and energies
	A := make([]complex128, n+1)
	B := make([]complex128, n+1)
	EA := make([]float64, n+1)
	EB := make([]float64, n+1)
	th := 2 * math.Pi / 512
	for i := range n {
		var a, b complex128
		var ea, eb float64
		if i+p1Lag1 < n {
			v := y[i+p1Lag1] * dsp.Conj(y[i])
			a = dsp.C128(v) * complex(math.Cos(th*float64(i%512)), math.Sin(th*float64(i%512)))
			ea = float64(dsp.Abs2(y[i])+dsp.Abs2(y[i+p1Lag1])) / 2
		}
		if i >= p1Lag2 {
			v := y[i] * dsp.Conj(y[i-p1Lag2])
			b = dsp.C128(v) * complex(math.Cos(th*float64(i%512)), -math.Sin(th*float64(i%512)))
			eb = float64(dsp.Abs2(y[i])+dsp.Abs2(y[i-p1Lag2])) / 2
		}
		A[i+1], B[i+1] = A[i]+a, B[i]+b
		EA[i+1], EB[i+1] = EA[i]+ea, EB[i]+eb
	}
	last := n - p1Len - p1Lag1
	rho := make([]float64, max(0, last))
	for t := range rho {
		mc := A[t+p1Lag1] - A[t]
		mb := B[t+p1Len] - B[t+783]
		e := (EA[t+p1Lag1] - EA[t]) + (EB[t+p1Len] - EB[t+783])
		if e > 0 {
			rho[t] = (cmplxAbs(mc) + cmplxAbs(mb)) / e
		}
	}
	// peaks: local maxima above the threshold, at least one P1 apart
	var hits []p1Hit
	for t := 0; t < len(rho); {
		if rho[t] < p1Thr {
			t++
			continue
		}
		bt := t
		for u := t; u < min(len(rho), t+2*p1Len); u++ {
			if rho[u] > rho[bt] {
				bt = u
			}
		}
		mc := A[bt+p1Lag1] - A[bt]
		mb := B[bt+p1Len] - B[bt+783]
		ph := math.Remainder(dsp.Phase(mc)+dsp.Phase(mb), 2*math.Pi)
		hits = append(hits, p1Hit{At: bt, Rho: rho[bt], CFO: ph / (2 * math.Pi) * fSH})
		t = bt + 2*p1Len
	}
	if len(hits) > 1 { // keep the consistent ones (repeating T2 frames)
		mx := 0.0
		for _, h := range hits {
			mx = math.Max(mx, h.Rho)
		}
		k := hits[:0]
		for _, h := range hits {
			if h.Rho >= 0.5*mx {
				k = append(k, h)
			}
		}
		hits = k
	}
	return hits
}

// p1Soft accumulates the soft MSS bits of one P1 occurrence into soft/
// cover (index = MSS index). It returns the integer offset found and the
// fraction of slice energy on the active carriers (carrier fit).
func p1Soft(y []complex64, h p1Hit, offHz float64, soft *[384]float64, cover *[384]int) (int, float64) {
	s := h.At + p1Lag1
	if s+512 > len(y) {
		return 0, 0
	}
	a := make([]complex64, 512)
	copy(a, y[s:s+512])
	dsp.Mix(a, -h.CFO, 2*fs)
	dsp.NewCFFT(512).Forward(a)
	Y := fftshift(a)
	off := int(math.Round(offHz / fSH))
	maxB := int(sliceHalf / fSH)
	binOf := func(i, kint int) (int, bool) {
		b := int(p1Carriers[i]) - 426 - off + kint
		if b < -maxB || b > maxB {
			return 0, false
		}
		return b + 256, true
	}
	var tot float64
	for b := -maxB; b <= maxB; b++ {
		tot += float64(dsp.Abs2(Y[b+256]))
	}
	if tot == 0 {
		return 0, 0
	}
	bestK, bestFit := 0, -1.0
	for kint := -4; kint <= 4; kint++ {
		var e float64
		for i := range 384 {
			if b, ok := binOf(i, kint); ok {
				e += float64(dsp.Abs2(Y[b]))
			}
		}
		if e/tot > bestFit {
			bestK, bestFit = kint, e/tot
		}
	}
	// differential products of neighbouring active carriers
	type pair struct {
		i  int
		dk int
		z  complex128
	}
	var ps []pair
	var norm float64
	for i := 1; i < 384; i++ {
		b1, ok1 := binOf(i-1, bestK)
		b2, ok2 := binOf(i, bestK)
		if !ok1 || !ok2 {
			continue
		}
		z := dsp.C128(Y[b2]*dsp.Conj(Y[b1])) * complex(float64(p1Scr[i]*p1Scr[i-1]), 0)
		ps = append(ps, pair{i, int(p1Carriers[i] - p1Carriers[i-1]), z})
		norm += cmplxAbs(z)
	}
	if len(ps) == 0 || norm == 0 {
		return bestK, bestFit
	}
	// residual timing → phase ramp across carriers: pick the ramp that
	// makes the products most real
	bestTau, bestM := 0.0, -1.0
	for tau := -16.0; tau <= 16; tau += 0.25 {
		var m float64
		for _, p := range ps {
			ph := -2 * math.Pi * tau * float64(p.dk) / 512
			m += math.Abs(real(p.z)*math.Cos(ph) - imag(p.z)*math.Sin(ph))
		}
		if m > bestM {
			bestM, bestTau = m, tau
		}
	}
	for _, p := range ps {
		ph := -2 * math.Pi * bestTau * float64(p.dk) / 512
		soft[p.i] += (real(p.z)*math.Cos(ph) - imag(p.z)*math.Sin(ph)) / norm * float64(len(ps))
		cover[p.i]++
	}
	return bestK, bestFit
}

// P1Info is the decoded P1 signalling.
type P1Info struct {
	Count    int      `json:"count"` // P1 symbols seen
	Rho      float64  `json:"rho"`   // mean normalised correlation
	FrameMS  *float64 `json:"frame_ms"`
	S1       *int     `json:"s1"`
	S2       *int     `json:"s2"`
	S1Conf   float64  `json:"s1_conf"` // 0..1 margin of the best over the 2nd best sequence
	S2Conf   float64  `json:"s2_conf"`
	S1Bits   int      `json:"s1_bits"` // MSS bits observed (of 127 / 255)
	S2Bits   int      `json:"s2_bits"`
	Preamble string   `json:"preamble,omitempty"` // S1 meaning
	FFT      string   `json:"fft,omitempty"`      // from S2 field 1
	GIGroup  string   `json:"gi_group,omitempty"`
	Mixed    *bool    `json:"mixed"`
	Fit      float64  `json:"fit"` // energy fraction on the P1 active carriers
}

// decodeS1S2 picks the S1 and S2 sequences that best match soft.
func decodeS1S2(soft *[384]float64, cover *[384]int, info *P1Info) {
	type cand struct {
		v int
		c float64
	}
	score := func(n int, idx func(int) bool, bit func(v, i int) byte) ([]cand, int, float64) {
		var cs []cand
		used := 0
		var tot float64
		for i := 1; i < 384; i++ {
			if idx(i) && cover[i] > 0 {
				used++
				tot += math.Abs(soft[i])
			}
		}
		for v := range n {
			var c float64
			for i := 1; i < 384; i++ {
				if idx(i) && cover[i] > 0 {
					c += soft[i] * float64(1-2*int(bit(v, i)))
				}
			}
			cs = append(cs, cand{v, c})
		}
		sort.Slice(cs, func(a, b int) bool { return cs[a].c > cs[b].c })
		return cs, used, tot
	}
	isS1 := func(i int) bool { return i < 64 || i >= 320 }
	isS2 := func(i int) bool { return i >= 64 && i < 320 }
	c1, u1, t1 := score(8, isS1, func(v, i int) byte { return mssBit(v, 0, i) })
	c2, u2, t2 := score(16, isS2, func(v, i int) byte { return mssBit(0, v, i) })
	info.S1Bits, info.S2Bits = u1, u2
	if u1 >= 16 && t1 > 0 && c1[0].c > 0 {
		v := c1[0].v
		info.S1 = &v
		info.S1Conf = math.Round((c1[0].c-c1[1].c)/t1*1000) / 1000
		info.Preamble = s1Names[v]
	}
	if u2 >= 16 && t2 > 0 && c2[0].c > 0 {
		v := c2[0].v
		info.S2 = &v
		info.S2Conf = math.Round((c2[0].c-c2[1].c)/t2*1000) / 1000
		f := s2FFT[v>>1]
		info.FFT, info.GIGroup = f.FFT, f.GI
		mixed := v&1 == 1
		info.Mixed = &mixed
	}
}
