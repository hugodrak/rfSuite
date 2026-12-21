package fm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// tuner is a retunable u8 IQ source.
type tuner interface {
	io.Reader
	SetCenter(hz int64) error
	SetRate(sps int) error
	// SetGain sets a manual gain in tenths of dB.
	SetGain(tenths int) error
	// Gains lists the available gain steps (tenths of dB).
	Gains() []int
	TunerName() string
	// StaleBytes is how many bytes may still be in flight from before a
	// retune at the given rate (discarded after every retune).
	StaleBytes(rate int) int
	Close() error
}

// ---- rtl_tcp ----

type tcpTuner struct {
	c *sdr.RTLTCP
}

func (t *tcpTuner) Read(p []byte) (int, error) {
	_ = t.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	return t.c.Read(p)
}
func (t *tcpTuner) SetCenter(hz int64) error { return t.c.SetFreq(int(hz)) }
func (t *tcpTuner) SetRate(sps int) error    { return t.c.SetSampleRate(sps) }
func (t *tcpTuner) SetGain(tenths int) error { return t.c.SetGain(tenths) }
func (t *tcpTuner) Gains() []int {
	if g := t.c.Gains(); g != nil {
		return g
	}
	return sdr.TunerGains[5]
}
func (t *tcpTuner) TunerName() string { return t.c.TunerName() }

// librtlsdr (as used by rtl_tcp) delivers 256 KiB USB buffers; discard
// two of them after a retune.
func (t *tcpTuner) StaleBytes(rate int) int { return 2 * 262144 }
func (t *tcpTuner) Close() error            { return t.c.Close() }

// ---- sim ----

// simTuner paces Sim output in real time.
type simTuner struct {
	sim     *Sim
	mu      sync.Mutex
	rate    int
	gain    int
	start   time.Time
	sent    int64 // samples delivered since start (at the current rate)
	closed  chan struct{}
	closeMu sync.Once
}

func newSimTuner(s *Sim) *simTuner {
	return &simTuner{sim: s, rate: IQRate, gain: 197, closed: make(chan struct{})}
}

func (t *simTuner) Read(p []byte) (int, error) {
	t.mu.Lock()
	if t.start.IsZero() {
		t.start = time.Now()
	}
	rate := t.rate
	chunk := int64(rate / 50) // 20 ms
	due := int64(time.Since(t.start).Seconds()*float64(rate)) - t.sent
	if due < chunk {
		wait := time.Duration(float64(chunk-due) / float64(rate) * float64(time.Second))
		t.mu.Unlock()
		select {
		case <-t.closed:
			return 0, net_ErrClosed
		case <-time.After(wait):
		}
		t.mu.Lock()
		due = chunk
	}
	if due > int64(rate) { // fell behind by > 1 s: skip ahead
		t.start = time.Now()
		t.sent = 0
		due = chunk
	}
	n := min(int(due), len(p)/2)
	t.sent += int64(n)
	t.mu.Unlock()
	select {
	case <-t.closed:
		return 0, net_ErrClosed
	default:
	}
	t.sim.Generate(p[:2*n])
	return 2 * n, nil
}

var net_ErrClosed = errors.New("sim closed")

func (t *simTuner) SetCenter(hz int64) error { t.sim.SetCenter(hz); return nil }
func (t *simTuner) SetRate(sps int) error {
	t.mu.Lock()
	t.rate, t.start, t.sent = sps, time.Time{}, 0
	t.mu.Unlock()
	t.sim.SetRate(sps)
	return nil
}
func (t *simTuner) SetGain(tenths int) error {
	t.sim.SetGain(float64(tenths) / 10)
	return nil
}
func (t *simTuner) Gains() []int      { return sdr.TunerGains[5] }
func (t *simTuner) TunerName() string { return "sim" }

// one read may already be generated for the old settings
func (t *simTuner) StaleBytes(rate int) int { return 64 << 10 }
func (t *simTuner) Close() error {
	t.closeMu.Do(func() { close(t.closed) })
	return nil
}

// openTuner starts the configured source.
func openTuner(ctx context.Context, source string, device int, rate int, center int64, ppm int, biasTee bool, logf func(string)) (tuner, error) {
	if source == "sim" {
		s := NewSim(DefaultSimStations)
		s.SetCenter(center)
		s.SetRate(rate)
		return newSimTuner(s), nil
	}
	c, err := sdr.StartRTLTCP(ctx, sdr.RTLTCPConfig{Device: device, SampleRate: rate, FreqHz: int(center), PPM: ppm, BiasTee: biasTee, Log: logf})
	if err != nil {
		return nil, err
	}
	return &tcpTuner{c: c}, nil
}

// stuckPeriod is the repeat length of the garbage stream a wedged
// RTL2832U/R820T delivers ("PLL not locked", observed on this hardware).
const stuckPeriod = 3760

// isStuckPattern reports whether b repeats with period stuckPeriod, which
// real (noisy) IQ never does.
func isStuckPattern(b []byte) bool {
	if len(b) < 4*stuckPeriod {
		return false
	}
	o := len(b) / 2
	return bytes.Equal(b[o-stuckPeriod:o], b[o:o+stuckPeriod])
}
