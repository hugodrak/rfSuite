package adsb

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"
)

// recorder appends raw frames to a file in AVR-MLAT format
// ("@<12 hex 12 MHz ticks><hex>;") so captures can be replayed with the
// original timing. Timestamps derive from wall-clock time.
type recorder struct {
	mu        sync.Mutex
	f         *os.File
	w         *bufio.Writer
	lastFlush time.Time
	line      [64]byte
}

func openRecorder(path string) (*recorder, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	r := &recorder{f: f, w: bufio.NewWriterSize(f, 64<<10), lastFlush: time.Now()}
	fmt.Fprintf(r.w, "# rfSuite ADS-B capture started %s\n", time.Now().Format(time.RFC3339))
	return r, nil
}

func (r *recorder) write(frame []byte, sig float64) {
	if len(frame) > 14 {
		return
	}
	now := time.Now()
	ticks := uint64(now.UnixMicro()) * 12 // 12 MHz
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w == nil {
		return
	}
	b := r.line[:0]
	b = append(b, '@')
	for s := 44; s >= 0; s -= 4 {
		b = append(b, hexdigits[(ticks>>uint(s))&0xF])
	}
	for _, c := range frame {
		b = append(b, hexdigitsUpper[c>>4], hexdigitsUpper[c&0xF])
	}
	b = append(b, ';')
	if sig > 0 {
		b = append(b, '#')
		b = strconv.AppendFloat(b, dbfs(sig), 'f', 1, 64)
	}
	b = append(b, '\n')
	r.w.Write(b)
	if now.Sub(r.lastFlush) > time.Second {
		r.w.Flush()
		r.lastFlush = now
	}
}

func (r *recorder) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w == nil {
		return
	}
	r.w.Flush()
	r.f.Close()
	r.w = nil
}

const hexdigitsUpper = "0123456789ABCDEF"
