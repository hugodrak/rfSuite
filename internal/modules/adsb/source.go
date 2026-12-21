package adsb

import (
	"bufio"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// Sink receives raw Mode S frames. signal is 0..1 or -1 if unknown.
type Sink func(frame []byte, signal float64)

// Source produces frames until ctx is cancelled. Implementations should
// reconnect/restart internally and only return on ctx cancellation or a
// fatal configuration error.
type Source interface {
	Run(ctx context.Context, sink Sink, status func(string)) error
}

// parseAVR parses "*8d...;" or "@<12 hex ts><hex>;" lines (rtl_adsb,
// dump1090 port 30002). An optional rfSuite extension "#<dBFS>" after the
// ';' carries the signal level (written by the recorder and adsbsim); the
// returned signal is power relative to full scale, or -1 if absent.
func parseAVR(line string) ([]byte, float64) {
	line = strings.TrimSpace(line)
	if len(line) < 2 {
		return nil, -1
	}
	switch line[0] {
	case '*':
		line = line[1:]
	case '@':
		if len(line) < 13 {
			return nil, -1
		}
		line = line[13:]
	default:
		return nil, -1
	}
	sig := -1.0
	if i := strings.IndexByte(line, ';'); i >= 0 {
		rest := line[i+1:]
		line = line[:i]
		if len(rest) > 1 && rest[0] == '#' {
			if v, err := strconv.ParseFloat(rest[1:], 64); err == nil && v <= 0 && v > -100 {
				sig = math.Pow(10, v/10)
			}
		}
	}
	if len(line) != 14 && len(line) != 28 {
		return nil, -1
	}
	b, err := hex.DecodeString(line)
	if err != nil {
		return nil, -1
	}
	return b, sig
}

func scanAVR(ctx context.Context, r io.Reader, sink Sink) error {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if b, sig := parseAVR(sc.Text()); b != nil {
			sink(b, sig)
		}
	}
	return sc.Err()
}

// RTLAdsb spawns the rtl_adsb tool from librtlsdr (fallback source; its
// demodulator is much weaker than the native RTLSDR source).
type RTLAdsb struct {
	Device  int    // resolved device index
	Gain    string // same semantics as RTLSDR.Gain
	PPM     int
	BiasTee bool
	Rx      *RxStats
}

func (s RTLAdsb) Run(ctx context.Context, sink Sink, status func(string)) error {
	bin, err := exec.LookPath("rtl_adsb")
	if err != nil {
		return fmt.Errorf("rtl_adsb not found in PATH (brew install librtlsdr / apt install rtl-sdr)")
	}
	gain := resolveGain(s.Gain)
	if err := checkBiasTee(bin, s.BiasTee); err != nil {
		return err
	}
	if s.BiasTee {
		defer biasTeeOff(s.Device)
	}
	for ctx.Err() == nil {
		// rtl_adsb calls rtlsdr_set_bias_tee(-T flag) itself, so -T is
		// required to keep it on; rtl_biast is only used if -T is missing.
		extra, err := sdr.PrepareBiasTee(ctx, bin, s.Device, s.BiasTee)
		if err != nil {
			status("error: " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		args := []string{"-d", strconv.Itoa(s.Device)}
		if gain != "" {
			args = append(args, "-g", gain)
		}
		if s.PPM != 0 {
			args = append(args, "-p", strconv.Itoa(s.PPM))
		}
		args = append(args, extra...)
		if s.Rx != nil {
			s.Rx.SetRadio(s.Device, adsbFreq, 2000000, parseGainPtr(gain), s.PPM)
		}
		cmd := exec.CommandContext(ctx, bin, args...)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			status("error: " + err.Error())
		} else {
			status("rtl_adsb running")
			go parseRTLStderr("rtl_adsb", stderr, s.Rx, make(chan string, 1))
			_ = scanAVR(ctx, stdout, sink)
			err := cmd.Wait()
			if ctx.Err() == nil {
				status(fmt.Sprintf("rtl_adsb exited (%v), restarting", err))
			}
		}
		sleepCtx(ctx, 2*time.Second)
	}
	return nil
}

// AVRTCP connects to a raw AVR feed (dump1090/readsb port 30002).
type AVRTCP struct{ Addr string }

func (s AVRTCP) Run(ctx context.Context, sink Sink, status func(string)) error {
	return dialLoop(ctx, s.Addr, status, func(c net.Conn) error { return scanAVR(ctx, c, sink) })
}

// BeastTCP connects to a Beast binary feed (dump1090/readsb port 30005).
type BeastTCP struct{ Addr string }

func (s BeastTCP) Run(ctx context.Context, sink Sink, status func(string)) error {
	return dialLoop(ctx, s.Addr, status, func(c net.Conn) error { return readBeast(ctx, bufio.NewReader(c), sink) })
}

func readBeast(ctx context.Context, r *bufio.Reader, sink Sink) error {
	readByte := func() (byte, error) { // unescape 0x1a 0x1a
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		if b == 0x1a {
			if _, err := r.ReadByte(); err != nil {
				return 0, err
			}
		}
		return b, nil
	}
	buf := make([]byte, 21)
	for ctx.Err() == nil {
		b, err := r.ReadByte()
		if err != nil {
			return err
		}
		if b != 0x1a {
			continue
		}
		t, err := r.ReadByte()
		if err != nil {
			return err
		}
		var n int
		switch t {
		case '2':
			n = 7
		case '3':
			n = 14
		case '1':
			n = 2
		default:
			continue
		}
		total := 6 + 1 + n
		for i := 0; i < total; i++ {
			if buf[i], err = readByte(); err != nil {
				return err
			}
		}
		if t == '1' {
			continue
		}
		sig := float64(buf[6]) / 255
		frame := make([]byte, n)
		copy(frame, buf[7:7+n])
		sink(frame, sig*sig)
	}
	return ctx.Err()
}

func dialLoop(ctx context.Context, addr string, status func(string), fn func(net.Conn) error) error {
	var d net.Dialer
	for ctx.Err() == nil {
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			status("connect " + addr + ": " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		status("connected " + addr)
		go func() { <-ctx.Done(); c.Close() }()
		err = fn(c)
		c.Close()
		if ctx.Err() == nil {
			status(fmt.Sprintf("disconnected %s: %v", addr, err))
			sleepCtx(ctx, 2*time.Second)
		}
	}
	return nil
}

// Replay loops an AVR text file in real time. Lines in AVR-MLAT format
// ("@<12 hex timestamp><hex>;", 12 MHz ticks) are paced by their
// timestamps; plain "*<hex>;" lines are paced at one line per 2 ms.
// Comment lines "#noise <dBFS>" update the noise floor estimate. Useful for
// development without hardware.
type Replay struct {
	File string
	Rx   *RxStats
}

// avrTimestamp returns the 48-bit 12 MHz timestamp of an AVR-MLAT line.
func avrTimestamp(line string) (uint64, bool) {
	line = strings.TrimSpace(line)
	if len(line) < 13 || line[0] != '@' {
		return 0, false
	}
	v, err := strconv.ParseUint(line[1:13], 16, 64)
	return v, err == nil
}

func (s Replay) Run(ctx context.Context, sink Sink, status func(string)) error {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	wait := func(d time.Duration) bool {
		if d <= time.Millisecond {
			return ctx.Err() == nil
		}
		timer.Reset(d)
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	for ctx.Err() == nil {
		f, err := os.Open(s.File)
		if err != nil {
			return err
		}
		status("replaying " + s.File)
		sc := bufio.NewScanner(f)
		var (
			start      time.Time
			base, last uint64
			haveBase   bool
			lines      int
		)
		next := time.Now()
		for sc.Scan() && ctx.Err() == nil {
			line := sc.Text()
			if strings.HasPrefix(line, "#noise ") && s.Rx != nil {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line[7:]), 64); err == nil {
					s.Rx.SetNoise(math.Pow(10, v/10))
				}
				continue
			}
			if ts, ok := avrTimestamp(line); ok {
				if !haveBase || ts < last || ts-last > 12e6*60 { // first, wrap or gap > 60 s
					base, start, haveBase = ts, time.Now(), true
				}
				last = ts
				target := start.Add(time.Duration((ts - base) * 1000 / 12)) // ticks -> ns
				if !wait(time.Until(target)) {
					break
				}
			} else {
				next = next.Add(2 * time.Millisecond)
				if d := time.Until(next); d > 0 {
					if !wait(d) {
						break
					}
				} else if d < -time.Second {
					next = time.Now()
				}
			}
			if b, sig := parseAVR(line); b != nil {
				lines++
				sink(b, sig)
			}
		}
		f.Close()
		if lines == 0 && ctx.Err() == nil {
			status("replay file has no frames: " + s.File)
			sleepCtx(ctx, 5*time.Second)
		}
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
