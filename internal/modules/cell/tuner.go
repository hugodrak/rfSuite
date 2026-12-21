package cell

import (
	"context"
	"time"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// openTuner starts the configured source at SampleRate.
func openTuner(ctx context.Context, source string, device int, center int64, ppm int, biasTee bool, logf func(string)) (sdr.Tuner, *Sim, error) {
	if source == "sim" {
		s := NewSim(DefaultSimCarriers, uint64(time.Now().UnixNano()))
		s.SetCenter(center)
		s.SetPPM(ppm)
		// settings apply before the next generated block
		return sdr.NewSimTuner(s, SampleRate, 0), s, nil
	}
	// discard three 256 KiB USB buffers after a retune (~200 ms at 1.92
	// MS/s) so the PLL has settled and no old-frequency data is mixed into
	// a capture
	t, err := sdr.OpenTCPTuner(ctx, sdr.RTLTCPConfig{Device: device, SampleRate: SampleRate, FreqHz: int(center), PPM: ppm, BiasTee: biasTee, Log: logf}, 3)
	if err != nil {
		return nil, nil, err
	}
	return t, nil, nil
}
