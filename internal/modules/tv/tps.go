package tv

import (
	"math"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// DVB-T TPS decoding (EN 300 744 §4.6) on a slice.
//
// TPS carriers carry one bit per OFDM symbol, DBPSK-coded across symbols:
// the product Y_l·conj(Y_{l-1}) of a TPS carrier is positive for s_l = 0
// and negative for s_l = 1 (l = 1..67 of a 68-symbol frame). Continual
// pilots have a constant value, so their products give the common phase
// error per symbol pair; they also find the integer carrier offset
// (dongle error in whole carrier spacings). The frame is found by the
// 16-bit sync word, checked with the BCH(67,53) parity and decoded.

// TPSInfo is a decoded TPS frame.
type TPSInfo struct {
	Constellation string `json:"constellation"`
	Hierarchy     string `json:"hierarchy"`
	CodeRateHP    string `json:"code_rate_hp"`
	CodeRateLP    string `json:"code_rate_lp"`
	GuardInterval string `json:"guard_interval"`
	Mode          string `json:"mode"`
	CellID        *int   `json:"cell_id"` // when signalled (length indicator 31) and both bytes seen
	LengthInd     int    `json:"length_indicator"`
	Frames        int    `json:"frames"`   // TPS frames decoded with valid BCH parity
	BadBCH        int    `json:"bad_bch"`  // frames found by sync word but failing parity
	Carriers      int    `json:"carriers"` // TPS carriers used (inside the slice)
}

var (
	tpsSyncEven = [16]byte{0, 0, 1, 1, 0, 1, 0, 1, 1, 1, 1, 0, 1, 1, 1, 0}
	tpsSyncOdd  = [16]byte{1, 1, 0, 0, 1, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 1}
)

// tpsBCHOK checks the BCH(67,53) parity of s[1..67] (s[0] unused).
// Generator x^14+x^9+x^8+x^6+x^5+x^4+x^2+x+1; the code is shortened from
// BCH(127,113) by 60 leading zeros.
func tpsBCHOK(s []byte) bool {
	return tpsParity(s) == tpsParityBits(s)
}

func tpsParity(s []byte) uint16 {
	var reg uint16
	for i := range 113 {
		var d byte
		if i >= 60 {
			d = s[1+i-60]
		}
		fb := (uint16(d) ^ reg) & 1
		reg >>= 1
		reg |= fb << 13
		if fb != 0 {
			reg ^= 1<<12 | 1<<11 | 1<<9 | 1<<8 | 1<<7 | 1<<5 | 1<<4
		}
	}
	return reg & 0x3fff
}

func tpsParityBits(s []byte) uint16 {
	var v uint16
	for i := range 14 {
		v |= uint16(s[54+i]&1) << i
	}
	return v
}

func bitsVal(s []byte, from, to int) int {
	v := 0
	for i := from; i <= to; i++ {
		v = v<<1 | int(s[i])
	}
	return v
}

// tpsCarrierSets returns the continual pilot and TPS carriers for a mode.
func tpsCarrierSets(k int) (cp, tps []int16) {
	if k == 2 {
		return cpCarriers2K, tpsCarriers2K
	}
	return cpCarriers8K, tpsCarriers8K
}

// tpsResult is the outcome of decodeTPS.
type tpsResult struct {
	Info     *TPSInfo
	KInt     int     // integer carrier offset found
	PilotFit float64 // mean continual-pilot coherence (0..1)
	MER      float64 // dB, from the continual pilots' differential spread
}

// decodeTPS works on a slice tuned offHz from the channel centre, with
// the CP hypothesis h (DVB-T 2K or 8K).
func decodeTPS(x []complex64, h cpHyp, offHz float64) tpsResult {
	var r tpsResult
	m := h.Mode
	if m.K != 2 && m.K != 8 {
		return r
	}
	y := append([]complex64(nil), x...)
	dsp.Mix(y, -h.CFO, fs)
	syms := symbols(y, m, h.Start)
	if len(syms) < 70 {
		return r
	}
	n := m.N()
	df := m.df()
	_, kc := m.carriers()
	off := int(math.Round(offHz / df))
	maxB := int(sliceHalf / df)
	cps, tpss := tpsCarrierSets(m.K)
	// per-bin coherence of the symbol-to-symbol products
	coh := make([]float64, n)
	for b := range n {
		var s complex128
		var a float64
		for l := 1; l < len(syms); l++ {
			v := dsp.C128(syms[l][b] * dsp.Conj(syms[l-1][b]))
			s += v
			a += cmplxAbs(v)
		}
		if a > 0 {
			coh[b] = cmplxAbs(s) / a
		}
	}
	binOf := func(k int16, kint int) (int, bool) {
		b := int(k) - kc - off + kint
		if b < -maxB || b > maxB {
			return 0, false
		}
		return b + n/2, true
	}
	// integer offset search: ±20 kHz
	rng := int(math.Ceil(20_000 / df))
	best, bestK := -1.0, 0
	for kint := -rng; kint <= rng; kint++ {
		var s float64
		cnt := 0
		for _, k := range cps {
			if b, ok := binOf(k, kint); ok {
				s += coh[b]
				cnt++
			}
		}
		if cnt >= 3 && s/float64(cnt) > best {
			best, bestK = s/float64(cnt), kint
		}
	}
	r.KInt, r.PilotFit = bestK, math.Max(0, best)
	if best < 0.5 {
		return r
	}
	var cpBins, tpsBins []int
	for _, k := range cps {
		if b, ok := binOf(k, bestK); ok {
			cpBins = append(cpBins, b)
		}
	}
	for _, k := range tpss {
		if b, ok := binOf(k, bestK); ok {
			tpsBins = append(tpsBins, b)
		}
	}
	if len(tpsBins) == 0 {
		return r
	}
	// pilot MER: spread of the CPE-corrected differential pilot products
	var sig, errp float64
	bits := make([]byte, len(syms))
	soft := make([]float64, len(syms))
	for l := 1; l < len(syms); l++ {
		var z complex128
		for _, b := range cpBins {
			z += dsp.C128(syms[l][b] * dsp.Conj(syms[l-1][b]))
		}
		rot := complex(1, 0)
		if a := cmplxAbs(z); a > 0 {
			rot = complex(real(z)/a, -imag(z)/a)
		}
		mean := cmplxAbs(z) / float64(len(cpBins))
		for _, b := range cpBins {
			v := dsp.C128(syms[l][b]*dsp.Conj(syms[l-1][b])) * rot
			e := v - complex(mean, 0)
			sig += mean * mean
			errp += real(e)*real(e) + imag(e)*imag(e)
		}
		var t complex128
		for _, b := range tpsBins {
			t += dsp.C128(syms[l][b]*dsp.Conj(syms[l-1][b])) * rot
		}
		soft[l] = real(t)
		if real(t) < 0 {
			bits[l] = 1
		}
	}
	if errp > 0 {
		// the differential product doubles the noise: MER ≈ ratio + 3 dB
		r.MER = 10*math.Log10(sig/errp) + 3
	}
	info := &TPSInfo{Carriers: len(tpsBins)}
	cellHi, cellLo := -1, -1
	var first []byte
	for p := 1; p+66 < len(bits); p++ {
		e, o := 0, 0
		for i := range 16 {
			if bits[p+i] != tpsSyncEven[i] {
				e++
			}
			if bits[p+i] != tpsSyncOdd[i] {
				o++
			}
		}
		if e > 1 && o > 1 {
			continue
		}
		s := make([]byte, 68)
		copy(s[1:], bits[p:p+67])
		if !tpsBCHOK(s) {
			info.BadBCH++
			continue
		}
		info.Frames++
		if first == nil {
			first = s
		}
		li := bitsVal(s, 17, 22)
		fn := bitsVal(s, 23, 24)
		if li == 31 {
			if fn%2 == 0 {
				cellHi = bitsVal(s, 40, 47)
			} else {
				cellLo = bitsVal(s, 40, 47)
			}
		}
		p += 66
	}
	if first == nil {
		return r
	}
	s := first
	info.LengthInd = bitsVal(s, 17, 22)
	info.Constellation = tpsConst[bitsVal(s, 25, 26)]
	info.Hierarchy = tpsHier[bitsVal(s, 27, 29)]
	info.CodeRateHP = tpsCR[bitsVal(s, 30, 32)]
	info.CodeRateLP = tpsCR[bitsVal(s, 33, 35)]
	info.GuardInterval = tpsGI[bitsVal(s, 36, 37)]
	info.Mode = tpsMode[bitsVal(s, 38, 39)]
	if info.Hierarchy == "none" {
		info.CodeRateLP = "" // not used without hierarchy
	}
	if cellHi >= 0 && cellLo >= 0 {
		id := cellHi<<8 | cellLo
		info.CellID = &id
	}
	r.Info = info
	return r
}
