package cell

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"github.com/hugodrak/rfSuite/internal/ocid"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

// ---- API types (GET /api/cell/state and /api/cell/stream) ----

type ScanInfo struct {
	Running  bool    `json:"running"`
	Progress float64 `json:"progress"` // 0..1
	Band     *string `json:"band"`
	FreqHz   *int64  `json:"freq_hz"`
	Phase    *string `json:"phase"` // sweep | search | null
	// additive
	Bands  []string `json:"bands"`   // bands of the running (or next) scan
	LastMS *int64   `json:"last_ms"` // end of the last completed scan
}

type CarrierOut struct {
	ID        string  `json:"id"`
	Band      string  `json:"band"`
	RAT       string  `json:"rat"` // LTE | NR | ?
	CenterHz  int64   `json:"center_hz"`
	BWHz      *int64  `json:"bw_hz"`
	EARFCN    *int    `json:"earfcn"`
	NRARFCN   *int    `json:"nrarfcn"`
	PowerDBFS float64 `json:"power_dbfs"`
	Operator  *string `json:"operator"`
	LastSeen  int64   `json:"last_seen"`
	// additive
	LoHz               int64        `json:"lo_hz"` // measured occupied edges
	HiHz               int64        `json:"hi_hz"`
	Searched           bool         `json:"searched"`
	SSBHz              *int64       `json:"ssb_hz"` // NR SS_REF
	GSCN               *int         `json:"gscn"`
	Cells              int          `json:"cells"`
	OperatorCandidates []BandHolder `json:"operator_candidates"` // who holds spectrum in the band (position unverified)
}

type CellOut struct {
	ID        string  `json:"id"` // LTE-<centre>-<pci> | NR-<ssb>-<pci>
	RAT       string  `json:"rat"`
	PCI       int     `json:"pci"`
	NID1      int     `json:"nid1"`
	NID2      int     `json:"nid2"`
	CenterHz  int64   `json:"center_hz"`
	EARFCN    *int    `json:"earfcn"`
	NRARFCN   *int    `json:"nrarfcn"`
	Band      string  `json:"band"`
	RSRPDBFS  float64 `json:"rsrp_dbfs"`
	SINRDB    float64 `json:"sinr_db"`
	CFOHz     float64 `json:"cfo_hz"`
	PPM       float64 `json:"ppm"` // implied absolute dongle error (applied correction + residual)
	MIB       *MIB    `json:"mib"`
	Operator  *string `json:"operator"`
	FirstSeen int64   `json:"first_seen"`
	LastSeen  int64   `json:"last_seen"`
	Seen      int     `json:"seen"`
	// additive
	CarrierID   string `json:"carrier_id"`
	CP          string `json:"cp"`           // normal | extended
	SSBHz       *int64 `json:"ssb_hz"`       // NR
	GSCN        *int   `json:"gscn"`         // NR
	PBCHDecoded bool   `json:"pbch_decoded"` // LTE: MIB decoded; NR: always false
	PBCHNote    string `json:"pbch_note,omitempty"`
}

type MonitorInfo struct {
	CarrierID *string `json:"carrier_id"`
}

type PPMEst struct {
	PPM    float64 `json:"ppm"`
	NCells int     `json:"n_cells"`
	Spread float64 `json:"spread"` // standard deviation (ppm)
	// additive
	Rounded int `json:"rounded"` // what apply-ppm writes (configs take whole ppm)
	Applied int `json:"applied"` // ppm correction currently in use
}

type ReceiverInfo struct {
	Source      string   `json:"source"`
	DeviceIndex *int     `json:"device_index,omitempty"`
	Tuner       string   `json:"tuner,omitempty"`
	CenterHz    int64    `json:"center_hz"`
	SampleRate  int      `json:"sample_rate"`
	GainDB      *float64 `json:"gain_db"`
	PPM         int      `json:"ppm"`
	UptimeS     float64  `json:"uptime_s"`
	IQDBFS      *float64 `json:"iq_dbfs"`
	// additive
	ClipPct *float64 `json:"clip_pct"`
	Gain    string   `json:"gain"` // setting: auto | max | dB
}

type State struct {
	Now      int64        `json:"now"`
	State    core.State   `json:"state"`
	Detail   string       `json:"detail"`
	Mode     string       `json:"mode"`
	Scan     ScanInfo     `json:"scan"`
	Carriers []CarrierOut `json:"carriers"`
	Cells    []CellOut    `json:"cells"`
	Monitor  MonitorInfo  `json:"monitor"`
	PPMEst   *PPMEst      `json:"ppm_est"`
	Receiver ReceiverInfo `json:"receiver"`
	// additive
	Bands  []string `json:"bands"` // configured sweep bands
	NRNote string   `json:"nr_note"`
}

const nrPBCHNote = "NR PBCH not decoded: the SSB is 3.6 MHz wide, beyond the 1.92 MS/s capture; PSS/SSS only"

func r1(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= -199 {
		return nil
	}
	x := math.Round(v*10) / 10
	return &x
}

// ppmEstLocked averages the ppm of strong LTE cells seen in the last 15 min.
func (m *Module) ppmEstLocked(now int64) *PPMEst {
	var v []float64
	for _, c := range m.cells {
		if c.RAT == "LTE" && c.SINRdB >= 3 && now-c.LastSeen < 15*60*1000 {
			v = append(v, c.PPM)
		}
	}
	if len(v) == 0 {
		return nil
	}
	var s, s2 float64
	for _, x := range v {
		s += x
	}
	mean := s / float64(len(v))
	for _, x := range v {
		s2 += (x - mean) * (x - mean)
	}
	sd := math.Sqrt(s2 / float64(len(v)))
	return &PPMEst{PPM: math.Round(mean*1000) / 1000, NCells: len(v), Spread: math.Round(sd*1000) / 1000,
		Rounded: int(math.Round(mean)), Applied: m.ppm}
}

func (m *Module) snapshot() State {
	info := m.Info()
	now := time.Now().UnixMilli()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := State{Now: now, State: info.State, Detail: info.Detail, Mode: m.mode, Carriers: []CarrierOut{}, Cells: []CellOut{},
		Bands: append([]string(nil), m.bands...), NRNote: nrPBCHNote}
	s.Scan = ScanInfo{Running: m.mode == "scan" && m.life.Running(), Progress: math.Round(m.scanProg*1000) / 1000,
		Band: m.scanBand, FreqHz: m.scanFreq, Phase: m.scanPhase, Bands: m.scanBands}
	if s.Scan.Bands == nil {
		s.Scan.Bands = s.Bands
	}
	if m.lastScan > 0 {
		ls := m.lastScan
		s.Scan.LastMS = &ls
	}
	s.Monitor.CarrierID = m.monitorID
	cellsPer := map[string]int{}
	for _, c := range m.cells {
		cellsPer[c.CarrierID]++
		co := CellOut{ID: c.ID, RAT: c.RAT, PCI: c.PCI, NID1: c.NID1, NID2: c.NID2, CenterHz: c.CenterHz, Band: c.Band,
			RSRPDBFS: c.RSRPdB, SINRDB: c.SINRdB, CFOHz: c.CFOHz, PPM: c.PPM, MIB: c.MIB,
			Operator: operatorAt(c.Band, c.CenterHz), FirstSeen: c.FirstSeen, LastSeen: c.LastSeen, Seen: c.Seen,
			CarrierID: c.CarrierID, CP: "normal"}
		if c.ExtCP {
			co.CP = "extended"
		}
		b := bandDefs[c.Band]
		if c.RAT == "LTE" {
			e := earfcn(b, c.CenterHz)
			co.EARFCN = &e
			co.PBCHDecoded = c.MIB != nil
			if c.MIB == nil {
				co.PBCHNote = "MIB not decoded (yet)"
				if c.ExtCP {
					co.PBCHNote = "MIB decoding supports normal CP only"
				}
			}
		} else {
			a := nrarfcn(c.SSBHz)
			ssb, g := c.SSBHz, c.GSCN
			co.NRARFCN, co.SSBHz, co.GSCN = &a, &ssb, &g
			co.PBCHNote = nrPBCHNote
		}
		s.Cells = append(s.Cells, co)
	}
	sort.Slice(s.Cells, func(i, j int) bool {
		if s.Cells[i].CenterHz != s.Cells[j].CenterHz {
			return s.Cells[i].CenterHz < s.Cells[j].CenterHz
		}
		return s.Cells[i].RSRPDBFS > s.Cells[j].RSRPDBFS
	})
	for _, c := range m.carriers {
		b := bandDefs[c.Band]
		co := CarrierOut{ID: c.ID, Band: c.Band, RAT: c.RAT, CenterHz: c.CenterHz, PowerDBFS: math.Round(c.PowerDB*10) / 10,
			Operator: operatorAt(c.Band, c.CenterHz), LastSeen: c.LastSeen, LoHz: c.LoHz, HiHz: c.HiHz,
			Searched: c.Searched, Cells: cellsPer[c.ID], OperatorCandidates: holders(c.Band)}
		if c.BWHz > 0 {
			bw := c.BWHz
			co.BWHz = &bw
		}
		if c.RAT != "NR" {
			e := earfcn(b, c.CenterHz)
			co.EARFCN = &e
		}
		if b.NR != "" && c.RAT != "LTE" {
			a := nrarfcn(c.CenterHz)
			co.NRARFCN = &a
		}
		if c.SSBHz != 0 {
			ssb, g := c.SSBHz, c.GSCN
			co.SSBHz, co.GSCN = &ssb, &g
		}
		s.Carriers = append(s.Carriers, co)
	}
	sort.Slice(s.Carriers, func(i, j int) bool { return s.Carriers[i].CenterHz < s.Carriers[j].CenterHz })
	s.PPMEst = m.ppmEstLocked(now)
	ri := ReceiverInfo{Source: m.source(), SampleRate: SampleRate, PPM: m.ppm, Gain: m.gainSet}
	if m.life.Running() {
		ri.Source = m.srcName
		ri.UptimeS = math.Round(time.Since(m.started).Seconds()*10) / 10
	}
	if m.tun != nil {
		ri.DeviceIndex, ri.Tuner, ri.CenterHz = m.devIdx, m.tunerName, m.curCenter
		ri.GainDB = m.gainDBLocked()
		if m.statsOK {
			ri.IQDBFS = r1(dsp.DB10(m.iqPow))
			c := math.Round(m.clipFrac*1e5) / 1e3
			ri.ClipPct = &c
		}
	}
	s.Receiver = ri
	return s
}

// ---- HTTP ----

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(v)
}

func (m *Module) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.life.Running()
}

// PPMChange is one config field written by apply-ppm.
type PPMChange struct {
	Module string `json:"module"`
	Old    int    `json:"old"`
	New    int    `json:"new"`
	Note   string `json:"note,omitempty"`
}

// PPMSkip is a module apply-ppm left alone.
type PPMSkip struct {
	Module string `json:"module"`
	Reason string `json:"reason"`
}

// ApplyPPMResult is the POST /api/cell/apply-ppm response.
type ApplyPPMResult struct {
	PPM      int         `json:"ppm"`
	Estimate PPMEst      `json:"estimate"`
	Applied  []PPMChange `json:"applied"`
	Skipped  []PPMSkip   `json:"skipped"`
}

func (m *Module) applyPPM() (ApplyPPMResult, error) {
	m.mu.Lock()
	est := m.ppmEstLocked(time.Now().UnixMilli())
	m.mu.Unlock()
	if est == nil {
		return ApplyPPMResult{}, errors.New("no ppm estimate yet: scan until LTE cells with SINR >= 3 dB are found")
	}
	res := ApplyPPMResult{PPM: est.Rounded, Estimate: *est, Applied: []PPMChange{}, Skipped: []PPMSkip{}}
	err := m.cfg.Update(func(c *config.Config) {
		sim := c.Cell.Source == "sim"
		res.Applied = append(res.Applied, PPMChange{Module: "cell", Old: c.Cell.PPM, New: est.Rounded, Note: "applied live"})
		c.Cell.PPM = est.Rounded
		key := sdr.Key(string(c.Cell.Device))
		same := func(dev sdr.Spec) bool { return sdr.Key(string(dev)) == key }
		type target struct {
			id     string
			dev    sdr.Spec
			ppm    *int
			usable bool
			why    string
		}
		targets := []target{
			{"adsb", c.ADSB.Device, &c.ADSB.PPM, c.ADSB.Source == "rtlsdr" || c.ADSB.Source == "rtl_adsb" || c.ADSB.Source == "",
				"source " + c.ADSB.Source + " does not tune a dongle"},
			{"ais", c.AIS.Device, &c.AIS.PPM, c.AIS.Source == "rtlsdr" || c.AIS.Source == "", "source " + c.AIS.Source + " does not tune a dongle"},
			{"fm", c.FM.Device, &c.FM.PPM, c.FM.Source != "sim", "source is sim"},
			{"atc", c.ATC.Device, &c.ATC.PPM, c.ATC.Source != "sim", "source is sim"},
		}
		for _, t := range targets {
			switch {
			case sim:
				res.Skipped = append(res.Skipped, PPMSkip{t.id, "cell source is sim: the estimate is of the simulated dongle"})
			case !same(t.dev):
				res.Skipped = append(res.Skipped, PPMSkip{t.id, "uses another dongle (" + sdr.Normalize(string(t.dev)) + ")"})
			case !t.usable:
				res.Skipped = append(res.Skipped, PPMSkip{t.id, t.why})
			default:
				res.Applied = append(res.Applied, PPMChange{Module: t.id, Old: *t.ppm, New: est.Rounded, Note: "takes effect on the module's next start"})
				*t.ppm = est.Rounded
			}
		}
	})
	return res, err
}

func parseBBox(s string) (sw [4]float64, err error) {
	p := strings.Split(s, ",")
	if len(p) != 4 {
		return sw, errors.New("bbox: want s,w,n,e")
	}
	for i, v := range p {
		f, e := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if e != nil || math.IsNaN(f) {
			return sw, errors.New("bbox: bad number " + v)
		}
		sw[i] = f
	}
	if sw[0] > sw[2] || sw[1] > sw[3] {
		return sw, errors.New("bbox: want s<=n and w<=e")
	}
	return sw, nil
}

func parseFilter(q map[string][]string) (ocid.Filter, error) {
	f := ocid.Filter{}
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	if r := get("radio"); r != "" {
		f.Radios = map[uint8]bool{}
		for _, x := range strings.Split(r, ",") {
			if x = strings.TrimSpace(x); x == "" {
				continue
			}
			c := ocid.ParseRadio(x)
			if c == 0 {
				return f, errors.New("radio: want LTE,NR,UMTS,GSM,CDMA")
			}
			f.Radios[c] = true
		}
	}
	if r := get("mnc"); r != "" {
		f.MNCs = map[int]bool{}
		for _, x := range strings.Split(r, ",") {
			if x = strings.TrimSpace(x); x == "" {
				continue
			}
			v, err := strconv.Atoi(x)
			if err != nil {
				return f, errors.New("mnc: want numbers, e.g. 1,7")
			}
			f.MNCs[v] = true
		}
	}
	return f, nil
}

func (m *Module) Mount(mux *http.ServeMux, p string) {
	mux.HandleFunc("GET "+p+"state", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().Cell.RateMS) * time.Millisecond
		if iv < 100*time.Millisecond {
			iv = 500 * time.Millisecond
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"spectrum", func(w http.ResponseWriter, r *http.Request) {
		core.ServeSSE(w, r, time.Second/specRateHz, func() any { return m.spec.Frame() })
	})
	mux.HandleFunc("GET "+p+"bandscan", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		out := []BandScan{}
		for _, b := range validBands {
			if s, ok := m.bandscans[b]; ok {
				out = append(out, *s)
			}
		}
		m.mu.Unlock()
		core.WriteJSON(w, out)
	})
	mux.HandleFunc("POST "+p+"scan", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Bands []string `json:"bands"`
		}
		if r.ContentLength != 0 {
			if err := readJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
				http.Error(w, "want {\"bands\"?: [\"B28\",\"B20\",\"B8\"]}", http.StatusBadRequest)
				return
			}
		}
		bands, err := normBands(req.Bands)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !m.running() {
			http.Error(w, "cell module is not running (start it first)", http.StatusConflict)
			return
		}
		if len(bands) == 0 {
			m.mu.Lock()
			bands = append([]string(nil), m.bands...)
			m.mu.Unlock()
		}
		m.setMode("scan", nil, bands)
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("DELETE "+p+"scan", func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		scanning := m.mode == "scan"
		m.mu.Unlock()
		if scanning {
			m.setMode("idle", nil, nil)
		}
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"monitor", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			CarrierID *string `json:"carrier_id"`
		}
		if err := readJSON(r, &req); err != nil {
			http.Error(w, "want {\"carrier_id\": \"B20-796000000\" | null}", http.StatusBadRequest)
			return
		}
		if req.CarrierID == nil || *req.CarrierID == "" {
			m.mu.Lock()
			mon := m.mode == "monitor"
			m.mu.Unlock()
			if mon {
				m.setMode("idle", nil, nil)
			}
			core.WriteJSON(w, m.snapshot())
			return
		}
		m.mu.Lock()
		_, ok := m.carriers[*req.CarrierID]
		m.mu.Unlock()
		if !ok {
			http.Error(w, "no carrier "+*req.CarrierID+" (scan first)", http.StatusNotFound)
			return
		}
		if !m.running() {
			http.Error(w, "cell module is not running (start it first)", http.StatusConflict)
			return
		}
		id := *req.CarrierID
		m.setMode("monitor", &id, nil)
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
		if err := m.cfg.Update(func(c *config.Config) { c.Cell.Gain = g }); err != nil {
			log.Printf("cell: save gain: %v", err)
		}
		m.mu.Lock()
		m.gainSet = g
		m.applyGainLocked(false)
		m.mu.Unlock()
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"apply-ppm", func(w http.ResponseWriter, r *http.Request) {
		res, err := m.applyPPM()
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		core.WriteJSON(w, res)
	})
	mux.HandleFunc("GET "+p+"log", func(w http.ResponseWriter, r *http.Request) {
		n := 200
		if v, err := strconv.Atoi(r.URL.Query().Get("n")); err == nil && v > 0 {
			n = min(v, logKeep)
		}
		core.WriteJSON(w, m.slog.recent(n))
	})
	mux.HandleFunc("GET "+p+"ocid", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.DB.Status())
	})
	mux.HandleFunc("POST "+p+"ocid/update", func(w http.ResponseWriter, r *http.Request) {
		c := m.cfg.Get()
		switch {
		case !c.Online.Enabled:
			http.Error(w, "online access is disabled (Settings → Online)", http.StatusForbidden)
			return
		case strings.TrimSpace(c.Cell.OpenCellIDToken) == "":
			http.Error(w, "no OpenCelliD token configured (Settings → Cellular)", http.StatusBadRequest)
			return
		case m.DB.Status().Updating:
			http.Error(w, "update already in progress", http.StatusConflict)
			return
		}
		go func() {
			if err := m.DB.Update(); err != nil {
				log.Printf("cell: opencellid update: %v", err)
			} else {
				log.Printf("cell: opencellid update: %d records", m.DB.Status().Records)
			}
		}()
		w.WriteHeader(http.StatusAccepted)
		core.WriteJSON(w, map[string]string{"status": "started"})
	})
	mux.HandleFunc("GET "+p+"towers", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		bb, err := parseBBox(q.Get("bbox"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f, err := parseFilter(q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		limit := 500
		if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
			limit = min(v, 20000)
		}
		st := m.DB.Status()
		w.Header().Set("X-OCID-Present", strconv.FormatBool(st.Present))
		w.Header().Set("X-OCID-Synthetic", strconv.FormatBool(st.Synthetic))
		var items any
		var total int
		switch g := q.Get("group"); g {
		case "", "site":
			items, total, err = m.DB.Sites(bb[0], bb[1], bb[2], bb[3], f, limit, MNCName)
		case "cell":
			items, total, err = m.DB.Cells(bb[0], bb[1], bb[2], bb[3], f, limit, MNCName)
		default:
			http.Error(w, "group: want site|cell", http.StatusBadRequest)
			return
		}
		if errors.Is(err, ocid.ErrNoDB) {
			core.WriteJSON(w, []any{})
			return
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
		core.WriteJSON(w, items)
	})
	mux.HandleFunc("GET "+p+"towers/near", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		lat, e1 := strconv.ParseFloat(q.Get("lat"), 64)
		lon, e2 := strconv.ParseFloat(q.Get("lon"), 64)
		if e1 != nil || e2 != nil || math.Abs(lat) > 90 || math.Abs(lon) > 180 {
			http.Error(w, "want lat & lon", http.StatusBadRequest)
			return
		}
		f, err := parseFilter(q)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		n := 10
		if v, err := strconv.Atoi(q.Get("n")); err == nil && v > 0 {
			n = min(v, 200)
		}
		st := m.DB.Status()
		w.Header().Set("X-OCID-Present", strconv.FormatBool(st.Present))
		w.Header().Set("X-OCID-Synthetic", strconv.FormatBool(st.Synthetic))
		sites, err := m.DB.Near(lat, lon, f, n, 100, MNCName)
		if errors.Is(err, ocid.ErrNoDB) {
			core.WriteJSON(w, []any{})
			return
		}
		core.WriteJSON(w, sites)
	})
	mux.HandleFunc("GET "+p+"mnc", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, plan().MNC)
	})
	mux.HandleFunc("GET "+p+"bandplan", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, plan())
	})
}
