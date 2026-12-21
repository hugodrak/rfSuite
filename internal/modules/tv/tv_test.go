package tv

import (
	"testing"
)

// simSlices renders the three analysis slices of one synthetic mux.
func simSlices(m SimMux, n int) []slice {
	s := NewSim([]SimMux{m}, 7)
	var out []slice
	for _, off := range sliceOffsets {
		s.SetCenter(ChannelHz(m.Channel) + int64(off))
		x := append([]complex64(nil), s.complexBlock(n)...)
		out = append(out, slice{OffHz: off, X: x})
	}
	return out
}

const testLen = 731_000 // 320 ms

func TestCPModeGI(t *testing.T) {
	for _, m := range DefaultSimMuxes {
		sl := simSlices(m, testLen)
		r := detectCP(sl[1].X)
		want := ofdmMode{K: m.K, GN: m.GN, GD: m.GD}
		if r.Best.Mode.K != want.K || r.Best.Mode.GN != want.GN || r.Best.Mode.GD != want.GD {
			t.Errorf("ch%d: got %s %s (ρ=%.2f), want %s %s; 2nd %s %s ρ=%.2f", m.Channel, r.Best.Mode.FFTName(), r.Best.Mode.GIName(), r.Best.Rho,
				want.FFTName(), want.GIName(), r.Second.Mode.FFTName(), r.Second.Mode.GIName(), r.Second.Rho)
		}
	}
}

func TestAnalyzeSim(t *testing.T) {
	for _, m := range DefaultSimMuxes {
		sl := simSlices(m, testLen)
		a := analyze(sl, ChannelHz(m.Channel), 0)
		t.Logf("ch%d: %s %s %s conf=%s score=%.2f cfo=%v ppm=%v measured=%v notes=%v", m.Channel, a.System, a.FFT, a.GI, a.Confidence, a.Score, deref(a.CFOHz), deref(a.PPM), a.Measured, a.Notes)
		if m.T2 {
			if a.P1 == nil || a.P1.S1 == nil || a.P1.S2 == nil {
				t.Fatalf("ch%d: P1/S1/S2 not decoded: %+v", m.Channel, a.P1)
			}
			if *a.P1.S1 != m.S1 || *a.P1.S2 != m.s2() {
				t.Errorf("ch%d: S1=%d S2=%d, want %d %d", m.Channel, *a.P1.S1, *a.P1.S2, m.S1, m.s2())
			}
		} else {
			if a.System != "DVB-T" || a.TPS == nil {
				t.Fatalf("ch%d: TPS not decoded: %s", m.Channel, a.System)
			}
			tp := a.TPS
			if tp.Constellation != tpsConst[m.Const] || tp.CodeRateHP != tpsCR[m.CRHP] || tp.Mode != a.FFT || tp.GuardInterval != a.GI {
				t.Errorf("ch%d: TPS %+v", m.Channel, *tp)
			}
			if (m.CellID >= 0) != (tp.CellID != nil) || tp.CellID != nil && *tp.CellID != m.CellID {
				t.Errorf("ch%d: cell id %v want %d", m.Channel, tp.CellID, m.CellID)
			}
		}
		if a.PPM == nil || *a.PPM < SimTrueErrPPM-0.1 || *a.PPM > SimTrueErrPPM+0.1 {
			t.Errorf("ch%d: ppm %v, want %.1f", m.Channel, deref(a.PPM), SimTrueErrPPM)
		}
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestEmptyChannel(t *testing.T) {
	s := NewSim(nil, 3) // noise only
	var sl []slice
	for _, off := range sliceOffsets {
		sl = append(sl, slice{OffHz: off, X: append([]complex64(nil), s.complexBlock(testLen/2)...)})
	}
	a := analyze(sl, ChannelHz(30), 0)
	if a.P1 != nil || a.TPS != nil || a.System != "none" {
		t.Fatalf("noise analysed as %s (P1 %v, CP %+v)", a.System, a.P1 != nil, a.CP)
	}
}
