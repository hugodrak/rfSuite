package ais

import (
	"bufio"
	"fmt"
	"os"
	"sync"
	"time"
)

// recorder appends frames as timestamped !AIVDM sentences
// ("\s:rfsuite,c:<unix ms>,i:<dBFS>*hh\!AIVDM,..."), replayable by the
// replay source and readable by any NMEA 4 tool.
type recorder struct {
	mu        sync.Mutex
	f         *os.File
	w         *bufio.Writer
	lastFlush time.Time
	seq       int
}

func openRecorder(path string) (*recorder, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	r := &recorder{f: f, w: bufio.NewWriterSize(f, 64<<10), lastFlush: time.Now()}
	fmt.Fprintf(r.w, "# rfSuite AIS capture started %s\n", time.Now().Format(time.RFC3339))
	return r, nil
}

func (r *recorder) write(f *Frame, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.w == nil {
		return
	}
	sig := -100.0
	if f.Signal > 0 {
		sig = dbfs(f.Signal)
	}
	tag := TagBlock(now, sig)
	lines := EncodeNMEA(f.Data, f.Bits, f.Channel, r.seq)
	if len(lines) > 1 {
		r.seq = (r.seq + 1) % 10
	}
	for _, l := range lines {
		r.w.WriteString(tag)
		r.w.WriteString(l)
		r.w.WriteByte('\n')
	}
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
