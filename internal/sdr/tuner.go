package sdr

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"sync"
	"time"
)

// Tuner is a retunable u8 IQ source: an rtl_tcp session (TCPTuner) or a
// paced synthetic generator (SimTuner). Shared by the rtl_tcp modules
// (FM, ATC, cell).
type Tuner interface {
	io.Reader
	SetCenter(hz int64) error
	SetRate(sps int) error
	SetGain(tenths int) error // manual gain in tenths of dB
	SetPPM(ppm int) error
	// Gains lists the available gain steps (tenths of dB).
	Gains() []int
	TunerName() string
	// StaleBytes is how many bytes may still be in flight from before a
	// retune; callers discard them after every retune.
	StaleBytes() int
	Close() error
}

// usbBuf is the librtlsdr USB transfer size used by rtl_tcp.
const usbBuf = 262144

// TCPTuner adapts an rtl_tcp session to Tuner.
type TCPTuner struct {
	C *RTLTCP
	// StaleBufs is how many 256 KiB USB buffers to discard after a retune.
	StaleBufs int
}

// OpenTCPTuner starts rtl_tcp (see StartRTLTCP) and wraps it.
func OpenTCPTuner(ctx context.Context, c RTLTCPConfig, staleBufs int) (*TCPTuner, error) {
	t, err := StartRTLTCP(ctx, c)
	if err != nil {
		return nil, err
	}
	return &TCPTuner{C: t, StaleBufs: staleBufs}, nil
}

func (t *TCPTuner) Read(p []byte) (int, error) {
	_ = t.C.SetReadDeadline(time.Now().Add(5 * time.Second))
	return t.C.Read(p)
}
func (t *TCPTuner) SetCenter(hz int64) error { return t.C.SetFreq(int(hz)) }
func (t *TCPTuner) SetRate(sps int) error    { return t.C.SetSampleRate(sps) }
func (t *TCPTuner) SetGain(tenths int) error { return t.C.SetGain(tenths) }
func (t *TCPTuner) SetPPM(ppm int) error     { return t.C.SetPPM(ppm) }
func (t *TCPTuner) Gains() []int {
	if g := t.C.Gains(); g != nil {
		return g
	}
	return TunerGains[5]
}
func (t *TCPTuner) TunerName() string { return t.C.TunerName() }
func (t *TCPTuner) StaleBytes() int   { return t.StaleBufs * usbBuf }
func (t *TCPTuner) Close() error      { return t.C.Close() }

// SimGen is a synthetic IQ generator driven by SimTuner. Generators may
// also implement SetRate(int) and SetPPM(int).
type SimGen interface {
	Generate(iq []byte) // fills u8 IQ
	SetCenter(hz int64)
	SetGain(db float64)
}

var errSimClosed = errors.New("sim closed")

// SimTuner paces a SimGen in real time (20 ms chunks).
type SimTuner struct {
	gen   SimGen
	stale int

	mu      sync.Mutex
	rate    int
	start   time.Time
	sent    int64 // samples delivered since start (at the current rate)
	closed  chan struct{}
	closeMu sync.Once
}

// NewSimTuner paces gen at rate samples/s. stale is the StaleBytes value
// (how much may already be generated for the old settings).
func NewSimTuner(gen SimGen, rate, stale int) *SimTuner {
	return &SimTuner{gen: gen, rate: rate, stale: stale, closed: make(chan struct{})}
}

func (t *SimTuner) Read(p []byte) (int, error) {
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
			return 0, errSimClosed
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
		return 0, errSimClosed
	default:
	}
	t.gen.Generate(p[:2*n])
	return 2 * n, nil
}

func (t *SimTuner) SetCenter(hz int64) error { t.gen.SetCenter(hz); return nil }
func (t *SimTuner) SetRate(sps int) error {
	t.mu.Lock()
	t.rate, t.start, t.sent = sps, time.Time{}, 0
	t.mu.Unlock()
	if g, ok := t.gen.(interface{ SetRate(int) }); ok {
		g.SetRate(sps)
	}
	return nil
}
func (t *SimTuner) SetGain(tenths int) error { t.gen.SetGain(float64(tenths) / 10); return nil }
func (t *SimTuner) SetPPM(ppm int) error {
	if g, ok := t.gen.(interface{ SetPPM(int) }); ok {
		g.SetPPM(ppm)
	}
	return nil
}
func (t *SimTuner) Gains() []int      { return TunerGains[5] }
func (t *SimTuner) TunerName() string { return "sim" }
func (t *SimTuner) StaleBytes() int   { return t.stale }
func (t *SimTuner) Close() error {
	t.closeMu.Do(func() { close(t.closed) })
	return nil
}

// StuckPeriod is the repeat length of the garbage stream a wedged
// RTL2832U/R820T delivers ("PLL not locked", observed on this hardware).
const StuckPeriod = 3760

// IsStuckPattern reports whether b repeats with period StuckPeriod, which
// real (noisy) IQ never does.
func IsStuckPattern(b []byte) bool {
	if len(b) < 4*StuckPeriod {
		return false
	}
	o := len(b) / 2
	return bytes.Equal(b[o-StuckPeriod:o], b[o:o+StuckPeriod])
}

const stuckWarning = "warning: dongle returns a repeating 3760-byte pattern (tuner PLL not locked?) - replug it"

// IQStream reads even-length u8 IQ blocks from a Tuner for a session
// loop: it carries odd bytes over, reconnects rtl_tcp after a dropped
// connection and watches for a wedged dongle.
type IQStream struct {
	Tuner    Tuner
	Name     string       // log prefix ("fm")
	Warn     func(string) // stuck-dongle / PLL warnings (may be nil)
	OnRedial func()       // after a successful rtl_tcp reconnect (may be nil)

	buf          []byte
	have, n      int // carried bytes; length of the last block
	stuckChecked bool
	start        time.Time
	pllSeen      int64
	pllBase      int64
}

// NewIQStream reads in blocks of up to size bytes.
func NewIQStream(t Tuner, name string, size int) *IQStream {
	return &IQStream{Tuner: t, Name: name, buf: make([]byte, size), start: time.Now()}
}

// Next returns the next block (valid until the following call). It
// returns ctx.Err() once the context ends.
func (s *IQStream) Next(ctx context.Context) ([]byte, error) {
	if s.have == 1 {
		s.buf[0] = s.buf[s.n]
	}
	for {
		n, err := s.Tuner.Read(s.buf[s.have:])
		if err == nil {
			n += s.have
			even := n &^ 1
			s.n, s.have = even, n-even
			data := s.buf[:even]
			s.watch(data)
			return data, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if tc, ok := s.Tuner.(*TCPTuner); ok && !tc.C.Exited() && tc.C.Redial(ctx) == nil {
			if s.OnRedial != nil {
				s.OnRedial()
			}
			continue
		}
		return nil, err
	}
}

func (s *IQStream) warn(msg string) {
	if s.Warn != nil {
		s.Warn(msg)
	}
}

func (s *IQStream) watch(data []byte) {
	if !s.stuckChecked && len(data) >= 4*StuckPeriod+2 {
		s.stuckChecked = true
		if IsStuckPattern(data) {
			s.warn(stuckWarning)
			log.Printf("%s: IQ stream repeats every %d bytes (stuck dongle)", s.Name, StuckPeriod)
		}
	}
	tc, ok := s.Tuner.(*TCPTuner)
	if !ok {
		return
	}
	// librtlsdr prints one "PLL not locked" while opening the device
	// (benign); only later ones indicate trouble
	if time.Since(s.start) < 3*time.Second {
		s.pllSeen = tc.C.PLLErrors()
		s.pllBase = s.pllSeen
	} else if p := tc.C.PLLErrors(); p > s.pllSeen {
		s.pllSeen = p
		s.warn(fmt.Sprintf("warning: tuner reports PLL not locked (%d times) - check the dongle", p-s.pllBase))
	}
}

// BiasTeeOff switches the bias-tee of device idx off, logging failures
// with the module name. librtlsdr tools leave GPIO 0 as-is on close, so
// modules call this after their source exits whenever bias-tee was on.
func BiasTeeOff(name string, idx int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := DisableBiasTee(ctx, idx); err != nil {
		log.Printf("%s: bias-tee off failed (may stay on until replug): %v", name, err)
		return
	}
	log.Printf("%s: bias-tee off (device %d)", name, idx)
}

// SleepCtx waits d or until ctx ends; it reports whether ctx is still live.
func SleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
