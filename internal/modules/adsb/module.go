// Package adsb implements the 1090 MHz Mode S / ADS-B receiver module.
package adsb

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

type Module struct {
	cfg     *config.Store
	Tracker *Tracker

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	state   core.State
	detail  string
	srcName string // effective source
	runDev  string // device spec in use while running ("" if not an SDR source)

	rateWin  rateCounter // all frames from the source
	validWin rateCounter // valid frames
	rx       RxStats
	hist     history
}

func New(cfg *config.Store) *Module {
	m := &Module{cfg: cfg, Tracker: NewTracker(), state: core.StateStopped}
	apply := func(c config.Config) { m.Tracker.SetReceiver(c.Receiver.Lat, c.Receiver.Lon, c.Receiver.Set) }
	apply(cfg.Get())
	cfg.OnChange(apply)
	return m
}

func (m *Module) Info() core.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := core.Info{ID: "adsb", Name: "ADS-B", Order: 1, State: m.state, Detail: m.detail, UsesSDR: m.usesSDR()}
	if m.cancel != nil && m.runDev != "" {
		info.UsesSDR, info.Device = true, m.runDev // what we actually hold
	} else if info.UsesSDR {
		info.Device = sdr.Normalize(string(m.cfg.Get().ADSB.Device))
	}
	return info
}

func (m *Module) usesSDR() bool {
	switch m.cfg.Get().ADSB.Source {
	case "", "rtlsdr", "rtl_adsb":
		return true
	}
	return false
}

// source builds the configured source and returns its effective name.
// "rtlsdr" (the default) falls back to rtl_adsb if rtl_sdr is missing.
func (m *Module) source() (Source, string, error) {
	c := m.cfg.Get().ADSB
	dev := 0
	switch c.Source {
	case "", "rtlsdr", "rtl_adsb":
		idx, err := sdr.Resolve(string(c.Device))
		if err != nil {
			return nil, "", err
		}
		dev = idx
	}
	switch c.Source {
	case "", "rtlsdr":
		if _, err := exec.LookPath("rtl_sdr"); err != nil {
			if _, err2 := exec.LookPath("rtl_adsb"); err2 == nil {
				log.Printf("adsb: rtl_sdr not found, falling back to rtl_adsb")
				return RTLAdsb{Device: dev, Gain: c.Gain, PPM: c.PPM, BiasTee: c.BiasTee, Rx: &m.rx}, "rtl_adsb", nil
			}
		}
		return RTLSDR{Device: dev, Gain: c.Gain, PPM: c.PPM, BiasTee: c.BiasTee, Rx: &m.rx}, "rtlsdr", nil
	case "rtl_adsb":
		return RTLAdsb{Device: dev, Gain: c.Gain, PPM: c.PPM, BiasTee: c.BiasTee, Rx: &m.rx}, "rtl_adsb", nil
	case "avr":
		return AVRTCP{Addr: c.Addr}, "avr", nil
	case "beast":
		return BeastTCP{Addr: c.Addr}, "beast", nil
	case "replay":
		return Replay{File: c.File, Rx: &m.rx}, "replay", nil
	}
	return nil, "", fmt.Errorf("unknown adsb source %q", c.Source)
}

func (m *Module) Start(parent context.Context) error {
	m.mu.Lock()
	if m.cancel != nil {
		m.mu.Unlock()
		return nil
	}
	src, name, err := m.source()
	if err != nil {
		m.state, m.detail = core.StateError, err.Error()
		m.mu.Unlock()
		return err
	}
	var rec *recorder
	if path := m.cfg.Get().ADSB.RecordFile; path != "" {
		if rec, err = openRecorder(path); err != nil {
			m.state, m.detail = core.StateError, "record: "+err.Error()
			m.mu.Unlock()
			return err
		}
		log.Printf("adsb: recording raw frames to %s", path)
	}
	ctx, cancel := context.WithCancel(parent)
	m.cancel, m.done = cancel, make(chan struct{})
	m.state, m.detail, m.srcName = core.StateRunning, "starting", name
	m.runDev = ""
	if name == "rtlsdr" || name == "rtl_adsb" {
		m.runDev = sdr.Normalize(string(m.cfg.Get().ADSB.Device))
	}
	done := m.done
	m.mu.Unlock()
	m.rx.reset(name)
	m.Tracker.ResetSession()

	sink := func(b []byte, sig float64) {
		m.rateWin.add()
		if rec != nil {
			rec.write(b, sig) // before Ingest: Decode may repair bits in place
		}
		if m.Tracker.Ingest(b, sig) {
			m.validWin.add()
			if sig >= 0 {
				m.rx.addSignal(sig)
			}
		}
	}
	status := func(s string) {
		log.Printf("adsb: %s", s)
		m.mu.Lock()
		m.detail = s
		m.mu.Unlock()
	}
	go m.sampleHistory(ctx)
	go func() {
		defer close(done)
		if rec != nil {
			defer rec.close()
		}
		err := src.Run(ctx, sink, status)
		m.mu.Lock()
		if err != nil && ctx.Err() == nil {
			m.state, m.detail = core.StateError, err.Error()
			log.Printf("adsb: %v", err)
		} else {
			m.state, m.detail = core.StateStopped, ""
		}
		m.cancel = nil
		m.mu.Unlock()
	}()
	return nil
}

func (m *Module) Stop() error {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.mu.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	return nil
}

type snapshot struct {
	Now      int64        `json:"now"`
	Stats    Stats        `json:"stats"`
	State    core.State   `json:"state"`
	Detail   string       `json:"detail,omitempty"`
	Receiver ReceiverInfo `json:"receiver"`
	Aircraft []Aircraft   `json:"aircraft"`
}

func (m *Module) snapshot() snapshot {
	ac, st := m.Tracker.Snapshot()
	st.Rate = m.rateWin.rate()
	info := m.Info()
	return snapshot{Now: time.Now().UnixMilli(), Stats: st, State: info.State, Detail: info.Detail,
		Receiver: m.receiver(info.State == core.StateRunning, len(ac)), Aircraft: ac}
}

func (m *Module) receiver(running bool, aircraftNow int) ReceiverInfo {
	ri := m.rx.info(running)
	ss := m.Tracker.Session()
	if ri.MsgsTotal == 0 {
		ri.MsgsTotal = ss.Received
	}
	ri.MsgsValid, ri.MsgsFixed = ss.Valid, ss.Fixed
	if ri.MsgsTotal > ss.Valid {
		ri.MsgsRejected = ri.MsgsTotal - ss.Valid
	}
	ri.Rate = m.validWin.rate()
	ri.AircraftNow, ri.AircraftUnique = aircraftNow, ss.Unique
	if ss.HasRef {
		r := round1(ss.MaxRangeNM)
		ri.MaxRangeNM = &r
		ri.RangeByBearing = make([]float64, 36)
		for i, v := range ss.RangeByBearing {
			ri.RangeByBearing[i] = round1(v)
		}
	}
	return ri
}

// sampleHistory records a stats point every 10 s while running.
func (m *Module) sampleHistory(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			ac, st := m.Tracker.Snapshot()
			p := HistPoint{T: now.UnixMilli() / 10000 * 10000, Rate: m.validWin.rate(), Aircraft: len(ac), WithPos: st.WithPos}
			m.rx.mu.Lock()
			if mean, _, _, ok := m.rx.signalOver(10); ok {
				p.SignalDBFS = dbfsPtr(mean)
			}
			p.NoiseDBFS = m.rx.noiseDBFS()
			m.rx.mu.Unlock()
			if r := m.Tracker.TakeBucketRange(); r > 0 {
				v := round1(r)
				p.MaxRangeNM = &v
			}
			m.hist.add(p)
		}
	}
}

func (m *Module) Mount(mux *http.ServeMux, p string) {
	mux.HandleFunc("GET "+p+"aircraft", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().ADSB.RateMS) * time.Millisecond
		if iv < 200*time.Millisecond {
			iv = time.Second
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"trail/{hex}", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.Tracker.Trail(strings.ToLower(r.PathValue("hex"))))
	})
	mux.HandleFunc("GET "+p+"trails", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.Tracker.Trails())
	})
	// last 60 min in 1-min buckets; ?res=10s for the last 5 min in 10 s buckets
	mux.HandleFunc("GET "+p+"stats/history", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("res") == "10s" {
			core.WriteJSON(w, m.hist.tenSec())
			return
		}
		core.WriteJSON(w, m.hist.minutes())
	})
}

// rateCounter tracks messages/second over a sliding window of 1s buckets.
type rateCounter struct {
	mu      sync.Mutex
	buckets [10]int
	sec     int64
}

func (r *rateCounter) roll(now int64) {
	if r.sec == 0 {
		r.sec = now
	}
	for r.sec < now {
		r.sec++
		r.buckets[r.sec%10] = 0
	}
}

func (r *rateCounter) add() {
	now := time.Now().Unix()
	r.mu.Lock()
	r.roll(now)
	r.buckets[now%10]++
	r.mu.Unlock()
}

func (r *rateCounter) rate() float64 {
	now := time.Now().Unix()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roll(now)
	sum := 0
	for i := int64(1); i <= 5; i++ { // last 5 complete seconds
		sum += r.buckets[(now-i)%10]
	}
	return float64(sum) / 5
}
