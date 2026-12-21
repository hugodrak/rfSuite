package cell

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"math/rand/v2"
)

// Synthetic LTE / NR baseband generators (used by the sim source and the
// tests). They render the central 128 subcarriers at 1.92 MS/s with real
// PSS/SSS/CRS/PBCH (LTE) or PSS/SSS (NR) content; each resource element has
// unit amplitude.

// LTECellParams describes a synthetic LTE cell.
type LTECellParams struct {
	PCI      int
	BWRB     int     // MIB DL bandwidth (6..100 RB)
	Ports    int     // 1, 2 or 4 CRS ports
	PHICHExt bool    // MIB phich-Duration extended
	PHICHNg  int     // 0..3 (1/6, 1/2, 1, 2)
	Load     float64 // fraction of data REs carrying random QPSK
	SFN0     int     // SFN of frame 0
}

// lteGen renders radio frames of one cell.
type lteGen struct {
	p    LTECellParams
	h    [4]complex64 // flat channel per antenna port
	rng  *rand.Rand
	fft  *dsp.CFFT
	pss  [62]complex64
	sss  [2][62]float32
	crs  [20][7][12]complex64 // per slot / symbol (only CRS symbols filled)
	res  [pbchREs][2]uint8
	grid [7][72]complex64
	buf  [nFFT]complex64
}

func newLTEGen(p LTECellParams, seed uint64) *lteGen {
	if p.Ports == 0 {
		p.Ports = 1
	}
	if p.BWRB == 0 {
		p.BWRB = 50
	}
	g := &lteGen{p: p, rng: rand.New(rand.NewPCG(seed, uint64(p.PCI))), fft: dsp.NewCFFT(nFFT)}
	g.h = [4]complex64{1, dsp.Cis(1.1) * 0.8, dsp.Cis(-2.0) * 0.6, dsp.Cis(2.6) * 0.5}
	nid1, nid2 := p.PCI/3, p.PCI%3
	g.pss = ltePSS(nid2)
	g.sss[0] = lteSSS(nid1, nid2, false)
	g.sss[1] = lteSSS(nid1, nid2, true)
	for ns := range 20 {
		for l := range 7 {
			g.crs[ns][l] = lteCRS(p.PCI, ns, l, 1)
		}
	}
	g.res = pbchREList(p.PCI % 6)
	return g
}

func (g *lteGen) qpsk() complex64 {
	const a = 1 / math.Sqrt2
	re, im := float32(a), float32(a)
	if g.rng.IntN(2) == 1 {
		re = -re
	}
	if g.rng.IntN(2) == 1 {
		im = -im
	}
	return complex(re, im)
}

// frame renders radio frame sfn into out (len frameLen).
func (g *lteGen) frame(sfn int, out []complex64) {
	p := g.p
	vshift := p.PCI % 6
	// PBCH symbols for this frame (per port, after SFBC precoding)
	var pb [4][pbchREs]complex64
	{
		a := mibPayload(p.BWRB, p.PHICHExt, p.PHICHNg, sfn)
		bits := pbchEncode(mibAttach(a, p.Ports), p.PCI)
		seg := sfn % 4
		const s = 1 / math.Sqrt2
		var x [pbchREs]complex64
		for i := range x {
			b0, b1 := bits[seg*pbchPerFrm+2*i], bits[seg*pbchPerFrm+2*i+1]
			x[i] = complex(float32(s*(1-2*float64(b0))), float32(s*(1-2*float64(b1))))
		}
		switch p.Ports {
		case 1:
			pb[0] = x
		case 2:
			for i := 0; i < pbchREs; i += 2 {
				x0, x1 := x[i], x[i+1]
				pb[0][i], pb[1][i] = x0*s, -dsp.Conj(x1)*s
				pb[0][i+1], pb[1][i+1] = x1*s, dsp.Conj(x0)*s
			}
		default:
			for i := 0; i < pbchREs; i += 4 {
				x0, x1, x2, x3 := x[i], x[i+1], x[i+2], x[i+3]
				pb[0][i], pb[2][i] = x0*s, -dsp.Conj(x1)*s
				pb[0][i+1], pb[2][i+1] = x1*s, dsp.Conj(x0)*s
				pb[1][i+2], pb[3][i+2] = x2*s, -dsp.Conj(x3)*s
				pb[1][i+3], pb[3][i+3] = x3*s, dsp.Conj(x2)*s
			}
		}
	}
	for ns := range 20 {
		// occupancy of this slot: 0 free, 1 used
		var used [7][72]bool
		for l := range 7 {
			clear(g.grid[l][:])
		}
		// CRS: all real ports; reserve them
		for port := range p.Ports {
			for _, lv := range crsSymbols(port, ns) {
				l, v := lv[0], lv[1]
				for m := range 12 {
					kk := crsKK(m, v, vshift)
					g.grid[l][kk] += g.h[port] * g.crs[ns][l][m]
					used[l][kk] = true
				}
			}
		}
		if ns == 0 || ns == 10 {
			sf := 0
			if ns == 10 {
				sf = 1
			}
			for n := range 62 {
				kk := n + 5
				g.grid[6][kk] = g.h[0] * g.pss[n]
				g.grid[5][kk] = g.h[0] * complex(g.sss[sf][n], 0)
			}
			for kk := range 72 {
				used[5][kk], used[6][kk] = true, true
			}
		}
		if ns == 1 {
			for l := range 2 { // reserved CRS REs of 4 ports
				for kk := range 72 {
					if kk%3 == vshift%3 {
						used[l][kk] = true
					}
				}
			}
			for i, re := range g.res {
				l, kk := int(re[0]), int(re[1])
				var v complex64
				for port := range p.Ports {
					v += g.h[port] * pb[port][i]
				}
				g.grid[l][kk] = v
				used[l][kk] = true
			}
		}
		for l := range 7 {
			for kk := range 72 {
				if !used[l][kk] && g.rng.Float64() < p.Load {
					g.grid[l][kk] = g.qpsk()
				}
			}
			clear(g.buf[:])
			for kk := range 72 {
				g.buf[binOf(kkOffset(kk))] = g.grid[l][kk]
			}
			g.fft.Inverse(g.buf[:])
			st := symStart(ns, l, false)
			cp := cpNormal
			if l == 0 {
				cp = cpFirst
			}
			copy(out[st:st+nFFT], g.buf[:])
			copy(out[st-cp:st], g.buf[nFFT-cp:])
		}
	}
}

// nrGen renders 20 ms SSB periods of one NR cell: SS/PBCH blocks at
// symbols 2 and 8 of the first slot (case A), random data elsewhere.
type nrGen struct {
	pci  int
	load float64
	rng  *rand.Rand
	fft  *dsp.CFFT
	pss  [127]float32
	sss  [127]float32
	buf  [nFFT]complex64
}

var nrSSBSymbols = []int{2, 8}

func newNRGen(pci int, load float64, seed uint64) *nrGen {
	return &nrGen{pci: pci, load: load, rng: rand.New(rand.NewPCG(seed, uint64(pci)+7)), fft: dsp.NewCFFT(nFFT),
		pss: nrPSS(pci % 3), sss: nrSSS(pci/3, pci%3)}
}

// period renders one 20 ms SSB period into out (len nrPeriod).
func (g *nrGen) period(out []complex64) {
	const a = 1 / math.Sqrt2
	for ns := range nrPeriod / slotLen {
		for l := range 7 {
			sym := (ns/2)*14 + (ns%2)*7 + l // symbol index within the 1 ms slot grid
			clear(g.buf[:])
			ssb := -1
			for _, s := range nrSSBSymbols {
				if ns < 2 && sym >= s && sym < s+4 {
					ssb = sym - s
				}
			}
			for off := -64; off < 64; off++ {
				var v complex64
				switch {
				case ssb == 0 || ssb == 2:
					if n := off + 64; n < 127 {
						if ssb == 0 {
							v = complex(g.pss[n], 0)
						} else {
							v = complex(g.sss[n], 0)
						}
					}
				case ssb == 1 || ssb == 3:
					v = complex(float32(a*float64(1-2*g.rng.IntN(2))), float32(a*float64(1-2*g.rng.IntN(2))))
				default:
					if g.rng.Float64() < g.load {
						v = complex(float32(a*float64(1-2*g.rng.IntN(2))), float32(a*float64(1-2*g.rng.IntN(2))))
					}
				}
				g.buf[binOf(off)] = v
			}
			g.fft.Inverse(g.buf[:])
			st := symStart(ns, l, false)
			cp := cpNormal
			if l == 0 {
				cp = cpFirst
			}
			copy(out[st:st+nFFT], g.buf[:])
			copy(out[st-cp:st], g.buf[nFFT-cp:])
		}
	}
}
