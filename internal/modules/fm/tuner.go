package fm

import (
	"context"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// openTuner starts the configured source at IQRate.
func openTuner(ctx context.Context, source string, device int, center int64, ppm int, biasTee bool, logf func(string)) (sdr.Tuner, error) {
	if source == "sim" {
		s := NewSim(DefaultSimStations)
		s.SetCenter(center)
		s.SetRate(IQRate)
		// one read may already be generated for the old settings
		return sdr.NewSimTuner(s, IQRate, 64<<10), nil
	}
	// librtlsdr delivers 256 KiB USB buffers; discard two after a retune
	return sdr.OpenTCPTuner(ctx, sdr.RTLTCPConfig{Device: device, SampleRate: IQRate, FreqHz: int(center), PPM: ppm, BiasTee: biasTee, Log: logf}, 2)
}
