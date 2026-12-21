package dsp

import (
	"math"
	"testing"
)

func tone(n int, f, fs float64) []float32 {
	x := make([]float32, n)
	for i := range x {
		x[i] = float32(math.Sin(2 * math.Pi * f * float64(i) / fs))
	}
	return x
}

func amp(x []float32) float64 {
	var p float64
	for _, v := range x {
		p += float64(v) * float64(v)
	}
	return math.Sqrt(2 * p / float64(len(x)))
}

func TestInterpPreservesLevel(t *testing.T) {
	it := NewInterp(KaiserLowpass(KaiserTaps(60, 9000, 48000), 8000, 48000, 60), 3)
	in := tone(1600, 1000, 16000)
	var out []float32
	for i := 0; i < len(in); i += 133 { // odd chunking
		out = it.Process(in[i:min(len(in), i+133)], out)
	}
	if len(out) < 3*len(in)-60 || len(out) > 3*len(in) {
		t.Fatalf("len %d, want ~%d", len(out), 3*len(in))
	}
	if a := amp(out[300:]); math.Abs(a-1) > 0.01 {
		t.Fatalf("amplitude %.3f, want 1", a)
	}
	// the 15 kHz image of the 1 kHz tone is suppressed
	var re, im float64
	for i, v := range out[300:] {
		a := 2 * math.Pi * 15000 * float64(i) / 48000
		re += float64(v) * math.Cos(a)
		im += float64(v) * math.Sin(a)
	}
	if img := 2 * math.Hypot(re, im) / float64(len(out)-300); img > 0.002 {
		t.Fatalf("image at 15 kHz: %.4f", img)
	}
}

func TestBiquadBandpass(t *testing.T) {
	const fs = 16000
	resp := func(f float64) float64 {
		h1, h2 := NewHighpass(300, fs, 0.5412), NewHighpass(300, fs, 1.3066)
		l1, l2 := NewLowpass(3000, fs, 0.5412), NewLowpass(3000, fs, 1.3066)
		x := tone(16000, f, fs)
		for i, v := range x {
			x[i] = l2.Step(l1.Step(h2.Step(h1.Step(v))))
		}
		return amp(x[4000:])
	}
	if a := resp(1000); math.Abs(a-1) > 0.03 {
		t.Fatalf("1 kHz gain %.3f", a)
	}
	if a := resp(300); math.Abs(a-0.707) > 0.03 {
		t.Fatalf("300 Hz gain %.3f, want -3 dB", a)
	}
	if a := resp(100); a > 0.02 {
		t.Fatalf("100 Hz gain %.3f", a)
	}
	if a := resp(6000); a > 0.05 {
		t.Fatalf("6 kHz gain %.3f", a)
	}
}

func TestFIRDecimMatchesDirect(t *testing.T) {
	taps := KaiserLowpass(31, 10_000, 100_000, 60)
	in := make([]float32, 1000)
	for i := range in {
		in[i] = float32(math.Sin(float64(i) * 0.37))
	}
	f := NewFIRDecim(taps, 3)
	var out []float32
	for i := 0; i < len(in); i += 77 { // odd chunking
		out = f.Process(in[i:min(len(in), i+77)], out)
	}
	// direct: output k covers padded input [3k, 3k+31)
	pad := append(make([]float32, len(taps)-1), in...)
	for k := range out {
		var s float32
		for j := range taps {
			s += taps[j] * pad[3*k+j]
		}
		if math.Abs(float64(s-out[k])) > 1e-5 {
			t.Fatalf("out[%d] = %v, want %v", k, out[k], s)
		}
	}
}
