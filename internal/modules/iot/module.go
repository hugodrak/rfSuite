// Package iot is the ISM / IoT sensor module: 433/868/915 MHz sensors
// decoded by rtl_433 (weather stations, thermometers, tyre-pressure
// sensors, remotes, door sensors, meters) and Wireless M-Bus water/heat
// meters (internal/wmbus).
//
// Legal note (Sweden, LEK): content not meant for you must not be used or
// spread. Meters are shown with header fields only (manufacturer, ID,
// type, RSSI); payloads are decrypted/decoded only for meters the user
// marked as their own or configured a key for (iot.meter_keys).
package iot

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

type Module struct {
	cfg     *config.Store
	Tracker *Tracker
	keys    atomic.Pointer[map[string][]byte]
	badKeys atomic.Int32

	mu      sync.Mutex
	parent  context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	state   core.State
	detail  string
	srcName string
	runDev  string // normalized device spec held while running
	devIdx  int
	plan    Plan
	since   time.Time
	rx      RxInfo
}

func New(cfg *config.Store) *Module {
	m := &Module{cfg: cfg, state: core.StateStopped, devIdx: -1}
	m.Tracker = NewTracker(m.keyFor)
	m.loadKeys(cfg.Get().IoT.MeterKeys)
	cfg.OnChange(func(c config.Config) { m.loadKeys(c.IoT.MeterKeys) })
	if err := m.Tracker.Load(m.devicesPath()); err != nil {
		log.Printf("iot: load %s: %v", m.devicesPath(), err)
	}
	return m
}

func (m *Module) devicesPath() string {
	dir := m.cfg.Get().DataDir
	if dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "iot-devices.json")
}

// loadKeys parses the configured meter keys. Keys are never logged.
func (m *Module) loadKeys(ks []config.IoTMeterKey) {
	mp := map[string][]byte{}
	bad := 0
	for _, k := range ks {
		id := config.NormMeterID(k.ID)
		key, err := hex.DecodeString(strings.TrimSpace(k.Key))
		if strings.TrimSpace(k.ID) == "" || err != nil || len(key) != 16 {
			bad++
			continue
		}
		mp[id] = key
	}
	m.keys.Store(&mp)
	m.badKeys.Store(int32(bad))
	if bad > 0 {
		log.Printf("iot: %d meter key(s) ignored (need an ID and 32 hex digits)", bad)
	}
}

func (m *Module) keyFor(id string) []byte {
	if p := m.keys.Load(); p != nil {
		return (*p)[config.NormMeterID(id)]
	}
	return nil
}

func (m *Module) Info() core.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := core.Info{ID: "iot", Name: "IoT", Order: 6, State: m.state, Detail: m.detail, UsesSDR: m.usesSDR()}
	if m.cancel != nil && m.runDev != "" {
		info.UsesSDR, info.Device = true, m.runDev
	} else if info.UsesSDR {
		info.Device = sdr.Normalize(string(m.cfg.Get().IoT.Device))
	}
	return info
}

func (m *Module) usesSDR() bool {
	switch m.cfg.Get().IoT.Source {
	case "", "rtl433":
		return true
	}
	return false
}

// ResolvePlan returns the frequency plan of an IoT config.
func ResolvePlan(c config.IoT) Plan {
	p := Plan{HopS: c.HopS}
	if p.HopS <= 0 {
		p.HopS = 30
	}
	if len(c.FreqHz) > 0 {
		p.FreqHz = append([]int64{}, c.FreqHz...)
		p.SampleRate = 250_000
		for _, f := range p.FreqHz {
			if f > 800_000_000 {
				p.SampleRate = 1_200_000
			}
		}
	} else {
		pr, ok := presetByName(c.Preset)
		if !ok {
			pr = Presets[0]
		}
		p.FreqHz, p.SampleRate = append([]int64{}, pr.FreqHz...), pr.SampleRate
	}
	if c.SampleRate > 0 {
		p.SampleRate = c.SampleRate
	}
	return p
}

func (m *Module) source(rx *RxInfo) (Source, string, int, error) {
	c := m.cfg.Get().IoT
	switch c.Source {
	case "", "rtl433":
		idx, err := sdr.Resolve(string(c.Device))
		if err != nil {
			return nil, "", -1, err
		}
		return RTL433{Device: idx, Gain: c.Gain, PPM: c.PPM, BiasTee: c.BiasTee, Plan: ResolvePlan(c), Protocols: c.Protocols, Info: rx}, "rtl433", idx, nil
	case "replay":
		return Replay{File: c.File}, "replay", -1, nil
	case "net":
		return Net{Addr: c.Addr}, "net", -1, nil
	}
	return nil, "", -1, fmt.Errorf("unknown iot source %q", c.Source)
}

func (m *Module) Start(parent context.Context) error {
	m.mu.Lock()
	if m.cancel != nil {
		m.mu.Unlock()
		return nil
	}
	m.rx.reset()
	src, name, idx, err := m.source(&m.rx)
	if err != nil {
		m.state, m.detail = core.StateError, err.Error()
		m.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	m.parent = parent
	m.cancel, m.done = cancel, make(chan struct{})
	m.state, m.detail, m.srcName = core.StateRunning, "starting", name
	m.devIdx, m.since = idx, time.Now()
	m.plan = ResolvePlan(m.cfg.Get().IoT)
	m.runDev = ""
	if name == "rtl433" {
		m.runDev = sdr.Normalize(string(m.cfg.Get().IoT.Device))
	}
	done := m.done
	m.mu.Unlock()
	m.Tracker.ResetSession()

	sink := func(line []byte, useNow bool) {
		ev, err := ParseEvent(line, time.Now(), useNow)
		if err != nil {
			return
		}
		m.Tracker.Ingest(ev)
	}
	status := func(s string) {
		log.Printf("iot: %s", s)
		m.mu.Lock()
		m.detail = s
		m.mu.Unlock()
	}
	go m.housekeeping(ctx)
	go func() {
		defer close(done)
		err := src.Run(ctx, sink, status)
		m.mu.Lock()
		if err != nil && ctx.Err() == nil {
			m.state, m.detail = core.StateError, err.Error()
			log.Printf("iot: %v", err)
		} else {
			m.state, m.detail = core.StateStopped, ""
		}
		m.cancel = nil
		m.mu.Unlock()
		if err := m.Tracker.Save(m.devicesPath(), false); err != nil {
			log.Printf("iot: save: %v", err)
		}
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
	case <-time.After(5 * time.Second):
	}
	return nil
}

// housekeeping expires devices and saves the table every minute.
func (m *Module) housekeeping(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			exp := time.Duration(m.cfg.Get().IoT.ExpireMin) * time.Minute
			m.Tracker.Expire(now, exp)
			if err := m.Tracker.Save(m.devicesPath(), false); err != nil {
				log.Printf("iot: save: %v", err)
			}
		}
	}
}

// Receiver is the receiver block of the state snapshot.
type Receiver struct {
	Source      string   `json:"source"`
	DeviceIndex *int     `json:"device_index,omitempty"`
	DeviceName  string   `json:"device_name,omitempty"`
	Tuner       string   `json:"tuner,omitempty"`
	SampleRate  int      `json:"sample_rate,omitempty"`
	Gain        string   `json:"gain"`
	GainDB      *float64 `json:"gain_db,omitempty"`
	CenterHz    int64    `json:"center_hz,omitempty"` // currently tuned (from rtl_433), or the single configured freq
	UptimeS     float64  `json:"uptime_s"`
	NoiseDB     *float64 `json:"noise_db,omitempty"` // rtl_433 -M level noise (dB, uncalibrated)
}

type snapshot struct {
	Now      int64      `json:"now"`
	State    core.State `json:"state"`
	Detail   string     `json:"detail,omitempty"`
	Preset   string     `json:"preset"`
	FreqHz   []int64    `json:"freq_hz"`
	HopS     int        `json:"hop_s"`
	Stats    Stats      `json:"stats"`
	Receiver Receiver   `json:"receiver"`
	Keys     int        `json:"meter_keys"`     // configured (valid) meter keys
	BadKeys  int        `json:"bad_meter_keys"` // ignored entries
	Devices  []Device   `json:"devices"`
}

func (m *Module) snapshot() snapshot {
	now := time.Now()
	devs, st := m.Tracker.Snapshot(now)
	info := m.Info()
	c := m.cfg.Get().IoT
	m.mu.Lock()
	running := m.cancel != nil
	plan := m.plan
	src, idx, since := m.srcName, m.devIdx, m.since
	m.mu.Unlock()
	if !running {
		plan = ResolvePlan(c)
		src = c.Source
		if src == "" {
			src = "rtl433"
		}
	}
	r := Receiver{Source: src, Gain: c.Gain, NoiseDB: m.Tracker.NoiseDB()}
	if src == "rtl433" {
		r.SampleRate = plan.SampleRate
		if g, err := strconv.ParseFloat(gainArg(c.Gain), 64); err == nil {
			r.GainDB = &g
		}
		if running && idx >= 0 {
			r.DeviceIndex = &idx
		}
		m.rx.mu.Lock()
		r.Tuner, r.DeviceName, r.CenterHz = m.rx.Tuner, m.rx.DevName, m.rx.TunedHz
		if m.rx.Rate > 0 {
			r.SampleRate = int(m.rx.Rate + 0.5)
		}
		m.rx.mu.Unlock()
	}
	if r.CenterHz == 0 && len(plan.FreqHz) == 1 {
		r.CenterHz = plan.FreqHz[0]
	}
	if running {
		r.UptimeS = float64(int(now.Sub(since).Seconds()))
	}
	preset := c.Preset
	if len(c.FreqHz) > 0 {
		preset = "custom"
	}
	nk := 0
	if p := m.keys.Load(); p != nil {
		nk = len(*p)
	}
	hop := 0
	if len(plan.FreqHz) > 1 {
		hop = plan.HopS
	}
	return snapshot{Now: now.UnixMilli(), State: info.State, Detail: info.Detail, Preset: preset, FreqHz: plan.FreqHz, HopS: hop,
		Stats: st, Receiver: r, Keys: nk, BadKeys: int(m.badKeys.Load()), Devices: devs}
}

func httpErr(w http.ResponseWriter, code int, msg string) { http.Error(w, msg, code) }

func (m *Module) Mount(mux *http.ServeMux, p string) {
	mux.HandleFunc("GET "+p+"state", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().IoT.RateMS) * time.Millisecond
		if iv < 250*time.Millisecond {
			iv = time.Second
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"presets", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, Presets)
	})
	// raw event log: ?n=200&key=<device key>
	mux.HandleFunc("GET "+p+"events", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		core.WriteJSON(w, m.Tracker.Events(n, r.URL.Query().Get("key")))
	})
	mux.HandleFunc("GET "+p+"devices/{key}", func(w http.ResponseWriter, r *http.Request) {
		d, ok := m.Tracker.Get(r.PathValue("key"))
		if !ok {
			httpErr(w, http.StatusNotFound, "unknown device")
			return
		}
		core.WriteJSON(w, d)
	})
	mux.HandleFunc("GET "+p+"devices/{key}/history", func(w http.ResponseWriter, r *http.Request) {
		field := r.URL.Query().Get("field")
		if field == "" {
			field = "rssi"
		}
		h, ok := m.Tracker.History(r.PathValue("key"), field)
		if !ok {
			httpErr(w, http.StatusNotFound, "unknown device")
			return
		}
		core.WriteJSON(w, map[string]any{"key": r.PathValue("key"), "field": field, "points": h})
	})
	mux.HandleFunc("PATCH "+p+"devices/{key}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Label *string `json:"label"`
			Mine  *bool   `json:"mine"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			httpErr(w, http.StatusBadRequest, err.Error())
			return
		}
		d, ok := m.Tracker.SetMeta(r.PathValue("key"), body.Label, body.Mine)
		if !ok {
			httpErr(w, http.StatusNotFound, "unknown device")
			return
		}
		_ = m.Tracker.Save(m.devicesPath(), false)
		core.WriteJSON(w, d)
	})
	mux.HandleFunc("DELETE "+p+"devices/{key}", func(w http.ResponseWriter, r *http.Request) {
		if !m.Tracker.Delete(r.PathValue("key")) {
			httpErr(w, http.StatusNotFound, "unknown device")
			return
		}
		_ = m.Tracker.Save(m.devicesPath(), false)
		w.WriteHeader(http.StatusNoContent)
	})
	// {"preset":"868"} or {"freq_hz":[433920000,868950000],"hop_s":30}
	mux.HandleFunc("POST "+p+"freq", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Preset string  `json:"preset"`
			FreqHz []int64 `json:"freq_hz"`
			HopS   *int    `json:"hop_s"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			httpErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if body.Preset == "" && len(body.FreqHz) == 0 {
			httpErr(w, http.StatusBadRequest, "want preset or freq_hz")
			return
		}
		if body.Preset != "" {
			if _, ok := presetByName(body.Preset); !ok {
				httpErr(w, http.StatusBadRequest, "unknown preset "+body.Preset)
				return
			}
		}
		if len(body.FreqHz) > 8 {
			httpErr(w, http.StatusBadRequest, "at most 8 frequencies")
			return
		}
		for _, f := range body.FreqHz {
			if f < 24_000_000 || f > 1_766_000_000 {
				httpErr(w, http.StatusBadRequest, "frequency out of the RTL-SDR range (24-1766 MHz)")
				return
			}
		}
		if body.HopS != nil && (*body.HopS < 5 || *body.HopS > 3600) {
			httpErr(w, http.StatusBadRequest, "hop_s must be 5-3600")
			return
		}
		err := m.cfg.Update(func(c *config.Config) {
			if body.Preset != "" {
				c.IoT.Preset, c.IoT.FreqHz = body.Preset, nil
			} else {
				c.IoT.FreqHz = append([]int64{}, body.FreqHz...)
			}
			if body.HopS != nil {
				c.IoT.HopS = *body.HopS
			}
		})
		if err != nil {
			httpErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		m.mu.Lock()
		restart := m.cancel != nil && m.srcName == "rtl433"
		parent := m.parent
		m.mu.Unlock()
		if restart {
			_ = m.Stop()
			if err := m.Start(parent); err != nil {
				httpErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		core.WriteJSON(w, m.snapshot())
	})
}
