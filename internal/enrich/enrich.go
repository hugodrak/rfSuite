// Package enrich provides optional online metadata lookups. It is inert
// unless explicitly enabled in settings (online.enabled && online.enrich).
// Results are cached on disk so later sessions benefit while offline.
package enrich

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type AircraftInfo struct {
	Reg      string `json:"r,omitempty"`
	Type     string `json:"t,omitempty"`
	Operator string `json:"o,omitempty"`
	Missing  bool   `json:"x,omitempty"` // negative cache
}

type Aircraft struct {
	mu      sync.Mutex
	path    string
	cache   map[string]AircraftInfo
	pending map[string]bool
	queue   chan string
	enabled func() bool
	client  *http.Client
	dirty   bool
}

func NewAircraft(dataDir string, enabled func() bool) *Aircraft {
	a := &Aircraft{
		path:    filepath.Join(dataDir, "enrich-aircraft.json"),
		cache:   map[string]AircraftInfo{},
		pending: map[string]bool{},
		queue:   make(chan string, 512),
		enabled: enabled,
		client:  &http.Client{Timeout: 8 * time.Second},
	}
	if b, err := os.ReadFile(a.path); err == nil {
		_ = json.Unmarshal(b, &a.cache)
	}
	go a.worker()
	go a.flusher()
	return a
}

// Lookup returns cached info. Cached data is always served (it's local);
// a network fetch is only queued when online enrichment is enabled.
func (a *Aircraft) Lookup(hex string) (reg, typ, op string, ok bool) {
	a.mu.Lock()
	info, hit := a.cache[hex]
	if !hit && !a.pending[hex] && a.enabled() {
		select {
		case a.queue <- hex:
			a.pending[hex] = true
		default:
		}
	}
	a.mu.Unlock()
	if !hit || info.Missing {
		return "", "", "", false
	}
	return info.Reg, info.Type, info.Operator, true
}

func (a *Aircraft) worker() {
	tick := time.NewTicker(700 * time.Millisecond) // be polite to the API
	defer tick.Stop()
	for hex := range a.queue {
		<-tick.C
		if !a.enabled() {
			a.mu.Lock()
			delete(a.pending, hex)
			a.mu.Unlock()
			continue
		}
		info, err := a.fetch(hex)
		a.mu.Lock()
		delete(a.pending, hex)
		if err == nil {
			a.cache[hex] = info
			a.dirty = true
		}
		a.mu.Unlock()
		if err != nil {
			log.Printf("enrich: %s: %v", hex, err)
		}
	}
}

func (a *Aircraft) fetch(hex string) (AircraftInfo, error) {
	resp, err := a.client.Get("https://hexdb.io/api/v1/aircraft/" + hex)
	if err != nil {
		return AircraftInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return AircraftInfo{Missing: true}, nil
	}
	var r struct {
		Registration     string
		ICAOTypeCode     string
		RegisteredOwners string
		Status           string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return AircraftInfo{}, err
	}
	if r.Registration == "" && r.ICAOTypeCode == "" {
		return AircraftInfo{Missing: true}, nil
	}
	return AircraftInfo{Reg: r.Registration, Type: r.ICAOTypeCode, Operator: strings.TrimSpace(r.RegisteredOwners)}, nil
}

func (a *Aircraft) flusher() {
	for range time.Tick(30 * time.Second) {
		a.mu.Lock()
		if !a.dirty {
			a.mu.Unlock()
			continue
		}
		b, _ := json.Marshal(a.cache)
		a.dirty = false
		a.mu.Unlock()
		_ = os.MkdirAll(filepath.Dir(a.path), 0o755)
		_ = os.WriteFile(a.path, b, 0o644)
	}
}
