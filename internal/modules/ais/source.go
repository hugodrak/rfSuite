package ais

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Sink receives decoded frames (Data valid only during the call).
type Sink func(f *Frame)

// Source produces frames until ctx is cancelled. Implementations reconnect
// or restart internally and only return on cancellation or a fatal error.
// reject is called for each frame/sentence that failed validation on
// channel 0 (A), 1 (B) or -1 (unknown); sources reporting cumulative
// counts through RxStats (rtlsdr) don't call it.
type Source interface {
	Run(ctx context.Context, sink Sink, reject func(ch int), status func(string)) error
}

// scanNMEA feeds lines from r through an Assembler.
func scanNMEA(ctx context.Context, r io.Reader, sink Sink, reject func(int)) error {
	a := NewAssembler()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), 64<<10)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		feedLine(a, sc.Text(), sink, reject)
	}
	return sc.Err()
}

func feedLine(a *Assembler, line string, sink Sink, reject func(int)) time.Time {
	ts, err := a.Line(line, func(f *Frame) { sink(f) })
	if err != nil && reject != nil {
		reject(chanIndex(sentenceChannel(line)))
	}
	return ts
}

func sentenceChannel(line string) byte {
	// cheap: 5th comma-separated field of the sentence
	if i := strings.IndexByte(line, '!'); i >= 0 {
		f := strings.SplitN(line[i:], ",", 6)
		if len(f) >= 5 && len(f[4]) == 1 {
			switch f[4][0] {
			case 'A', '1':
				return 'A'
			case 'B', '2':
				return 'B'
			}
		}
	}
	return 0
}

func chanIndex(c byte) int {
	switch c {
	case 'A':
		return 0
	case 'B':
		return 1
	}
	return -1
}

// NMEATCP connects to a TCP NMEA feed (AIS-catcher -S/-P, rtl_ais -T,
// aggregators).
type NMEATCP struct{ Addr string }

func (s NMEATCP) Run(ctx context.Context, sink Sink, reject func(int), status func(string)) error {
	if s.Addr == "" {
		return errors.New("nmea-tcp: no address configured")
	}
	var d net.Dialer
	for ctx.Err() == nil {
		c, err := d.DialContext(ctx, "tcp", s.Addr)
		if err != nil {
			status("connect " + s.Addr + ": " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		status("connected " + s.Addr)
		stop := context.AfterFunc(ctx, func() { c.Close() })
		err = scanNMEA(ctx, c, sink, reject)
		stop()
		c.Close()
		if ctx.Err() == nil {
			status(fmt.Sprintf("disconnected %s: %v", s.Addr, err))
			sleepCtx(ctx, 2*time.Second)
		}
	}
	return nil
}

// NMEAUDP listens for NMEA datagrams (AIS-catcher -u, rtl_ais default
// 127.0.0.1:10110, OpenCPN-style feeds). Addr is the local listen address.
type NMEAUDP struct{ Addr string }

func (s NMEAUDP) Run(ctx context.Context, sink Sink, reject func(int), status func(string)) error {
	addr := s.Addr
	if addr == "" {
		addr = ":10110"
	}
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("nmea-udp listen %s: %w", addr, err)
	}
	defer pc.Close()
	stop := context.AfterFunc(ctx, func() { pc.Close() })
	defer stop()
	status("listening on udp " + pc.LocalAddr().String())
	a := NewAssembler()
	buf := make([]byte, 65536)
	for ctx.Err() == nil {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		for _, line := range strings.Split(string(buf[:n]), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				feedLine(a, line, sink, reject)
			}
		}
	}
	return nil
}

// Replay loops an NMEA file in real time. Lines with a tag block
// timestamp (c:) or a trailing unix time are paced by it; others at one
// sentence per 50 ms. "#noise <dBFS>" comment lines set the noise floor.
type Replay struct {
	File string
	Rx   *RxStats
}

func (s Replay) Run(ctx context.Context, sink Sink, reject func(int), status func(string)) error {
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
		a := NewAssembler()
		sc := bufio.NewScanner(f)
		var (
			start, base, last time.Time
			frames            int
		)
		next := time.Now()
		for sc.Scan() && ctx.Err() == nil {
			line := sc.Text()
			if strings.HasPrefix(line, "#noise ") {
				if v, err := strconv.ParseFloat(strings.TrimSpace(line[7:]), 64); err == nil && s.Rx != nil {
					p := math.Pow(10, v/10)
					s.Rx.SetNoise(p, p)
				}
				continue
			}
			if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
				continue
			}
			sen, ok, _ := parseSentence(line)
			if !ok {
				continue
			}
			if !sen.ts.IsZero() {
				ts := sen.ts
				if base.IsZero() || ts.Before(last) || ts.Sub(last) > time.Minute {
					base, start = ts, time.Now()
				}
				last = ts
				if !wait(time.Until(start.Add(ts.Sub(base)))) {
					break
				}
			} else {
				next = next.Add(50 * time.Millisecond)
				if d := time.Until(next); d > 0 {
					if !wait(d) {
						break
					}
				} else if d < -time.Second {
					next = time.Now()
				}
			}
			feedLine(a, line, func(f *Frame) { frames++; sink(f) }, reject)
		}
		f.Close()
		if frames == 0 && ctx.Err() == nil {
			status("replay file has no AIS sentences: " + s.File)
			sleepCtx(ctx, 5*time.Second)
		}
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
