package cell

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"sort"
	"sync"
)

// 5G NR SSB search (15 kHz SCS, n28) on a 1.92 MS/s capture centred on a
// sync-raster frequency (SS_REF): PSS (3 m-sequences, length 127) → N_ID2
// and timing, SSS (336 Gold sequences, two symbols later) → N_ID1, then
// SSB-level RSRP/SINR from the PSS and SSS channel estimates. The PBCH is
// not decoded: the SSB is 240 subcarriers (3.6 MHz) wide, beyond the
// usable bandwidth of the capture.

// NRCell is one detected NR cell (SSB).
type NRCell struct {
	PCI, NID1, NID2 int
	Tau             int
	PSSStat         float64
	SSSStat         float64
	RSRP            float64 // linear per RE
	SINR            float64 // linear
	CFO             float64 // Hz
	SSBs            int     // SS blocks of this PCI seen per period (beams)
}

var nrSSSTable = sync.OnceValue(func() *[3][336][127]float32 {
	var t [3][336][127]float32
	for nid2 := range 3 {
		for nid1 := range 336 {
			t[nid2][nid1] = nrSSS(nid1, nid2)
		}
	}
	return &t
})

func nrPSSReplica(nid2 int) [nFFT]complex64 {
	var buf [nFFT]complex64
	d := nrPSS(nid2)
	for n, v := range d {
		buf[binOf(nrOffset(n))] = complex(v, 0)
	}
	dsp.NewCFFT(nFFT).Inverse(buf[:])
	return buf
}

type nrSearcher struct {
	corr *correlator
	fft  *dsp.CFFT
	pss  [3][127]float32
	pfa  float64
}

func newNRSearcher() *nrSearcher {
	s := &nrSearcher{fft: dsp.NewCFFT(nFFT), pfa: 1e-3}
	var reps [][nFFT]complex64
	for i := range 3 {
		reps = append(reps, nrPSSReplica(i))
		s.pss[i] = nrPSS(i)
	}
	s.corr = newCorrelator(reps)
	return s
}

// estimates returns the PSS and SSS LS channel estimates of every SSB
// occurrence (period 20 ms) of a cell.
func (s *nrSearcher) estimates(x []complex64, tau, nid1, nid2 int, cfo float64) (hp, hs [][]complex64) {
	sss := &nrSSSTable()[nid2][nid1]
	for t := tau; t+nrSSSDelay+nFFT <= len(x); t += nrPeriod {
		var yp, ys [nFFT]complex64
		if !fftWindow(s.fft, x, t, cfo, &yp) || !fftWindow(s.fft, x, t+nrSSSDelay, cfo, &ys) {
			continue
		}
		p := make([]complex64, nrSeqLen)
		q := make([]complex64, nrSeqLen)
		for n := range nrSeqLen {
			b := binOf(nrOffset(n))
			p[n] = yp[b] * complex(s.pss[nid2][n], 0)
			q[n] = ys[b] * complex(sss[n], 0)
		}
		hp = append(hp, p)
		hs = append(hs, q)
	}
	return
}

func (s *nrSearcher) search(x []complex64) []NRCell {
	nPer := min(2, (len(x)-nFFT-nrSSSDelay)/nrPeriod)
	if nPer < 1 {
		return nil
	}
	nOut := s.corr.run(x[:nPer*nrPeriod+nFFT-1])
	s.corr.fold(nOut, nrPeriod, nPer)
	k := 2 * nPer
	thr := gammaThreshold(k, s.pfa/(3*nrPeriod))
	pk := s.corr.peaks(nrPeriod, k, thr, 4, 16)
	tab := nrSSSTable()
	byPCI := map[int]*NRCell{}
	tried := 0
	for i, p := range pk {
		leak := false
		for _, q := range pk[:i] {
			if q.tpl != p.tpl && absInt(p.tau-q.tau) <= 2 && p.stat < q.stat/30 {
				leak = true
			}
		}
		if leak {
			continue
		}
		if tried++; tried > 8 {
			break
		}
		coarse := s.corr.coarseCFO(p.tpl, p.tau, nrPeriod, nPer, nOut)
		// SSS, equalised with the PSS estimate
		var z [][127]complex64
		for t := p.tau; t+nrSSSDelay+nFFT <= len(x); t += nrPeriod {
			var yp, ys [nFFT]complex64
			if !fftWindow(s.fft, x, t, coarse, &yp) || !fftWindow(s.fft, x, t+nrSSSDelay, coarse, &ys) {
				continue
			}
			var zi [127]complex64
			for n := range nrSeqLen {
				b := binOf(nrOffset(n))
				zi[n] = ys[b] * dsp.Conj(yp[b]*complex(s.pss[p.tpl][n], 0))
			}
			z = append(z, zi)
		}
		if len(z) == 0 {
			continue
		}
		var metrics [336]float64
		bestN, bestV := 0, -1.0
		for nid1 := range 336 {
			seq := &tab[p.tpl][nid1]
			var m float64
			for i := range z {
				var re, im float32
				for n := range nrSeqLen {
					re += real(z[i][n]) * seq[n]
					im += imag(z[i][n]) * seq[n]
				}
				m += float64(re*re + im*im)
			}
			metrics[nid1] = m
			if m > bestV {
				bestN, bestV = nid1, m
			}
		}
		sorted := metrics
		sort.Float64s(sorted[:])
		kk := float64(len(z))
		noise := sorted[168] / ((kk - 1.0/3) / kk)
		stat := 0.0
		if noise > 0 {
			stat = bestV / noise
		}
		if stat < max(minSSSStat, gammaThreshold(len(z), s.pfa/336)) {
			continue
		}
		// fine CFO from the PSS→SSS phase (±3.5 kHz around the coarse value)
		hp, hs := s.estimates(x, p.tau, bestN, p.tpl, coarse)
		var cross complex128
		for i := range hp {
			for n := range hp[i] {
				cross += dsp.C128(hs[i][n] * dsp.Conj(hp[i][n]))
			}
		}
		cfo := coarse + dsp.Phase(cross)/(2*math.Pi*nrSSSDelay/SampleRate)
		hp, hs = s.estimates(x, p.tau, bestN, p.tpl, cfo)
		rsrp, sinr := levelFromEstimates(hp, hs)
		if sinr < math.Pow(10, nrMinSINRdB/10) {
			continue
		}
		pci := 3*bestN + p.tpl
		if c, ok := byPCI[pci]; ok {
			c.SSBs++
			if rsrp <= c.RSRP {
				continue
			}
		} else {
			byPCI[pci] = &NRCell{SSBs: 1}
		}
		c := byPCI[pci]
		*c = NRCell{PCI: pci, NID1: bestN, NID2: p.tpl, Tau: p.tau, PSSStat: p.stat, SSSStat: stat,
			RSRP: rsrp, SINR: sinr, CFO: cfo, SSBs: c.SSBs}
	}
	out := make([]NRCell, 0, len(byPCI))
	for _, c := range byPCI {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RSRP > out[j].RSRP })
	return out
}
