package ais

import (
	"context"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// DefaultGain is the default tuner gain. AIS sits next to strong VHF
// broadcast/FM signals; mid gain avoids overload with indoor antennas.
const DefaultGain = "40.2"

// RTLSDR spawns rtl_sdr (162.000 MHz, 288 kS/s) and demodulates both AIS
// channels natively.
type RTLSDR struct {
	Device  int
	Gain    string // "" = DefaultGain, "max" = 49.6, "auto" = tuner AGC, else dB
	PPM     int
	BiasTee bool
	Rx      *RxStats
}

func (s RTLSDR) Run(ctx context.Context, sink Sink, _ func(int), status func(string)) error {
	rx := s.Rx
	if rx == nil {
		rx = &RxStats{}
	}
	emit := func(f *Frame) { sink(f) }
	r := sdr.RTLSDR{BufBytes: 64 << 10, // 32K samples ≈ 114 ms
		RTLTool: sdr.RTLTool{Name: "ais", Device: s.Device, Gain: sdr.ResolveGain(s.Gain, DefaultGain), PPM: s.PPM,
			BiasTee: s.BiasTee, FreqHz: CenterHz, RateHz: SampleRate, Rx: &rx.RxStats}}
	return r.Run(ctx, status, func() func([]byte) {
		d := NewDemod()
		return func(iq []byte) {
			d.Process(iq, emit)
			a, b := d.Stats(0), d.Stats(1)
			rx.SetNoise(a.NoisePow, b.NoisePow)
			rx.SetRejected(a.Rejected, b.Rejected)
		}
	})
}
