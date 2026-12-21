package cell

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"sort"
	"sync"
)

// LTE cell search on a 1.92 MS/s capture centred on the carrier:
//
//  1. PSS: half-symbol correlation with the three Zadoff-Chu roots, folded
//     modulo 5 ms → N_ID2, timing, coarse CFO (±15 kHz).
//  2. SSS: equalised with the PSS channel estimate, all 168 N_ID1 × 2
//     half-frame hypotheses × normal/extended CP → N_ID1, frame timing, CP.
//     A second co-timed cell with the same N_ID2 is searched after
//     subtracting the first one's SSS.
//  3. CFO: cyclic-prefix correlation (fine, ±7.5 kHz) resolved with the
//     coarse estimate, then refined with the PSS phase across half frames.
//  4. Level: RSRP-like power per RE and SINR from the PSS and SSS channel
//     estimates (their correlation is signal, their difference noise and
//     interference).
//  5. MIB: CRS channel estimate, SFBC (1/2/4 ports), descrambling, rate
//     de-matching, tail-biting Viterbi, CRC with the antenna mask.

// LTECell is one detected cell.
type LTECell struct {
	PCI, NID1, NID2 int
	ExtCP           bool
	Tau             int     // PSS position in the capture (samples)
	PSSStat         float64 // PSS peak / noise
	SSSStat         float64 // SSS peak / noise
	RSRP            float64 // linear power per RE (full scale = 1)
	SINR            float64 // linear
	CFO             float64 // Hz
	MIB             *MIB
	PBCHTried       bool
}

var sssTable = sync.OnceValue(func() *[3][168][2][62]float32 {
	var t [3][168][2][62]float32
	for nid2 := range 3 {
		for nid1 := range 168 {
			t[nid2][nid1][0] = lteSSS(nid1, nid2, false)
			t[nid2][nid1][1] = lteSSS(nid1, nid2, true)
		}
	}
	return &t
})

func ltePSSReplica(nid2 int) [nFFT]complex64 {
	var buf [nFFT]complex64
	d := ltePSS(nid2)
	for n, v := range d {
		buf[binOf(lteSyncOffset(n))] = v
	}
	dsp.NewCFFT(nFFT).Inverse(buf[:])
	return buf
}

// lteSearcher holds reusable state; not safe for concurrent use.
type lteSearcher struct {
	corr *correlator
	fft  *dsp.CFFT
	pss  [3][62]complex64
	dec  pbchDecoder
	pfa  float64 // false-alarm probability per detector stage
}

func newLTESearcher() *lteSearcher {
	s := &lteSearcher{fft: dsp.NewCFFT(nFFT), pfa: 1e-3}
	var reps [][nFFT]complex64
	for i := range 3 {
		reps = append(reps, ltePSSReplica(i))
		s.pss[i] = ltePSS(i)
	}
	s.corr = newCorrelator(reps)
	return s
}

func (s *lteSearcher) fftAt(x []complex64, start int, cfo float64, out *[nFFT]complex64) bool {
	return fftWindow(s.fft, x, start, cfo, out)
}

// fftWindow returns the 1/N-scaled FFT of the 128-sample window whose
// useful part starts at start, derotated by cfo (phase referenced to
// sample 0 of x).
func fftWindow(f *dsp.CFFT, x []complex64, start int, cfo float64, out *[nFFT]complex64) bool {
	st := start - fftBack
	if st < 0 || st+nFFT > len(x) {
		return false
	}
	w := -2 * math.Pi * cfo / SampleRate
	ph := complex(math.Cos(w*float64(st)), math.Sin(w*float64(st)))
	step := complex(math.Cos(w), math.Sin(w))
	const inv = 1.0 / nFFT
	for i := range nFFT {
		v := dsp.C128(x[st+i]) * ph
		out[i] = complex64(v * inv)
		ph *= step
	}
	f.Forward(out[:])
	return true
}

// tauData holds the PSS and SSS subcarriers of every half-frame
// occurrence at one timing; detected cells are cancelled from it so that
// weaker co-timed cells (other sectors of the same site, or the same N_ID2)
// are detected on the residual.
type tauData struct {
	tau int
	cfo float64
	idx []int              // half-frame index of each occurrence (from tau)
	yp  [][62]complex64    // PSS symbol
	ys  [2][][62]complex64 // SSS symbol for normal / extended CP
}

var sssBack = [2]int{nFFT + cpNormal, nFFT + cpExt}

func (s *lteSearcher) loadTau(x []complex64, tau int, cfo float64) *tauData {
	d := &tauData{tau: tau, cfo: cfo}
	for t := tau; t+nFFT <= len(x); t += halfFrame {
		if t-sssBack[1]-fftBack < 0 {
			continue
		}
		var yp, y0, y1 [nFFT]complex64
		s.fftAt(x, t, cfo, &yp)
		s.fftAt(x, t-sssBack[0], cfo, &y0)
		s.fftAt(x, t-sssBack[1], cfo, &y1)
		var p, a, b [62]complex64
		for n := range 62 {
			k := binOf(lteSyncOffset(n))
			p[n], a[n], b[n] = yp[k], y0[k], y1[k]
		}
		d.idx = append(d.idx, (t-tau)/halfFrame)
		d.yp = append(d.yp, p)
		d.ys[0] = append(d.ys[0], a)
		d.ys[1] = append(d.ys[1], b)
	}
	return d
}

type sssHit struct {
	nid1, parity int
	ext          bool
	stat         float64
}

// minSSSStat and minSINR reject structured false alarms (correlation
// sidelobes of strong cells) that the Gamma noise model underestimates.
//
// Live data (indoor, 2026-12-21) showed false cells down to about -2 dB
// SINR, so a cell needs a decoded MIB or SINR >= minConfirmSINRdB
// (normal CP) / minExtSINRdB (extended CP, unused by Swedish operators)
// to be reported; minSINRdB only gates the MIB attempt.
const (
	minSSSStat       = 6.0
	minSINRdB        = -4.0
	minConfirmSINRdB = -1.5
	minExtSINRdB     = 0.0
	nrMinSINRdB      = 0.0
)

// sssDetect tests all N_ID1 × parity × CP hypotheses for root nid2, with
// the SSS equalised by the PSS channel estimate.
func (s *lteSearcher) sssDetect(d *tauData, nid2 int) (sssHit, bool) {
	if len(d.yp) == 0 {
		return sssHit{}, false
	}
	tab := &sssTable()[nid2]
	var best sssHit
	z := make([][62]complex64, len(d.yp))
	for cp := range 2 {
		for i := range d.yp {
			for n := range 62 {
				h := d.yp[i][n] * dsp.Conj(s.pss[nid2][n])
				z[i][n] = d.ys[cp][i][n] * dsp.Conj(h)
			}
		}
		nid1, par, stat := sssScan(tab, z, d.idx)
		if stat > best.stat {
			best = sssHit{nid1: nid1, parity: par, ext: cp == 1, stat: stat}
		}
	}
	thr := max(minSSSStat, gammaThreshold(len(d.yp), s.pfa/(168*2*2)))
	return best, best.stat >= thr
}

// sssScan tests all N_ID1 × parity hypotheses on equalised SSS symbols.
func sssScan(tab *[168][2][62]float32, z [][62]complex64, idx []int) (int, int, float64) {
	var metrics [336]float64
	bestN, bestP, bestV := 0, 0, -1.0
	for nid1 := range 168 {
		for par := range 2 {
			var m float64
			for i := range z {
				seq := &tab[nid1][(idx[i]+par)%2]
				var re, im float32
				for n := range 62 {
					re += real(z[i][n]) * seq[n]
					im += imag(z[i][n]) * seq[n]
				}
				m += float64(re*re + im*im)
			}
			metrics[nid1*2+par] = m
			if m > bestV {
				bestV, bestN, bestP = m, nid1, par
			}
		}
	}
	sort.Float64s(metrics[:])
	k := float64(len(z))
	noise := metrics[len(metrics)/2] / ((k - 1.0/3) / k)
	if noise <= 0 {
		return bestN, bestP, 0
	}
	return bestN, bestP, bestV / noise
}

// estimates returns the per-occurrence LS channel estimates from the PSS
// and from the SSS of a hypothesis.
func (s *lteSearcher) estimates(d *tauData, nid2 int, h sssHit) (hp, hs [][]complex64) {
	tab := &sssTable()[nid2]
	cp := 0
	if h.ext {
		cp = 1
	}
	for i := range d.yp {
		seq := &tab[h.nid1][(d.idx[i]+h.parity)%2]
		p := make([]complex64, 62)
		q := make([]complex64, 62)
		for n := range 62 {
			p[n] = d.yp[i][n] * dsp.Conj(s.pss[nid2][n])
			q[n] = d.ys[cp][i][n] * complex(seq[n], 0)
		}
		hp = append(hp, p)
		hs = append(hs, q)
	}
	return
}

// cancel subtracts a detected cell's PSS and SSS from the tau data.
func (s *lteSearcher) cancel(d *tauData, nid2 int, h sssHit) {
	tab := &sssTable()[nid2]
	cp := 0
	if h.ext {
		cp = 1
	}
	hp, hs := s.estimates(d, nid2, h)
	var ch [62]complex64
	for i := range d.yp {
		seq := &tab[h.nid1][(d.idx[i]+h.parity)%2]
		// the channel seen by both symbols, smoothed across subcarriers so
		// the subtraction removes this cell only
		for n := range 62 {
			ch[n] = (hp[i][n] + hs[i][n]) / 2
		}
		smoothSync(&ch)
		for n := range 62 {
			d.yp[i][n] -= ch[n] * s.pss[nid2][n]
			d.ys[cp][i][n] -= ch[n] * complex(seq[n], 0)
		}
	}
}

// syncRamp[n] undoes the phase ramp the FFT window backoff puts on sync
// subcarrier n.
var syncRamp = func() (r [62]complex64) {
	for n := range 62 {
		r[n] = dsp.Cis(2 * math.Pi * float64(lteSyncOffset(n)*fftBack) / nFFT)
	}
	return
}()

// smoothSync smooths a channel estimate over the 62 sync subcarriers
// (9-tap moving average after removing the window phase ramp).
func smoothSync(h *[62]complex64) {
	var t [62]complex64
	for n := range 62 {
		t[n] = h[n] * syncRamp[n]
	}
	for n := range 62 {
		var a complex64
		c := 0
		for j := max(0, n-4); j <= min(61, n+4); j++ {
			a += t[j]
			c++
		}
		h[n] = a / complex(float32(c), 0) * dsp.Conj(syncRamp[n])
	}
}

// cpCFO estimates the CFO from cyclic-prefix correlation given the slot
// timing (the PSS useful part at tau ends a slot). Result in ±7.5 kHz.
func cpCFO(x []complex64, tau int, ext bool) float64 {
	slot0 := (tau+nFFT)%slotLen - slotLen
	nsym := 7
	if ext {
		nsym = 6
	}
	var acc complex128
	for s := slot0; s < len(x); s += slotLen {
		for l := range nsym {
			u := s + symStart(0, l, ext)
			cp := cpNormal
			if ext {
				cp = cpExt
			} else if l == 0 {
				cp = cpFirst
			}
			lo := max(u-cp+2, 0)
			hi := min(u, len(x)-nFFT)
			for n := lo; n < hi; n++ {
				acc += dsp.C128(x[n] * dsp.Conj(x[n+nFFT]))
			}
		}
	}
	return -dsp.Phase(acc) / (2 * math.Pi * nFFT / SampleRate)
}

// search runs the full LTE cell search on x (centred on the carrier).
func (s *lteSearcher) search(x []complex64, wantMIB bool) []LTECell {
	nPer := min(8, (len(x)-nFFT)/halfFrame)
	if nPer < 1 {
		return nil
	}
	nOut := s.corr.run(x[:nPer*halfFrame+nFFT-1])
	s.corr.fold(nOut, halfFrame, nPer)
	k := 2 * nPer
	thr := gammaThreshold(k, s.pfa/(3*halfFrame))
	pk := s.corr.peaks(halfFrame, k, thr, 3, 16)
	// drop correlation sidelobes of much stronger peaks: cross-root
	// leakage at the same timing, and partial overlaps within a symbol
	var cand []peak
	for i, p := range pk {
		ghost := false
		for _, q := range pk[:i] {
			d := cycDist(p.tau, q.tau, halfFrame)
			if (q.tpl != p.tpl && d <= 2 && p.stat < q.stat/100) || (d > 2 && d < nFFT+16 && p.stat < q.stat/30) {
				ghost = true
			}
		}
		if !ghost {
			cand = append(cand, p)
		}
		if len(cand) == 6 {
			break
		}
	}
	var cells []LTECell
	seen := map[int]bool{}
	var datas []*tauData
	anchor := math.NaN()
	minSINR := math.Pow(10, minSINRdB/10)
	for _, p := range cand {
		coarse := s.corr.coarseCFO(p.tpl, p.tau, halfFrame, nPer, nOut)
		var d *tauData
		for _, e := range datas {
			if cycDist(e.tau, p.tau, halfFrame) <= 2 {
				d = e
			}
		}
		if d == nil {
			d = s.loadTau(x, p.tau, coarse)
			datas = append(datas, d)
		}
		for range 2 { // up to two cells per timing and root
			h, ok := s.sssDetect(d, p.tpl)
			if !ok {
				break
			}
			hp, hs := s.estimates(d, p.tpl, h)
			rsrp, sinr := levelFromEstimates(hp, hs)
			s.cancel(d, p.tpl, h)
			pci := 3*h.nid1 + p.tpl
			if sinr < minSINR || seen[pci] {
				continue
			}
			seen[pci] = true
			// all cells of a carrier share the CFO (base stations are
			// accurate to 0.05 ppm): the strongest cell's CP estimate
			// anchors the per-cell refinement of weaker ones
			fresh := math.IsNaN(anchor)
			if fresh {
				fine := cpCFO(x, d.tau, h.ext)
				anchor = fine + math.Round((coarse-fine)/scHz)*scHz
			}
			cfo := s.refineCFO(x, d.tau, anchor)
			c := LTECell{NID1: h.nid1, NID2: p.tpl, PCI: pci, ExtCP: h.ext, Tau: d.tau,
				PSSStat: p.stat, SSSStat: h.stat, RSRP: rsrp, SINR: sinr, CFO: cfo}
			if wantMIB && !c.ExtCP {
				c.PBCHTried = true
				c.MIB = s.decodeMIB(x, &c, h.parity)
			}
			need := minConfirmSINRdB
			if c.ExtCP {
				need = minExtSINRdB
			}
			if c.MIB == nil && sinr < math.Pow(10, need/10) {
				if fresh {
					anchor = math.NaN() // never anchor on an unconfirmed cell
				}
				continue
			}
			cells = append(cells, c)
		}
	}
	sort.Slice(cells, func(i, j int) bool { return cells[i].RSRP > cells[j].RSRP })
	return cells
}

func cycDist(a, b, n int) int {
	d := absInt(a-b) % n
	return min(d, n-d)
}

// refineCFO adds the residual from the phase progression of the PSS
// subcarriers over 5 ms (unambiguous within ±100 Hz). Per-subcarrier
// products make it independent of the channel and the FFT timing.
func (s *lteSearcher) refineCFO(x []complex64, tau int, cfo float64) float64 {
	var prev [nFFT]complex64
	var acc complex128
	n := 0
	for t := tau; t+nFFT <= len(x); t += halfFrame {
		var y [nFFT]complex64
		if !s.fftAt(x, t, cfo, &y) {
			continue
		}
		if n > 0 {
			for i := range 62 {
				k := binOf(lteSyncOffset(i))
				acc += dsp.C128(y[k] * dsp.Conj(prev[k]))
			}
		}
		prev = y
		n++
	}
	if n < 2 {
		return cfo
	}
	return cfo + dsp.Phase(acc)/(2*math.Pi*halfFrame/SampleRate)
}

// levelFromEstimates: the PSS and SSS LS estimates see the same channel,
// so their correlation is the signal power per RE and half their
// (phase-aligned) difference power the noise-plus-interference per RE.
func levelFromEstimates(hp, hs [][]complex64) (float64, float64) {
	var cross complex128
	cnt := 0
	for i := range hp {
		for n := range hp[i] {
			cross += dsp.C128(hp[i][n] * dsp.Conj(hs[i][n]))
			cnt++
		}
	}
	if cnt == 0 {
		return 0, 0
	}
	mag := math.Hypot(real(cross), imag(cross))
	sig := mag / float64(cnt)
	rot := complex64(cross / complex(mag+1e-30, 0))
	var nse float64
	for i := range hp {
		for n := range hp[i] {
			nse += float64(dsp.Abs2(hp[i][n] - hs[i][n]*rot))
		}
	}
	nse /= 2 * float64(cnt)
	sinr := 1e4
	if nse > 0 {
		sinr = min(sig/nse, 1e4)
	}
	return sig, sinr
}

// ---- PBCH / MIB ----

// chanEst estimates the channel of each port on the 72 central
// subcarriers of subframe 0 from the CRS of slots 0 and 1.
func (s *lteSearcher) chanEst(x []complex64, frame int, pci int, cfo float64, crs *[2][7][12]complex64) [4][72]complex64 {
	vshift := pci % 6
	var out [4][72]complex64
	var ys [2][7]*[nFFT]complex64
	for port := range 4 {
		var sum [72]complex64
		var cnt [72]int
		for ns := range 2 {
			for _, lv := range crsSymbols(port, ns) {
				l, v := lv[0], lv[1]
				if ys[ns][l] == nil {
					y := new([nFFT]complex64)
					if !s.fftAt(x, frame+symStart(ns, l, false), cfo, y) {
						continue
					}
					ys[ns][l] = y
				}
				y := ys[ns][l]
				for m := range 12 {
					kk := crsKK(m, v, vshift)
					sum[kk] += y[binOf(kkOffset(kk))] * dsp.Conj(crs[ns][l][m])
					cnt[kk]++
				}
			}
		}
		var pos []int
		var val []complex64
		for kk := range 72 {
			if cnt[kk] > 0 {
				pos = append(pos, kk)
				val = append(val, sum[kk]/complex(float32(cnt[kk]), 0))
			}
		}
		if len(pos) == 0 {
			continue
		}
		// 3-tap smoothing across neighbouring pilots
		sm := make([]complex64, len(val))
		for i := range val {
			a, n := val[i], float32(1)
			if i > 0 {
				a += val[i-1]
				n++
			}
			if i+1 < len(val) {
				a += val[i+1]
				n++
			}
			sm[i] = a / complex(n, 0)
		}
		j := 0
		for kk := range 72 {
			for j+1 < len(pos) && pos[j+1] <= kk {
				j++
			}
			switch {
			case kk <= pos[0]:
				out[port][kk] = sm[0]
			case j+1 >= len(pos):
				out[port][kk] = sm[len(sm)-1]
			default:
				f := float32(kk-pos[j]) / float32(pos[j+1]-pos[j])
				out[port][kk] = sm[j]*complex(1-f, 0) + sm[j+1]*complex(f, 0)
			}
		}
	}
	return out
}

// pbchLLR equalises the PBCH REs of one frame for a port count and writes
// 480 soft bits (positive = bit 0).
func pbchLLR(y *[4][nFFT]complex64, h *[4][72]complex64, res *[pbchREs][2]uint8, ports int, out []float32) {
	var xs [pbchREs]complex64
	re := func(i int) (complex64, int) {
		l, kk := int(res[i][0]), int(res[i][1])
		return y[l][binOf(kkOffset(kk))], kk
	}
	switch ports {
	case 1:
		for i := range pbchREs {
			v, kk := re(i)
			xs[i] = v * dsp.Conj(h[0][kk])
		}
	default:
		for i := 0; i < pbchREs; i += 2 {
			r0, k0 := re(i)
			r1, k1 := re(i + 1)
			pa, pb := 0, 1
			if ports == 4 {
				if i%4 == 0 {
					pa, pb = 0, 2
				} else {
					pa, pb = 1, 3
				}
			}
			h0 := (h[pa][k0] + h[pa][k1]) / 2
			h1 := (h[pb][k0] + h[pb][k1]) / 2
			xs[i] = dsp.Conj(h0)*r0 + h1*dsp.Conj(r1)
			xs[i+1] = dsp.Conj(h0)*r1 - h1*dsp.Conj(r0)
		}
	}
	for i, v := range xs {
		out[2*i] = real(v)
		out[2*i+1] = imag(v)
	}
}

func (s *lteSearcher) decodeMIB(x []complex64, c *LTECell, parity int) *MIB {
	scr := pbchScrambling(c.PCI)
	res := pbchREList(c.PCI % 6)
	var crs [2][7][12]complex64
	for ns := range 2 {
		for _, l := range []int{0, 1, 4} {
			crs[ns][l] = lteCRS(c.PCI, ns, l, 1)
		}
	}
	type frameData struct {
		start int
		llr   [3][pbchPerFrm]float32 // per port hypothesis 1, 2, 4
	}
	var frames []frameData
	portsList := [3]int{1, 2, 4}
	for t := c.Tau; t+nFFT <= len(x); t += halfFrame {
		if ((t-c.Tau)/halfFrame+parity)%2 != 0 {
			continue
		}
		f := t - pssUseful
		if f-fftBack-cpFirst < 0 || f+2*slotLen > len(x) {
			continue
		}
		h := s.chanEst(x, f, c.PCI, c.CFO, &crs)
		var y [4][nFFT]complex64
		ok := true
		for l := range 4 {
			ok = ok && s.fftAt(x, f+symStart(1, l, false), c.CFO, &y[l])
		}
		if !ok {
			continue
		}
		fd := frameData{start: f}
		for pi, p := range portsList {
			pbchLLR(&y, &h, &res, p, fd.llr[pi][:])
		}
		frames = append(frames, fd)
	}
	var tmp [pbchPerFrm]float32
	// try decodes frames group[0..] as segments seg0, seg0+1, ... and
	// returns the MIB with the SFN of group[0].
	try := func(group []frameData, seg0, pi int) *MIB {
		s.dec.reset()
		for j, fd := range group {
			seg := seg0 + j
			for k, v := range fd.llr[pi] {
				if scr[seg*pbchPerFrm+k] == 1 {
					v = -v
				}
				tmp[k] = v
			}
			s.dec.combine(tmp[:], seg)
		}
		bits, _ := s.dec.viterbi()
		m, ok := checkMIB(bits, seg0)
		if !ok || m.Ports != portsList[pi] {
			return nil
		}
		return &m
	}
	report := func(m *MIB, fi int) *MIB {
		// SFN of the first usable captured frame
		m.SFN = (m.SFN + 1024 - (frames[fi].start-frames[0].start)/frameLen%1024) % 1024
		return m
	}
	for fi := range frames {
		for seg := range 4 {
			for pi := range portsList {
				if m := try(frames[fi:fi+1], seg, pi); m != nil {
					return report(m, fi)
				}
			}
		}
	}
	// combine consecutive frames of one 40 ms TTI
	for fi := range frames {
		for seg := range 3 {
			n := min(4-seg, len(frames)-fi)
			if n < 2 {
				continue
			}
			ok := true
			for j := 1; j < n; j++ {
				if frames[fi+j].start-frames[fi+j-1].start != frameLen {
					ok = false
				}
			}
			if !ok {
				continue
			}
			for pi := range portsList {
				if m := try(frames[fi:fi+n], seg, pi); m != nil {
					return report(m, fi)
				}
			}
		}
	}
	return nil
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

const (
	lteTuneOffset = 120_000 // LO above the carrier, keeps the DC spike off the DC subcarrier
	lteCaptureLen = 163_840 // 85 ms: 8 half frames for the PSS + whole frames for the MIB
)
