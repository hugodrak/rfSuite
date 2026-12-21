package atc

import (
	"context"
	"time"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// openTuner starts the configured source at IQRate.
func openTuner(ctx context.Context, source string, device int, center int64, ppm int, biasTee bool, logf func(string)) (sdr.Tuner, *Sim, error) {
	if source == "sim" {
		s := NewSim(DefaultSimChannels, uint64(time.Now().UnixNano()))
		s.SetCenter(center)
		// one read may already be generated for the old settings
		return sdr.NewSimTuner(s, IQRate, 128<<10), s, nil
	}
	// discard two 256 KiB USB buffers after a retune (~110 ms at 2.4 MS/s)
	t, err := sdr.OpenTCPTuner(ctx, sdr.RTLTCPConfig{Device: device, SampleRate: IQRate, FreqHz: int(center), PPM: ppm, BiasTee: biasTee, Log: logf}, 2)
	if err != nil {
		return nil, nil, err
	}
	return t, nil, nil
}
