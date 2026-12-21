package cell

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// synth renders n samples of the given LTE cells (power per RE in dB,
// timing offset in samples) plus white noise (per-RE dB) at a CFO.
type synthCell struct {
	p      LTECellParams
	db     float64
	offset int
}

func synthLTE(cells []synthCell, n int, cfo, noiseDB float64, seed uint64) []complex64 {
	x := make([]complex64, n)
	for ci, c := range cells {
		g := newLTEGen(c.p, seed+uint64(ci))
		a := complex(float32(math.Pow(10, c.db/20)), 0)
		fr := make([]complex64, frameLen)
		for f := -1; f*frameLen+c.offset < n; f++ {
			g.frame((c.p.SFN0+f+1024)%1024, fr)
			for i, v := range fr {
				j := f*frameLen + c.offset + i
				if j >= 0 && j < n {
					x[j] += v * a
				}
			}
		}
	}
	rng := rand.New(rand.NewPCG(seed, 99))
	// per-RE noise power σ²: time-domain variance = 128·σ² over the full band
	sd := math.Sqrt(math.Pow(10, noiseDB/10) * nFFT / 2)
	w := 2 * math.Pi * cfo / SampleRate
	for i := range x {
		x[i] = x[i]*dsp.Cis(w*float64(i)) + complex(float32(rng.NormFloat64()*sd), float32(rng.NormFloat64()*sd))
	}
	return x
}

func TestPBCHCodingRoundTrip(t *testing.T) {
	a := mibPayload(50, false, 2, 517)
	for _, ports := range []int{1, 2, 4} {
		c := mibAttach(a, ports)
		bits := pbchEncode(c, 301)
		scr := pbchScrambling(301)
		var d pbchDecoder
		seg := 517 % 4
		llr := make([]float32, pbchPerFrm)
		for k := range llr {
			b := bits[seg*pbchPerFrm+k] ^ scr[seg*pbchPerFrm+k]
			llr[k] = 1 - 2*float32(b)
		}
		d.combine(llr, seg)
		got, _ := d.viterbi()
		m, ok := checkMIB(got, seg)
		if !ok || m.BWRB != 50 || m.SFN != 517 || m.PHICHNg != "1" || m.Ports != ports {
			t.Fatalf("ports %d: %+v ok=%v", ports, m, ok)
		}
	}
}

func TestLTESearchSingle(t *testing.T) {
	x := synthLTE([]synthCell{{p: LTECellParams{PCI: 123, BWRB: 50, Ports: 2, Load: 0.5, SFN0: 200}, db: -50, offset: 5000}},
		163840, -2706, -65, 1)
	s := newLTESearcher()
	cells := s.search(x, true)
	if len(cells) == 0 {
		t.Fatal("no cells")
	}
	c := cells[0]
	t.Logf("%+v mib=%+v", c, c.MIB)
	if c.PCI != 123 || c.NID1 != 41 || c.NID2 != 0 {
		t.Fatalf("pci %d", c.PCI)
	}
	if math.Abs(c.CFO+2706) > 30 {
		t.Fatalf("cfo %.1f", c.CFO)
	}
}

func synthNR(pci int, db float64, offset, n int, cfo, noiseDB float64, seed uint64) []complex64 {
	x := make([]complex64, n)
	g := newNRGen(pci, 0.5, seed)
	a := complex(float32(math.Pow(10, db/20)), 0)
	blk := make([]complex64, nrPeriod)
	for p := -1; p*nrPeriod+offset < n; p++ {
		g.period(blk)
		for i, v := range blk {
			if j := p*nrPeriod + offset + i; j >= 0 && j < n {
				x[j] += v * a
			}
		}
	}
	rng := rand.New(rand.NewPCG(seed, 98))
	sd := math.Sqrt(math.Pow(10, noiseDB/10) * nFFT / 2)
	w := 2 * math.Pi * cfo / SampleRate
	for i := range x {
		x[i] = x[i]*dsp.Cis(w*float64(i)) + complex(float32(rng.NormFloat64()*sd), float32(rng.NormFloat64()*sd))
	}
	return x
}

func TestNRSearch(t *testing.T) {
	x := synthNR(517, -55, 7000, 80000, 2500, -65, 3)
	cells := newNRSearcher().search(x)
	if len(cells) == 0 {
		t.Fatal("no NR cells")
	}
	c := cells[0]
	t.Logf("%+v sinr %.1f dB", c, 10*math.Log10(c.SINR))
	if c.PCI != 517 || c.NID1 != 172 || c.NID2 != 1 || c.SSBs != 2 {
		t.Fatalf("got %+v", c)
	}
	if math.Abs(c.CFO-2500) > 60 {
		t.Fatalf("cfo %.1f", c.CFO)
	}
}

// Noise and a carrier without sync signals must not produce cells.
func TestNoFalseCells(t *testing.T) {
	ls, ns := newLTESearcher(), newNRSearcher()
	for seed := uint64(1); seed <= 6; seed++ {
		x := synthLTE(nil, lteCaptureLen, 0, -60, seed)
		if c := ls.search(x, true); len(c) != 0 {
			t.Fatalf("LTE false alarm on noise: %+v", c)
		}
		if c := ns.search(x[:nrCaptureLen]); len(c) != 0 {
			t.Fatalf("NR false alarm on noise: %+v", c)
		}
	}
	// an NR SSB must not look like LTE and vice versa
	if c := ls.search(synthNR(517, -50, 3000, lteCaptureLen, 0, -70, 9), false); len(c) != 0 {
		t.Fatalf("LTE cells on an NR signal: %+v", c)
	}
	lte := synthLTE([]synthCell{{p: LTECellParams{PCI: 77, Load: 0.6}, db: -50, offset: 100}}, nrCaptureLen, 0, -70, 4)
	if c := ns.search(lte); len(c) != 0 {
		t.Fatalf("NR cells on an LTE signal: %+v", c)
	}
}

// Sequence sanity: PCIs decode to their own N_ID1/N_ID2 for all hypotheses.
func TestSSSDistinct(t *testing.T) {
	seen := map[[62]float32]int{}
	for nid2 := range 3 {
		for nid1 := range 168 {
			for _, sf5 := range []bool{false, true} {
				s := lteSSS(nid1, nid2, sf5)
				if o, ok := seen[s]; ok {
					t.Fatalf("SSS collision %d/%d with %d", nid1, nid2, o)
				}
				seen[s] = 3*nid1 + nid2
			}
		}
	}
	if gscnFreq(1901) != 760_850_000 || gscnFreq(2002) != 800_650_000 {
		t.Fatal("GSCN")
	}
	if e := earfcn(bandDefs["B20"], 796_000_000); e != 6200 {
		t.Fatalf("earfcn %d", e)
	}
	if a := nrarfcn(773_000_000); a != 154600 {
		t.Fatalf("nrarfcn %d", a)
	}
}

func BenchmarkLTESearch(b *testing.B) {
	x := synthLTE([]synthCell{
		{p: LTECellParams{PCI: 123, BWRB: 50, Ports: 2, Load: 0.6}, db: -50, offset: 5000},
		{p: LTECellParams{PCI: 124, BWRB: 50, Ports: 2, Load: 0.6}, db: -57, offset: 5000},
	}, lteCaptureLen, -2500, -68, 1)
	s := newLTESearcher()
	b.Run("sync", func(b *testing.B) {
		for b.Loop() {
			s.search(x, false)
		}
	})
	b.Run("sync+MIB", func(b *testing.B) {
		for b.Loop() {
			s.search(x, true)
		}
	})
}

func BenchmarkNRSearch(b *testing.B) {
	x := synthNR(517, -55, 7000, nrCaptureLen, 2500, -68, 3)
	s := newNRSearcher()
	for b.Loop() {
		s.search(x)
	}
}
