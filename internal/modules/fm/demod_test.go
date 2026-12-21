package fm

import (
	"fmt"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"strings"
	"testing"
)

// runSim demodulates secs seconds of the synthetic band tuned to freq.
func runSim(t testing.TB, sim *Sim, freq int64, secs float64, audio bool, fn func(pcm []int16)) *Demod {
	sim.SetCenter(freq - TuneOffset)
	d := NewDemod(50)
	buf := make([]byte, 2*24000) // 20 ms
	for i := 0; i < int(secs*50); i++ {
		sim.Generate(buf)
		pcm := d.Process(buf, audio)
		if fn != nil {
			fn(pcm)
		}
	}
	return d
}

func TestSimDecodesPSandRT(t *testing.T) {
	sim := NewSim(DefaultSimStations)
	d := runSim(t, sim, 99_300_000, 6, false, nil)
	r := d.RDS.info()
	st := d.Stats()
	t.Logf("rds=%+v stats=%+v", r, st)
	if r.PS != "RFSUITE " && strings.TrimSpace(r.PS) != "RFSUITE" {
		t.Fatalf("PS = %q", r.PS)
	}
	if r.RT != "rfSuite synthetic FM: melody left, bass right. Välkommen!" {
		t.Fatalf("RT = %q", r.RT)
	}
	if r.PI == nil || *r.PI != "E001" {
		t.Fatalf("PI = %v", r.PI)
	}
	if r.PTYText != "Pop Music" {
		t.Fatalf("PTY = %q", r.PTYText)
	}
	if !st.Locked || !st.Stereo {
		t.Fatalf("pilot not locked: %+v", st)
	}
	if r.BlockRate == nil || *r.BlockRate < 0.95 {
		t.Fatalf("block rate %v", r.BlockRate)
	}
}

func goertzel(x []float64, f, fs float64) float64 {
	w := 2 * math.Pi * f / fs
	c := 2 * math.Cos(w)
	var s1, s2 float64
	for _, v := range x {
		s1, s2 = v+c*s1-s2, s1
	}
	return math.Sqrt(s1*s1+s2*s2-c*s1*s2) / float64(len(x)) * 2
}

func TestSimStereoSeparation(t *testing.T) {
	sim := NewSim(DefaultSimStations)
	var l, r []float64
	n := 0
	runSim(t, sim, 89_500_000, 3, true, func(pcm []int16) {
		n++
		if n < 100 { // skip the first 2 s (PLL lock + blend ramp)
			return
		}
		for i := 0; i+1 < len(pcm); i += 2 {
			l = append(l, float64(pcm[i])/32768)
			r = append(r, float64(pcm[i+1])/32768)
		}
	})
	l440, l660 := goertzel(l, 440, AudioRate), goertzel(l, 660, AudioRate)
	r440, r660 := goertzel(r, 440, AudioRate), goertzel(r, 660, AudioRate)
	sepL, sepR := 20*math.Log10(l440/l660), 20*math.Log10(r660/r440)
	t.Logf("L: 440=%.3f 660=%.3f  R: 440=%.3f 660=%.3f  separation L %.1f dB R %.1f dB", l440, l660, r440, r660, sepL, sepR)
	if sepL < 25 || sepR < 25 {
		t.Fatalf("stereo separation too low: %.1f / %.1f dB", sepL, sepR)
	}
	if l440 < 0.4 || l440 > 0.9 {
		t.Fatalf("audio level %.2f", l440)
	}
}

func TestSimMonoStation(t *testing.T) {
	sim := NewSim(DefaultSimStations)
	d := runSim(t, sim, 93_800_000, 4, true, nil)
	st, r := d.Stats(), d.RDS.info()
	if st.Locked || st.Stereo || r.PS != "P1 SIM  " && r.PS != "P1 SIM" {
		t.Fatalf("mono station: %+v ps=%q", st, r.PS)
	}
}

func TestSimScanFindsStations(t *testing.T) {
	sim := NewSim(DefaultSimStations)
	sim.SetRate(ScanRate)
	f, win := dsp.NewFFT(scanFFTN), dsp.Hann(scanFFTN)
	re, im := make([]float32, scanFFTN), make([]float32, scanFFTN)
	buf := make([]byte, scanCaptureBytes)
	var pts []scanPoint
	var bins []float64
	for _, c := range sweepCenters() {
		sim.SetCenter(c)
		sim.Generate(buf)
		p, b := measureWindow(buf, c, ScanRate, f, win, re, im)
		pts, bins = append(pts, p...), append(bins, b...)
	}
	peaks := findPeaks(pts, noiseFloorChan(bins, ScanRate), scanThreshD)
	var got []int64
	for _, p := range peaks {
		got = append(got, p.FreqHz)
	}
	want := []int64{89_500_000, 93_800_000, 99_300_000, 101_900_000, 104_700_000, 106_300_000}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("peaks %v, want %v", got, want)
	}
}

// BenchmarkDemod1s measures the CPU cost of demodulating one second of
// IQ (1.2 MS/s) with audio, stereo and RDS.
func BenchmarkDemod1s(b *testing.B) {
	sim := NewSim(DefaultSimStations)
	sim.SetCenter(99_300_000 - TuneOffset)
	buf := make([]byte, 2*IQRate)
	sim.Generate(buf)
	d := NewDemod(50)
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for range b.N {
		for i := 0; i < len(buf); i += 65536 {
			d.Process(buf[i:min(len(buf), i+65536)], true)
		}
	}
}

func BenchmarkDemod1sNoAudio(b *testing.B) {
	sim := NewSim(DefaultSimStations)
	sim.SetCenter(99_300_000 - TuneOffset)
	buf := make([]byte, 2*IQRate)
	sim.Generate(buf)
	d := NewDemod(50)
	b.ResetTimer()
	for range b.N {
		for i := 0; i < len(buf); i += 65536 {
			d.Process(buf[i:min(len(buf), i+65536)], false)
		}
	}
}

func BenchmarkSim1s(b *testing.B) {
	sim := NewSim(DefaultSimStations)
	sim.SetCenter(99_300_000 - TuneOffset)
	buf := make([]byte, 2*IQRate)
	for range b.N {
		sim.Generate(buf)
	}
}
