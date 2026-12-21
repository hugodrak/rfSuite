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

	life    core.Lifecycle
	startMu sync.Mutex // serialises Start
	srcName string     // effective source

	rateWin  sdr.RateCounter // all frames from the source
	validWin sdr.RateCounter // valid frames
	rx       RxStats
	hist     sdr.History
}

func New(cfg *config.Store) *Module {
	m := &Module{cfg: cfg, Tracker: NewTracker()}
	apply := func(c config.Config) { m.Tracker.SetReceiver(c.Receiver.Lat, c.Receiver.Lon, c.Receiver.Set) }
	apply(cfg.Get())
	cfg.OnChange(apply)
	return m
}

func (m *Module) Info() core.Info {
	base := core.Info{ID: "adsb", Name: "ADS-B", Order: 1, UsesSDR: m.usesSDR()}
	return m.life.Info(base, sdr.Normalize(string(m.cfg.Get().ADSB.Device)))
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
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.life.Running() {
		return nil
	}
	src, name, err := m.source()
	if err != nil {
		m.life.Fail(err)
		return err
	}
	var rec *recorder
	if path := m.cfg.Get().ADSB.RecordFile; path != "" {
		if rec, err = openRecorder(path); err != nil {
			m.life.Fail(fmt.Errorf("record: %w", err))
			return err
		}
		log.Printf("adsb: recording raw frames to %s", path)
	}
	runDev := ""
	if name == "rtlsdr" || name == "rtl_adsb" {
		runDev = sdr.Normalize(string(m.cfg.Get().ADSB.Device))
	}
	m.srcName = name
	ctx, done := m.life.Begin(parent, runDev)
	m.rx.reset(name)
	m.Tracker.ResetSession()

	sink := func(b []byte, sig float64) {
		m.rateWin.Add()
		if rec != nil {
			rec.write(b, sig) // before Ingest: Decode may repair bits in place
		}
		if m.Tracker.Ingest(b, sig) {
			m.validWin.Add()
			if sig >= 0 {
				m.rx.AddSignal(sig)
			}
		}
	}
	status := func(s string) {
		log.Printf("adsb: %s", s)
		m.life.SetDetail(s)
	}
	go m.sampleHistory(ctx)
	go func() {
		defer close(done)
		if rec != nil {
			defer rec.close()
		}
		err := src.Run(ctx, sink, status)
		if err != nil && ctx.Err() == nil {
			log.Printf("adsb: %v", err)
		} else {
			err = nil
		}
		m.life.End(err)
	}()
	return nil
}

func (m *Module) Stop() error {
	m.life.Stop(3 * time.Second)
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
	st.Rate = m.rateWin.Rate()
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
	ri.Rate = m.validWin.Rate()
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
			p := sdr.HistPoint{T: now.UnixMilli() / 10000 * 10000, Rate: m.validWin.Rate(), Count: len(ac), WithPos: st.WithPos}
			if mean, _, _, ok := m.rx.SignalOver(10); ok {
				p.SignalDBFS = sdr.DBFSPtr(mean)
			}
			p.NoiseDBFS = m.rx.noiseDBFS()
			if r := m.Tracker.TakeBucketRange(); r > 0 {
				v := round1(r)
				p.MaxRangeNM = &v
			}
			m.hist.Add(p)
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
			core.WriteJSON(w, histJSON(m.hist.TenSec()))
			return
		}
		core.WriteJSON(w, histJSON(m.hist.Minutes()))
	})
}
