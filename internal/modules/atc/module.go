// Package atc implements the ATC airband (AM) receiver: an rtl_tcp tuner,
// native multi-channel AM demodulation on the 8.33/25 kHz grids with
// per-channel squelch, single/monitor/scan modes, an activity log with
// optional WAV recordings, a wideband spectrum and 48 kHz PCM audio
// streamed to the browser. Source "sim" renders a synthetic airband.
package atc

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

const (
	// Auto-range: start gain, ceiling, and the ADC clipping thresholds.
	// Airband sits just above FM broadcast, which overloads the R820T at
	// high gain indoors, so the ceiling stays well below max.
	autoStartTenths = 297
	autoMaxTenths   = 386
	clipHigh        = 0.005 // lower gain above 0.5 % clipped samples
	clipLow         = 0.0005
	widePowMax      = 0.05 // don't raise gain above this IQ power (-13 dBFS)

	specN      = 2048
	specFrames = 4
	specRateHz = 12
	SpecDBMin  = -100.0
	SpecDBMax  = -20.0

	scanDwellMin = 400 * time.Millisecond // per window, after the retune settles
	scanHoldMax  = 30 * time.Second       // longer openings no longer hold a scan window
	gainHold     = 300 * time.Millisecond // squelch hold after a gain change
)

var validModes = map[string]bool{"single": true, "monitor": true, "scan": true}

// chanStatus is the runtime state of one decoded channel.
type chanStatus struct {
	level, noise float64
	hasLevel     bool
	open         bool
	since        int64
	effOpen      float64
}

type Module struct {
	cfg  *config.Store
	hub  *dsp.AudioHub
	spec *dsp.Spectrum
	log  *activityLog

	mu      sync.Mutex
	runCtx  context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	state   core.State
	detail  string
	warn    string
	runDev  string
	srcName string
	started time.Time
	dataDir string

	// settings (mirrored from config, owned by the module while running)
	mode         string
	single       Chan
	gainSet      string
	globalSq     *float64
	record       bool
	chans        []config.ATCChannel // normalised (SpacingKHz set)
	chansPersist bool                // false: runtime-only list (sim demo channels)
	cfgChans     []config.ATCChannel // last seen config list
	cfgFreq      int64               // last seen config freq_hz
	ppm          int
	planGen      uint64 // bumps on changes that affect the decoded set / centre
	metaGen      uint64 // bumps on name/priority/mute/squelch changes
	persistT     *time.Timer

	// radio, valid while a session is open
	tun       tuner
	sim       *Sim
	tunerName string
	devIdx    *int
	gains     []int
	gainIdx   int
	center    int64 // commanded
	curCenter int64 // applied to incoming data (after the stale bytes)
	skip      int
	windows   []window
	winChans  []Chan
	winIdx    int
	winSince  time.Time
	settled   bool

	status      map[string]chanStatus
	decoded     map[string]bool
	lastActive  map[string]int64
	noiseMem    map[string]float64
	clipFrac    float64
	widePow     float64
	statsValid  bool
	capPerHz    float64
	gainApplied int     // tenths of dB last commanded (0 = none yet)
	gainShift   float64 // dB not yet applied to the bank's noise floors
}

func New(cfg *config.Store) *Module {
	c := cfg.Get()
	m := &Module{cfg: cfg, hub: dsp.NewAudioHub(AudioRate),
		spec:  dsp.NewSpectrum(specN, specRateHz, specFrames, SpecDBMin, SpecDBMax),
		log:   newActivityLog(c.DataDir),
		state: core.StateStopped, dataDir: c.DataDir,
		status: map[string]chanStatus{}, decoded: map[string]bool{}, lastActive: map[string]int64{},
		noiseMem: map[string]float64{}}
	m.loadSettings(c.ATC)
	cfg.OnChange(m.configChanged)
	return m
}

// ---- settings ----

func normGain(g string) (string, bool) {
	g = strings.ToLower(strings.TrimSpace(g))
	switch g {
	case "", "auto", "agc":
		return "auto", true
	case "max":
		return "max", true
	}
	if v, err := strconv.ParseFloat(strings.TrimSuffix(g, "db"), 64); err == nil && !math.IsNaN(v) {
		return strconv.FormatFloat(math.Max(0, math.Min(60, v)), 'f', -1, 64), true
	}
	return "auto", false
}

func normMode(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if validModes[s] {
		return s
	}
	return "single"
}

// parseFreq parses Hz or MHz (values < 1000 are MHz).
func parseFreq(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || v <= 0 {
		return 0, false
	}
	if v < 1000 {
		v *= 1e6
	}
	return v, true
}

func singleChan(c config.ATC) Chan {
	f := float64(c.FreqHz)
	if v, ok := parseFreq(c.FreqOverride); ok {
		f = v
	}
	if f <= 0 {
		f = 121_500_000
	}
	ch, _ := Resolve(Clamp(f), spacingOf(c.Channels, int64(f)))
	return ch
}

func spacingOf(chs []config.ATCChannel, f int64) float64 {
	for _, c := range chs {
		if c.FreqHz == f {
			return c.SpacingKHz
		}
	}
	return 0
}

// normChannels resolves frequencies/spacing and drops duplicates and
// out-of-band entries.
func normChannels(in []config.ATCChannel) ([]config.ATCChannel, error) {
	out := make([]config.ATCChannel, 0, len(in))
	seen := map[int64]bool{}
	for _, c := range in {
		if c.FreqHz <= 0 {
			return nil, fmt.Errorf("channel %q: missing freq_hz", c.Name)
		}
		f := float64(c.FreqHz)
		if f < 1000 {
			f *= 1e6
		}
		ch, ok := Resolve(f, c.SpacingKHz)
		if !ok {
			return nil, fmt.Errorf("channel %q: %.4f MHz is outside 108–137 / 225–400 MHz", c.Name, f/1e6)
		}
		if c.SpacingKHz == Spacing833 && ch.SpacingKHz != Spacing833 && inCOM(ch.FreqHz) {
			ch.SpacingKHz = Spacing833
		}
		if seen[ch.FreqHz] {
			continue
		}
		seen[ch.FreqHz] = true
		c.FreqHz, c.SpacingKHz = ch.FreqHz, ch.SpacingKHz
		c.Name = strings.TrimSpace(c.Name)
		if len(c.Name) > 64 {
			c.Name = c.Name[:64]
		}
		if c.SquelchDB != nil {
			v := math.Max(-150, math.Min(0, *c.SquelchDB))
			c.SquelchDB = &v
		}
		out = append(out, c)
	}
	return out, nil
}

func chansEqual(a, b []config.ATCChannel) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.FreqHz != y.FreqHz || x.Name != y.Name || x.Priority != y.Priority || x.LockedOut != y.LockedOut ||
			x.Muted != y.Muted || x.SpacingKHz != y.SpacingKHz || !fpEq(x.SquelchDB, y.SquelchDB) {
			return false
		}
	}
	return true
}

func fpEq(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// isDefaultChannels reports whether the list is the shipped default
// (guard only), which the sim source replaces with its demo channels.
func isDefaultChannels(chs []config.ATCChannel) bool {
	return len(chs) == 0 || (len(chs) == 1 && chs[0].FreqHz == 121_500_000)
}

func simChannels() []config.ATCChannel {
	out := make([]config.ATCChannel, 0, len(DefaultSimChannels))
	for _, s := range DefaultSimChannels {
		c := s.Chan()
		out = append(out, config.ATCChannel{FreqHz: c.FreqHz, Name: s.Name, SpacingKHz: c.SpacingKHz, Priority: s.Name == "GUARD"})
	}
	return out
}

func (m *Module) loadSettings(c config.ATC) {
	m.mode = normMode(c.Mode)
	m.single = singleChan(c)
	m.cfgFreq = c.FreqHz
	m.gainSet, _ = normGain(c.Gain)
	m.globalSq = c.SquelchDB
	m.record = c.Record
	m.ppm = c.PPM
	chs, err := normChannels(c.Channels)
	if err != nil {
		log.Printf("atc: config channels: %v", err)
	}
	m.cfgChans = c.Channels
	m.chans, m.chansPersist = chs, true
	if c.Source == "sim" && isDefaultChannels(c.Channels) {
		m.chans, m.chansPersist = simChannels(), false
	}
	m.planGen++
}

// configChanged mirrors settings changed through the config API (or the
// module's own persistence) and applies them live.
func (m *Module) configChanged(c config.Config) {
	a := c.ATC
	m.mu.Lock()
	defer m.mu.Unlock()
	if mode := normMode(a.Mode); mode != m.mode {
		m.mode = mode
		m.planGen++
	}
	if g, _ := normGain(a.Gain); g != m.gainSet {
		m.gainSet = g
		m.applyGainLocked(true)
	}
	if !fpEq(a.SquelchDB, m.globalSq) {
		m.globalSq = a.SquelchDB
		m.metaGen++
	}
	m.record = a.Record
	if !chansEqual(a.Channels, m.cfgChans) {
		m.cfgChans = a.Channels
		if chs, err := normChannels(a.Channels); err == nil && (m.chansPersist || !isDefaultChannels(a.Channels)) {
			m.chans, m.chansPersist = chs, true
			m.planGen++
		}
	}
	// the single channel follows config edits of freq_hz only (tune
	// persists it with a delay; don't revert to the old value meanwhile)
	if a.FreqHz != m.cfgFreq {
		m.cfgFreq = a.FreqHz
		if s := singleChan(a); s != m.single && a.FreqOverride == "" {
			m.single = s
			if m.mode == "single" {
				m.planGen++
			}
		}
	}
}

func (m *Module) source() string {
	if m.cfg.Get().ATC.Source == "sim" {
		return "sim"
	}
	return "rtltcp"
}

// ---- lifecycle ----

func (m *Module) Info() core.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := core.Info{ID: "atc", Name: "ATC", Order: 4, State: m.state, Detail: m.detail, UsesSDR: m.source() != "sim"}
	if m.warn != "" && m.state == core.StateRunning {
		info.Detail = m.warn
	}
	if m.cancel != nil && m.runDev != "" {
		info.UsesSDR, info.Device = true, m.runDev
	} else if info.UsesSDR {
		info.Device = sdr.Normalize(string(m.cfg.Get().ATC.Device))
	}
	return info
}

func (m *Module) Start(parent context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return nil
	}
	cfg := m.cfg.Get()
	c := cfg.ATC
	src := m.source()
	m.devIdx, m.runDev = nil, ""
	if src == "rtltcp" {
		idx, err := sdr.Resolve(string(c.Device))
		if err != nil {
			m.state, m.detail = core.StateError, err.Error()
			return err
		}
		m.devIdx, m.runDev = &idx, sdr.Normalize(string(c.Device))
	}
	ctx, cancel := context.WithCancel(parent)
	m.runCtx, m.cancel, m.done = ctx, cancel, make(chan struct{})
	m.state, m.detail, m.warn, m.srcName = core.StateRunning, "starting", "", src
	m.started = time.Now()
	m.dataDir = cfg.DataDir
	m.loadSettings(c)
	go m.run(ctx, m.done, c)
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

func (m *Module) setDetail(s string) {
	m.mu.Lock()
	m.detail = s
	m.mu.Unlock()
}

func (m *Module) setWarn(s string) {
	m.mu.Lock()
	m.warn = s
	m.mu.Unlock()
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (m *Module) run(ctx context.Context, done chan struct{}, c config.ATC) {
	defer close(done)
	for ctx.Err() == nil {
		err := m.session(ctx, c)
		if ctx.Err() != nil {
			break
		}
		msg := "source stopped"
		if err != nil {
			msg = err.Error()
		}
		log.Printf("atc: %s - restarting", msg)
		m.setDetail("error: " + msg + " - restarting")
		sleepCtx(ctx, 3*time.Second)
	}
	if c.BiasTee && m.devIdx != nil && c.Source != "sim" {
		bctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := sdr.DisableBiasTee(bctx, *m.devIdx); err != nil {
			log.Printf("atc: bias-tee off failed: %v", err)
		}
		cancel()
	}
	m.mu.Lock()
	m.state, m.detail, m.warn = core.StateStopped, "", ""
	m.cancel, m.tun, m.sim = nil, nil, nil
	m.statsValid = false
	clear(m.status)
	clear(m.decoded)
	m.mu.Unlock()
}

// ---- planning ----

func chanOf(c config.ATCChannel) Chan { return Chan{FreqHz: c.FreqHz, SpacingKHz: c.SpacingKHz} }

func chanID(f int64) string { return strconv.FormatInt(f, 10) }

// metaFor builds the bank metadata of a channel.
func (m *Module) metaForLocked(ch Chan) chanMeta {
	mt := chanMeta{ID: chanID(ch.FreqHz), FreqHz: ch.FreqHz, Spacing: ch.SpacingKHz, Name: ch.Label(), Manual: m.globalSq}
	for _, c := range m.chans {
		if c.FreqHz == ch.FreqHz {
			mt.Name, mt.Priority, mt.Muted = c.Name, c.Priority, c.Muted
			if c.SquelchDB != nil {
				mt.Manual = c.SquelchDB
			}
			break
		}
	}
	return mt
}

// planLocked computes the tuner centre and the decoded channels for the
// current mode.
func (m *Module) planLocked() (int64, []chanMeta) {
	fallback := m.single.FreqHz - singleOffset
	switch m.mode {
	case "monitor", "scan":
		var chs []Chan
		for _, c := range m.chans {
			if !c.LockedOut {
				chs = append(chs, chanOf(c))
			}
		}
		if len(chs) == 0 {
			m.windows, m.winChans = nil, nil
			return fallback, nil
		}
		var w window
		if m.mode == "monitor" {
			w = bestWindow(chs, IQRate)
			m.windows, m.winChans = []window{w}, nil // scan recomputes its own
			m.winIdx = 0
		} else {
			if !sameChans(chs, m.winChans) {
				m.windows, m.winChans = scanWindows(chs, IQRate), chs
				m.winIdx = 0
			}
			m.winIdx %= len(m.windows)
			w = m.windows[m.winIdx]
		}
		metas := make([]chanMeta, 0, len(w.Idx))
		for _, i := range w.Idx {
			metas = append(metas, m.metaForLocked(chs[i]))
		}
		return w.Center, metas
	}
	m.windows, m.winChans = nil, nil
	return fallback, []chanMeta{m.metaForLocked(m.single)}
}

func sameChans(a, b []Chan) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// retuneLocked commands a new centre; incoming bytes are discarded until
// the tuner's stale buffers have passed.
func (m *Module) retuneLocked(center int64) {
	if m.tun == nil || center == m.center {
		return
	}
	if err := m.tun.SetCenter(center); err != nil {
		log.Printf("atc: retune: %v", err)
	}
	m.center = center
	m.skip = m.tun.StaleBytes()
	m.settled = false
}
