// Package cell implements the cellular scanner: an rtl_tcp tuner at
// 1.92 MS/s sweeps the LTE/NR downlink bands an RTL-SDR can reach in
// Sweden (B28/n28 700 MHz, B20 800 MHz, B8 900 MHz), detects carriers,
// and runs native LTE cell search (PSS/SSS → PCI, CFO, RSRP/SINR, MIB) and
// 5G NR SSB search (PSS/SSS → NR PCI) on them. LTE carriers calibrate the
// dongle's ppm error. An offline OpenCelliD tower database (internal/ocid)
// provides the tower layer. Source "sim" renders synthetic carriers.
package cell

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"github.com/hugodrak/rfSuite/internal/ocid"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

const (
	// auto-range gain: start, ceiling and ADC thresholds
	autoStartTenths = 297
	autoMaxTenths   = 496
	clipHigh        = 0.002 // lower gain above 0.2 % clipped samples
	powLow          = -32.0 // raise gain below this IQ power (dBFS)

	specN      = 1024
	specFrames = 4
	specRateHz = 10
	SpecDBMin  = -100.0
	SpecDBMax  = -20.0

	nrCaptureLen = 80_000 // ~41.7 ms: two 20 ms SSB periods
	monitorMIB   = 4      // decode the MIB every n-th monitor cycle
	maxCells     = 500
)

var validBands = []string{"B28", "B20", "B8"}

type carrier struct {
	ID       string
	Band     string
	RAT      string // LTE | NR | ?
	CenterHz int64
	LoHz     int64
	HiHz     int64
	BWHz     int64
	PowerDB  float64
	LastSeen int64
	SSBHz    int64 // NR: SS_REF of the strongest SSB
	GSCN     int
	Searched bool
}

type cellState struct {
	ID        string
	RAT       string
	PCI       int
	NID1      int
	NID2      int
	CenterHz  int64
	Band      string
	CarrierID string
	RSRPdB    float64
	SINRdB    float64
	CFOHz     float64
	PPM       float64
	MIB       *MIB
	ExtCP     bool
	SSBHz     int64
	GSCN      int
	FirstSeen int64
	LastSeen  int64
	Seen      int
}

type capReq struct {
	center int64
	n      int
	settle bool
	buf    []byte
	got    int
	done   chan error
}

type Module struct {
	cfg  *config.Store
	spec *dsp.Spectrum
	slog *sightLog
	DB   *ocid.DB

	life core.Lifecycle

	mu      sync.Mutex
	srcName string
	devIdx  *int
	started time.Time

	// settings
	gainSet string
	ppm     int
	bands   []string

	// radio (valid while a session is open)
	tun       sdr.Tuner
	sim       *Sim
	tunerName string
	gains     []int
	gainIdx   int
	center    int64
	curCenter int64
	skip      int
	reqCh     chan *capReq
	clipFrac  float64
	iqPow     float64
	statsOK   bool

	// controller
	mode      string // idle | scan | monitor
	gen       uint64 // bumps on every mode command
	wake      chan struct{}
	scanBands []string
	scanProg  float64
	scanBand  *string
	scanFreq  *int64
	scanPhase *string
	monitorID *string
	carriers  map[string]*carrier
	cells     map[string]*cellState
	bandscans map[string]*BandScan
	lastScan  int64
}

func New(cfg *config.Store) *Module {
	c := cfg.Get()
	m := &Module{cfg: cfg, spec: dsp.NewSpectrum(specN, specRateHz, specFrames, SpecDBMin, SpecDBMax),
		slog: newSightLog(c.DataDir), mode: "idle",
		reqCh: make(chan *capReq), wake: make(chan struct{}, 1),
		carriers: map[string]*carrier{}, cells: map[string]*cellState{}, bandscans: map[string]*BandScan{}}
	m.DB = ocid.New(c.DataDir, func() bool { return m.cfg.Get().Cell.Source == "sim" },
		func() string { return m.cfg.Get().Cell.OpenCellIDToken })
	m.loadSettings(c.Cell)
	cfg.OnChange(m.configChanged)
	go func() {
		if err := m.DB.Load(); err != nil {
			log.Printf("cell: opencellid db: %v", err)
		} else if st := m.DB.Status(); st.Present && !st.Synthetic {
			log.Printf("cell: opencellid db: %d cells", st.Records)
		}
	}()
	return m
}

// ---- settings ----

// normBands validates a band list ("b20" → "B20"), keeping the order.
func normBands(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, b := range in {
		b = strings.ToUpper(strings.TrimSpace(b))
		if b == "N28" {
			b = "B28"
		}
		if _, ok := bandDefs[b]; !ok {
			return nil, fmt.Errorf("unknown band %q (want %s)", b, strings.Join(validBands, ", "))
		}
		if !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out, nil
}

func (m *Module) loadSettings(c config.Cell) {
	m.gainSet, _ = sdr.NormGain(c.Gain)
	m.ppm = c.PPM
	if b, err := normBands(c.Bands); err == nil && len(b) > 0 {
		m.bands = b
	} else {
		m.bands = append([]string(nil), validBands...)
	}
}

func (m *Module) configChanged(c config.Config) {
	cc := c.Cell
	m.mu.Lock()
	defer m.mu.Unlock()
	if g, _ := sdr.NormGain(cc.Gain); g != m.gainSet {
		m.gainSet = g
		m.applyGainLocked(true)
	}
	if cc.PPM != m.ppm {
		m.ppm = cc.PPM
		if m.tun != nil {
			if err := m.tun.SetPPM(cc.PPM); err != nil {
				log.Printf("cell: set ppm: %v", err)
			}
		}
	}
	if b, err := normBands(cc.Bands); err == nil && len(b) > 0 {
		m.bands = b
	}
}

func (m *Module) source() string {
	if m.cfg.Get().Cell.Source == "sim" {
		return "sim"
	}
	return "rtltcp"
}

// ---- lifecycle ----

func (m *Module) Info() core.Info {
	base := core.Info{ID: "cell", Name: "CELL", Order: 7, UsesSDR: m.source() != "sim"}
	return m.life.Info(base, sdr.Normalize(string(m.cfg.Get().Cell.Device)))
}

func (m *Module) Start(parent context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.life.Running() {
		return nil
	}
	cfg := m.cfg.Get()
	c := cfg.Cell
	src := m.source()
	m.devIdx = nil
	runDev := ""
	if src == "rtltcp" {
		idx, err := sdr.Resolve(string(c.Device))
		if err != nil {
			m.life.Fail(err)
			return err
		}
		m.devIdx, runDev = &idx, sdr.Normalize(string(c.Device))
	}
	ctx, done := m.life.Begin(parent, runDev)
	m.srcName = src
	m.started = time.Now()
	m.loadSettings(c)
	m.mode, m.monitorID = "idle", nil
	m.gen++
	m.clearScanLocked()
	go m.run(ctx, done, c)
	return nil
}

func (m *Module) Stop() error {
	m.life.Stop(5 * time.Second)
	return nil
}

func (m *Module) run(ctx context.Context, done chan struct{}, c config.Cell) {
	defer close(done)
	ctl := make(chan struct{})
	go func() { defer close(ctl); m.controller(ctx) }()
	m.life.Supervise(ctx, "cell", 3*time.Second, func(ctx context.Context) error { return m.session(ctx, c) })
	<-ctl
	if c.BiasTee && m.devIdx != nil && c.Source != "sim" {
		sdr.BiasTeeOff("cell", *m.devIdx)
	}
	m.slog.flush()
	m.mu.Lock()
	m.tun, m.sim = nil, nil
	m.statsOK = false
	m.mode, m.monitorID = "idle", nil
	m.gen++
	m.clearScanLocked()
	m.mu.Unlock()
	m.life.End(nil)
}

// session opens the tuner and streams until an error. It serves capture
// requests from the controller and feeds the live spectrum.
func (m *Module) session(ctx context.Context, c config.Cell) error {
	idx := 0
	if m.devIdx != nil {
		idx = *m.devIdx
	}
	m.mu.Lock()
	center := m.center
	if center == 0 {
		center = bandDefs[m.bands[0]].SweepLo + 5_000_000
	}
	ppm := m.ppm
	m.mu.Unlock()
	logf := func(s string) { log.Printf("cell: rtl_tcp: %s", s) }
	tun, sim, err := openTuner(ctx, m.srcName, idx, center, ppm, c.BiasTee, logf)
	if err != nil {
		return err
	}
	defer tun.Close()
	m.mu.Lock()
	m.tun, m.sim, m.tunerName, m.gains = tun, sim, tun.TunerName(), tun.Gains()
	m.center, m.curCenter, m.skip = center, center, 0
	m.gainIdx = sdr.NearestGain(m.gains, autoStartTenths)
	m.applyGainLocked(false)
	desc := "rtl_tcp"
	if m.srcName == "sim" {
		desc = "synthetic LTE/NR carriers"
	} else if m.tunerName != "" {
		desc += " " + m.tunerName
	}
	m.mu.Unlock()
	m.life.SetDetail(desc + " running")
	log.Printf("cell: %s at %.2f MS/s", desc, float64(SampleRate)/1e6)

	var cur *capReq
	defer func() {
		if cur != nil {
			cur.done <- errors.New("source stopped")
		}
		m.mu.Lock()
		m.tun, m.sim = nil, nil
		m.mu.Unlock()
	}()
	iq := sdr.NewIQStream(tun, "cell", 64<<10)
	iq.Warn = m.life.SetWarn
	iq.OnRedial = func() {
		m.life.SetDetail("rtl_tcp reconnected")
		m.mu.Lock()
		m.applyGainLocked(false)
		m.mu.Unlock()
	}
	lastStat := time.Time{}
	for ctx.Err() == nil {
		if cur == nil {
			select {
			case r := <-m.reqCh:
				cur = r
				m.mu.Lock()
				if r.center != m.center || r.settle {
					if r.center != m.center {
						if err := tun.SetCenter(r.center); err != nil {
							log.Printf("cell: retune: %v", err)
						}
						m.center = r.center
					}
					m.skip = tun.StaleBytes()
				}
				m.mu.Unlock()
			default:
			}
		}
		data, err := iq.Next(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		m.mu.Lock()
		if m.skip > 0 {
			k := min(m.skip, len(data))
			m.skip -= k
			data = data[k:]
		}
		if m.skip == 0 {
			m.curCenter = m.center
		}
		curCenter := m.curCenter
		settled := m.skip == 0
		m.mu.Unlock()
		if settled && len(data) > 0 {
			m.spec.Feed(data, curCenter, SampleRate)
			if time.Since(lastStat) > 250*time.Millisecond {
				lastStat = time.Now()
				clip, pow := byteStats(data)
				m.mu.Lock()
				m.clipFrac, m.iqPow, m.statsOK = clip, pow, true
				m.mu.Unlock()
			}
			if cur != nil {
				k := copy(cur.buf[cur.got:], data)
				cur.got += k
				if cur.got == len(cur.buf) {
					cur.done <- nil
					cur = nil
				}
			}
		}
	}
	return nil
}

func byteStats(b []byte) (clip, pow float64) {
	n := len(b) / 2
	if n == 0 {
		return 0, 0
	}
	nc := 0
	var p float64
	for i := range n {
		bi, bq := b[2*i], b[2*i+1]
		if bi == 0 || bi == 255 || bq == 0 || bq == 255 {
			nc++
		}
		re, im := dsp.U8LUT[bi], dsp.U8LUT[bq]
		p += float64(re*re + im*im)
	}
	return float64(nc) / float64(n), p / float64(n)
}

var errCanceled = errors.New("canceled")

// capture returns n samples (u8 IQ) at center. It gives up when the mode
// command generation changes (errCanceled).
func (m *Module) capture(ctx context.Context, gen uint64, center int64, n int, settle bool) ([]byte, error) {
	r := &capReq{center: center, n: n, settle: settle, buf: make([]byte, 2*n), done: make(chan error, 1)}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case m.reqCh <- r:
		case <-time.After(500 * time.Millisecond):
			if m.genChanged(gen) {
				return nil, errCanceled
			}
			continue
		}
		break
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case err := <-r.done:
		return r.buf, err
	}
}

// captureAuto captures and, with gain "auto", adjusts the gain until the
// ADC neither clips nor idles (a few retries).
func (m *Module) captureAuto(ctx context.Context, gen uint64, center int64, n int) ([]complex64, float64, float64, error) {
	x := make([]complex64, n)
	settle := false
	var clip, pow float64
	for try := range 4 {
		b, err := m.capture(ctx, gen, center, n, settle)
		if err != nil {
			return nil, 0, 0, err
		}
		clip, pow = dsp.IQToComplex(b, x)
		if try == 3 || !m.autoStep(clip, dsp.DB10(pow)) {
			break
		}
		settle = true
	}
	return x, clip, pow, nil
}

// autoStep moves the auto gain one step for the measured capture and
// reports whether it changed.
func (m *Module) autoStep(clip, powDB float64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gainSet != "auto" || len(m.gains) == 0 {
		return false
	}
	switch {
	case clip > clipHigh && m.gainIdx > 0:
		step := 1
		if clip > 0.02 {
			step = 3
		}
		m.gainIdx = max(0, m.gainIdx-step)
	case clip == 0 && powDB < powLow && m.gainIdx+1 < len(m.gains) && m.gains[m.gainIdx+1] <= autoMaxTenths:
		// raise towards the target in up to ~6 dB steps
		want := m.gains[m.gainIdx] + int(math.Min(60, (powLow+4-powDB)*10))
		j := m.gainIdx + 1
		for j+1 < len(m.gains) && m.gains[j+1] <= min(want, autoMaxTenths) {
			j++
		}
		m.gainIdx = j
	default:
		return false
	}
	m.applyGainLocked(false)
	return true
}

// currentGainTenthsLocked resolves the gain setting to a tuner step.
func (m *Module) currentGainTenthsLocked() (int, bool) {
	return sdr.GainTenths(m.gainSet, m.gains, m.gainIdx)
}

func (m *Module) applyGainLocked(reset bool) {
	if reset && m.gainSet == "auto" && len(m.gains) > 0 {
		m.gainIdx = sdr.NearestGain(m.gains, autoStartTenths)
	}
	if m.tun == nil {
		return
	}
	if t, ok := m.currentGainTenthsLocked(); ok {
		if err := m.tun.SetGain(t); err != nil {
			log.Printf("cell: set gain: %v", err)
		}
	}
}

func (m *Module) gainDBLocked() *float64 {
	if t, ok := m.currentGainTenthsLocked(); ok && m.tun != nil {
		g := float64(t) / 10
		return &g
	}
	return nil
}
