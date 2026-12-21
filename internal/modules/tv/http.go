package tv

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"github.com/hugodrak/rfSuite/internal/mpegts"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

// ---- API types (GET /api/tv/state and /api/tv/stream) ----

type ScanInfo struct {
	Running  bool    `json:"running"`
	Mode     string  `json:"mode"` // idle | scan | analyze
	Progress float64 `json:"progress"`
	Phase    string  `json:"phase"` // sweep | analyze | ""
	Channel  int     `json:"channel"`
	LastMS   *int64  `json:"last_ms"`
}

// Mux is one UHF channel: sweep rating plus (when analysed) the decoded
// signal parameters.
type Mux struct {
	ChanScan
	Analysis *Analysis `json:"analysis"`
	Updated  int64     `json:"updated"` // analysis time (ms), 0 = not analysed
	GainDB   *float64  `json:"gain_db"`
}

type ReceiverInfo struct {
	Source      string   `json:"source"`
	DeviceIndex *int     `json:"device_index,omitempty"`
	Tuner       string   `json:"tuner,omitempty"`
	CenterHz    int64    `json:"center_hz"`
	SampleRate  int      `json:"sample_rate"`
	GainDB      *float64 `json:"gain_db"`
	Gain        string   `json:"gain"`
	PPM         int      `json:"ppm"`
	UptimeS     float64  `json:"uptime_s"`
	IQDBFS      *float64 `json:"iq_dbfs"`
	ClipPct     *float64 `json:"clip_pct"`
}

type TSInfo struct {
	URL   string `json:"url"`
	Error string `json:"error,omitempty"`
	mpegts.Snapshot
}

type State struct {
	Now      int64        `json:"now"`
	State    core.State   `json:"state"`
	Detail   string       `json:"detail"`
	Scan     ScanInfo     `json:"scan"`
	FloorDB  *float64     `json:"floor_db"` // band noise floor (dBFS per 50 kHz)
	Muxes    []Mux        `json:"muxes"`    // occupied or analysed channels
	Channels []ChanScan   `json:"channels"` // every swept channel
	TS       *TSInfo      `json:"ts"`
	Receiver ReceiverInfo `json:"receiver"`
	HWNote   string       `json:"hw_note"`
}

const hwNote = "An 8 MHz DVB-T/T2 multiplex needs 9.14 MS/s; the RTL-SDR gives 2.4 MS/s, and its RTL2832U demodulator is DVB-T only (no T2) and needs a kernel driver. " +
	"rfSuite therefore measures multiplexes from 2.29 MHz slices (mode, guard interval, P1/TPS signalling, CFO, SNR) but cannot decode video or SI. " +
	"For services and now/next, feed an MPEG-TS from a DVB-T2 tuner (source ts)."

func (m *Module) snapshot() State {
	info := m.Info()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := State{Now: time.Now().UnixMilli(), State: info.State, Detail: info.Detail, Muxes: []Mux{}, Channels: []ChanScan{}, HWNote: hwNote}
	s.Scan = ScanInfo{Running: m.mode != "idle" && m.life.Running(), Mode: m.mode, Progress: math.Round(m.prog*1000) / 1000, Phase: m.phase, Channel: m.progCh}
	if m.lastScan > 0 {
		ls := m.lastScan
		s.Scan.LastMS = &ls
	}
	if !math.IsNaN(m.floor) {
		s.FloorDB = rp(m.floor, 10)
	}
	for _, c := range m.chans {
		if c.Scan.CenterHz != 0 && c.Scan.Channel != 0 {
			s.Channels = append(s.Channels, c.Scan)
		}
		if c.Scan.Occupied || c.Analysis != nil {
			s.Muxes = append(s.Muxes, Mux{ChanScan: c.Scan, Analysis: c.Analysis, Updated: c.Updated, GainDB: c.GainDB})
		}
	}
	sort.Slice(s.Channels, func(i, j int) bool { return s.Channels[i].Channel < s.Channels[j].Channel })
	sort.Slice(s.Muxes, func(i, j int) bool { return s.Muxes[i].Channel < s.Muxes[j].Channel })
	if m.ts != nil {
		s.TS = &TSInfo{URL: m.tsURL, Error: m.tsError, Snapshot: m.ts.Snapshot()}
	}
	ri := ReceiverInfo{Source: m.source(), SampleRate: SampleRate, PPM: m.ppm, Gain: m.gainSet}
	if m.life.Running() {
		ri.Source = m.srcName
		ri.UptimeS = math.Round(time.Since(m.started).Seconds()*10) / 10
	}
	if ri.Source == "ts" {
		ri.SampleRate = 0
	}
	if m.tun != nil {
		ri.DeviceIndex, ri.Tuner, ri.CenterHz, ri.GainDB = m.devIdx, m.tunerName, m.curCenter, m.gainDBLocked()
		if m.statsOK {
			ri.IQDBFS = rp(dsp.DB10(m.iqPow), 10)
			ri.ClipPct = rp(m.clipFrac*100, 1000)
		}
	}
	s.Receiver = ri
	return s
}

// bandFrame renders the swept band as a spectrum frame (100 kHz bins).
func (m *Module) bandFrame() dsp.SpectrumFrame {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := gridN / 2
	lo, hi := math.Inf(1), math.Inf(-1)
	vals := make([]float64, n)
	for i := range n {
		a, b := m.grid[2*i], m.grid[2*i+1]
		v := math.NaN()
		if !math.IsNaN(a) && !math.IsNaN(b) {
			v = dsp.DB10((math.Pow(10, a/10) + math.Pow(10, b/10)) / 2)
		}
		vals[i] = v
		if !math.IsNaN(v) {
			lo, hi = math.Min(lo, v), math.Max(hi, v)
		}
	}
	dbMin, dbMax := -100.0, -30.0
	if !math.IsInf(lo, 0) {
		dbMin = math.Floor((lo-5)/5) * 5
		dbMax = math.Max(dbMin+30, math.Ceil((hi+5)/5)*5)
	}
	b := make([]byte, n)
	for i, v := range vals {
		if math.IsNaN(v) {
			continue
		}
		b[i] = byte(math.Max(0, math.Min(255, math.Round((v-dbMin)/(dbMax-dbMin)*255))))
	}
	return dsp.SpectrumFrame{CenterHz: (bandLo + bandHi) / 2, SpanHz: bandHi - bandLo, DBMin: dbMin, DBMax: dbMax,
		Bins: base64.StdEncoding.EncodeToString(b), N: n, Seq: m.gridSeq}
}

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v)
}

func (m *Module) radioRunning() error {
	if !m.life.Running() {
		return errors.New("DVB-T module is not running (start it first)")
	}
	if m.source() == "ts" {
		return errors.New("source is ts: the RTL-SDR analyser is not in use")
	}
	return nil
}

func (m *Module) Mount(mux *http.ServeMux, p string) {
	mux.HandleFunc("GET "+p+"state", func(w http.ResponseWriter, r *http.Request) { core.WriteJSON(w, m.snapshot()) })
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().TV.RateMS) * time.Millisecond
		if iv < 200*time.Millisecond {
			iv = 500 * time.Millisecond
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"spectrum", func(w http.ResponseWriter, r *http.Request) {
		core.ServeSSE(w, r, 500*time.Millisecond, func() any { return m.bandFrame() })
	})
	mux.HandleFunc("POST "+p+"scan", func(w http.ResponseWriter, r *http.Request) {
		if err := m.radioRunning(); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		m.setMode("scan", 0)
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("DELETE "+p+"scan", func(w http.ResponseWriter, r *http.Request) {
		m.setMode("idle", 0)
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"analyze", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Channel int `json:"channel"`
		}
		if err := readJSON(r, &req); err != nil || req.Channel < FirstCh || req.Channel > 69 {
			http.Error(w, "want {\"channel\": 21..69}", http.StatusBadRequest)
			return
		}
		if err := m.radioRunning(); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		m.setMode("analyze", req.Channel)
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"gain", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Gain json.RawMessage `json:"gain"`
		}
		if err := readJSON(r, &req); err != nil || len(req.Gain) == 0 {
			http.Error(w, "want {\"gain\": \"auto\"|\"max\"|dB}", http.StatusBadRequest)
			return
		}
		raw := strings.Trim(string(req.Gain), "\" ")
		g, ok := sdr.NormGain(raw)
		if !ok {
			http.Error(w, "bad gain "+raw, http.StatusBadRequest)
			return
		}
		if err := m.cfg.Update(func(c *config.Config) { c.TV.Gain = g }); err != nil {
			log.Printf("tv: save gain: %v", err)
		}
		core.WriteJSON(w, m.snapshot())
	})
}
