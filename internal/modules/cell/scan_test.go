package cell

import (
	"math"
	"testing"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

func simCapture(s *Sim, center int64, n int) []complex64 {
	s.SetCenter(center)
	b := make([]byte, 2*n)
	s.Generate(b[:2*4096]) // flush the window change
	s.Generate(b)
	x := make([]complex64, n)
	dsp.IQToComplex(b, x)
	return x
}

func sweepSim(t *testing.T, s *Sim, band string) ([]carrierDet, float64) {
	p := newSweepPlan(bandDefs[band])
	grid := make([]float64, p.n)
	est := newPSD()
	for _, c := range p.centers {
		p.accumulate(grid, c, est.run(simCapture(s, c, sweepSamples)))
	}
	floor := percentileDB(grid, 0.05)
	return detectCarriers(&p, grid, floor), floor
}

func TestSweepDetectsSimCarriers(t *testing.T) {
	s := NewSim(DefaultSimCarriers, 1)
	want := map[string][][2]int64{ // centre, bw
		"B28": {{763_000_000, 10_000_000}, {773_000_000, 10_000_000}},
		"B20": {{796_000_000, 10_000_000}, {806_000_000, 10_000_000}, {816_000_000, 10_000_000}},
		"B8":  {{947_600_000, 5_000_000}, {958_400_000, 0}},
	}
	for band, w := range want {
		got, floor := sweepSim(t, s, band)
		t.Logf("%s floor %.1f dB: %+v", band, floor, got)
		if len(got) != len(w) {
			t.Fatalf("%s: %d carriers, want %d", band, len(got), len(w))
		}
		for i, g := range got {
			// the dongle's ppm error shifts what it sees by ~2.5 kHz: snap ok
			if g.CenterHz != w[i][0] || g.BWHz != w[i][1] {
				t.Errorf("%s carrier %d: %d / %d, want %v", band, i, g.CenterHz, g.BWHz, w[i])
			}
		}
	}
	_ = math.Abs
}

func TestSimLTEPipeline(t *testing.T) {
	s := NewSim(DefaultSimCarriers, 2)
	ls := newLTESearcher()
	type want struct {
		pci, bw, ports int
	}
	cases := map[int64][]want{
		796_000_000: {{123, 50, 2}, {124, 50, 2}, {301, 50, 1}},
		806_000_000: {{57, 50, 4}},
		816_000_000: {{412, 50, 2}},
		763_000_000: {{88, 50, 2}},
		947_600_000: {{225, 25, 2}},
	}
	for fc, ws := range cases {
		x := simCapture(s, fc+lteTuneOffset, lteCaptureLen)
		dsp.Mix(x, lteTuneOffset, SampleRate)
		cells := ls.search(x, true)
		for _, w := range ws {
			found := false
			for _, c := range cells {
				if c.PCI != w.pci {
					continue
				}
				found = true
				ppm := -c.CFO / float64(fc) * 1e6
				t.Logf("%.1f MHz PCI %d rsrp %.1f dB sinr %.1f dB cfo %.0f Hz ppm %.3f mib %+v", float64(fc)/1e6, c.PCI,
					10*math.Log10(c.RSRP), 10*math.Log10(c.SINR), c.CFO, ppm, c.MIB)
				if math.Abs(ppm-SimTrueErrPPM) > 0.1 {
					t.Errorf("PCI %d: ppm %.3f, want %.1f", c.PCI, ppm, SimTrueErrPPM)
				}
				if c.MIB == nil || c.MIB.BWRB != w.bw || c.MIB.Ports != w.ports {
					t.Errorf("PCI %d: MIB %+v, want %d RB %d ports", c.PCI, c.MIB, w.bw, w.ports)
				}
			}
			if !found {
				t.Errorf("%.1f MHz: PCI %d not found (got %+v)", float64(fc)/1e6, w.pci, cells)
			}
		}
		if len(cells) != len(ws) {
			t.Errorf("%.1f MHz: %d cells, want %d", float64(fc)/1e6, len(cells), len(ws))
		}
	}
}
