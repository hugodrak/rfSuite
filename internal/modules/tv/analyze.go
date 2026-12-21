package tv

import (
	"fmt"
	"math"
)

// Per-channel analysis of three slices (-2.86, 0, +2.86 MHz from the
// channel centre): CP mode/GI, P1 (DVB-T2) or TPS (DVB-T), CFO, SNR.

var sliceOffsets = []float64{-sliceOff, 0, sliceOff}

type slice struct {
	OffHz float64
	X     []complex64
}

// CPInfo is the cyclic-prefix analysis result.
type CPInfo struct {
	FFT    string  `json:"fft"`
	GI     string  `json:"gi"`
	Rho    float64 `json:"rho"`    // normalised CP correlation (0..1)
	Margin float64 `json:"margin"` // ρ of the best minus the runner-up
	Next   string  `json:"next"`   // runner-up hypothesis
	SNRDB  float64 `json:"snr_db"` // ρ/(1-ρ) on the centre slice
	SymUS  float64 `json:"symbol_us"`
}

// Analysis is the decoded description of one multiplex.
type Analysis struct {
	System     string   `json:"system"` // DVB-T | DVB-T2 | T2-Lite | unknown | none
	FFT        string   `json:"fft"`
	GI         string   `json:"gi"`
	MISO       *bool    `json:"miso"`
	CP         *CPInfo  `json:"cp"`
	P1         *P1Info  `json:"p1"`
	TPS        *TPSInfo `json:"tps"`
	CFOHz      *float64 `json:"cfo_hz"`
	PPM        *float64 `json:"ppm"` // implied dongle error (applied + residual)
	MERDB      *float64 `json:"mer_db"`
	Confidence string   `json:"confidence"` // high | medium | low
	Score      float64  `json:"score"`      // 0..1
	Measured   []string `json:"measured"`
	Inferred   []string `json:"inferred"`
	Notes      []string `json:"notes"`
}

func rp(v float64, d float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	x := math.Round(v*d) / d
	return &x
}

func bp(b bool) *bool { return &b }

// analyze runs the detectors on the slices of a channel centred at centerHz.
func analyze(sl []slice, centerHz int64, ppmApplied int) Analysis {
	a := Analysis{System: "unknown", Measured: []string{}, Inferred: []string{}, Notes: []string{}}
	// --- CP: weighted mean of the normalised correlation per hypothesis
	// over the slices (centre ×2: the outer slices may catch aliases of
	// the adjacent channels through the RTL2832U's decimation filter)
	type agg struct {
		rho  float64
		n    int
		best cpHyp // from the centre slice (or the strongest)
	}
	sum := map[string]*agg{}
	var centre cpResult
	for _, s := range sl {
		r := detectCP(s.X)
		if s.OffHz == 0 {
			centre = r
		}
		w := 1.0
		if s.OffHz == 0 {
			w = 2
		}
		for _, h := range r.All {
			k := h.Mode.FFTName() + " " + h.Mode.GIName()
			g := sum[k]
			if g == nil {
				g = &agg{}
				sum[k] = g
			}
			g.rho += w * h.Rho
			g.n += int(w)
			if s.OffHz == 0 || g.best.Rho == 0 {
				g.best = h
			}
		}
	}
	var best, second *agg
	for _, g := range sum {
		g.rho /= float64(max(1, g.n))
		if best == nil || g.rho > best.rho {
			best, second = g, best
		} else if second == nil || g.rho > second.rho {
			second = g
		}
	}
	var cp cpHyp
	if best != nil && best.rho > 0.12 {
		cp = best.best
		ci := &CPInfo{FFT: cp.Mode.FFTName(), GI: cp.Mode.GIName(), Rho: r3(best.rho),
			SymUS: r3(float64(cp.Mode.Ns()) / fs * 1e6)}
		if second != nil {
			ci.Margin = r3(best.rho - second.rho)
			ci.Next = second.best.Mode.FFTName() + " " + second.best.Mode.GIName()
		}
		for _, h := range centre.All {
			if h.Mode == cp.Mode {
				ci.SNRDB = r1v(rhoSNR(h.Rho))
			}
		}
		a.CP = ci
		a.FFT, a.GI = ci.FFT, ci.GI
		a.Measured = append(a.Measured, fmt.Sprintf("FFT %s and guard interval %s from cyclic-prefix correlation (ρ=%.2f)", ci.FFT, ci.GI, ci.Rho))
		a.Measured = append(a.Measured, fmt.Sprintf("SNR ≈ %.1f dB from the CP correlation (centre slice)", ci.SNRDB))
	} else {
		a.Notes = append(a.Notes, "no OFDM cyclic prefix found")
	}

	// --- P1 (DVB-T2)
	var soft [384]float64
	var cover [384]int
	var p1 P1Info
	var p1CFO []float64
	var fits []float64
	var period []float64
	for _, s := range sl {
		y := upsample2(s.X)
		hits := findP1(y)
		for i, h := range hits {
			var tmp [384]float64
			var tc [384]int
			k, fit := p1Soft(y, h, s.OffHz, &tmp, &tc)
			if fit < 0.6 { // energy not on this channel's P1 carriers (alias, interference)
				continue
			}
			for j := range tmp {
				soft[j] += tmp[j]
				cover[j] += tc[j]
			}
			p1.Count++
			p1.Rho += h.Rho
			p1CFO = append(p1CFO, h.CFO+float64(k)*fSH)
			fits = append(fits, fit)
			if i > 0 {
				period = append(period, float64(h.At-hits[i-1].At)/(2*fs)*1e3)
			}
		}
	}
	if p1.Count > 0 {
		p1.Rho = r3(p1.Rho / float64(p1.Count))
		p1.Fit = r3(mean(fits))
		if len(period) > 0 {
			p1.FrameMS = rp(minF(period), 100)
		}
		decodeS1S2(&soft, &cover, &p1)
		a.P1 = &p1
		a.Measured = append(a.Measured, fmt.Sprintf("P1 preamble seen %d× (ρ=%.2f)", p1.Count, p1.Rho))
		if p1.FrameMS != nil {
			a.Measured = append(a.Measured, fmt.Sprintf("T2 frame period %.2f ms (P1 spacing)", *p1.FrameMS))
		}
		switch {
		case p1.S1 == nil:
			a.System = "DVB-T2"
			a.Notes = append(a.Notes, "S1 not covered by the slices: T2 vs T2-Lite unknown")
		case *p1.S1 == 0 || *p1.S1 == 1:
			a.System = "DVB-T2"
			a.MISO = bp(*p1.S1 == 1)
		case *p1.S1 == 3 || *p1.S1 == 4:
			a.System = "T2-Lite"
			a.MISO = bp(*p1.S1 == 4)
		default:
			a.System = "DVB-T2"
			a.Notes = append(a.Notes, "S1 = "+s1Names[*p1.S1]+" (FEF or future extension frames)")
		}
		if p1.S1 != nil {
			a.Measured = append(a.Measured, fmt.Sprintf("S1=%d (%s), margin %.2f over %d bits", *p1.S1, p1.Preamble, p1.S1Conf, p1.S1Bits))
		}
		if p1.S2 != nil {
			a.Measured = append(a.Measured, fmt.Sprintf("S2=%d: FFT %s, GI group %s, mixed=%v (margin %.2f over %d bits)", *p1.S2, p1.FFT, p1.GIGroup, *p1.Mixed, p1.S2Conf, p1.S2Bits))
			if a.CP != nil && a.CP.FFT != p1.FFT {
				a.Notes = append(a.Notes, fmt.Sprintf("P1 S2 says %s but the CP analysis found %s", p1.FFT, a.CP.FFT))
			}
			if a.FFT == "" {
				a.FFT = p1.FFT
				a.Inferred = append(a.Inferred, "FFT size from P1 S2 only")
			}
		}
		// CFO: P1 gives it modulo/with integer fSH; the data CP refines it
		f := median(p1CFO)
		if cp.Mode.K > 0 {
			df := cp.Mode.df()
			f += math.Remainder(cp.CFO-f, df)
		}
		a.CFOHz = rp(f, 10)
	} else if cp.Mode.T {
		// --- DVB-T: TPS
		order := []int{1, 0, 2} // centre first
		var tr tpsResult
		for _, i := range order {
			if i >= len(sl) {
				continue
			}
			var h cpHyp
			for _, x := range detectCP(sl[i].X).All {
				if x.Mode == cp.Mode {
					h = x
				}
			}
			if h.Rho == 0 {
				continue
			}
			r := decodeTPS(sl[i].X, h, sl[i].OffHz)
			if r.Info != nil || tr.Info == nil && r.PilotFit > tr.PilotFit {
				tr = r
				if r.PilotFit >= 0.5 {
					a.CFOHz = rp(h.CFO+float64(r.KInt)*cp.Mode.df(), 10)
				}
			}
			if r.Info != nil {
				break
			}
		}
		if tr.Info != nil {
			a.System = "DVB-T"
			a.TPS = tr.Info
			a.MERDB = rp(tr.MER, 10)
			a.Measured = append(a.Measured, fmt.Sprintf("TPS decoded: %d frame(s) with valid BCH parity on %d TPS carriers", tr.Info.Frames, tr.Info.Carriers))
			a.Measured = append(a.Measured, fmt.Sprintf("MER ≈ %.1f dB from the continual pilots", tr.MER))
			if tr.Info.Mode != cp.Mode.FFTName() || tr.Info.GuardInterval != cp.Mode.GIName() {
				a.Notes = append(a.Notes, "TPS mode/GI differ from the CP analysis: "+tr.Info.Mode+" "+tr.Info.GuardInterval)
			}
			if tr.Info.CellID == nil && tr.Info.LengthInd == 31 {
				a.Notes = append(a.Notes, "cell ID signalled but not both bytes seen (needs two consecutive TPS frames)")
			}
		} else {
			a.System = "DVB-T"
			a.Inferred = append(a.Inferred, "DVB-T inferred: no P1 preamble and a DVB-T FFT/GI; TPS not decoded")
			if tr.PilotFit > 0 {
				a.Notes = append(a.Notes, fmt.Sprintf("continual-pilot fit %.2f", tr.PilotFit))
			}
		}
	} else if a.CP != nil {
		a.Inferred = append(a.Inferred, "no P1 found and the FFT/GI is not a DVB-T mode: probably DVB-T2 with P1 missed")
		a.System = "DVB-T2?"
		a.CFOHz = rp(cp.CFO, 10)
		a.Notes = append(a.Notes, "CFO is only known modulo one carrier spacing")
	}
	if a.CFOHz != nil {
		ppm := float64(ppmApplied) - *a.CFOHz/float64(centerHz)*1e6
		a.PPM = rp(ppm, 1000)
	}
	// --- confidence
	score := 0.0
	switch {
	case a.System == "DVB-T" && a.TPS != nil:
		score = 0.6 + 0.4*math.Min(1, float64(a.TPS.Frames)/2)
	case a.P1 != nil:
		score = 0.4 + 0.3*math.Min(1, a.P1.Rho/0.6)
		if a.P1.S1 != nil && a.P1.S1Conf > 0.2 {
			score += 0.15
		}
		if a.P1.S2 != nil && a.P1.S2Conf > 0.2 && a.CP != nil && a.CP.FFT == a.P1.FFT {
			score += 0.15
		}
	case a.CP != nil:
		score = 0.2 + 0.3*math.Min(1, a.CP.Margin/0.2)
	}
	a.Score = r3(math.Min(1, score))
	switch {
	case a.Score >= 0.8:
		a.Confidence = "high"
	case a.Score >= 0.5:
		a.Confidence = "medium"
	default:
		a.Confidence = "low"
	}
	if a.System == "unknown" && a.CP == nil {
		a.System = "none"
	}
	return a
}

func r3(v float64) float64 { return math.Round(v*1000) / 1000 }

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}

func minF(v []float64) float64 {
	m := math.Inf(1)
	for _, x := range v {
		m = math.Min(m, x)
	}
	return m
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s[len(s)/2]
}
