package dsp

import (
	"encoding/base64"
	"math"
	"slices"
	"sync"
)

// Spectrum computes averaged wideband power spectra from a u8 IQ stream
// and publishes them about RateHz times per second.
type Spectrum struct {
	n            int
	rateHz       int
	frames       int // FFTs averaged per published frame
	dbMin, dbMax float64

	f      *FFT
	win    []float32
	wsum2  float64
	re, im []float32
	acc    []float64
	nacc   int
	skip   int // samples to skip before the next frame

	mu     sync.Mutex
	db     []float32 // latest averaged spectrum (dBFS per bin, DC centred)
	center int64
	rate   int
	seq    uint64
}

// NewSpectrum creates an n-bin spectrum publishing rateHz frames per
// second, each averaging frames FFTs, scaled to [dbMin, dbMax] for frames.
func NewSpectrum(n, rateHz, frames int, dbMin, dbMax float64) *Spectrum {
	s := &Spectrum{n: n, rateHz: rateHz, frames: frames, dbMin: dbMin, dbMax: dbMax,
		f: NewFFT(n), win: Hann(n), re: make([]float32, n), im: make([]float32, n),
		acc: make([]float64, n), db: make([]float32, n)}
	var ws float64
	for _, w := range s.win {
		ws += float64(w)
	}
	s.wsum2 = ws * ws
	return s
}

// RateHz is the publish rate.
func (s *Spectrum) RateHz() int { return s.rateHz }

func (s *Spectrum) reset() { clear(s.acc); s.nacc, s.skip = 0, 0 }

// Feed takes u8 IQ sampled at rate around center.
func (s *Spectrum) Feed(iq []byte, center int64, rate int) {
	s.mu.Lock()
	if center != s.center || rate != s.rate {
		s.center, s.rate = center, rate
		s.reset()
	}
	s.mu.Unlock()
	n := len(iq) / 2
	hop := max(1, rate/s.rateHz/s.frames)
	pos := s.skip
	for ; pos+s.n <= n; pos += hop {
		PowerSpectrum(s.f, s.win, iq[2*pos:2*(pos+s.n)], s.re, s.im)
		for i := range s.acc {
			s.acc[i] += float64(s.re[i])
		}
		if s.nacc++; s.nacc == s.frames {
			s.publish()
		}
	}
	s.skip = max(0, pos-n)
}

// PowerSpectrum writes |X|² (unnormalised) of a Hann-windowed u8 IQ frame
// into re.
func PowerSpectrum(f *FFT, win []float32, iq []byte, re, im []float32) {
	for i, w := range win {
		re[i] = U8LUT[iq[2*i]] * w
		im[i] = U8LUT[iq[2*i+1]] * w
	}
	f.Transform(re, im)
	for i := range re {
		re[i] = re[i]*re[i] + im[i]*im[i]
	}
}

func (s *Spectrum) publish() {
	norm := 1 / (float64(s.nacc) * s.wsum2)
	s.mu.Lock()
	half := s.n / 2
	for i := range s.acc {
		j := (i + half) % s.n // fftshift
		s.db[j] = float32(DB10(s.acc[i] * norm))
	}
	s.seq++
	s.mu.Unlock()
	clear(s.acc)
	s.nacc = 0
}

// SpectrumFrame is one spectrum SSE event.
type SpectrumFrame struct {
	CenterHz int64   `json:"center_hz"`
	SpanHz   int     `json:"span_hz"`
	DBMin    float64 `json:"db_min"`
	DBMax    float64 `json:"db_max"`
	Bins     string  `json:"bins"` // base64 Uint8Array, 0..255 between db_min and db_max
	N        int     `json:"n"`
	Seq      uint64  `json:"seq"`
}

// Frame returns the latest spectrum.
func (s *Spectrum) Frame() SpectrumFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := make([]byte, s.n)
	for i, v := range s.db {
		x := (float64(v) - s.dbMin) / (s.dbMax - s.dbMin) * 255
		b[i] = byte(math.Max(0, math.Min(255, math.Round(x))))
	}
	return SpectrumFrame{CenterHz: s.center, SpanHz: s.rate, DBMin: s.dbMin, DBMax: s.dbMax,
		Bins: base64.StdEncoding.EncodeToString(b), N: s.n, Seq: s.seq}
}

// NoiseFloor returns the 20th-percentile bin power (linear, per bin,
// normalised) and the bin width, or ok=false before the first frame.
// Convert to a channel of bandwidth bw: perBin / 1.5 * bw / binHz (1.5 is
// the Hann window's noise bandwidth in bins).
func (s *Spectrum) NoiseFloor() (perBin float64, binHz float64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seq == 0 || s.rate == 0 {
		return 0, 0, false
	}
	v := slices.Clone(s.db)
	// ignore the DC spike and the band edges (anti-alias roll-off)
	v = v[s.n/16 : s.n-s.n/16]
	slices.Sort(v)
	p := float64(v[len(v)/5])
	return math.Pow(10, p/10), float64(s.rate) / float64(s.n), true
}
