package cell

import (
	"math"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// LTE / NR physical-layer constants at the 1.92 MS/s capture rate: a
// 128-point FFT spans 128 subcarriers of 15 kHz, which covers the central
// 72 LTE subcarriers (PSS, SSS, PBCH, MIB) and the 127-subcarrier NR
// PSS/SSS.
const (
	SampleRate = 1_920_000
	nFFT       = 128
	cpFirst    = 10  // normal CP, first symbol of each 0.5 ms slot
	cpNormal   = 9   // normal CP, other symbols
	cpExt      = 32  // extended CP
	slotLen    = 960 // 0.5 ms
	halfFrame  = 9600
	frameLen   = 19200
	scHz       = 15000.0

	pssUseful = 832 // start of the PSS useful part within slot 0 / 10 (both CP types)
	fftBack   = 2   // FFT windows start this many samples into the CP
)

// lteSyncOffset maps sync-sequence index n (0..61) to the subcarrier offset
// from DC (-31..-1, +1..+31; the DC subcarrier is unused).
func lteSyncOffset(n int) int {
	if n < 31 {
		return n - 31
	}
	return n - 30
}

// binOf maps a subcarrier offset from DC to a 128-point FFT bin.
func binOf(off int) int { return (off + nFFT) % nFFT }

// kkOffset maps a local index of the central 72 subcarriers (0..71) to the
// subcarrier offset from DC.
func kkOffset(kk int) int {
	if kk < 36 {
		return kk - 36
	}
	return kk - 35
}

var pssRoots = [3]int{25, 29, 34}

// ltePSS returns d_u(n) (36.211 6.11.1.1).
func ltePSS(nid2 int) [62]complex64 {
	var d [62]complex64
	u := float64(pssRoots[nid2])
	for n := range 62 {
		var ph float64
		fn := float64(n)
		if n <= 30 {
			ph = -math.Pi * u * fn * (fn + 1) / 63
		} else {
			ph = -math.Pi * u * (fn + 1) * (fn + 2) / 63
		}
		d[n] = dsp.Cis(ph)
	}
	return d
}

// mseq31 generates a length-31 m-sequence (as ±1) with x(0..4) = 0,0,0,0,1
// and feedback x(i+5) = XOR of x(i+t) for the given taps.
func mseq31(taps ...int) [31]float32 {
	var x [31 + 5]uint8
	x[4] = 1
	for i := 0; i+5 < len(x); i++ {
		var v uint8
		for _, t := range taps {
			v ^= x[i+t]
		}
		x[i+5] = v
	}
	var s [31]float32
	for i := range s {
		s[i] = 1 - 2*float32(x[i])
	}
	return s
}

var (
	sssS = mseq31(2, 0)       // s~: x(i+5) = x(i+2) + x(i)
	sssC = mseq31(3, 0)       // c~: x(i+5) = x(i+3) + x(i)
	sssZ = mseq31(4, 2, 1, 0) // z~: x(i+5) = x(i+4) + x(i+2) + x(i+1) + x(i)
)

func sssM(nid1 int) (m0, m1 int) {
	qp := nid1 / 30
	q := (nid1 + qp*(qp+1)/2) / 30
	mp := nid1 + q*(q+1)/2
	m0 = mp % 31
	m1 = (m0 + mp/31 + 1) % 31
	return
}

// lteSSS returns the SSS d(n) (±1) for subframe 0 (sf5 false) or 5
// (36.211 6.11.2.1).
func lteSSS(nid1, nid2 int, sf5 bool) [62]float32 {
	m0, m1 := sssM(nid1)
	var d [62]float32
	for n := range 31 {
		s0 := sssS[(n+m0)%31]
		s1 := sssS[(n+m1)%31]
		c0 := sssC[(n+nid2)%31]
		c1 := sssC[(n+nid2+3)%31]
		z0 := sssZ[(n+m0%8)%31]
		z1 := sssZ[(n+m1%8)%31]
		if !sf5 {
			d[2*n] = s0 * c0
			d[2*n+1] = s1 * c1 * z0
		} else {
			d[2*n] = s1 * c0
			d[2*n+1] = s0 * c1 * z1
		}
	}
	return d
}

// goldSeq returns n bits of the length-31 Gold sequence c(n) (36.211 7.2).
func goldSeq(cinit uint32, n int) []uint8 {
	const nc = 1600
	l := n + nc + 31
	x1 := make([]uint8, l)
	x2 := make([]uint8, l)
	x1[0] = 1
	for i := range 31 {
		x2[i] = uint8(cinit >> i & 1)
	}
	for i := 0; i+31 < l; i++ {
		x1[i+31] = x1[i+3] ^ x1[i]
		x2[i+31] = x2[i+3] ^ x2[i+2] ^ x2[i+1] ^ x2[i]
	}
	c := make([]uint8, n)
	for i := range c {
		c[i] = x1[i+nc] ^ x2[i+nc]
	}
	return c
}

// lteCRS returns the 12 cell-specific reference symbols falling into the
// central 72 subcarriers for slot ns, symbol l (normal CP: ncp = 1). The
// central part always uses m' = 104..115, whatever the carrier bandwidth.
func lteCRS(nid, ns, l, ncp int) [12]complex64 {
	cinit := uint32(1024*(7*(ns+1)+l+1)*(2*nid+1) + 2*nid + ncp)
	c := goldSeq(cinit, 2*116)
	var r [12]complex64
	const a = 1 / math.Sqrt2
	for m := range 12 {
		mp := 104 + m
		r[m] = complex(float32(a*(1-2*float64(c[2*mp]))), float32(a*(1-2*float64(c[2*mp+1]))))
	}
	return r
}

// crsSymbols lists the CRS OFDM symbols (normal CP) of an antenna port
// within a slot and the frequency shift v of each.
func crsSymbols(port, ns int) [][2]int {
	switch port {
	case 0:
		return [][2]int{{0, 0}, {4, 3}}
	case 1:
		return [][2]int{{0, 3}, {4, 0}}
	case 2:
		return [][2]int{{1, 3 * (ns % 2)}}
	default:
		return [][2]int{{1, 3 + 3*(ns%2)}}
	}
}

// crsKK returns the local subcarrier index (0..71) of the m-th CRS of a
// symbol with shift v.
func crsKK(m, v, vshift int) int { return 6*m + (v+vshift)%6 }

// symStart returns the sample offset (from the frame start) of the useful
// part of symbol l in slot ns.
func symStart(ns, l int, ext bool) int {
	base := ns * slotLen
	if ext {
		return base + cpExt + l*(nFFT+cpExt)
	}
	if l == 0 {
		return base + cpFirst
	}
	return base + cpFirst + nFFT + (l-1)*(nFFT+cpNormal) + cpNormal
}

// LTE band definitions (36.101 table 5.7.3-1) and EARFCN.
type bandDef struct {
	Name     string
	DLLow    int64 // Hz, F_DL_low
	NOffs    int   // N_Offs-DL
	NR       string
	SweepLo  int64 // swept range (Hz)
	SweepHi  int64
	NRGSCNLo int
	NRGSCNHi int
}

var bandDefs = map[string]bandDef{
	// Europe uses 758–788 MHz of B28 (2x30 MHz APT lower part)
	"B28": {Name: "B28", DLLow: 758_000_000, NOffs: 9210, NR: "n28", SweepLo: 758_000_000, SweepHi: 788_000_000, NRGSCNLo: 1901, NRGSCNHi: 2002},
	"B20": {Name: "B20", DLLow: 791_000_000, NOffs: 6150, SweepLo: 791_000_000, SweepHi: 821_000_000},
	"B8":  {Name: "B8", DLLow: 925_000_000, NOffs: 3450, SweepLo: 925_000_000, SweepHi: 960_000_000},
}

// earfcn returns the downlink EARFCN of a centre frequency.
func earfcn(b bandDef, hz int64) int {
	return b.NOffs + int((hz-b.DLLow+50_000)/100_000)
}

// nrarfcn returns the NR-ARFCN of a frequency below 3 GHz (ΔF_Global 5 kHz).
func nrarfcn(hz int64) int { return int((hz + 2500) / 5000) }

// gscnFreq returns SS_REF for a GSCN below 3 GHz (38.101-1 5.4.3.1).
func gscnFreq(g int) int64 {
	// GSCN = 3N + (M-3)/2, M in {1,3,5}
	n := (g + 1) / 3
	m := 2*(g-3*n) + 3
	return int64(n)*1_200_000 + int64(m)*50_000
}
