// Package dsp holds the signal-processing building blocks shared by the
// rtl_tcp based receivers (FM, ATC): Kaiser FIR design, decimating and
// interpolating FIR filters, biquads, a radix-2 FFT, an averaged wideband
// spectrum and the 48 kHz PCM listener hub. Everything works on
// caller-owned, reused slices: no allocation happens per sample once
// buffers have grown to the chunk size.
package dsp

import "math"

// BesselI0 is the zeroth-order modified Bessel function (Kaiser window).
func BesselI0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 50; k++ {
		term *= (x / (2 * float64(k))) * (x / (2 * float64(k)))
		sum += term
		if term < 1e-12*sum {
			break
		}
	}
	return sum
}

// KaiserLowpass designs a linear-phase lowpass FIR (windowed sinc) with
// cutoff (-6 dB) cutoffHz at sample rate fs, n taps and a Kaiser window
// for the given stopband attenuation (dB). DC gain is normalised to 1.
func KaiserLowpass(n int, cutoffHz, fs, attenDB float64) []float32 {
	beta := 0.0
	switch {
	case attenDB > 50:
		beta = 0.1102 * (attenDB - 8.7)
	case attenDB >= 21:
		beta = 0.5842*math.Pow(attenDB-21, 0.4) + 0.07886*(attenDB-21)
	}
	fc := cutoffHz / fs
	m := float64(n - 1)
	i0b := BesselI0(beta)
	h := make([]float64, n)
	var sum float64
	for i := range h {
		x := float64(i) - m/2
		s := 2 * fc
		if x != 0 {
			s = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		r := 2*float64(i)/m - 1
		w := BesselI0(beta*math.Sqrt(math.Max(0, 1-r*r))) / i0b
		h[i] = s * w
		sum += h[i]
	}
	out := make([]float32, n)
	for i := range h {
		out[i] = float32(h[i] / sum)
	}
	return out
}

// KaiserTaps estimates the (odd) FIR length for a transition band of
// widthHz at sample rate fs and the given stopband attenuation.
func KaiserTaps(attenDB, widthHz, fs float64) int {
	n := int(math.Ceil((attenDB-7.95)/(2.285*2*math.Pi*widthHz/fs))) + 1
	if n%2 == 0 {
		n++
	}
	return n
}

// Dot returns sum(a[i]*b[i]) over len(a); b must be at least as long.
func Dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

// FIRDecim is a real FIR filter followed by decimation by Dec; only the
// kept outputs are computed (polyphase-equivalent cost).
type FIRDecim struct {
	taps []float32
	dec  int
	buf  []float32 // pending input; buf[0] is the oldest sample of the next window
}

func NewFIRDecim(taps []float32, dec int) *FIRDecim {
	return &FIRDecim{taps: taps, dec: dec, buf: make([]float32, len(taps)-1, 1<<15)}
}

// Reset clears the filter history.
func (f *FIRDecim) Reset() {
	clear(f.buf)
	f.buf = f.buf[:len(f.taps)-1]
}

// Process filters in and appends the decimated outputs to out.
func (f *FIRDecim) Process(in, out []float32) []float32 {
	f.buf = append(f.buf, in...)
	n := len(f.taps)
	pos := 0
	for ; pos+n <= len(f.buf); pos += f.dec {
		out = append(out, Dot(f.taps, f.buf[pos:]))
	}
	rem := copy(f.buf, f.buf[pos:])
	f.buf = f.buf[:rem]
	return out
}

// Interp upsamples by an integer factor L with a polyphase lowpass FIR
// (taps designed at the output rate; gain L is applied so the passband
// level is preserved).
type Interp struct {
	l      int
	phases [][]float32 // phases[p][k] = L*h[k*L+p], reversed for Dot
	hist   []float32   // last len(phase)-1 inputs + pending
}

// NewInterp builds an L-fold interpolator from lowpass taps h.
func NewInterp(h []float32, l int) *Interp {
	k := (len(h) + l - 1) / l
	it := &Interp{l: l, phases: make([][]float32, l)}
	for p := range l {
		ph := make([]float32, k)
		for j := range k {
			if idx := j*l + p; idx < len(h) {
				ph[k-1-j] = float32(l) * h[idx] // reversed: oldest input first
			}
		}
		it.phases[p] = ph
	}
	it.hist = make([]float32, k-1, 4096)
	return it
}

// Reset clears the filter history.
func (it *Interp) Reset() {
	k := len(it.phases[0])
	clear(it.hist)
	it.hist = it.hist[:k-1]
}

// Process appends L outputs per input sample to out.
func (it *Interp) Process(in, out []float32) []float32 {
	it.hist = append(it.hist, in...)
	k := len(it.phases[0])
	pos := 0
	for ; pos+k <= len(it.hist); pos++ {
		w := it.hist[pos : pos+k]
		for p := range it.l {
			out = append(out, Dot(it.phases[p], w))
		}
	}
	rem := copy(it.hist, it.hist[pos:])
	it.hist = it.hist[:rem]
	return out
}

// Biquad is a direct-form-I second-order IIR section (RBJ cookbook).
type Biquad struct {
	b0, b1, b2, a1, a2 float32
	x1, x2, y1, y2     float32
}

// NewLowpass returns a 2nd-order lowpass at f0 (Hz) with quality q.
func NewLowpass(f0, fs, q float64) Biquad {
	w := 2 * math.Pi * f0 / fs
	c, al := math.Cos(w), math.Sin(w)/(2*q)
	a0 := 1 + al
	return Biquad{b0: float32((1 - c) / 2 / a0), b1: float32((1 - c) / a0), b2: float32((1 - c) / 2 / a0),
		a1: float32(-2 * c / a0), a2: float32((1 - al) / a0)}
}

// NewHighpass returns a 2nd-order highpass at f0 (Hz) with quality q.
func NewHighpass(f0, fs, q float64) Biquad {
	w := 2 * math.Pi * f0 / fs
	c, al := math.Cos(w), math.Sin(w)/(2*q)
	a0 := 1 + al
	return Biquad{b0: float32((1 + c) / 2 / a0), b1: float32(-(1 + c) / a0), b2: float32((1 + c) / 2 / a0),
		a1: float32(-2 * c / a0), a2: float32((1 - al) / a0)}
}

// Step filters one sample.
func (b *Biquad) Step(x float32) float32 {
	y := b.b0*x + b.b1*b.x1 + b.b2*b.x2 - b.a1*b.y1 - b.a2*b.y2
	b.x2, b.x1 = b.x1, x
	b.y2, b.y1 = b.y1, y
	return y
}

// Reset clears the section state.
func (b *Biquad) Reset() { b.x1, b.x2, b.y1, b.y2 = 0, 0, 0, 0 }

// FFT is an in-place radix-2 complex FFT of fixed size.
type FFT struct {
	n      int
	rev    []int
	cs, sn []float32
}

func NewFFT(n int) *FFT {
	f := &FFT{n: n, rev: make([]int, n), cs: make([]float32, n/2), sn: make([]float32, n/2)}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := range n {
		r := 0
		for b := range bits {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		f.rev[i] = r
	}
	for i := range n / 2 {
		a := -2 * math.Pi * float64(i) / float64(n)
		f.cs[i], f.sn[i] = float32(math.Cos(a)), float32(math.Sin(a))
	}
	return f
}

// N returns the transform size.
func (f *FFT) N() int { return f.n }

// Transform computes the forward FFT of (re, im) in place.
func (f *FFT) Transform(re, im []float32) {
	n := f.n
	re, im = re[:n], im[:n]
	for i, r := range f.rev {
		if i < r {
			re[i], re[r] = re[r], re[i]
			im[i], im[r] = im[r], im[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half, step := size/2, n/size
		for start := 0; start < n; start += size {
			for k := range half {
				c, s := f.cs[k*step], f.sn[k*step]
				i, j := start+k, start+k+half
				tr := re[j]*c - im[j]*s
				ti := re[j]*s + im[j]*c
				re[j], im[j] = re[i]-tr, im[i]-ti
				re[i] += tr
				im[i] += ti
			}
		}
	}
}

// Hann returns a Hann window of length n.
func Hann(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n)))
	}
	return w
}

// U8LUT maps an RTL-SDR sample byte to [-1, 1).
var U8LUT = func() (t [256]float32) {
	for i := range t {
		t[i] = (float32(i) - 127.5) / 127.5
	}
	return
}()

// DB10 converts a linear power to dB (-200 for ~0).
func DB10(p float64) float64 {
	if p <= 1e-20 {
		return -200
	}
	return 10 * math.Log10(p)
}

// Grow returns b resized to n, reallocating only when capacity is short.
func Grow(b []float32, n int) []float32 {
	if cap(b) < n {
		return make([]float32, n, n+n/4)
	}
	return b[:n]
}

// ToS16 converts a sample scaled to int16 range with saturation.
func ToS16(v float32) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}
