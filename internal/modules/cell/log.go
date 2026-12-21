package cell

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Sighting is one heard cell (per RAT + frequency + PCI) in the sightings
// log, persisted to <data_dir>/cell-log.jsonl (one JSON object per line,
// rewritten atomically when it changes).
type Sighting struct {
	RAT       string  `json:"rat"`
	FreqHz    int64   `json:"freq_hz"` // LTE: carrier centre; NR: SSB (SS_REF)
	PCI       int     `json:"pci"`
	Band      string  `json:"band"`
	EARFCN    *int    `json:"earfcn"`
	NRARFCN   *int    `json:"nrarfcn"`
	Operator  *string `json:"operator"`
	FirstSeen int64   `json:"first_seen"` // ms
	LastSeen  int64   `json:"last_seen"`
	MaxRSRP   float64 `json:"max_rsrp_dbfs"`
	MaxSINR   float64 `json:"max_sinr_db"`
	Count     int     `json:"count"` // detections
}

const (
	logFile  = "cell-log.jsonl"
	logKeep  = 5000
	logFlush = 10 * time.Second
)

type sightLog struct {
	mu    sync.Mutex
	path  string
	byKey map[string]*Sighting
	dirty bool
	last  time.Time
}

func sightKey(rat string, f int64, pci int) string { return fmt.Sprintf("%s|%d|%d", rat, f, pci) }

func newSightLog(dataDir string) *sightLog {
	l := &sightLog{byKey: map[string]*Sighting{}}
	if dataDir == "" {
		return l
	}
	l.path = filepath.Join(dataDir, logFile)
	f, err := os.Open(l.path)
	if err != nil {
		return l
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var s Sighting
		if json.Unmarshal(sc.Bytes(), &s) == nil && s.RAT != "" {
			l.byKey[sightKey(s.RAT, s.FreqHz, s.PCI)] = &s
		}
	}
	return l
}

func (l *sightLog) observe(rat string, f int64, pci int, band string, earfcn, nrarfcn *int, op *string, rsrp, sinr float64, now int64) {
	l.mu.Lock()
	k := sightKey(rat, f, pci)
	s, ok := l.byKey[k]
	if !ok {
		s = &Sighting{RAT: rat, FreqHz: f, PCI: pci, Band: band, FirstSeen: now, MaxRSRP: rsrp, MaxSINR: sinr}
		l.byKey[k] = s
	}
	s.EARFCN, s.NRARFCN, s.Operator, s.LastSeen = earfcn, nrarfcn, op, now
	s.MaxRSRP = max(s.MaxRSRP, rsrp)
	s.MaxSINR = max(s.MaxSINR, sinr)
	s.Count++
	l.dirty = true
	due := time.Since(l.last) >= logFlush
	l.mu.Unlock()
	if due {
		l.flush()
	}
}

// recent returns the n most recently seen sightings.
func (l *sightLog) recent(n int) []Sighting {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Sighting, 0, len(l.byKey))
	for _, s := range l.byKey {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func (l *sightLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last = time.Now()
	if !l.dirty || l.path == "" {
		return
	}
	all := make([]*Sighting, 0, len(l.byKey))
	for _, s := range l.byKey {
		all = append(all, s)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].LastSeen > all[j].LastSeen })
	if len(all) > logKeep {
		for _, s := range all[logKeep:] {
			delete(l.byKey, sightKey(s.RAT, s.FreqHz, s.PCI))
		}
		all = all[:logKeep]
	}
	_ = os.MkdirAll(filepath.Dir(l.path), 0o755)
	tmp := l.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		log.Printf("cell: log: %v", err)
		return
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, s := range all {
		_ = enc.Encode(s)
	}
	if err := w.Flush(); err == nil {
		f.Close()
		if err := os.Rename(tmp, l.path); err == nil {
			l.dirty = false
		}
	} else {
		f.Close()
		os.Remove(tmp)
	}
}
