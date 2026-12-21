package tv

import (
	"math"
	"sort"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// Cyclic-prefix analysis (works on a band-limited slice: the CP repeats
// the end of the symbol for every subcarrier, so the relation
// x[n] = x[n+N] over the CP holds for the subcarriers inside the slice).
//
// For each FFT size N (at fs: N/4 samples) the lag product
// c[n] = x[n]·conj(x[n+N]) is folded modulo the symbol length Ns = N + L
// of every guard interval and summed over a window of L. The right
// hypothesis gives a sharp peak once per symbol whose normalised height ρ
// approaches SNR/(SNR+1); wrong ones smear out. The peak's phase gives the
// fractional frequency offset (±Δf/2) and its position the symbol timing.

type cpHyp struct {
	Mode  ofdmMode
	Rho   float64 // normalised CP correlation at the peak (0..1)
	Start int     // CP start of the first full symbol (sample index)
	CFO   float64 // fractional CFO (Hz), |CFO| <= Δf/2
}

type cpResult struct {
	Best   cpHyp
	Second cpHyp   // best hypothesis with a different FFT size or GI
	Floor  float64 // median ρ over all hypotheses (noise reference)
	All    []cpHyp
}

// SNR estimate from the CP correlation (dB).
func rhoSNR(rho float64) float64 {
	rho = math.Min(rho, 0.999)
	if rho <= 0 {
		return math.Inf(-1)
	}
	return 10 * math.Log10(rho/(1-rho))
}

func detectCP(x []complex64) cpResult {
	var res cpResult
	byN := map[int][]ofdmMode{}
	for _, m := range modes {
		byN[m.N()] = append(byN[m.N()], m)
	}
	var c []complex64
	var p []float32
	for n, ms := range byN {
		if len(x) < 4*(n+n/4) {
			continue
		}
		cnt := len(x) - n
		c, p = growC(c, cnt), growF(p, cnt)
		for i := range cnt {
			a, b := x[i], x[i+n]
			c[i] = a * dsp.Conj(b)
			p[i] = (dsp.Abs2(a) + dsp.Abs2(b)) / 2
		}
		for _, m := range ms {
			res.All = append(res.All, foldCP(c[:cnt], p[:cnt], m))
		}
	}
	if len(res.All) == 0 {
		return res
	}
	sort.Slice(res.All, func(i, j int) bool { return res.All[i].Rho > res.All[j].Rho })
	res.Best = res.All[0]
	if len(res.All) > 1 {
		res.Second = res.All[1]
	}
	res.Floor = res.All[len(res.All)/2].Rho
	return res
}

// foldCP folds in chunks of ~30 ms (at least 8 symbols): a DVB-T2 frame
// starts with the 2048T P1, which shifts the symbol grid every frame, so
// folding a whole capture would smear T2 peaks. ρ is the median of the
// chunks' peaks; timing and CFO come from the strongest chunk.
func foldCP(c []complex64, p []float32, m ofdmMode) cpHyp {
	ns := m.Ns()
	chunk := max(8*ns, 70_000)
	var rhos []float64
	best := cpHyp{Mode: m}
	C := make([]complex128, ns)
	P := make([]float64, ns)
	for s0 := 0; s0+chunk <= len(c) || s0 == 0; s0 += chunk {
		e := min(len(c), s0+chunk)
		rho, at, g := foldOne(c[s0:e], p[s0:e], m, C, P)
		rhos = append(rhos, rho)
		if rho > best.Rho {
			best.Rho = rho
			best.Start = (s0 + at) % ns
			// c = x·conj(x[n+N]) has phase -2π·CFO·N/fs
			best.CFO = -dsp.Phase(g) / (2 * math.Pi) * m.df()
		}
		if e == len(c) {
			break
		}
	}
	best.Rho = median(rhos)
	return best
}

func foldOne(c []complex64, p []float32, m ofdmMode, C []complex128, P []float64) (float64, int, complex128) {
	ns, l := m.Ns(), m.L()
	clear(C)
	clear(P)
	ph := 0
	for i, v := range c {
		C[ph] += dsp.C128(v)
		P[ph] += float64(p[i])
		if ph++; ph == ns {
			ph = 0
		}
	}
	// circular moving sum of length L
	var gc complex128
	var gp float64
	for i := range l {
		gc += C[i]
		gp += P[i]
	}
	best, bestAt := 0.0, 0
	var bestC complex128
	for s := range ns {
		if gp > 0 {
			if r := cmplxAbs(gc) / gp; r > best {
				best, bestAt, bestC = r, s, gc
			}
		}
		j := (s + l) % ns
		gc += C[j] - C[s]
		gp += P[j] - P[s]
	}
	return best, bestAt, bestC
}

func cmplxAbs(v complex128) float64 { return math.Hypot(real(v), imag(v)) }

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

// symbols FFTs every full OFDM symbol of mode m whose CP starts at
// start + j·Ns, taking the window half-way into the CP. It returns the
// spectra with bin 0 at index N/2 (DC centred).
func symbols(x []complex64, m ofdmMode, start int) [][]complex64 {
	n, l, ns := m.N(), m.L(), m.Ns()
	f := dsp.NewCFFT(n)
	var out [][]complex64
	for s := start + l/2; s+n <= len(x); s += ns {
		y := make([]complex64, n)
		copy(y, x[s:s+n])
		f.Forward(y)
		out = append(out, fftshift(y))
	}
	return out
}

func fftshift(y []complex64) []complex64 {
	h := len(y) / 2
	z := make([]complex64, len(y))
	copy(z[h:], y[:h])
	copy(z[:h], y[h:])
	return z
}
