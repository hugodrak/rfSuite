// Package tv implements the DVB-T/T2 multiplex analyser. An RTL-SDR at
// 16/7 MS/s cannot demodulate an 8 MHz multiplex (that needs 9.14 MS/s),
// but it can measure one: a band sweep over UHF 21-48 finds the occupied
// channels, and three 2.29 MHz slices per channel give the OFDM mode and
// guard interval (cyclic prefix), DVB-T2 detection and its S1/S2
// signalling (P1 preamble), DVB-T TPS parameters and cell ID, CFO and SNR.
// Source "ts" instead reads an MPEG-TS from a real DVB-T2 tuner
// (HDHomeRun, tvheadend, UDP or a file) and shows its services and
// now/next (internal/mpegts). Source "sim" renders synthetic multiplexes.
package tv

import (
	"context"
	"errors"
	"log"
	"math"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"github.com/hugodrak/rfSuite/internal/mpegts"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

const (
	autoStartTenths = 297
	autoMaxTenths   = 496
	clipHigh        = 0.002
	powLow          = -30.0
	sliceSamples    = 731_428 // 320 ms: at least two T2 frames
)

type chanState struct {
	Scan     ChanScan
	Analysis *Analysis
	Updated  int64 // analysis time (ms)
	GainDB   *float64
}

type capReq struct {
	center int64
	settle bool
	buf    []byte
	got    int
	done   chan error
}

type Module struct {
	cfg  *config.Store
	life core.Lifecycle

	mu      sync.Mutex
	srcName string
	devIdx  *int
	started time.Time
	gainSet string
	ppm     int

	// radio session
	tun       sdr.Tuner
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
	mode     string // idle | scan | analyze
	gen      uint64
	wake     chan struct{}
	target   int // channel for analyze
	prog     float64
	phase    string
	progCh   int
	chans    map[int]*chanState
	grid     []float64 // band PSD, dB per 50 kHz (NaN = not swept)
	floor    float64
	gridSeq  uint64
	lastScan int64

	// TS input
	ts      *mpegts.Demux
	tsURL   string
	tsError string
}

func New(cfg *config.Store) *Module {
	m := &Module{cfg: cfg, mode: "idle", reqCh: make(chan *capReq), wake: make(chan struct{}, 1), chans: map[int]*chanState{}}
	m.resetGrid()
	m.loadSettings(cfg.Get().TV)
	cfg.OnChange(func(c config.Config) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if g, _ := sdr.NormGain(c.TV.Gain); g != m.gainSet {
			m.gainSet = g
			m.applyGainLocked(true)
		}
		if c.TV.PPM != m.ppm {
			m.ppm = c.TV.PPM
			if m.tun != nil {
				_ = m.tun.SetPPM(m.ppm)
			}
		}
	})
	return m
}

func (m *Module) resetGrid() {
	m.grid = make([]float64, gridN)
	for i := range m.grid {
		m.grid[i] = math.NaN()
	}
	m.floor = math.NaN()
}

func (m *Module) loadSettings(c config.TV) {
	m.gainSet, _ = sdr.NormGain(c.Gain)
	m.ppm = c.PPM
}

func (m *Module) source() string {
	switch m.cfg.Get().TV.Source {
	case "sim", "ts":
		return m.cfg.Get().TV.Source
	}
	return "rtltcp"
}

func (m *Module) Info() core.Info {
	base := core.Info{ID: "tv", Name: "DVB-T", Order: 5, UsesSDR: m.source() == "rtltcp"}
	return m.life.Info(base, sdr.Normalize(string(m.cfg.Get().TV.Device)))
}

func (m *Module) Start(parent context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.life.Running() {
		return nil
	}
	c := m.cfg.Get().TV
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
	m.srcName, m.started = src, time.Now()
	m.loadSettings(c)
	m.mode = "idle"
	m.gen++
	m.ts, m.tsURL, m.tsError = nil, "", ""
	go m.run(ctx, done, c)
	return nil
}

func (m *Module) Stop() error {
	m.life.Stop(5 * time.Second)
	return nil
}

func (m *Module) run(ctx context.Context, done chan struct{}, c config.TV) {
	defer close(done)
	if m.srcName == "ts" {
		d := mpegts.New()
		m.mu.Lock()
		m.ts, m.tsURL = d, c.TSURL
		m.mu.Unlock()
		m.life.SetDetail("reading " + c.TSURL)
		m.life.Supervise(ctx, "tv", 3*time.Second, func(ctx context.Context) error {
			err := mpegts.Run(ctx, c.TSURL, d)
			m.mu.Lock()
			if err != nil {
				m.tsError = err.Error()
			}
			m.mu.Unlock()
			return err
		})
		m.life.End(nil)
		return
	}
	ctl := make(chan struct{})
	go func() { defer close(ctl); m.controller(ctx) }()
	m.life.Supervise(ctx, "tv", 3*time.Second, func(ctx context.Context) error { return m.session(ctx) })
	<-ctl
	if c.BiasTee && m.devIdx != nil {
		sdr.BiasTeeOff("tv", *m.devIdx)
	}
	m.mu.Lock()
	m.tun, m.statsOK, m.mode = nil, false, "idle"
	m.gen++
	m.mu.Unlock()
	m.life.End(nil)
}

func (m *Module) openTuner(ctx context.Context, center int64) (sdr.Tuner, error) {
	c := m.cfg.Get().TV
	if m.srcName == "sim" {
		s := NewSim(DefaultSimMuxes, uint64(time.Now().UnixNano()))
		s.SetCenter(center)
		s.SetPPM(m.ppm)
		return sdr.NewSimTuner(s, SampleRate, 0), nil
	}
	idx := 0
	if m.devIdx != nil {
		idx = *m.devIdx
	}
	// discard three 256 KiB USB buffers (~170 ms) after every retune
	return sdr.OpenTCPTuner(ctx, sdr.RTLTCPConfig{Device: idx, SampleRate: SampleRate, FreqHz: int(center), PPM: m.ppm,
		BiasTee: c.BiasTee, Log: func(s string) { log.Printf("tv: rtl_tcp: %s", s) }}, 3)
}

// session opens the tuner and serves capture requests until an error.
func (m *Module) session(ctx context.Context) error {
	m.mu.Lock()
	center := m.center
	if center == 0 {
		center = ChannelHz(FirstCh)
	}
	m.mu.Unlock()
	tun, err := m.openTuner(ctx, center)
	if err != nil {
		return err
	}
	defer tun.Close()
	m.mu.Lock()
	m.tun, m.tunerName, m.gains = tun, tun.TunerName(), tun.Gains()
	m.center, m.curCenter, m.skip = center, center, 0
	m.gainIdx = sdr.NearestGain(m.gains, autoStartTenths)
	m.applyGainLocked(false)
	desc := "rtl_tcp " + m.tunerName
	if m.srcName == "sim" {
		desc = "synthetic multiplexes"
	}
	m.mu.Unlock()
	m.life.SetDetail(desc + " ready")
	var cur *capReq
	defer func() {
		if cur != nil {
			cur.done <- errors.New("source stopped")
		}
		m.mu.Lock()
		m.tun = nil
		m.mu.Unlock()
	}()
	iq := sdr.NewIQStream(tun, "tv", 64<<10)
	iq.Warn = m.life.SetWarn
	iq.OnRedial = func() {
		m.mu.Lock()
		m.applyGainLocked(false)
		m.mu.Unlock()
	}
	for ctx.Err() == nil {
		if cur == nil {
			select {
			case r := <-m.reqCh:
				cur = r
				m.mu.Lock()
				if r.center != m.center {
					if err := tun.SetCenter(r.center); err != nil {
						log.Printf("tv: retune: %v", err)
					}
					m.center = r.center
					m.skip = tun.StaleBytes()
				} else if r.settle {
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
		settled := m.skip == 0
		m.mu.Unlock()
		if settled && cur != nil && len(data) > 0 {
			k := copy(cur.buf[cur.got:], data)
			cur.got += k
			if cur.got == len(cur.buf) {
				cur.done <- nil
				cur = nil
			}
		}
	}
	return nil
}

var errCanceled = errors.New("canceled")

func (m *Module) genChanged(gen uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen != gen
}

// capture returns n samples (u8 IQ) at center.
func (m *Module) capture(ctx context.Context, gen uint64, center int64, n int, settle bool) ([]byte, error) {
	r := &capReq{center: center, settle: settle, buf: make([]byte, 2*n), done: make(chan error, 1)}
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

// captureAuto captures n samples as complex, adjusting an auto gain until
// the ADC neither clips nor idles (up to 4 tries).
func (m *Module) captureAuto(ctx context.Context, gen uint64, center int64, n int) ([]complex64, float64, error) {
	x := make([]complex64, n)
	settle := false
	var clip, pow float64
	for try := range 4 {
		b, err := m.capture(ctx, gen, center, n, settle)
		if err != nil {
			return nil, 0, err
		}
		clip, pow = dsp.IQToComplex(b, x)
		m.mu.Lock()
		m.clipFrac, m.iqPow, m.statsOK = clip, pow, true
		m.mu.Unlock()
		if try == 3 || !m.autoStep(clip, dsp.DB10(pow)) {
			break
		}
		settle = true
	}
	return x, clip, nil
}

// autoStep moves the auto gain one step and reports whether it changed.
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
		m.gainIdx++
	default:
		return false
	}
	m.applyGainLocked(false)
	return true
}

func (m *Module) applyGainLocked(reset bool) {
	if reset && m.gainSet == "auto" && len(m.gains) > 0 {
		m.gainIdx = sdr.NearestGain(m.gains, autoStartTenths)
	}
	if m.tun == nil {
		return
	}
	if t, ok := sdr.GainTenths(m.gainSet, m.gains, m.gainIdx); ok {
		if err := m.tun.SetGain(t); err != nil {
			log.Printf("tv: set gain: %v", err)
		}
	}
}

func (m *Module) gainDBLocked() *float64 {
	if t, ok := sdr.GainTenths(m.gainSet, m.gains, m.gainIdx); ok && m.tun != nil {
		g := float64(t) / 10
		return &g
	}
	return nil
}

// ---- controller: idle | scan (sweep + analyse occupied) | analyze (one channel)

func (m *Module) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Module) setMode(mode string, ch int) {
	m.mu.Lock()
	m.mode, m.target = mode, ch
	m.gen++
	m.prog, m.phase, m.progCh = 0, "", 0
	m.mu.Unlock()
	m.poke()
}

func (m *Module) progress(p float64, phase string, ch int) {
	m.mu.Lock()
	m.prog, m.phase, m.progCh = math.Min(1, p), phase, ch
	m.mu.Unlock()
}

func (m *Module) controller(ctx context.Context) {
	for ctx.Err() == nil {
		m.mu.Lock()
		mode, gen, target := m.mode, m.gen, m.target
		m.mu.Unlock()
		var err error
		switch mode {
		case "scan":
			err = m.runScan(ctx, gen)
		case "analyze":
			err = m.analyzeChannel(ctx, gen, target, 0, 1)
		default:
			select {
			case <-ctx.Done():
			case <-m.wake:
			case <-time.After(time.Second):
			}
			continue
		}
		if err != nil && !errors.Is(err, errCanceled) && ctx.Err() == nil {
			log.Printf("tv: %s: %v", mode, err)
			m.life.SetWarn(mode + ": " + err.Error())
		}
		m.mu.Lock()
		if m.gen == gen {
			m.mode, m.prog, m.phase, m.progCh = "idle", 0, "", 0
			m.gen++
		}
		m.mu.Unlock()
	}
}

// runScan sweeps the band, rates every channel and analyses the occupied ones.
func (m *Module) runScan(ctx context.Context, gen uint64) error {
	centers := sweepCenters()
	m.mu.Lock()
	m.applyGainLocked(true)
	g0 := m.gainDBLocked()
	m.resetGrid()
	m.gridSeq++
	m.mu.Unlock()
	ref := 0.0
	if g0 != nil {
		ref = *g0
	}
	grid := make([]float64, gridN)
	cnt := make([]float64, gridN)
	x := make([]complex64, sweepN)
	total := float64(len(centers)) + 10*6
	for i, c := range centers {
		m.progress(float64(i)/total, "sweep", ChannelOf(c))
		var p []float64
		var g *float64
		for try := range 3 {
			b, err := m.capture(ctx, gen, c, sweepN, try > 0)
			if err != nil {
				return err
			}
			clip, pow := dsp.IQToComplex(b, x)
			m.mu.Lock()
			m.clipFrac, m.iqPow, m.statsOK = clip, pow, true
			g = m.gainDBLocked()
			m.mu.Unlock()
			p = psd(x)
			if clip <= 0.01 || !m.autoStep(clip, dsp.DB10(pow)) {
				break
			}
		}
		scale := 1.0
		if g != nil {
			scale = math.Pow(10, -(*g-ref)/10)
		}
		accumulate(grid, cnt, c, p, scale)
		m.mu.Lock()
		for j := range grid {
			if cnt[j] > 0 {
				m.grid[j] = dsp.DB10(grid[j] / cnt[j])
			}
		}
		m.gridSeq++
		m.mu.Unlock()
	}
	m.mu.Lock()
	db := append([]float64(nil), m.grid...)
	m.mu.Unlock()
	for i, v := range db {
		if math.IsNaN(v) {
			db[i] = -200
		}
	}
	rated, floor := rateChannels(db)
	var occ []int
	pw := map[int]float64{}
	m.mu.Lock()
	m.floor = floor
	for _, cs := range rated {
		st := m.chans[cs.Channel]
		if st == nil {
			st = &chanState{}
			m.chans[cs.Channel] = st
		}
		st.Scan = cs
		if !cs.Occupied {
			st.Analysis, st.Updated = nil, 0
		} else {
			occ = append(occ, cs.Channel)
			pw[cs.Channel] = cs.PowerDBFS
		}
	}
	m.mu.Unlock()
	// strongest first
	for i := 1; i < len(occ); i++ {
		for j := i; j > 0 && pw[occ[j]] > pw[occ[j-1]]; j-- {
			occ[j], occ[j-1] = occ[j-1], occ[j]
		}
	}
	base := float64(len(centers))
	total = base + float64(len(occ))*6
	for i, ch := range occ {
		if err := m.analyzeChannel(ctx, gen, ch, (base+float64(i)*6)/total, 6/total); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.lastScan = time.Now().UnixMilli()
	m.mu.Unlock()
	return nil
}

// analyzeChannel captures the three slices of ch and runs the detectors.
func (m *Module) analyzeChannel(ctx context.Context, gen uint64, ch int, p0, span float64) error {
	if ch < FirstCh || ch > 69 {
		return errors.New("channel out of range")
	}
	c := ChannelHz(ch)
	var sl []slice
	var gain *float64
	for i, off := range sliceOffsets {
		m.progress(p0+span*float64(i)/4, "analyze", ch)
		x, _, err := m.captureAuto(ctx, gen, c+int64(off), sliceSamples)
		if err != nil {
			return err
		}
		sl = append(sl, slice{OffHz: off, X: x})
	}
	m.progress(p0+span*0.8, "analyze", ch)
	m.mu.Lock()
	ppm := m.ppm
	gain = m.gainDBLocked()
	m.mu.Unlock()
	a := analyze(sl, c, ppm)
	m.mu.Lock()
	st := m.chans[ch]
	if st == nil {
		st = &chanState{Scan: ChanScan{Channel: ch, CenterHz: c}}
		m.chans[ch] = st
	}
	st.Analysis, st.Updated, st.GainDB = &a, time.Now().UnixMilli(), gain
	m.mu.Unlock()
	log.Printf("tv: ch%d %.1f MHz: %s %s %s (%s)", ch, float64(c)/1e6, a.System, a.FFT, a.GI, a.Confidence)
	return nil
}
