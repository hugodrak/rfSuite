package cell

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"sort"
)

// Half-symbol PSS correlator. Each 128-sample PSS replica is split into two
// 64-sample halves; correlating them separately keeps the detector
// sensitive with a carrier offset of up to ±7.5 kHz (the halves are
// combined non-coherently) and the phase between the halves gives a coarse
// CFO estimate over ±15 kHz. Correlation runs as FFT overlap-save.

const (
	corrBlock = 1024
	halfLen   = nFFT / 2
	corrStep  = corrBlock - halfLen + 1
)

type corrTemplate struct {
	h [2][]complex64 // dsp.Conj(FFT(zero-padded half)), per half
}

type correlator struct {
	fft   *dsp.CFFT
	tpl   []corrTemplate
	blk   []complex64
	tmp   []complex64
	a, b  [][]complex64 // per template: correlation with half 1 / half 2
	accum [][]float32   // per template: |A|²+|B|² folded modulo the period
}

// newCorrelator builds templates from time-domain 128-sample replicas.
func newCorrelator(replicas [][nFFT]complex64) *correlator {
	c := &correlator{fft: dsp.NewCFFT(corrBlock), blk: make([]complex64, corrBlock), tmp: make([]complex64, corrBlock)}
	for _, r := range replicas {
		var t corrTemplate
		// unit energy per half
		var e float64
		for _, v := range r {
			e += float64(dsp.Abs2(v))
		}
		sc := float32(1 / math.Sqrt(e/2))
		for h := range 2 {
			buf := make([]complex64, corrBlock)
			for i := range halfLen {
				buf[i] = r[h*halfLen+i] * complex(sc, 0)
			}
			c.fft.Forward(buf)
			for i := range buf {
				buf[i] = dsp.Conj(buf[i])
			}
			t.h[h] = buf
		}
		c.tpl = append(c.tpl, t)
	}
	return c
}

// run correlates x with every template: a[t][τ] = Σ x[τ+n]·dsp.Conj(h1[n]),
// b[t][τ] = Σ x[τ+64+n]·dsp.Conj(h2[n]) for τ in [0, len(x)-128].
func (c *correlator) run(x []complex64) int {
	nOut := len(x) - nFFT + 1
	if nOut <= 0 {
		return 0
	}
	for len(c.a) < len(c.tpl) {
		c.a = append(c.a, nil)
		c.b = append(c.b, nil)
	}
	for t := range c.tpl {
		c.a[t] = growC(c.a[t], nOut)
		c.b[t] = growC(c.b[t], nOut+halfLen)
	}
	nHalf := len(x) - halfLen + 1 // valid half-correlation lags
	inv := complex(1/float32(corrBlock), 0)
	for s := 0; s < nHalf; s += corrStep {
		n := copy(c.blk, x[s:])
		clear(c.blk[n:])
		c.fft.Forward(c.blk)
		for t, tp := range c.tpl {
			for h := range 2 {
				hh := tp.h[h]
				for i, v := range c.blk {
					c.tmp[i] = v * hh[i]
				}
				c.fft.Inverse(c.tmp)
				dst := c.a[t]
				off := s
				if h == 1 {
					dst = c.b[t]
				}
				for i := 0; i < corrStep && s+i < nHalf; i++ {
					if h == 0 {
						if off+i < nOut {
							dst[off+i] = c.tmp[i] * inv
						}
					} else if off+i-halfLen >= 0 && off+i-halfLen < nOut {
						dst[off+i-halfLen] = c.tmp[i] * inv
					}
				}
			}
		}
	}
	return nOut
}

// fold accumulates |A|²+|B|² modulo period over nPer periods.
func (c *correlator) fold(nOut, period, nPer int) {
	for len(c.accum) < len(c.tpl) {
		c.accum = append(c.accum, nil)
	}
	for t := range c.tpl {
		acc := growF(c.accum[t], period)
		clear(acc)
		a, b := c.a[t], c.b[t]
		for p := range nPer {
			base := p * period
			for i := range period {
				j := base + i
				if j >= nOut {
					break
				}
				acc[i] += dsp.Abs2(a[j]) + dsp.Abs2(b[j])
			}
		}
		c.accum[t] = acc
	}
}

// coarseCFO returns the CFO (Hz) from the phase between the half
// correlations at lag tau and its repetitions.
func (c *correlator) coarseCFO(t, tau, period, nPer, nOut int) float64 {
	var s complex128
	for p := range nPer {
		j := tau + p*period
		if j >= nOut {
			break
		}
		s += dsp.C128(dsp.Conj(c.a[t][j]) * c.b[t][j])
	}
	return dsp.Phase(s) / (2 * math.Pi * halfLen / SampleRate)
}

type peak struct {
	tpl  int
	tau  int
	stat float64 // peak / noise estimate (≈1 for noise)
}

// peaks returns peaks above thr per template (normalised by the median),
// at most maxPer per template, suppressing ±guard samples around each.
func (c *correlator) peaks(period, k int, thr float64, maxPer, guard int) []peak {
	var out []peak
	tmp := make([]float32, period)
	for t := range c.tpl {
		acc := c.accum[t][:period]
		copy(tmp, acc)
		sort.Slice(tmp, func(i, j int) bool { return tmp[i] < tmp[j] })
		med := float64(tmp[period/2])
		// median of Gamma(k)/k ≈ (k-1/3)/k of the mean
		noise := med / ((float64(k) - 1.0/3) / float64(k))
		if noise <= 0 {
			continue
		}
		used := make([]bool, period)
		for range maxPer {
			bi, bv := -1, float32(0)
			for i, v := range acc {
				if !used[i] && v > bv {
					bi, bv = i, v
				}
			}
			if bi < 0 || float64(bv)/noise < thr {
				break
			}
			out = append(out, peak{tpl: t, tau: bi, stat: float64(bv) / noise})
			for d := -guard; d <= guard; d++ {
				used[((bi+d)%period+period)%period] = true
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].stat > out[j].stat })
	return out
}

// gammaThreshold returns r such that P(Gamma(k,1)/k > r) <= pfa (via the
// Poisson identity P(Gamma(k) > y) = P(Poisson(y) <= k-1)).
func gammaThreshold(k int, pfa float64) float64 {
	tail := func(y float64) float64 {
		term, sum := math.Exp(-y), math.Exp(-y)
		for i := 1; i < k; i++ {
			term *= y / float64(i)
			sum += term
		}
		return sum
	}
	lo, hi := float64(k), float64(k)*20+60
	for range 100 {
		mid := (lo + hi) / 2
		if tail(mid) > pfa {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi / float64(k)
}

func growC(b []complex64, n int) []complex64 {
	if cap(b) < n {
		return make([]complex64, n)
	}
	return b[:n]
}

func growF(b []float32, n int) []float32 {
	if cap(b) < n {
		return make([]float32, n)
	}
	return b[:n]
}
