package adsb

import (
	"context"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

const (
	adsbFreq    = 1090000000
	defaultGain = "49.6" // R820T maximum
)

// RTLSDR spawns rtl_sdr for raw IQ at 2.4 MS/s and demodulates in Go.
type RTLSDR struct {
	Device  int    // resolved device index
	Gain    string // "" or "max" = 49.6 dB, "auto" = tuner AGC, else dB
	PPM     int
	BiasTee bool // enable the bias-tee (via -T if supported, else rtl_biast)
	Rx      *RxStats
}

func (s RTLSDR) Run(ctx context.Context, sink Sink, status func(string)) error {
	rx := s.Rx
	if rx == nil {
		rx = &RxStats{}
	}
	d := NewDemod()
	r := sdr.RTLSDR{BufBytes: 256 << 10, // 128K samples ≈ 55 ms
		RTLTool: sdr.RTLTool{Name: "adsb", Device: s.Device, Gain: sdr.ResolveGain(s.Gain, defaultGain), PPM: s.PPM,
			BiasTee: s.BiasTee, FreqHz: adsbFreq, RateHz: DemodSampleRate, Rx: &rx.RxStats}}
	return r.Run(ctx, status, func() func([]byte) {
		lastCand, lastEm := d.Preambles, d.Emitted
		return func(iq []byte) {
			d.Process(iq, sink)
			rx.AddCandidates(d.Preambles - lastCand)
			lastCand = d.Preambles
			rx.AddFrames(d.Emitted - lastEm)
			lastEm = d.Emitted
			rx.SetNoise(d.NoisePow)
		}
	})
}
