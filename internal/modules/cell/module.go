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
	"strconv"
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

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	state   core.State
	detail  string
	warn    string
	runDev  string
	srcName string
	devIdx  *int
	started time.Time

	// settings
	gainSet string
	ppm     int
	bands   []string

	// radio (valid while a session is open)
	tun       tuner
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
		slog: newSightLog(c.DataDir), state: core.StateStopped, mode: "idle",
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
	m.gainSet, _ = normGain(c.Gain)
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
	if g, _ := normGain(cc.Gain); g != m.gainSet {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	info := core.Info{ID: "cell", Name: "CELL", Order: 7, State: m.state, Detail: m.detail, UsesSDR: m.source() != "sim"}
	if m.warn != "" && m.state == core.StateRunning {
		info.Detail = m.warn
	}
	if m.cancel != nil && m.runDev != "" {
		info.UsesSDR, info.Device = true, m.runDev
	} else if info.UsesSDR {
		info.Device = sdr.Normalize(string(m.cfg.Get().Cell.Device))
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
	c := cfg.Cell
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
	m.cancel, m.done = cancel, make(chan struct{})
	m.state, m.detail, m.warn, m.srcName = core.StateRunning, "starting", "", src
	m.started = time.Now()
	m.loadSettings(c)
	m.mode, m.monitorID = "idle", nil
	m.gen++
	m.clearScanLocked()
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

func (m *Module) setDetail(s string) { m.mu.Lock(); m.detail = s; m.mu.Unlock() }
func (m *Module) setWarn(s string)   { m.mu.Lock(); m.warn = s; m.mu.Unlock() }

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (m *Module) run(ctx context.Context, done chan struct{}, c config.Cell) {
	defer close(done)
	ctl := make(chan struct{})
	go func() { defer close(ctl); m.controller(ctx) }()
	for ctx.Err() == nil {
		err := m.session(ctx, c)
		if ctx.Err() != nil {
			break
		}
		msg := "source stopped"
		if err != nil {
			msg = err.Error()
		}
		log.Printf("cell: %s - restarting", msg)
		m.setDetail("error: " + msg + " - restarting")
		sleepCtx(ctx, 3*time.Second)
	}
	<-ctl
	if c.BiasTee && m.devIdx != nil && c.Source != "sim" {
		bctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := sdr.DisableBiasTee(bctx, *m.devIdx); err != nil {
			log.Printf("cell: bias-tee off failed: %v", err)
		}
		cancel()
	}
	m.slog.flush()
	m.mu.Lock()
	m.state, m.detail, m.warn = core.StateStopped, "", ""
	m.cancel, m.tun, m.sim = nil, nil, nil
	m.statsOK = false
	m.mode, m.monitorID = "idle", nil
	m.gen++
	m.clearScanLocked()
	m.mu.Unlock()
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
	m.gainIdx = nearestGain(m.gains, autoStartTenths)
	m.applyGainLocked(false)
	desc := "rtl_tcp"
	if m.srcName == "sim" {
		desc = "synthetic LTE/NR carriers"
	} else if m.tunerName != "" {
		desc += " " + m.tunerName
	}
	m.detail = desc + " running"
	m.mu.Unlock()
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
	buf := make([]byte, 64<<10)
	have := 0
	stuckChecked := false
	sessStart := time.Now()
	var pllSeen, pllBase int64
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
		n, err := tun.Read(buf[have:])
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if tc, ok := tun.(*tcpTuner); ok && !tc.c.Exited() {
				if rerr := tc.c.Redial(ctx); rerr == nil {
					m.setDetail("rtl_tcp reconnected")
					m.mu.Lock()
					m.applyGainLocked(false)
					m.mu.Unlock()
					continue
				}
			}
			return err
		}
		n += have
		even := n &^ 1
		data := buf[:even]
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
			if !stuckChecked && len(data) >= 4*stuckPeriod+2 {
				stuckChecked = true
				if isStuckPattern(data) {
					m.setWarn("warning: dongle returns a repeating 3760-byte pattern (tuner PLL not locked?) - replug it")
					log.Printf("cell: IQ stream repeats every %d bytes (stuck dongle)", stuckPeriod)
				}
			}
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
		if n > even {
			buf[0] = buf[even]
			have = 1
		} else {
			have = 0
		}
		if tc, ok := tun.(*tcpTuner); ok {
			// one "PLL not locked" while opening is benign
			if time.Since(sessStart) < 3*time.Second {
				pllSeen = tc.c.PLLErrors()
				pllBase = pllSeen
			} else if p := tc.c.PLLErrors(); p > pllSeen {
				pllSeen = p
				m.setWarn(fmt.Sprintf("warning: tuner reports PLL not locked (%d times) - check the dongle", p-pllBase))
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
		clip, pow = iqToComplex(b, x)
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

func nearestGain(gains []int, tenths int) int {
	best := 0
	for i, g := range gains {
		if absInt(g-tenths) < absInt(gains[best]-tenths) {
			best = i
		}
	}
	return best
}

func (m *Module) currentGainTenthsLocked() (int, bool) {
	if len(m.gains) == 0 {
		return 0, false
	}
	switch m.gainSet {
	case "auto":
		return m.gains[min(m.gainIdx, len(m.gains)-1)], true
	case "max":
		return m.gains[len(m.gains)-1], true
	}
	v, err := strconv.ParseFloat(m.gainSet, 64)
	if err != nil {
		return 0, false
	}
	return m.gains[nearestGain(m.gains, int(math.Round(v*10)))], true
}

func (m *Module) applyGainLocked(reset bool) {
	if reset && m.gainSet == "auto" && len(m.gains) > 0 {
		m.gainIdx = nearestGain(m.gains, autoStartTenths)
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
