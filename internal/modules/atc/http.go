package atc

import (
	"bytes"
	"encoding/json"
	"github.com/hugodrak/rfSuite/internal/sdr"
	"io"
	"log"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/dsp"
)

// ChannelState is one entry of State.Channels.
type ChannelState struct {
	ID           string   `json:"id"` // carrier frequency in Hz
	FreqHz       int64    `json:"freq_hz"`
	Name         string   `json:"name"`
	SquelchDB    *float64 `json:"squelch_db"`     // configured per-channel threshold (dBFS)
	SquelchEffDB *float64 `json:"squelch_eff_db"` // effective open threshold (dBFS), null if unknown
	LevelDBFS    *float64 `json:"level_dbfs"`
	NoiseDBFS    *float64 `json:"noise_dbfs"`
	Open         bool     `json:"open"`
	ActiveSince  *int64   `json:"active_since"` // ms, while open
	LastActive   *int64   `json:"last_active"`  // ms
	Muted        bool     `json:"muted"`
	Priority     bool     `json:"priority"`
	LockedOut    bool     `json:"locked_out"`
	InWindow     bool     `json:"in_window"`
	// additive
	Label      string  `json:"label"`       // channel designator, e.g. "118.505"
	SpacingKHz float64 `json:"spacing_khz"` // 8.33 | 25
	Decoded    bool    `json:"decoded"`     // demodulated right now
	Adhoc      bool    `json:"adhoc"`       // single-mode channel that is not in the list
}

// Window is the usable tuner window.
type Window struct {
	LoHz int64 `json:"lo_hz"`
	HiHz int64 `json:"hi_hz"`
}

// ScanInfo is the "scan" object of the state.
type ScanInfo struct {
	Running   bool   `json:"running"`
	CurrentHz *int64 `json:"current_hz"` // centre of the current scan window
	// additive
	Window  int `json:"window"`  // index of the current window
	Windows int `json:"windows"` // number of windows
}

// ReceiverInfo is the "receiver" object of the state.
type ReceiverInfo struct {
	Source         string   `json:"source"`
	DeviceIndex    *int     `json:"device_index,omitempty"`
	Tuner          string   `json:"tuner,omitempty"`
	CenterHz       int64    `json:"center_hz"`
	SampleRate     int      `json:"sample_rate"`
	GainDB         *float64 `json:"gain_db"`
	PPM            int      `json:"ppm"`
	UptimeS        float64  `json:"uptime_s"`
	SignalDBFS     *float64 `json:"signal_dbfs"` // strongest decoded channel
	NoiseDBFS      *float64 `json:"noise_dbfs"`  // wideband floor in an 8.33 kHz channel (7 kHz)
	IQDBFS         *float64 `json:"iq_dbfs"`     // whole-window IQ power
	AudioListeners int      `json:"audio_listeners"`
	AudioDropped   uint64   `json:"audio_dropped"`
}

// State is GET /api/atc/state and each /api/atc/stream event.
type State struct {
	Now        int64          `json:"now"`
	State      core.State     `json:"state"`
	Detail     string         `json:"detail"`
	Mode       string         `json:"mode"`
	FreqHz     int64          `json:"freq_hz"`
	Gain       string         `json:"gain"`
	GainDB     *float64       `json:"gain_db"`
	ClipPct    *float64       `json:"clip_pct"`
	CenterHz   int64          `json:"center_hz"`
	SampleRate int            `json:"sample_rate"`
	Window     Window         `json:"window"`
	Channels   []ChannelState `json:"channels"`
	Active     []string       `json:"active"`
	Scan       ScanInfo       `json:"scan"`
	Receiver   ReceiverInfo   `json:"receiver"`
	// additive
	Label      string   `json:"label"`       // single channel designator
	SpacingKHz float64  `json:"spacing_khz"` // single channel spacing
	SquelchDB  *float64 `json:"squelch_db"`  // global threshold (null = auto)
	Record     bool     `json:"record"`
	// SquelchAutoDB is the auto open threshold (dBFS) for an 8.33 kHz
	// channel from the wideband noise floor: noise + SquelchAutoOffsetDB.
	SquelchAutoDB       *float64 `json:"squelch_auto_db"`
	SquelchAutoOffsetDB float64  `json:"squelch_auto_offset_db"`
}

func round1p(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= -199 {
		return nil
	}
	r := math.Round(v*10) / 10
	return &r
}

func (m *Module) snapshot() State {
	info := m.Info()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := State{Now: time.Now().UnixMilli(), State: info.State, Detail: info.Detail, Mode: m.mode,
		FreqHz: m.single.FreqHz, Gain: m.gainSet, SampleRate: IQRate, Label: m.single.Label(),
		SpacingKHz: m.single.SpacingKHz, SquelchDB: m.globalSq, Record: m.record, Active: []string{}, SquelchAutoOffsetDB: autoOpenDB}
	running := m.life.Running() && m.tun != nil
	ri := ReceiverInfo{Source: m.source(), AudioListeners: m.hub.Listeners(), AudioDropped: m.hub.Dropped(), PPM: m.ppm}
	if m.life.Running() {
		ri.Source = m.srcName
		ri.UptimeS = math.Round(time.Since(m.started).Seconds()*10) / 10
	}
	center, _ := m.center, 0
	if running {
		center = m.curCenter
		ri.DeviceIndex, ri.Tuner = m.devIdx, m.tunerName
		ri.CenterHz, ri.SampleRate = center, IQRate
		if t, ok := m.currentGainTenthsLocked(); ok {
			g := float64(t) / 10
			s.GainDB, ri.GainDB = &g, &g
		}
		if m.statsValid {
			s.ClipPct = round1p(m.clipFrac * 100)
			if m.clipFrac > 0 && m.clipFrac < 0.001 {
				v := math.Round(m.clipFrac*1e5) / 1e3
				s.ClipPct = &v
			}
			ri.IQDBFS = round1p(dsp.DB10(m.widePow))
		}
		if m.capPerHz > 0 {
			ri.NoiseDBFS = round1p(dsp.DB10(m.capPerHz * 7000))
			s.SquelchAutoDB = round1p(dsp.DB10(m.capPerHz*7000) + autoOpenDB)
		}
	} else {
		center, _ = m.planLocked()
	}
	s.CenterHz = center
	uh := int64(usableHalf(IQRate))
	s.Window = Window{LoHz: center - uh, HiHz: center + uh}

	chState := func(c config.ATCChannel, adhoc bool) ChannelState {
		ch := chanOf(c)
		id := chanID(c.FreqHz)
		cs := ChannelState{ID: id, FreqHz: c.FreqHz, Name: c.Name, SquelchDB: c.SquelchDB, Muted: c.Muted,
			Priority: c.Priority, LockedOut: c.LockedOut, Label: ch.Label(), SpacingKHz: c.SpacingKHz, Adhoc: adhoc,
			InWindow: fits(ch, center, IQRate, 0)}
		if c.SquelchDB != nil {
			cs.SquelchEffDB = round1p(*c.SquelchDB)
		} else if m.globalSq != nil {
			cs.SquelchEffDB = round1p(*m.globalSq)
		} else if running && m.capPerHz > 0 {
			// not decoded: estimate from the wideband floor in this bandwidth
			cs.SquelchEffDB = round1p(dsp.DB10(m.capPerHz*2*ch.HalfBW()) + autoOpenDB)
		}
		if la, ok := m.lastActive[id]; ok {
			cs.LastActive = &la
		}
		if running && m.decoded[id] {
			cs.Decoded = true
			if st, ok := m.status[id]; ok && st.hasLevel {
				cs.LevelDBFS, cs.NoiseDBFS = round1p(st.level), round1p(st.noise)
				cs.SquelchEffDB = round1p(st.effOpen)
				cs.Open = st.open
				if st.open {
					since := st.since
					cs.ActiveSince = &since
					s.Active = append(s.Active, id)
					if ri.SignalDBFS == nil || st.level > *ri.SignalDBFS {
						ri.SignalDBFS = round1p(st.level)
					}
				}
			}
		}
		return cs
	}
	s.Channels = make([]ChannelState, 0, len(m.chans)+1)
	found := false
	for _, c := range m.chans {
		s.Channels = append(s.Channels, chState(c, false))
		found = found || c.FreqHz == m.single.FreqHz
	}
	if m.mode == "single" && !found {
		s.Channels = append(s.Channels, chState(config.ATCChannel{FreqHz: m.single.FreqHz, Name: m.single.Label(),
			SpacingKHz: m.single.SpacingKHz}, true))
	}
	if running && ri.SignalDBFS == nil {
		for id, st := range m.status {
			if m.decoded[id] && st.hasLevel && (ri.SignalDBFS == nil || st.level > *ri.SignalDBFS) {
				ri.SignalDBFS = round1p(st.level)
			}
		}
	}
	if m.mode == "scan" && running && len(m.windows) > 0 {
		s.Scan.Running = true
		c := m.windows[m.winIdx%len(m.windows)].Center
		s.Scan.CurrentHz = &c
		s.Scan.Window, s.Scan.Windows = m.winIdx%len(m.windows), len(m.windows)
	}
	s.Receiver = ri
	return s
}

// ChannelConfig is a channel in GET/PUT /api/atc/channels responses: the
// config object plus its stable id and label.
type ChannelConfig struct {
	ID string `json:"id"`
	config.ATCChannel
	Label string `json:"label"`
}

func (m *Module) channelsOut() []ChannelConfig {
	chs := m.channelsCopy()
	out := make([]ChannelConfig, len(chs))
	for i, c := range chs {
		out[i] = ChannelConfig{ID: chanID(c.FreqHz), ATCChannel: c, Label: chanOf(c).Label()}
	}
	return out
}

// ---- HTTP ----

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<18)).Decode(v)
}

func httpErr(w http.ResponseWriter, msg string, code int) { http.Error(w, msg, code) }

// rawNumber parses a JSON number or numeric string.
func rawNumber(raw json.RawMessage) (float64, bool) {
	s := strings.Trim(strings.TrimSpace(string(raw)), "\"")
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// persistChannelsLocked stores the channel list (if config-backed) and
// bumps the plan.
func (m *Module) saveChannels(chs []config.ATCChannel, persist bool) error {
	m.mu.Lock()
	m.chans, m.chansPersist = chs, m.chansPersist || persist
	doSave := m.chansPersist
	m.planGen++
	m.metaGen++
	if doSave {
		m.cfgChans = chs
	}
	m.mu.Unlock()
	if !doSave {
		return nil
	}
	cp := append([]config.ATCChannel(nil), chs...)
	return m.cfg.Update(func(c *config.Config) { c.ATC.Channels = cp })
}

func (m *Module) channelsCopy() []config.ATCChannel {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]config.ATCChannel{}, m.chans...)
}

// tune sets the single-mode channel (switching to single mode).
func (m *Module) tune(hz float64) (Chan, error) {
	if hz < 1000 {
		hz *= 1e6
	}
	m.mu.Lock()
	ch, _ := Resolve(Clamp(hz), spacingOf(m.chans, int64(math.Round(hz))))
	m.single = ch
	modeChanged := m.mode != "single"
	m.mode = "single"
	m.planGen++
	if m.persistT != nil {
		m.persistT.Stop()
	}
	m.persistT = time.AfterFunc(500*time.Millisecond, func() {
		if err := m.cfg.Update(func(c *config.Config) { c.ATC.FreqHz, c.ATC.FreqOverride = ch.FreqHz, "" }); err != nil {
			log.Printf("atc: save freq: %v", err)
		}
	})
	m.mu.Unlock()
	if modeChanged {
		if err := m.cfg.Update(func(c *config.Config) { c.ATC.Mode = "single" }); err != nil {
			return ch, err
		}
	}
	return ch, nil
}

func (m *Module) recRoot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return filepath.Join(m.dataDir, recSubdir)
}

func (m *Module) Mount(mux *http.ServeMux, p string) {
	mux.HandleFunc("GET "+p+"state", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().ATC.RateMS) * time.Millisecond
		if iv < 100*time.Millisecond {
			iv = 200 * time.Millisecond
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"spectrum", func(w http.ResponseWriter, r *http.Request) {
		core.ServeSSE(w, r, time.Second/specRateHz, func() any { return m.spec.Frame() })
	})
	mux.HandleFunc("GET "+p+"audio", func(w http.ResponseWriter, r *http.Request) {
		m.hub.Serve(w, r, nil)
	})
	mux.HandleFunc("POST "+p+"tune", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			FreqHz json.RawMessage `json:"freq_hz"`
		}
		if err := readJSON(r, &req); err != nil {
			httpErr(w, "want {\"freq_hz\": N}", http.StatusBadRequest)
			return
		}
		v, ok := rawNumber(req.FreqHz)
		if !ok || v <= 0 {
			httpErr(w, "want {\"freq_hz\": N}", http.StatusBadRequest)
			return
		}
		if _, err := m.tune(v); err != nil {
			log.Printf("atc: tune: %v", err)
		}
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"mode", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Mode string `json:"mode"`
		}
		if err := readJSON(r, &req); err != nil || !validModes[strings.ToLower(strings.TrimSpace(req.Mode))] {
			httpErr(w, "want {\"mode\": \"single\"|\"monitor\"|\"scan\"}", http.StatusBadRequest)
			return
		}
		mode := normMode(req.Mode)
		m.mu.Lock()
		if m.mode != mode {
			m.mode = mode
			m.planGen++
		}
		m.mu.Unlock()
		if err := m.cfg.Update(func(c *config.Config) { c.ATC.Mode = mode }); err != nil {
			log.Printf("atc: save mode: %v", err)
		}
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"gain", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Gain json.RawMessage `json:"gain"`
		}
		if err := readJSON(r, &req); err != nil || len(req.Gain) == 0 {
			httpErr(w, "want {\"gain\": \"auto\"|\"max\"|dB}", http.StatusBadRequest)
			return
		}
		raw := strings.Trim(string(req.Gain), "\" ")
		g, ok := sdr.NormGain(raw)
		if !ok {
			httpErr(w, "bad gain "+raw, http.StatusBadRequest)
			return
		}
		if err := m.cfg.Update(func(c *config.Config) { c.ATC.Gain = g }); err != nil {
			log.Printf("atc: save gain: %v", err)
		}
		m.mu.Lock() // configChanged already applied it; re-apply in case it was equal
		m.gainSet = g
		m.applyGainLocked(false)
		m.mu.Unlock()
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"squelch", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			DB json.RawMessage `json:"db"`
		}
		if err := readJSON(r, &req); err != nil || len(req.DB) == 0 {
			httpErr(w, "want {\"db\": dBFS|null}", http.StatusBadRequest)
			return
		}
		var sq *float64
		if s := strings.TrimSpace(string(req.DB)); s != "null" && s != `""` && s != `"auto"` {
			v, ok := rawNumber(req.DB)
			if !ok {
				httpErr(w, "want {\"db\": dBFS|null}", http.StatusBadRequest)
				return
			}
			v = math.Max(-150, math.Min(0, v))
			sq = &v
		}
		m.mu.Lock()
		m.globalSq = sq
		m.metaGen++
		m.mu.Unlock()
		if err := m.cfg.Update(func(c *config.Config) { c.ATC.SquelchDB = sq }); err != nil {
			log.Printf("atc: save squelch: %v", err)
		}
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"record", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := readJSON(r, &req); err != nil || req.Enabled == nil {
			httpErr(w, "want {\"enabled\": bool}", http.StatusBadRequest)
			return
		}
		on := *req.Enabled
		m.mu.Lock()
		m.record = on
		m.mu.Unlock()
		if err := m.cfg.Update(func(c *config.Config) { c.ATC.Record = on }); err != nil {
			log.Printf("atc: save record: %v", err)
		}
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"channels", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.channelsOut())
	})
	mux.HandleFunc("PUT "+p+"channels", func(w http.ResponseWriter, r *http.Request) {
		var in []config.ATCChannel
		if err := readJSON(r, &in); err != nil {
			httpErr(w, "want [{\"freq_hz\":N,\"name\":\"...\",...}]: "+err.Error(), http.StatusBadRequest)
			return
		}
		if len(in) > 500 {
			httpErr(w, "too many channels (max 500)", http.StatusBadRequest)
			return
		}
		chs, err := normChannels(in)
		if err != nil {
			httpErr(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := m.saveChannels(chs, true); err != nil {
			log.Printf("atc: save channels: %v", err)
		}
		core.WriteJSON(w, m.channelsOut())
	})
	mux.HandleFunc("PATCH "+p+"channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req map[string]json.RawMessage
		if err := readJSON(r, &req); err != nil {
			httpErr(w, "want {name?, squelch_db?, priority?, locked_out?, muted?}", http.StatusBadRequest)
			return
		}
		chs := m.channelsCopy()
		idx := -1
		for i, c := range chs {
			if chanID(c.FreqHz) == id {
				idx = i
				break
			}
		}
		if idx < 0 {
			httpErr(w, "no channel "+id, http.StatusNotFound)
			return
		}
		c := chs[idx]
		for k, raw := range req {
			var err error
			switch k {
			case "name":
				var s string
				if err = json.Unmarshal(raw, &s); err == nil {
					c.Name = s
				}
			case "squelch_db":
				if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
					c.SquelchDB = nil
				} else if v, ok := rawNumber(raw); ok {
					c.SquelchDB = &v
				} else {
					err = errBad
				}
			case "priority":
				err = json.Unmarshal(raw, &c.Priority)
			case "locked_out":
				err = json.Unmarshal(raw, &c.LockedOut)
			case "muted":
				err = json.Unmarshal(raw, &c.Muted)
			}
			if err != nil {
				httpErr(w, "bad "+k, http.StatusBadRequest)
				return
			}
		}
		chs[idx] = c
		chs, _ = normChannels(chs)
		if err := m.saveChannels(chs, false); err != nil {
			log.Printf("atc: save channels: %v", err)
		}
		for _, cs := range m.snapshot().Channels {
			if cs.ID == id {
				core.WriteJSON(w, cs)
				return
			}
		}
		core.WriteJSON(w, c)
	})
	mux.HandleFunc("GET "+p+"log", func(w http.ResponseWriter, r *http.Request) {
		n := 100
		if v, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && v > 0 {
			n = min(v, logKeep)
		}
		core.WriteJSON(w, m.log.recent(n))
	})
	mux.HandleFunc("GET "+p+"recordings/{path...}", func(w http.ResponseWriter, r *http.Request) {
		serveRecording(w, r, m.recRoot(), r.PathValue("path"))
	})
}

type badErr struct{}

func (badErr) Error() string { return "bad value" }

var errBad = badErr{}
