package cell

import (
	"math"
	"sort"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// Band sweep: the downlink bands are stepped through in 1.25 MHz windows
// (the flat centre of the 1.92 MS/s capture), each window's averaged
// 1024-point PSD is resampled onto a 25 kHz grid, and occupied carriers
// are found as runs above the noise floor, split at guard-band dips, with
// the bandwidth matched to the LTE/NR channel widths and the centre snapped
// to the 100 kHz channel raster.

const (
	sweepStep    = 1_250_000
	sweepPad     = 1_000_000 // swept beyond the band edges (noise reference)
	psdStepHz    = 25_000
	psdFFT       = 1024
	sweepSamples = 1 << 16
	detectDB     = 8.0 // carrier threshold above the floor
)

// iqToComplex converts u8 IQ to complex64 with the mean (DC) removed and
// returns the clipped fraction and the mean power (linear, full scale 1).
func iqToComplex(b []byte, out []complex64) (clip, pow float64) {
	n := len(b) / 2
	out = out[:n]
	var sr, si float64
	nclip := 0
	for i := range n {
		bi, bq := b[2*i], b[2*i+1]
		if bi == 0 || bi == 255 || bq == 0 || bq == 255 {
			nclip++
		}
		v := complex(dsp.U8LUT[bi], dsp.U8LUT[bq])
		out[i] = v
		sr += float64(real(v))
		si += float64(imag(v))
	}
	if n == 0 {
		return 0, 0
	}
	dc := complex(float32(sr/float64(n)), float32(si/float64(n)))
	var p float64
	for i := range out {
		out[i] -= dc
		p += float64(abs2(out[i]))
	}
	return float64(nclip) / float64(n), p / float64(n)
}

// mix multiplies x by e^{j2π·hz·n/fs} in place.
func mix(x []complex64, hz float64) {
	if hz == 0 {
		return
	}
	w := 2 * math.Pi * hz / SampleRate
	var rot complex128
	step := complex(math.Cos(w), math.Sin(w))
	for i := range x {
		if i&1023 == 0 {
			ph := w * float64(i)
			rot = complex(math.Cos(ph), math.Sin(ph))
		}
		x[i] = complex64(c128(x[i]) * rot)
		rot *= step
	}
}

// psdEstimator computes averaged power spectra.
type psdEstimator struct {
	fft   *dsp.CFFT
	win   []float32
	wsum2 float64
	buf   []complex64
	acc   []float64
}

func newPSD() *psdEstimator {
	p := &psdEstimator{fft: dsp.NewCFFT(psdFFT), win: dsp.Hann(psdFFT), buf: make([]complex64, psdFFT), acc: make([]float64, psdFFT)}
	for _, w := range p.win {
		p.wsum2 += float64(w) * float64(w)
	}
	return p
}

// run returns the per-bin power (linear, fraction of full scale per
// 1.875 kHz bin), DC-centred, with the DC bins patched.
func (p *psdEstimator) run(x []complex64) []float64 {
	clear(p.acc)
	frames := 0
	for s := 0; s+psdFFT <= len(x); s += psdFFT {
		for i, w := range p.win {
			p.buf[i] = x[s+i] * complex(w, 0)
		}
		p.fft.Forward(p.buf)
		for i, v := range p.buf {
			p.acc[i] += float64(abs2(v))
		}
		frames++
	}
	out := make([]float64, psdFFT)
	if frames == 0 {
		return out
	}
	norm := 1 / (float64(frames) * p.wsum2 * psdFFT)
	half := psdFFT / 2
	for i, v := range p.acc {
		out[(i+half)%psdFFT] = v * norm
	}
	// patch the DC spike (±2 bins) with the neighbours' mean
	ref := (out[half-4] + out[half-3] + out[half+3] + out[half+4]) / 4
	for d := -2; d <= 2; d++ {
		out[half+d] = ref
	}
	return out
}

// BandScan is the last full sweep of a band (GET /api/cell/bandscan).
type BandScan struct {
	Band    string    `json:"band"`
	StartHz int64     `json:"start_hz"`
	StepHz  int64     `json:"step_hz"`
	DB      []float64 `json:"db"` // dBFS per 25 kHz
	Updated int64     `json:"updated"`
	// additive
	FloorDB *float64 `json:"floor_db"` // noise floor used for detection (dBFS per 25 kHz)
	LoHz    int64    `json:"lo_hz"`    // band downlink edges
	HiHz    int64    `json:"hi_hz"`
	GainDB  *float64 `json:"gain_db"` // tuner gain during the sweep
}

// sweepPlan lists the window centres of a band sweep.
type sweepPlan struct {
	band    bandDef
	start   int64 // first grid point
	n       int   // grid points
	centers []int64
}

func newSweepPlan(b bandDef) sweepPlan {
	lo, hi := b.SweepLo-sweepPad, b.SweepHi+sweepPad
	p := sweepPlan{band: b, start: lo, n: int((hi-lo)/psdStepHz) + 1}
	for c := lo + sweepStep/2; c-sweepStep/2 < hi; c += sweepStep {
		p.centers = append(p.centers, c)
	}
	return p
}

// accumulate writes a window PSD (bins around center) into the band grid.
func (p *sweepPlan) accumulate(grid []float64, center int64, bins []float64) {
	binHz := float64(SampleRate) / psdFFT
	half := psdFFT / 2
	for j := range p.n {
		f := p.start + int64(j)*psdStepHz
		if f < center-sweepStep/2 || f >= center+sweepStep/2 {
			continue
		}
		// average the FFT bins inside f ± 12.5 kHz
		lo := int(math.Ceil((float64(f-center)-psdStepHz/2)/binHz)) + half
		hi := int(math.Floor((float64(f-center)+psdStepHz/2)/binHz)) + half
		var s float64
		n := 0
		for k := max(lo, 0); k <= min(hi, psdFFT-1); k++ {
			s += bins[k]
			n++
		}
		if n > 0 {
			grid[j] = s / float64(n) * psdStepHz / binHz // power in 25 kHz
		}
	}
}

// percentileDB returns the q-quantile of a grid in dB.
func percentileDB(lin []float64, q float64) float64 {
	v := make([]float64, 0, len(lin))
	for _, x := range lin {
		if x > 0 {
			v = append(v, x)
		}
	}
	if len(v) == 0 {
		return -200
	}
	sort.Float64s(v)
	return dsp.DB10(v[int(q*float64(len(v)-1))])
}

// carrierDet is a detected carrier.
type carrierDet struct {
	Band     string
	CenterHz int64
	LoHz     int64
	HiHz     int64
	BWHz     int64 // nominal channel bandwidth, 0 = no match
	PowerDB  float64
}

// channel bandwidths and their occupied widths (LTE N_RB·180 kHz; NR
// 15 kHz SCS N_RB·180 kHz)
var bwTable = []struct {
	nominal int64
	occ     []int64
}{
	{1_400_000, []int64{1_080_000}},
	{3_000_000, []int64{2_700_000}},
	{5_000_000, []int64{4_500_000}},
	{10_000_000, []int64{9_000_000, 9_360_000}},
	{15_000_000, []int64{13_500_000, 14_220_000}},
	{20_000_000, []int64{18_000_000, 19_080_000}},
}

// matchBW maps a measured occupied width to a nominal channel bandwidth.
func matchBW(w int64) int64 {
	best, bestErr := int64(0), math.Inf(1)
	for _, b := range bwTable {
		for _, o := range b.occ {
			tol := math.Max(0.1*float64(o), 150_000)
			if e := math.Abs(float64(w - o)); e <= tol && e < bestErr {
				best, bestErr = b.nominal, e
			}
		}
	}
	return best
}

// detectCarriers finds occupied carriers within the band's downlink range.
func detectCarriers(p *sweepPlan, grid []float64, floorDB float64) []carrierDet {
	n := p.n
	sm := make([]float64, n)
	for i := range n {
		s, c := grid[i], 1.0
		if i > 0 {
			s, c = s+grid[i-1], c+1
		}
		if i+1 < n {
			s, c = s+grid[i+1], c+1
		}
		sm[i] = dsp.DB10(s / c)
	}
	inBand := func(i int) bool {
		f := p.start + int64(i)*psdStepHz
		return f >= p.band.SweepLo && f <= p.band.SweepHi
	}
	thr := floorDB + detectDB
	var out []carrierDet
	var emit func(a, b int)
	emit = func(a, b int) {
		if b-a+1 < 4 {
			return
		}
		v := append([]float64(nil), sm[a:b+1]...)
		sort.Float64s(v)
		med := v[len(v)/2]
		// split at guard-band dips (≥ 200 kHz at least 12 dB below the median)
		run := 0
		for i := a; i <= b; i++ {
			if sm[i] < med-12 {
				run++
				continue
			}
			if run >= 8 && i-run > a {
				emit(a, i-run-1)
				emit(i, b)
				return
			}
			run = 0
		}
		// edges at -6 dB from the median level
		lo, hi := a, b
		for lo < hi && sm[lo] < med-6 {
			lo++
		}
		for hi > lo && sm[hi] < med-6 {
			hi--
		}
		loHz := p.start + int64(lo)*psdStepHz - psdStepHz/2
		hiHz := p.start + int64(hi)*psdStepHz + psdStepHz/2
		w := hiHz - loHz
		if w < 150_000 {
			return
		}
		ctr := (loHz + hiHz) / 2
		ctr = (ctr + 50_000) / 100_000 * 100_000
		var pw float64
		for i := lo; i <= hi; i++ {
			pw += grid[i]
		}
		out = append(out, carrierDet{Band: p.band.Name, CenterHz: ctr, LoHz: loHz, HiHz: hiHz, BWHz: matchBW(w), PowerDB: dsp.DB10(pw)})
	}
	start, gap := -1, 0
	for i := 0; i <= n; i++ {
		above := i < n && inBand(i) && sm[i] >= thr
		if above {
			if start < 0 {
				start = i
			}
			gap = 0
			continue
		}
		if start >= 0 {
			if gap++; gap <= 1 && i < n && inBand(i) {
				continue
			}
			emit(start, i-gap)
			start, gap = -1, 0
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CenterHz < out[j].CenterHz })
	return out
}
