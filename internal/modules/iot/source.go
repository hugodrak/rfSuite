package iot

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

// Sink receives raw rtl_433 JSON lines (valid only during the call) and
// whether the event time should be "now" (replay).
type Sink func(line []byte, useNow bool)

// Source produces rtl_433 JSON lines until ctx is cancelled. Sources
// restart/reconnect internally and return only on cancellation or a
// fatal error.
type Source interface {
	Run(ctx context.Context, sink Sink, status func(string)) error
}

func scanLines(ctx context.Context, r io.Reader, fn func([]byte)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fn(sc.Bytes())
	}
	return sc.Err()
}

// Replay loops a file of rtl_433 JSON lines, paced by the "time" field
// relative to the first line (lines without a time come 1 s apart).
type Replay struct{ File string }

func (s Replay) Run(ctx context.Context, sink Sink, status func(string)) error {
	if s.File == "" {
		return errors.New("replay: no file configured")
	}
	for ctx.Err() == nil {
		f, err := os.Open(s.File)
		if err != nil {
			return err
		}
		status("replaying " + s.File)
		start := time.Now()
		var base time.Time
		next := start
		n := 0
		err = scanLines(ctx, f, func(b []byte) {
			if len(b) == 0 || b[0] == '#' {
				return
			}
			ev, perr := ParseEvent(b, time.Time{}, false)
			var at time.Time
			if perr == nil && !ev.T.IsZero() {
				if base.IsZero() {
					base = ev.T
				}
				at = start.Add(ev.T.Sub(base))
			} else {
				next = next.Add(time.Second)
				at = next
			}
			if !sleepUntil(ctx, at) {
				return
			}
			n++
			sink(b, true)
		})
		f.Close()
		if err != nil && ctx.Err() == nil {
			return err
		}
		if n == 0 && ctx.Err() == nil {
			status("replay file has no events: " + s.File)
		}
		sleepCtx(ctx, 2*time.Second)
	}
	return nil
}

// Net reads rtl_433 JSON lines from the network: "host:port" connects over
// TCP (e.g. `rtl_433 -F json | nc -lk 1433`), "udp:[host]:port" listens
// for datagrams (rtl_433 -F syslog:host:port, JSON after the syslog header).
type Net struct{ Addr string }

func (s Net) Run(ctx context.Context, sink Sink, status func(string)) error {
	if s.Addr == "" {
		return errors.New("net: no address configured")
	}
	if a, ok := strings.CutPrefix(s.Addr, "udp:"); ok {
		return s.udp(ctx, a, sink, status)
	}
	addr := strings.TrimPrefix(s.Addr, "tcp:")
	var d net.Dialer
	for ctx.Err() == nil {
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			status("connect " + addr + ": " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		status("connected " + addr)
		stop := context.AfterFunc(ctx, func() { c.Close() })
		err = scanLines(ctx, c, func(b []byte) { sink(b, false) })
		stop()
		c.Close()
		if ctx.Err() == nil {
			status(fmt.Sprintf("disconnected %s: %v", addr, err))
			sleepCtx(ctx, 2*time.Second)
		}
	}
	return nil
}

func (s Net) udp(ctx context.Context, addr string, sink Sink, status func(string)) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return fmt.Errorf("net udp listen %s: %w", addr, err)
	}
	defer pc.Close()
	stop := context.AfterFunc(ctx, func() { pc.Close() })
	defer stop()
	status("listening on udp " + pc.LocalAddr().String())
	buf := make([]byte, 65536)
	for ctx.Err() == nil {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		for _, l := range strings.Split(string(buf[:n]), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				sink([]byte(l), false)
			}
		}
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func sleepUntil(ctx context.Context, at time.Time) bool {
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err() == nil
	}
	return sleepCtx(ctx, d)
}
