// Package config holds persistent settings. Everything network-facing is
// off by default: rfSuite is designed to run fully offline.
package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

type Receiver struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
	Set bool    `json:"set"`
}

type Online struct {
	// Master switch. When false nothing leaves this machine.
	Enabled bool `json:"enabled"`
	Tiles   bool `json:"tiles"`  // online raster map tiles
	Enrich  bool `json:"enrich"` // aircraft registration/type lookups
}

type ADSB struct {
	// rtlsdr (native demod, default) | rtl_adsb | avr | beast | replay
	Source string `json:"source"`
	Addr   string `json:"addr"` // host:port for avr/beast
	File   string `json:"file"` // replay file
	// Device spec: "0", "1", ... (index) or "serial:XXXX". Old configs
	// with a JSON number (e.g. 0) are still accepted.
	Device     sdr.Spec `json:"device"`
	BiasTee    bool     `json:"bias_tee"` // power an LNA via the v3 bias-tee (off by default)
	Gain       string   `json:"gain"`     // "" or "max" = 49.6 dB, "auto" = tuner AGC, or dB e.g. "40.2"
	PPM        int      `json:"ppm"`
	Autostart  bool     `json:"autostart"`
	RateMS     int      `json:"rate_ms"`     // UI update interval
	RecordFile string   `json:"record_file"` // if set, append raw frames (AVR-MLAT) here
}

type AIS struct {
	// rtlsdr (native demod, default) | nmea-udp | nmea-tcp | replay
	Source     string   `json:"source"`
	Addr       string   `json:"addr"` // nmea-udp: local listen addr; nmea-tcp: host:port
	File       string   `json:"file"` // replay file (NMEA, optional tag-block timestamps)
	Device     sdr.Spec `json:"device"`
	BiasTee    bool     `json:"bias_tee"`
	Gain       string   `json:"gain"` // "" = 40.2 dB, "max" = 49.6 dB, "auto" = tuner AGC, or dB
	PPM        int      `json:"ppm"`
	Autostart  bool     `json:"autostart"`
	RateMS     int      `json:"rate_ms"`     // UI update interval
	RecordFile string   `json:"record_file"` // if set, append timestamped !AIVDM here
}

// FMPreset is a stored FM station.
type FMPreset struct {
	Name   string `json:"name"`
	FreqHz int64  `json:"freq_hz"`
}

type FM struct {
	// rtltcp (rtl_tcp tuner, default) | sim (synthetic band, no hardware)
	Source  string   `json:"source"`
	Device  sdr.Spec `json:"device"`
	BiasTee bool     `json:"bias_tee"`
	// "auto" = rfSuite auto-range (lowers gain while clipping), "max", or dB e.g. "14.4"
	Gain         string     `json:"gain"`
	PPM          int        `json:"ppm"`
	FreqHz       int64      `json:"freq_hz"` // last tuned frequency (persisted on tune)
	Stereo       bool       `json:"stereo"`
	DeemphasisUS int        `json:"deemphasis_us"` // 50 (Europe) or 75 (Americas), 0 = off
	Autostart    bool       `json:"autostart"`
	RateMS       int        `json:"rate_ms"` // UI stream interval
	Presets      []FMPreset `json:"presets"`
	// FreqOverride carries the -fm-freq CLI flag (Hz or MHz); runtime only.
	FreqOverride string `json:"-"`
}

// ATCChannel is a configured airband channel. FreqHz is the true carrier
// frequency (8.33 kHz channel names such as 118.505 are mapped to their
// carrier, 118.500 MHz, with SpacingKHz 8.33).
type ATCChannel struct {
	FreqHz     int64    `json:"freq_hz"`
	Name       string   `json:"name"`
	SquelchDB  *float64 `json:"squelch_db"`            // open threshold in dBFS; null = global/auto
	Priority   bool     `json:"priority"`              // ducks other channels while open
	LockedOut  bool     `json:"locked_out"`            // not decoded in monitor/scan
	Muted      bool     `json:"muted"`                 // decoded and logged, not audible
	SpacingKHz float64  `json:"spacing_khz,omitempty"` // 8.33 or 25 (derived when 0)
}

type ATC struct {
	// rtltcp (rtl_tcp tuner, default) | sim (synthetic airband, no hardware)
	Source  string   `json:"source"`
	Device  sdr.Spec `json:"device"`
	BiasTee bool     `json:"bias_tee"`
	// "auto" = rfSuite auto-range (lowers gain while clipping), "max", or dB
	Gain   string `json:"gain"`
	PPM    int    `json:"ppm"`
	Mode   string `json:"mode"`    // single | monitor | scan
	FreqHz int64  `json:"freq_hz"` // single-mode channel (true carrier)
	// SquelchDB is the global open threshold in dBFS; null = auto (noise
	// floor tracking).
	SquelchDB *float64     `json:"squelch_db"`
	Record    bool         `json:"record"` // write each transmission as a WAV
	Autostart bool         `json:"autostart"`
	RateMS    int          `json:"rate_ms"`
	Channels  []ATCChannel `json:"channels"`
	// FreqOverride carries the -atc-freq CLI flag (Hz or MHz); runtime only.
	FreqOverride string `json:"-"`
}

// Cell is the cellular (LTE/5G NR) scanner.
type Cell struct {
	// rtltcp (rtl_tcp tuner, default) | sim (synthetic LTE/NR carriers, no hardware)
	Source  string   `json:"source"`
	Device  sdr.Spec `json:"device"`
	BiasTee bool     `json:"bias_tee"`
	// "auto" = rfSuite auto-range (lowers gain while clipping), "max", or dB
	Gain  string   `json:"gain"`
	PPM   int      `json:"ppm"`
	Bands []string `json:"bands"` // downlink bands to sweep: B28, B20, B8
	// OpenCellIDToken is the user's OpenCelliD API token (used only for the
	// one-time tower DB download, with online.enabled). It is a registered
	// secret: see secrets.go for the redaction convention.
	OpenCellIDToken string `json:"opencellid_token"`
	Autostart       bool   `json:"autostart"`
	RateMS          int    `json:"rate_ms"` // UI stream interval
}

// TV is the DVB-T/T2 multiplex analyser.
type TV struct {
	// rtltcp (RTL-SDR via rtl_tcp, default) | sim (synthetic multiplexes) |
	// ts (MPEG-TS from a DVB-T2 tuner: UDP, HTTP or a file; see TSURL)
	Source  string   `json:"source"`
	Device  sdr.Spec `json:"device"`
	BiasTee bool     `json:"bias_tee"`
	// "auto" = rfSuite auto-range (lowers gain while clipping), "max", or dB
	Gain string `json:"gain"`
	PPM  int    `json:"ppm"`
	// TSURL: udp://@239.1.1.1:1234, udp://:1234, http://<hdhomerun>:5004/auto/v<ch>,
	// a tvheadend stream URL, or a file path (.ts)
	TSURL     string `json:"ts_url"`
	Autostart bool   `json:"autostart"`
	RateMS    int    `json:"rate_ms"` // UI stream interval
}

type Config struct {
	Listen   string   `json:"listen"`
	DataDir  string   `json:"data_dir"`
	Receiver Receiver `json:"receiver"`
	Online   Online   `json:"online"`
	ADSB     ADSB     `json:"adsb"`
	AIS      AIS      `json:"ais"`
	FM       FM       `json:"fm"`
	ATC      ATC      `json:"atc"`
	Cell     Cell     `json:"cell"`
	TV       TV       `json:"tv"`
	IoT      IoT      `json:"iot"` // see iot.go
}

func Default() Config {
	return Config{
		Listen:  "127.0.0.1:8090",
		DataDir: "data",
		ADSB: ADSB{
			Source:    "rtlsdr",
			Device:    "0",
			Addr:      "127.0.0.1:30002",
			Autostart: true,
			RateMS:    1000,
		},
		AIS: AIS{
			Source: "rtlsdr",
			Device: "0",
			Addr:   "127.0.0.1:10110",
			Gain:   "40.2",
			RateMS: 1000,
		},
		FM: FM{
			Source:       "rtltcp",
			Device:       "0",
			Gain:         "auto",
			FreqHz:       99_300_000,
			Stereo:       true,
			DeemphasisUS: 50,
			RateMS:       200,
			Presets:      []FMPreset{},
		},
		ATC: ATC{
			Source: "rtltcp",
			Device: "0",
			Gain:   "auto",
			Mode:   "single",
			FreqHz: 121_500_000,
			RateMS: 200,
			Channels: []ATCChannel{
				{FreqHz: 121_500_000, Name: "GUARD", SpacingKHz: 25},
			},
		},
		Cell: Cell{
			Source: "rtltcp",
			Device: "0",
			Gain:   "auto",
			Bands:  []string{"B28", "B20", "B8"},
			RateMS: 500,
		},
		TV: TV{
			Source: "rtltcp",
			Device: "0",
			Gain:   "auto",
			RateMS: 500,
		},
		IoT: DefaultIoT(),
	}
}

// Store holds the persisted config plus optional runtime overrides (CLI
// flags). Get returns the effective config (overrides applied); only the
// persisted base is ever written to disk.
type Store struct {
	mu        sync.RWMutex
	path      string
	exists    bool // config file existed at Load
	cfg       Config
	overrides []override
	subs      []func(Config)
}

type override struct {
	name  string
	field func(*Config) *string
	value string
}

func Load(path string) (*Store, error) {
	s := &Store{path: path, cfg: Default()}
	b, err := os.ReadFile(path)
	if err == nil {
		s.exists = true
		if err := json.Unmarshal(b, &s.cfg); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return s, nil
}

// Exists reports whether the config file existed when it was loaded.
func (s *Store) Exists() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.exists
}

// Save writes the persisted config (without overrides) to disk.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

// Override sets a runtime-only value for a string field (e.g. from a CLI
// flag). It is visible through Get but never saved. If a later Update
// changes the field to something other than the override value, that new
// value is persisted and the override is dropped.
func (s *Store) Override(name string, field func(*Config) *string, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, o := range s.overrides {
		if o.name == name {
			s.overrides[i].value = value
			return
		}
	}
	s.overrides = append(s.overrides, override{name, field, value})
}

// Overrides returns the names of active runtime overrides.
func (s *Store) Overrides() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.overrides))
	for _, o := range s.overrides {
		out = append(out, o.name)
	}
	return out
}

func (s *Store) effectiveLocked() Config {
	c := s.cfg
	for _, o := range s.overrides {
		*o.field(&c) = o.value
	}
	return c
}

// Get returns the effective config (persisted values + overrides).
func (s *Store) Get() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.effectiveLocked()
}

// OnChange registers a callback invoked after each successful Update.
func (s *Store) OnChange(fn func(Config)) {
	s.mu.Lock()
	s.subs = append(s.subs, fn)
	s.mu.Unlock()
}

// Update applies fn to the effective config and persists the result.
// Overridden fields that fn leaves at their override value keep their
// persisted value on disk.
func (s *Store) Update(fn func(*Config)) error {
	s.mu.Lock()
	next := s.effectiveLocked()
	fn(&next)
	kept := s.overrides[:0:0]
	for _, o := range s.overrides {
		if p := o.field(&next); *p == o.value {
			*p = *o.field(&s.cfg)
			kept = append(kept, o)
		}
	}
	s.cfg, s.overrides = next, kept
	cfg := s.effectiveLocked()
	subs := append([]func(Config){}, s.subs...)
	err := s.saveLocked()
	if err == nil {
		s.exists = s.path != ""
	}
	s.mu.Unlock()
	for _, f := range subs {
		f(cfg)
	}
	return err
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if dir := filepath.Dir(s.path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	b, _ := json.MarshalIndent(s.cfg, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
