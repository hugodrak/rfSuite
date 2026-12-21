package fm

import (
	"math"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// DSP building blocks. The generic pieces live in internal/dsp (shared
// with ATC); these thin wrappers keep FM's call sites unchanged.

func kaiserLowpass(n int, cutoffHz, fs, attenDB float64) []float32 {
	return dsp.KaiserLowpass(n, cutoffHz, fs, attenDB)
}

func kaiserTaps(attenDB, widthHz, fs float64) int { return dsp.KaiserTaps(attenDB, widthHz, fs) }

// firDecim is a real FIR filter followed by decimation.
type firDecim struct{ f *dsp.FIRDecim }

func newFIRDecim(taps []float32, dec int) *firDecim { return &firDecim{dsp.NewFIRDecim(taps, dec)} }
func (f *firDecim) reset()                          { f.f.Reset() }

// process filters in and appends the decimated outputs to out.
func (f *firDecim) process(in, out []float32) []float32 { return f.f.Process(in, out) }

// deemph is a single-pole de-emphasis filter (tau seconds) at rate fs.
type deemph struct {
	a, y float32
}

func newDeemph(tauSec, fs float64) deemph {
	if tauSec <= 0 {
		return deemph{a: 0}
	}
	return deemph{a: float32(math.Exp(-1 / (fs * tauSec)))}
}

func (d *deemph) step(x float32) float32 {
	d.y = x + d.a*(d.y-x) // y = (1-a)x + a*y
	return d.y
}

type fft = dsp.FFT

func newFFT(n int) *fft { return dsp.NewFFT(n) }

func hann(n int) []float32 { return dsp.Hann(n) }

// u8lut maps an RTL-SDR sample byte to [-1, 1).
var u8lut = dsp.U8LUT

func db10(p float64) float64 { return dsp.DB10(p) }
