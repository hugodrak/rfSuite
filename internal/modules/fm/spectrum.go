package fm

import "github.com/hugodrak/rfSuite/internal/dsp"

const (
	specN      = 1024
	specFrames = 6 // FFTs averaged per published frame
	specRateHz = 12
	SpecDBMin  = -90.0
	SpecDBMax  = -10.0
)

// spectrum computes averaged wideband power spectra from the IQ stream.
type spectrum struct{ s *dsp.Spectrum }

func newSpectrum() *spectrum {
	return &spectrum{dsp.NewSpectrum(specN, specRateHz, specFrames, SpecDBMin, SpecDBMax)}
}

// feed takes u8 IQ sampled at rate around center.
func (s *spectrum) feed(iq []byte, center int64, rate int) { s.s.Feed(iq, center, rate) }

// powerSpectrum writes |X|² (unnormalised) of a Hann-windowed u8 IQ frame
// into re.
func powerSpectrum(f *fft, win []float32, iq []byte, re, im []float32) {
	dsp.PowerSpectrum(f, win, iq, re, im)
}

// SpectrumFrame is one /api/fm/spectrum event.
type SpectrumFrame = dsp.SpectrumFrame

func (s *spectrum) frame() SpectrumFrame { return s.s.Frame() }

// noiseFloor returns the 20th-percentile bin power (linear, per bin,
// normalised) and the bin width, or ok=false before the first frame.
func (s *spectrum) noiseFloor() (perBin float64, binHz float64, ok bool) { return s.s.NoiseFloor() }
