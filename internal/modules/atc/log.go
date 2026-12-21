package atc

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Entry is one squelch-open transmission.
type Entry struct {
	TStart    int64   `json:"t_start"` // ms since epoch
	TEnd      int64   `json:"t_end"`   // ms, last time above the close threshold
	DurS      float64 `json:"dur_s"`
	FreqHz    int64   `json:"freq_hz"`
	Name      string  `json:"name"`
	PeakDBFS  float64 `json:"peak_dbfs"`
	Recording *string `json:"recording"` // path under /api/atc/recordings/, or null
	// additive
	Label string `json:"label,omitempty"` // channel designator (8.33 name)
}

const (
	logKeep    = 500
	logTrimAt  = 5000 // rewrite the file when it grows past this many lines
	logFile    = "atc-log.jsonl"
	recSubdir  = "recordings/atc"
	wavHdrSize = 44
)

// activityLog keeps the last logKeep entries in memory and appends every
// entry to <data_dir>/atc-log.jsonl.
type activityLog struct {
	mu      sync.Mutex
	path    string
	entries []Entry // oldest first
	lines   int     // lines in the file
}

func newActivityLog(dataDir string) *activityLog {
	l := &activityLog{}
	if dataDir == "" {
		return l
	}
	l.path = filepath.Join(dataDir, logFile)
	l.load()
	return l
}

func (l *activityLog) load() {
	b, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	var all []Entry
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.TStart > 0 {
			all = append(all, e)
		}
	}
	l.lines = len(all)
	if len(all) > logKeep {
		all = all[len(all)-logKeep:]
	}
	l.entries = all
	if l.lines > logTrimAt {
		l.rewriteLocked()
	}
}

func (l *activityLog) rewriteLocked() {
	var buf bytes.Buffer
	for _, e := range l.entries {
		b, _ := json.Marshal(e)
		buf.Write(b)
		buf.WriteByte('\n')
	}
	tmp := l.path + ".tmp"
	if os.WriteFile(tmp, buf.Bytes(), 0o644) == nil && os.Rename(tmp, l.path) == nil {
		l.lines = len(l.entries)
	}
}

func (l *activityLog) add(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
	if len(l.entries) > logKeep {
		l.entries = append(l.entries[:0:0], l.entries[len(l.entries)-logKeep:]...)
	}
	if l.path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	b, _ := json.Marshal(e)
	f.Write(append(b, '\n'))
	f.Close()
	if l.lines++; l.lines > logTrimAt {
		l.rewriteLocked()
	}
}

// recent returns up to n entries, newest first.
func (l *activityLog) recent(n int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n <= 0 || n > len(l.entries) {
		n = len(l.entries)
	}
	out := make([]Entry, 0, n)
	for i := len(l.entries) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, l.entries[i])
	}
	return out
}

// ---- recordings ----

// recording is an open 16 kHz mono WAV being written.
type recording interface {
	write(samples []float32)
	// finish closes the file and returns its path relative to the
	// recordings root ("" when discarded).
	finish(keep bool) string
}

type wavRec struct {
	f   *os.File
	w   *bufio.Writer
	rel string
	n   int // samples written
	tmp []byte
}

// safeName turns a channel name into a filename fragment.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_' || r == '.' || r == '/':
			if str := b.String(); str != "" && str[len(str)-1] != '_' {
				b.WriteByte('_')
			}
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "_")
}

// startRecording creates <root>/YYYYMMDD/HHMMSS_<label>_<name>.wav.
func startRecording(root string, t time.Time, label, name string) (recording, error) {
	day := t.Format("20060102")
	base := t.Format("150405") + "_" + strings.ReplaceAll(label, ".", "")
	if s := safeName(name); s != "" {
		base += "_" + s
	}
	dir := filepath.Join(root, day)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	rel := path.Join(day, base+".wav")
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); errors.Is(err, fs.ErrNotExist) {
			break
		}
		rel = path.Join(day, fmt.Sprintf("%s_%d.wav", base, i))
	}
	f, err := os.Create(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	r := &wavRec{f: f, w: bufio.NewWriterSize(f, 32<<10), rel: rel}
	r.w.Write(wavHeader(0))
	return r, nil
}

func wavHeader(samples int) []byte {
	h := make([]byte, wavHdrSize)
	data := uint32(2 * samples)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 36+data)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], 1) // mono
	binary.LittleEndian.PutUint32(h[24:], ChanRate)
	binary.LittleEndian.PutUint32(h[28:], ChanRate*2)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], data)
	return h
}

// maxRecSamples caps one recording (continuous carriers such as ATIS).
const maxRecSamples = 300 * ChanRate

func (r *wavRec) write(s []float32) {
	if r.n+len(s) > maxRecSamples {
		return
	}
	if cap(r.tmp) < 2*len(s) {
		r.tmp = make([]byte, 2*len(s))
	}
	b := r.tmp[:2*len(s)]
	for i, v := range s {
		x := v * 0.8 * 32767
		x = max(-32768, min(32767, x))
		binary.LittleEndian.PutUint16(b[2*i:], uint16(int16(x)))
	}
	r.w.Write(b)
	r.n += len(s)
}

func (r *wavRec) finish(keep bool) string {
	r.w.Flush()
	if keep {
		_, _ = r.f.WriteAt(wavHeader(r.n), 0)
	}
	name := r.f.Name()
	r.f.Close()
	if !keep {
		os.Remove(name)
		return ""
	}
	return r.rel
}

// serveRecording serves a WAV under root. rel comes from the URL; access
// is confined to root (os.Root rejects "..", absolute paths and symlinks
// that escape) and limited to .wav files.
func serveRecording(w http.ResponseWriter, r *http.Request, root, rel string) {
	if !validRecPath(rel) {
		http.Error(w, "bad recording path", http.StatusBadRequest)
		return
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer rt.Close()
	f, err := rt.Open(filepath.FromSlash(rel))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "audio/wav")
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
}

// validRecPath accepts clean relative slash paths ending in .wav with no
// "..", empty or hidden segments and no backslashes.
func validRecPath(rel string) bool {
	if rel == "" || len(rel) > 256 || strings.ContainsAny(rel, "\\\x00:") || !strings.HasSuffix(strings.ToLower(rel), ".wav") {
		return false
	}
	if path.IsAbs(rel) || path.Clean(rel) != rel || !fs.ValidPath(rel) {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}
