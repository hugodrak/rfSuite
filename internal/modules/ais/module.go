// Package ais implements the 161.975 / 162.025 MHz AIS receiver module:
// a native GMSK/HDLC demodulator on rtl_sdr IQ, NMEA feed/replay sources,
// message decoding and a vessel tracker.
package ais

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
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
	srcName string
	runDev  string // normalized device spec held while running

	rateWin  rateCounter // all frames from the source
	validWin rateCounter
	rx       RxStats
	hist     history

	valid, total uint64 // session counters (under mu)
	nmea         nmeaRing
}

func New(cfg *config.Store) *Module {
	m := &Module{cfg: cfg, Tracker: NewTracker(), state: core.StateStopped}
	c := cfg.Get()
	m.Tracker.SetReceiver(c.Receiver.Lat, c.Receiver.Lon, c.Receiver.Set)
	// Source/radio changes are applied by the server (PUT /api/config
	// restarts the module through the registry).
	cfg.OnChange(func(c config.Config) { m.Tracker.SetReceiver(c.Receiver.Lat, c.Receiver.Lon, c.Receiver.Set) })
	return m
}

func (m *Module) Info() core.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := core.Info{ID: "ais", Name: "AIS", Order: 2, State: m.state, Detail: m.detail, UsesSDR: m.usesSDR()}
	if m.cancel != nil && m.runDev != "" {
		info.UsesSDR, info.Device = true, m.runDev // what we actually hold
	} else if info.UsesSDR {
		info.Device = sdr.Normalize(string(m.cfg.Get().AIS.Device))
	}
	return info
}

func (m *Module) usesSDR() bool {
	switch m.cfg.Get().AIS.Source {
	case "", "rtlsdr":
		return true
	}
	return false
}

func (m *Module) source() (Source, string, error) {
	c := m.cfg.Get().AIS
	switch c.Source {
	case "", "rtlsdr":
		idx, err := sdr.Resolve(string(c.Device))
		if err != nil {
			return nil, "", err
		}
		return RTLSDR{Device: idx, Gain: c.Gain, PPM: c.PPM, BiasTee: c.BiasTee, Rx: &m.rx}, "rtlsdr", nil
	case "nmea-udp":
		return NMEAUDP{Addr: c.Addr}, "nmea-udp", nil
	case "nmea-tcp":
		return NMEATCP{Addr: c.Addr}, "nmea-tcp", nil
	case "replay":
		return Replay{File: c.File, Rx: &m.rx}, "replay", nil
	}
	return nil, "", fmt.Errorf("unknown ais source %q", c.Source)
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
	if path := m.cfg.Get().AIS.RecordFile; path != "" {
		if rec, err = openRecorder(path); err != nil {
			m.state, m.detail = core.StateError, "record: "+err.Error()
			m.mu.Unlock()
			return err
		}
		log.Printf("ais: recording NMEA to %s", path)
	}
	ctx, cancel := context.WithCancel(parent)
	m.cancel, m.done = cancel, make(chan struct{})
	m.state, m.detail, m.srcName = core.StateRunning, "starting", name
	m.valid, m.total = 0, 0
	m.runDev = ""
	if name == "rtlsdr" {
		m.runDev = sdr.Normalize(string(m.cfg.Get().AIS.Device))
	}
	done := m.done
	m.mu.Unlock()
	m.rx.reset(name)
	m.Tracker.ResetSession()

	nmeaSeq := 0
	sink := func(f *Frame) {
		now := time.Now()
		m.rateWin.add()
		if rec != nil {
			rec.write(f, now)
		}
		lines := EncodeNMEA(f.Data, f.Bits, f.Channel, nmeaSeq)
		if len(lines) > 1 {
			nmeaSeq = (nmeaSeq + 1) % 10
		}
		m.nmea.add(lines, f.Channel, f.Signal, now)
		msg, err := Decode(f.Data, f.Bits)
		ci := chanIndex(f.Channel)
		m.mu.Lock()
		m.total++
		if err == nil {
			m.valid++
		}
		m.mu.Unlock()
		if err != nil {
			m.rx.AddRejected(ci)
			m.Tracker.CountReceived()
			return
		}
		m.validWin.add()
		m.rx.addValid(ci, f.Signal)
		m.Tracker.Ingest(&msg, f.Channel, f.Signal, now)
	}
	reject := func(ch int) {
		m.mu.Lock()
		m.total++
		m.mu.Unlock()
		m.rx.AddRejected(ch)
	}
	status := func(s string) {
		log.Printf("ais: %s", s)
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
		err := src.Run(ctx, sink, reject, status)
		m.mu.Lock()
		if err != nil && ctx.Err() == nil {
			m.state, m.detail = core.StateError, err.Error()
			log.Printf("ais: %v", err)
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
	Vessels  []Vessel     `json:"vessels"`
}

func (m *Module) snapshot() snapshot {
	vs, st := m.Tracker.Snapshot()
	st.Rate = m.validWin.rate()
	info := m.Info()
	return snapshot{Now: time.Now().UnixMilli(), Stats: st, State: info.State, Detail: info.Detail,
		Receiver: m.receiver(info.State == core.StateRunning, len(vs)), Vessels: vs}
}

func (m *Module) receiver(running bool, vesselsNow int) ReceiverInfo {
	ri := m.rx.info(running)
	ss := m.Tracker.Session()
	m.mu.Lock()
	ri.MsgsValid = m.valid
	// rtlsdr CRC failures are counted by the demodulator (in rx), feed
	// errors by reject(); both end up in ri.MsgsRejected.
	ri.MsgsTotal = m.valid + ri.MsgsRejected
	m.mu.Unlock()
	ri.Rate = m.validWin.rate()
	ri.VesselsNow, ri.VesselsUnique = vesselsNow, ss.Unique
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

func (m *Module) sampleHistory(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			vs, st := m.Tracker.Snapshot()
			p := HistPoint{T: now.UnixMilli() / 10000 * 10000, Rate: m.validWin.rate(), Vessels: len(vs), WithPos: st.WithPos}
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
	mux.HandleFunc("GET "+p+"vessels", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().AIS.RateMS) * time.Millisecond
		if iv < 200*time.Millisecond {
			iv = time.Second
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"trail/{mmsi}", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.Tracker.Trail(r.PathValue("mmsi")))
	})
	mux.HandleFunc("GET "+p+"trails", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.Tracker.Trails())
	})
	mux.HandleFunc("GET "+p+"stats/history", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("res") == "10s" {
			core.WriteJSON(w, m.hist.tenSec())
			return
		}
		core.WriteJSON(w, m.hist.minutes())
	})
	// most recent NMEA sentences (native frames are re-encoded); ?n=50
	mux.HandleFunc("GET "+p+"nmea", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		core.WriteJSON(w, m.nmea.last(n))
	})
}

// NMEALine is one entry of /api/ais/nmea.
type NMEALine struct {
	T          int64    `json:"t"` // unix ms
	Channel    string   `json:"channel,omitempty"`
	SignalDBFS *float64 `json:"signal_dbfs,omitempty"`
	Sentence   string   `json:"sentence"`
}

type nmeaRing struct {
	mu  sync.Mutex
	buf [200]NMEALine
	n   int
}

func (r *nmeaRing) add(lines []string, ch byte, sig float64, now time.Time) {
	e := NMEALine{T: now.UnixMilli()}
	if ch != 0 {
		e.Channel = string(ch)
	}
	if sig > 0 {
		e.SignalDBFS = dbfsPtr(sig)
	}
	r.mu.Lock()
	for _, l := range lines {
		e.Sentence = l
		r.buf[r.n%len(r.buf)] = e
		r.n++
	}
	r.mu.Unlock()
}

func (r *nmeaRing) last(n int) []NMEALine {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || n > len(r.buf) {
		n = len(r.buf)
	}
	n = min(n, r.n)
	out := make([]NMEALine, 0, n)
	for i := r.n - n; i < r.n; i++ {
		out = append(out, r.buf[i%len(r.buf)])
	}
	return out
}
