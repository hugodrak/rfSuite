package server

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os/exec"
	"strings"
	"sync"

	"github.com/hugodrak/rfSuite/internal/acdb"
	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

type Server struct {
	Reg    *core.Registry
	Config *config.Store
	Static fs.FS
	Meta   *acdb.DB
	Dev    string // if set, serve static files from this dir (live edit)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.Reg.Mount(mux)

	mux.HandleFunc("GET /api/modules", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, s.Reg.List())
	})
	mux.HandleFunc("POST /api/modules/{id}/{action}", func(w http.ResponseWriter, r *http.Request) {
		var err error
		switch r.PathValue("action") {
		case "start":
			err = s.Reg.Start(r.PathValue("id"))
		case "stop":
			err = s.Reg.Stop(r.PathValue("id"))
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		core.WriteJSON(w, s.Reg.List())
	})
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, config.Redacted(s.Config.Get())) // secrets masked, see config/secrets.go
	})
	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		var next config.Config
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&next); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		prev := s.Config.Get()
		config.RestoreSecrets(prev, &next) // RedactedToken keeps the stored secret
		err := s.Config.Update(func(c *config.Config) {
			listen, dataDir := c.Listen, c.DataDir // not editable from UI
			keepFM, keepATC, keepCell := c.FM, c.ATC, c.Cell
			keepIoT := c.IoT
			keepTV := c.TV
			*c = next
			c.Listen, c.DataDir = listen, dataDir
			if next.FM.Source == "" { // body without an fm section: keep it
				c.FM = keepFM
			}
			c.FM.FreqHz = keepFM.FreqHz // owned by POST /api/fm/tune
			if next.ATC.Source == "" {  // body without an atc section: keep it
				c.ATC = keepATC
			}
			c.ATC.FreqHz = keepATC.FreqHz // owned by POST /api/atc/tune
			if next.ATC.Channels == nil { // owned by PUT /api/atc/channels when omitted
				c.ATC.Channels = keepATC.Channels
			}
			if next.IoT.Source == "" { // body without an iot section: keep it
				c.IoT = keepIoT
			}
			if next.TV.Source == "" { // body without a tv section: keep it
				c.TV = keepTV
			}
			if next.Cell.Source == "" { // body without a cell section: keep it
				c.Cell = keepCell
			} else if next.Cell.Bands == nil {
				c.Cell.Bands = keepCell.Bands
			}
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// restart ADS-B if its source settings changed
		if prev.ADSB.Source != next.ADSB.Source || prev.ADSB.Addr != next.ADSB.Addr ||
			prev.ADSB.Gain != next.ADSB.Gain || prev.ADSB.PPM != next.ADSB.PPM ||
			sdr.Normalize(string(prev.ADSB.Device)) != sdr.Normalize(string(next.ADSB.Device)) ||
			prev.ADSB.BiasTee != next.ADSB.BiasTee || prev.ADSB.File != next.ADSB.File ||
			prev.ADSB.RecordFile != next.ADSB.RecordFile {
			for _, m := range s.Reg.List() {
				if m.ID == "adsb" && m.State == core.StateRunning {
					_ = s.Reg.Stop("adsb")
					_ = s.Reg.Start("adsb")
				}
			}
		}
		// restart AIS if its source settings changed
		if prev.AIS.Source != next.AIS.Source || prev.AIS.Addr != next.AIS.Addr ||
			prev.AIS.Gain != next.AIS.Gain || prev.AIS.PPM != next.AIS.PPM ||
			sdr.Normalize(string(prev.AIS.Device)) != sdr.Normalize(string(next.AIS.Device)) ||
			prev.AIS.BiasTee != next.AIS.BiasTee || prev.AIS.File != next.AIS.File ||
			prev.AIS.RecordFile != next.AIS.RecordFile {
			for _, m := range s.Reg.List() {
				if m.ID == "ais" && m.State == core.StateRunning {
					_ = s.Reg.Stop("ais")
					_ = s.Reg.Start("ais")
				}
			}
		}
		// restart FM if its tuner settings changed (gain, stereo and
		// de-emphasis are applied live by the module)
		if nf := s.Config.Get().FM; prev.FM.Source != nf.Source || prev.FM.PPM != nf.PPM ||
			sdr.Normalize(string(prev.FM.Device)) != sdr.Normalize(string(nf.Device)) ||
			prev.FM.BiasTee != nf.BiasTee {
			for _, m := range s.Reg.List() {
				if m.ID == "fm" && m.State == core.StateRunning {
					_ = s.Reg.Stop("fm")
					_ = s.Reg.Start("fm")
				}
			}
		}
		// restart ATC if its tuner settings changed (gain, mode, squelch,
		// recording and channels are applied live by the module)
		if na := s.Config.Get().ATC; prev.ATC.Source != na.Source || prev.ATC.PPM != na.PPM ||
			sdr.Normalize(string(prev.ATC.Device)) != sdr.Normalize(string(na.Device)) ||
			prev.ATC.BiasTee != na.BiasTee {
			for _, m := range s.Reg.List() {
				if m.ID == "atc" && m.State == core.StateRunning {
					_ = s.Reg.Stop("atc")
					_ = s.Reg.Start("atc")
				}
			}
		}
		// restart the cellular scanner if its tuner settings changed (gain,
		// ppm and bands are applied live by the module)
		if nc := s.Config.Get().Cell; prev.Cell.Source != nc.Source ||
			sdr.Normalize(string(prev.Cell.Device)) != sdr.Normalize(string(nc.Device)) ||
			prev.Cell.BiasTee != nc.BiasTee {
			for _, m := range s.Reg.List() {
				if m.ID == "cell" && m.State == core.StateRunning {
					_ = s.Reg.Stop("cell")
					_ = s.Reg.Start("cell")
				}
			}
		}
		// restart DVB-T if its source changed (gain and ppm apply live)
		if nt := s.Config.Get().TV; prev.TV.Source != nt.Source || prev.TV.TSURL != nt.TSURL ||
			sdr.Normalize(string(prev.TV.Device)) != sdr.Normalize(string(nt.Device)) ||
			prev.TV.BiasTee != nt.BiasTee {
			for _, m := range s.Reg.List() {
				if m.ID == "tv" && m.State == core.StateRunning {
					_ = s.Reg.Stop("tv")
					_ = s.Reg.Start("tv")
				}
			}
		}
		// restart IoT if its receiver settings changed (meter keys apply live)
		if config.IoTNeedsRestart(prev.IoT, s.Config.Get().IoT) {
			for _, m := range s.Reg.List() {
				if m.ID == "iot" && m.State == core.StateRunning {
					_ = s.Reg.Stop("iot")
					_ = s.Reg.Start("iot")
				}
			}
		}
		core.WriteJSON(w, config.Redacted(s.Config.Get()))
	})
	mux.HandleFunc("GET /api/acdb", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, s.Meta.Status())
	})
	mux.HandleFunc("POST /api/acdb/update", func(w http.ResponseWriter, r *http.Request) {
		if !s.Config.Get().Online.Enabled {
			http.Error(w, "online access is disabled (Settings → Online)", http.StatusForbidden)
			return
		}
		if s.Meta.Status().Updating {
			http.Error(w, "update already in progress", http.StatusConflict)
			return
		}
		go func() {
			if err := s.Meta.Update(); err != nil {
				log.Printf("acdb update: %v", err)
			} else {
				log.Printf("acdb update: %d records", s.Meta.Status().Records)
			}
		}()
		w.WriteHeader(http.StatusAccepted)
		core.WriteJSON(w, map[string]string{"status": "started"})
	})
	mux.HandleFunc("GET /api/system", func(w http.ResponseWriter, r *http.Request) {
		tools := map[string]bool{}
		for _, t := range []string{"rtl_adsb", "rtl_sdr", "rtl_fm", "rtl_tcp", "readsb", "dump1090", "AIS-catcher"} {
			_, err := exec.LookPath(t)
			tools[t] = err == nil
		}
		devs, derr := s.devices()
		resp := map[string]any{
			"version":   Version,
			"tools":     tools,
			"devices":   devs,
			"bias_tee":  biasTeeCaps(),
			"overrides": s.Config.Overrides(),
		}
		if derr != nil {
			resp["devices_error"] = derr.Error()
		}
		core.WriteJSON(w, resp)
	})
	mux.HandleFunc("GET /api/devices", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("refresh") {
			sdr.FlushCache()
		}
		devs, err := s.devices()
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		core.WriteJSON(w, devs)
	})

	var static http.Handler
	if s.Dev != "" {
		static = http.FileServer(http.Dir(s.Dev))
	} else {
		static = http.FileServer(http.FS(s.Static))
	}
	mux.Handle("/", gzipStatic(static))
	return mux
}

var Version = "0.1.0"

// DeviceStatus is one dongle in GET /api/devices and /api/system.
type DeviceStatus struct {
	sdr.Device
	InUseBy string `json:"in_use_by"` // id of the running module holding it, or ""
}

func (s *Server) devices() ([]DeviceStatus, error) {
	devs, err := sdr.List()
	out := make([]DeviceStatus, 0, len(devs))
	if err != nil {
		return out, err
	}
	inUse := map[int]string{}
	for _, m := range s.Reg.List() {
		if !m.UsesSDR || m.State != core.StateRunning {
			continue
		}
		if idx, err := sdr.ResolveIn(m.Device, devs); err == nil {
			inUse[idx] = m.ID
		}
	}
	for _, d := range devs {
		out = append(out, DeviceStatus{Device: d, InUseBy: inUse[d.Index]})
	}
	return out, nil
}

// biasTeeCaps reports how the bias-tee can be driven on this machine.
func biasTeeCaps() map[string]any {
	flags := map[string]bool{}
	for _, t := range []string{"rtl_sdr", "rtl_adsb", "rtl_fm"} {
		flags[t] = sdr.ToolSupportsBiasTee(t)
	}
	biast := sdr.HasBiasT()
	return map[string]any{
		"rtl_biast":   biast,
		"tool_flag_t": flags,
		"rtl_sdr_t":   flags["rtl_sdr"],
		"available":   biast || flags["rtl_sdr"],
	}
}

var gzPool = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed); return w }}

type gzWriter struct {
	http.ResponseWriter
	gz *gzip.Writer
}

func (g gzWriter) Write(b []byte) (int, error) { return g.gz.Write(b) }

// gzipStatic compresses text assets (the map GeoJSON shrinks ~4x).
func gzipStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		compress := strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css") ||
			strings.HasSuffix(p, ".geojson") || strings.HasSuffix(p, ".json") || strings.HasSuffix(p, ".svg") ||
			strings.HasSuffix(p, ".html") || strings.HasSuffix(p, "/")
		if !compress || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.ServeHTTP(w, r)
			return
		}
		gz := gzPool.Get().(*gzip.Writer)
		gz.Reset(w)
		defer func() { gz.Close(); gzPool.Put(gz) }()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		if strings.HasSuffix(p, ".geojson") {
			w.Header().Set("Content-Type", "application/geo+json")
		}
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(gzWriter{w, gz}, r)
	})
}
