// Package fm implements the FM broadcast receiver: an rtl_tcp tuner
// (instant retune), native WBFM demodulation with stereo and RDS, a
// wideband spectrum, band scan with RDS names and 48 kHz PCM audio
// streamed to the browser. Source "sim" renders a synthetic band.
package fm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

const (
	// autoStartTenths is where auto-range starts; autoMaxTenths caps it.
	// FM broadcast is strong: at 100 MHz indoors the R820T saturates at
	// default gain, so auto-range only climbs while there is no clipping.
	autoStartTenths = 144
	autoMaxTenths   = 297
	clipHigh        = 0.01  // lower gain above 1 % clipped samples
	clipLow         = 0.001 // allow raising below 0.1 %
)

type tapReq struct {
	want int
	buf  []byte
	done chan struct{}
}

// ScanInfo is the "scan" object of the state.
type ScanInfo struct {
	Running  bool    `json:"running"`
	Progress float64 `json:"progress"`
	FreqHz   *int64  `json:"freq_hz"`
	Found    int     `json:"found"`
	Mode     string  `json:"mode,omitempty"` // "scan" | "seek" (additive)
}

type Module struct {
	cfg      *config.Store
	hub      *audioHub
	spec     *spectrum
	stations *stationList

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

	// radio, valid while a session is open
	tun       tuner
	tunerName string
	devIdx    *int
	freq      int64
	center    int64 // commanded
	rate      int
	curCenter int64 // applied to incoming data (after the stale bytes)
	curRate   int
	skip      int
	gen       uint64
	sweeping  bool
	muted     bool
	tap       *tapReq
	gainSet   string // "auto" | "max" | dB
	gainIdx   int
	gains     []int
	stereoOn  bool
	tauUS     int
	ppm       int

	stats      DemodStats
	rds        *rdsState
	scan       ScanInfo
	scanCancel context.CancelFunc
	scanDone   chan struct{}
	persistT   *time.Timer
	noiseChan  float64 // last channel noise power (linear), 0 = unknown
}

func New(cfg *config.Store) *Module {
	c := cfg.Get()
	m := &Module{cfg: cfg, hub: newAudioHub(), spec: newSpectrum(), stations: loadStations(c.DataDir),
		state: core.StateStopped, rds: newRDSState()}
	m.freq = initialFreq(c.FM)
	m.stereoOn, m.tauUS, m.gainSet = c.FM.Stereo, c.FM.DeemphasisUS, normGain(c.FM.Gain)
	cfg.OnChange(m.configChanged)
	return m
}

func initialFreq(c config.FM) int64 {
	if s := strings.TrimSpace(c.FreqOverride); s != "" {
		if v, err := strconv.ParseFloat(s, 64); err == nil {
			if v < 1000 { // MHz
				v *= 1e6
			}
			return clampFreq(int64(math.Round(v)))
		}
	}
	if c.FreqHz > 0 {
		return clampFreq(c.FreqHz)
	}
	return 99_300_000
}

func normGain(g string) string {
	g = strings.ToLower(strings.TrimSpace(g))
	switch g {
	case "", "auto", "agc":
		return "auto"
	case "max":
		return "max"
	}
	if v, err := strconv.ParseFloat(strings.TrimSuffix(g, "db"), 64); err == nil {
		return strconv.FormatFloat(math.Max(0, math.Min(60, v)), 'f', -1, 64)
	}
	return "auto"
}

// configChanged applies live settings (stereo, de-emphasis, gain).
// Source/device/ppm/bias-tee changes restart the module (server).
func (m *Module) configChanged(c config.Config) {
	m.mu.Lock()
	m.stereoOn, m.tauUS = c.FM.Stereo, c.FM.DeemphasisUS
	g := normGain(c.FM.Gain)
	changed := g != m.gainSet
	m.gainSet = g
	if changed {
		m.applyGainLocked(true)
	}
	m.mu.Unlock()
}

func (m *Module) source() string {
	if m.cfg.Get().FM.Source == "sim" {
		return "sim"
	}
	return "rtltcp"
}

func (m *Module) Info() core.Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	info := core.Info{ID: "fm", Name: "FM", Order: 3, State: m.state, Detail: m.detail, UsesSDR: m.source() != "sim"}
	if m.warn != "" && m.state == core.StateRunning {
		info.Detail = m.warn
	}
	if m.cancel != nil && m.runDev != "" {
		info.UsesSDR, info.Device = true, m.runDev
	} else if info.UsesSDR {
		info.Device = sdr.Normalize(string(m.cfg.Get().FM.Device))
	}
	return info
}

func (m *Module) Start(parent context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		return nil
	}
	c := m.cfg.Get().FM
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
	m.freq = initialFreq(c)
	m.stereoOn, m.tauUS, m.gainSet, m.ppm = c.Stereo, c.DeemphasisUS, normGain(c.Gain), c.PPM
	m.scan = ScanInfo{}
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

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (m *Module) run(ctx context.Context, done chan struct{}, c config.FM) {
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
		log.Printf("fm: %s - restarting", msg)
		m.setDetail("error: " + msg + " - restarting")
		sleepCtx(ctx, 3*time.Second)
	}
	if c.BiasTee && m.devIdx != nil && c.Source != "sim" {
		bctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := sdr.DisableBiasTee(bctx, *m.devIdx); err != nil {
			log.Printf("fm: bias-tee off failed: %v", err)
		}
		cancel()
	}
	m.mu.Lock()
	m.state, m.detail, m.warn = core.StateStopped, "", ""
	m.cancel, m.tun = nil, nil
	if m.scanCancel != nil {
		m.scanCancel()
	}
	m.scan.Running = false
	m.stats = DemodStats{}
	m.mu.Unlock()
}

// session opens the tuner and runs the demodulator until an error.
func (m *Module) session(ctx context.Context, c config.FM) error {
	idx := 0
	if m.devIdx != nil {
		idx = *m.devIdx
	}
	m.mu.Lock()
	center := m.freq - TuneOffset
	m.mu.Unlock()
	logf := func(s string) { log.Printf("fm: rtl_tcp: %s", s) }
	tun, err := openTuner(ctx, m.srcName, idx, IQRate, center, c.PPM, c.BiasTee, logf)
	if err != nil {
		return err
	}
	defer tun.Close()
	d := NewDemod(m.tauUS)
	m.mu.Lock()
	m.tun, m.tunerName, m.gains = tun, tun.TunerName(), tun.Gains()
	m.center, m.rate, m.curCenter, m.curRate = center, IQRate, center, IQRate
	m.skip, m.gen = 0, m.gen+1
	m.gainIdx = nearestGain(m.gains, autoStartTenths)
	m.applyGainLocked(false)
	m.rds = d.RDS
	if m.freq-TuneOffset != center { // tuned while the tuner was opening
		center = m.freq - TuneOffset
		_ = m.tun.SetCenter(center)
		m.center, m.curCenter = center, center
	}
	gen := m.gen
	tau := m.tauUS
	desc := "rtl_tcp"
	if m.srcName == "sim" {
		desc = "synthetic band"
	} else if m.tunerName != "" {
		desc += " " + m.tunerName
	}
	m.detail = desc + " running"
	m.mu.Unlock()
	log.Printf("fm: %s, %.1f MHz", desc, float64(center+TuneOffset)/1e6)
	defer func() {
		m.mu.Lock()
		m.tun = nil
		if m.tap != nil {
			m.tap = nil
		}
		m.mu.Unlock()
	}()

	buf := make([]byte, 64<<10)
	have := 0
	stuckChecked := false
	var pllSeen, pllBase int64
	sessStart := time.Now()
	lastAuto := time.Now()
	quiet := 0
	for ctx.Err() == nil {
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
			if m.skip == 0 {
				m.curCenter, m.curRate = m.center, m.rate
			}
		}
		if m.tap != nil && m.skip == 0 && len(data) > 0 {
			t := m.tap
			take := min(t.want-len(t.buf), len(data))
			t.buf = append(t.buf, data[:take]...)
			if len(t.buf) >= t.want {
				close(t.done)
				m.tap = nil
			}
		}
		curGen, sweeping, muted := m.gen, m.sweeping, m.muted
		curCenter, curRate := m.curCenter, m.curRate
		stereo, newTau := m.stereoOn, m.tauUS
		m.mu.Unlock()

		if len(data) > 0 {
			if !stuckChecked && len(data) >= 4*stuckPeriod+2 {
				stuckChecked = true
				if isStuckPattern(data) {
					m.setWarn("warning: dongle returns a repeating 3760-byte pattern (tuner PLL not locked?) - replug it")
					log.Printf("fm: IQ stream repeats every %d bytes (stuck dongle)", stuckPeriod)
				}
			}
			m.spec.feed(data, curCenter, curRate)
			if !sweeping && curRate == IQRate {
				if curGen != gen {
					d.Reset()
					gen = curGen
				}
				if newTau != tau {
					d.SetDeemphasis(newTau)
					tau = newTau
				}
				d.SetStereo(stereo)
				wantAudio := m.hub.active() && !muted
				pcm := d.Process(data, wantAudio)
				if wantAudio {
					m.hub.publish(pcm)
				}
				st := d.Stats()
				m.mu.Lock()
				m.stats = st
				m.mu.Unlock()
			}
		}
		// keep the odd byte for the next read
		if n > even {
			buf[0] = buf[even]
			have = 1
		} else {
			have = 0
		}

		if tc, ok := tun.(*tcpTuner); ok {
			// librtlsdr prints one "PLL not locked" while opening the
			// device (benign); only later ones indicate trouble
			if time.Since(sessStart) < 3*time.Second {
				pllSeen = tc.c.PLLErrors()
				pllBase = pllSeen
			} else if p := tc.c.PLLErrors(); p > pllSeen {
				pllSeen = p
				m.setWarn(fmt.Sprintf("warning: tuner reports PLL not locked (%d times) - check the dongle", p-pllBase))
			}
		}
		if time.Since(lastAuto) >= time.Second {
			lastAuto = time.Now()
			quiet = m.autoRange(quiet)
		}
	}
	return nil
}

func (m *Module) setWarn(s string) {
	m.mu.Lock()
	m.warn = s
	m.mu.Unlock()
}

// autoRange steps the gain down while clipping and slowly back up while
// the ADC has headroom (gain "auto" only, not during scans).
func (m *Module) autoRange(quiet int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gainSet != "auto" || m.scan.Running || !m.stats.Valid || len(m.gains) == 0 {
		return 0
	}
	clip := m.stats.ClipFrac
	switch {
	case clip > clipHigh && m.gainIdx > 0:
		// big overload: jump down faster
		step := 1
		if clip > 0.05 {
			step = 3
		}
		m.gainIdx = max(0, m.gainIdx-step)
		m.applyGainLocked(false)
		return 0
	case clip < clipLow && m.stats.WidePow < 0.03 && m.gainIdx+1 < len(m.gains) && m.gains[m.gainIdx+1] <= autoMaxTenths:
		if quiet++; quiet >= 5 {
			m.gainIdx++
			m.applyGainLocked(false)
			return 0
		}
		return quiet
	}
	return 0
}

func nearestGain(gains []int, tenths int) int {
	best := 0
	for i, g := range gains {
		if abs(g-tenths) < abs(gains[best]-tenths) {
			best = i
		}
	}
	return best
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// currentGainTenths resolves the gain setting to a tuner step.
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
			log.Printf("fm: set gain: %v", err)
		}
	}
}

// retuneLocked commands a new centre/rate; incoming bytes are discarded
// until the tuner's stale buffers have passed.
func (m *Module) retuneLocked(center int64, rate int) error {
	if m.tun == nil {
		return errors.New("fm receiver is not running")
	}
	rateChange := rate != m.rate
	if rateChange {
		if err := m.tun.SetRate(rate); err != nil {
			return err
		}
	}
	if err := m.tun.SetCenter(center); err != nil {
		return err
	}
	m.center, m.rate = center, rate
	m.skip = m.tun.StaleBytes(rate)
	if rateChange { // the resampler reconfigures: drop more
		m.skip *= 2
	}
	// meters/RDS describe the old station until new data arrives
	m.stats = DemodStats{}
	m.rds.reset()
	if m.skip == 0 {
		m.curCenter, m.curRate = center, rate
	}
	m.gen++
	return nil
}

// tune sets the station frequency (clamped/snapped). persist stores it as
// the last tuned frequency.
func (m *Module) tune(f int64, persist bool) error {
	f = clampFreq(f)
	m.mu.Lock()
	m.freq = f
	var err error
	if m.tun != nil {
		err = m.retuneLocked(f-TuneOffset, IQRate)
	}
	m.mu.Unlock()
	if persist {
		m.persistFreq(f)
	}
	return err
}

func (m *Module) persistFreq(f int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.persistT != nil {
		m.persistT.Stop()
	}
	m.persistT = time.AfterFunc(time.Second, func() {
		if err := m.cfg.Update(func(c *config.Config) { c.FM.FreqHz, c.FM.FreqOverride = f, "" }); err != nil {
			log.Printf("fm: save freq: %v", err)
		}
	})
}

// capture retunes and collects n bytes of IQ.
func (m *Module) capture(ctx context.Context, center int64, rate, n int) ([]byte, error) {
	m.mu.Lock()
	if err := m.retuneLocked(center, rate); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	req := &tapReq{want: n, buf: make([]byte, 0, n), done: make(chan struct{})}
	m.tap = req
	m.mu.Unlock()
	select {
	case <-req.done:
		return req.buf, nil
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	m.mu.Lock()
	if m.tap == req {
		m.tap = nil
	}
	m.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, errors.New("capture timed out")
}

// ---- scan / seek ----

func (m *Module) startScan(mode string, dir int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel == nil || m.tun == nil {
		return errors.New("fm receiver is not running")
	}
	if m.scan.Running {
		return nil
	}
	ctx, cancel := context.WithCancel(m.runCtx)
	done := make(chan struct{})
	m.scanCancel, m.scanDone = cancel, done
	m.scan = ScanInfo{Running: true, Mode: mode}
	go func() {
		defer close(done)
		if mode == "seek" {
			m.seekRun(ctx, dir)
		} else {
			m.scanRun(ctx)
		}
	}()
	return nil
}

// cancelScan stops a running scan/seek and waits until it has restored
// the previous frequency.
func (m *Module) cancelScan() {
	m.mu.Lock()
	c, done := m.scanCancel, m.scanDone
	m.mu.Unlock()
	if c != nil {
		c()
		select {
		case <-done:
		case <-time.After(6 * time.Second):
		}
	}
}

func (m *Module) setScan(fn func(s *ScanInfo)) {
	m.mu.Lock()
	fn(&m.scan)
	m.mu.Unlock()
}

const scanCaptureBytes = 2 * ScanRate * 40 / 1000 // 40 ms per window

// sweepWindow captures and measures one sweep window.
func (m *Module) sweepWindow(ctx context.Context, c int64, f *fft, win, re, im []float32) ([]scanPoint, []float64, error) {
	iq, err := m.capture(ctx, c, ScanRate, scanCaptureBytes)
	if err != nil {
		return nil, nil, err
	}
	pts, bins := measureWindow(iq, c, ScanRate, f, win, re, im)
	return pts, bins, nil
}

func (m *Module) scanRun(ctx context.Context) {
	m.mu.Lock()
	prev := m.freq
	m.muted, m.sweeping = true, true
	m.mu.Unlock()
	t0 := time.Now()
	defer m.endScan(ctx, prev, true)

	f, win := newFFT(scanFFTN), hann(scanFFTN)
	re, im := make([]float32, scanFFTN), make([]float32, scanFFTN)
	centers := sweepCenters()
	var pts []scanPoint
	var bins []float64
	if _, err := m.capture(ctx, centers[0], ScanRate, scanCaptureBytes); err != nil { // settle after the rate switch
		log.Printf("fm: scan aborted: %v", err)
		return
	}
	for i, c := range centers {
		p, b, err := m.sweepWindow(ctx, c, f, win, re, im)
		if err != nil {
			log.Printf("fm: scan aborted: %v", err)
			return
		}
		pts, bins = append(pts, p...), append(bins, b...)
		fc := c + scanOffMax
		m.setScan(func(s *ScanInfo) { s.Progress = 0.25 * float64(i+1) / float64(len(centers)); s.FreqHz = &fc })
	}
	noise := noiseFloorChan(bins, ScanRate)
	peaks := findPeaks(pts, noise, scanThreshD)
	log.Printf("fm: sweep %d windows in %v: noise %.1f dBFS/160kHz, %d carriers", len(centers), time.Since(t0).Round(time.Millisecond), db10(noise), len(peaks))
	m.mu.Lock()
	m.sweeping = false
	m.mu.Unlock()

	var found []Station
	for j, p := range peaks {
		if ctx.Err() != nil {
			return
		}
		fq := p.FreqHz
		m.setScan(func(s *ScanInfo) { s.FreqHz = &fq })
		_ = m.tune(fq, false)
		st, ok := m.dwell(ctx, fq, p.DB()-db10(noise))
		if !ok {
			return
		}
		found = append(found, st)
		m.setScan(func(s *ScanInfo) { s.Progress = 0.25 + 0.75*float64(j+1)/float64(len(peaks)); s.Found = len(found) })
	}
	if err := m.stations.replace(found); err != nil {
		log.Printf("fm: save stations: %v", err)
	}
	log.Printf("fm: scan done in %v: %d stations", time.Since(t0).Round(time.Second), len(found))
}

// dwell waits on a station until RDS PS/PI arrive (max 3.5 s, 5 s while
// RDS is synced but the PS is incomplete).
func (m *Module) dwell(ctx context.Context, f int64, snrSweep float64) (Station, bool) {
	t0 := time.Now()
	var st Station
	for {
		select {
		case <-ctx.Done():
			return st, false
		case <-time.After(100 * time.Millisecond):
		}
		m.mu.Lock()
		r := m.rds.info()
		stats := m.stats
		m.mu.Unlock()
		el := time.Since(t0)
		gotRDS := r.PS != "" && r.PI != nil
		// no RDS sync after 2 s: likely no RDS
		if (gotRDS && el > 1500*time.Millisecond) || el > 5*time.Second || (el > 3500*time.Millisecond && !r.Synced) ||
			(el > 2*time.Second && !r.Synced && r.PI == nil) {
			st = Station{FreqHz: f, PS: strings.TrimSpace(r.PS), PI: r.PI, PTYText: r.PTYText, RT: r.RT,
				Stereo: stats.Stereo, LastSeen: time.Now().UnixMilli()}
			if !r.Synced && r.PI == nil {
				st.PTYText = ""
			}
			if stats.Valid {
				st.RSSIDBFS = round1p(db10(stats.ChanPow))
			}
			st.SNRDB = round1p(snrSweep)
			return st, true
		}
	}
}

func (m *Module) endScan(ctx context.Context, prev int64, restore bool) {
	m.mu.Lock()
	m.sweeping, m.muted = false, false
	if restore {
		m.freq = prev
		if m.tun != nil {
			_ = m.retuneLocked(prev-TuneOffset, IQRate)
		}
	}
	m.scan.Running, m.scan.FreqHz = false, nil
	if m.scan.Progress > 0 && ctx.Err() == nil {
		m.scan.Progress = 1
	}
	m.scanCancel = nil
	m.mu.Unlock()
}

// seekRun sweeps from the current frequency in dir and tunes to the
// first carrier found (wrapping at the band edge).
func (m *Module) seekRun(ctx context.Context, dir int) {
	m.mu.Lock()
	cur := m.freq
	m.muted, m.sweeping = true, true
	m.mu.Unlock()
	target := int64(0)
	defer func() {
		if target != 0 {
			m.endScan(ctx, target, true)
			m.persistFreq(target)
		} else {
			m.endScan(ctx, cur, true)
		}
	}()
	f, win := newFFT(scanFFTN), hann(scanFFTN)
	re, im := make([]float32, scanFFTN), make([]float32, scanFFTN)
	span := int64(BandMaxHz - BandMinHz + gridHz)
	dist := func(fq int64) int64 { return ((fq-cur)*int64(dir)%span + span) % span }
	var pts []scanPoint
	var bins []float64
	covered := map[int64]bool{}
	// first window starts just beyond cur
	pos := cur + int64(dir)*gridHz
	if _, err := m.capture(ctx, cur-TuneOffset, ScanRate, scanCaptureBytes); err != nil { // settle after the rate switch
		return
	}
	for k := 0; k < 30; k++ {
		var c int64
		if dir > 0 {
			if pos > BandMaxHz {
				pos = BandMinHz
			}
			c = pos - scanOffMin
		} else {
			if pos < BandMinHz {
				pos = BandMaxHz
			}
			c = pos - scanOffMax + gridHz
		}
		p, b, err := m.sweepWindow(ctx, c, f, win, re, im)
		if err != nil {
			return
		}
		for _, q := range p {
			covered[q.FreqHz] = true
		}
		pts, bins = append(pts, p...), append(bins, b...)
		pos += int64(dir) * scanStep
		m.setScan(func(s *ScanInfo) { s.Progress = float64(k+1) / 26; fc := c + scanOffMin; s.FreqHz = &fc })
		noise := noiseFloorChan(bins, ScanRate)
		best := int64(-1)
		for _, pk := range findPeaks(append([]scanPoint(nil), pts...), noise, scanThreshD) {
			// both neighbours must have been measured (not a window edge)
			if pk.FreqHz == cur || !covered[pk.FreqHz+gridHz] && pk.FreqHz+gridHz <= BandMaxHz || !covered[pk.FreqHz-gridHz] && pk.FreqHz-gridHz >= BandMinHz {
				continue
			}
			if best < 0 || dist(pk.FreqHz) < dist(best) {
				best = pk.FreqHz
			}
		}
		if best > 0 {
			target = best
			log.Printf("fm: seek %+d -> %.1f MHz", dir, float64(best)/1e6)
			return
		}
	}
}

// ---- state ----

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
	SignalDBFS     *float64 `json:"signal_dbfs"`
	NoiseDBFS      *float64 `json:"noise_dbfs"`
	SamplesDropped *uint64  `json:"samples_dropped,omitempty"`
	// additive
	IQDBFS         *float64 `json:"iq_dbfs"`         // whole-band IQ power
	AudioListeners int      `json:"audio_listeners"` // connected /api/fm/audio clients
	AudioDropped   uint64   `json:"audio_dropped"`   // chunks dropped for slow listeners
}

// State is GET /api/fm/state and each /api/fm/stream event.
type State struct {
	Now           int64        `json:"now"`
	State         core.State   `json:"state"`
	Detail        string       `json:"detail"`
	FreqHz        int64        `json:"freq_hz"`
	GainDB        *float64     `json:"gain_db"`
	Stereo        bool         `json:"stereo"`
	StereoEnabled bool         `json:"stereo_enabled"`
	PilotDB       *float64     `json:"pilot_db"`
	RSSIDBFS      *float64     `json:"rssi_dbfs"`
	SNRDB         *float64     `json:"snr_db"`
	ClipPct       *float64     `json:"clip_pct"`
	RDS           RDSInfo      `json:"rds"`
	Scan          ScanInfo     `json:"scan"`
	Receiver      ReceiverInfo `json:"receiver"`
	// additive
	Gain        string   `json:"gain"`         // gain setting: "auto" | "max" | dB
	PilotSNRDB  *float64 `json:"pilot_snr_db"` // pilot vs noise in the PLL bandwidth
	StereoBlend *float64 `json:"stereo_blend"` // 0 = mono .. 1 = full separation
	Muted       bool     `json:"muted"`        // audio muted (scan/seek)
}

func round1p(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	r := math.Round(v*10) / 10
	return &r
}

func (m *Module) snapshot() State {
	info := m.Info()
	m.mu.Lock()
	defer m.mu.Unlock()
	s := State{Now: time.Now().UnixMilli(), State: info.State, Detail: info.Detail, FreqHz: m.freq,
		StereoEnabled: m.stereoOn, Scan: m.scan, Gain: m.gainSet, Muted: m.muted}
	s.RDS = m.rds.info()
	running := m.cancel != nil && m.tun != nil
	ri := ReceiverInfo{Source: m.source(), AudioListeners: m.hub.Listeners(), AudioDropped: m.hub.Dropped()}
	if m.cancel != nil {
		ri.Source = m.srcName
		ri.UptimeS = math.Round(time.Since(m.started).Seconds()*10) / 10
	}
	ri.PPM = m.ppm
	if running {
		ri.DeviceIndex, ri.Tuner = m.devIdx, m.tunerName
		ri.CenterHz, ri.SampleRate = m.curCenter, m.curRate
		if t, ok := m.currentGainTenthsLocked(); ok {
			g := float64(t) / 10
			s.GainDB, ri.GainDB = &g, &g
		}
	}
	st := m.stats
	if running && st.Valid {
		rssi := db10(st.ChanPow)
		s.RSSIDBFS, ri.SignalDBFS = round1p(rssi), round1p(rssi)
		ri.IQDBFS = round1p(db10(st.WidePow))
		s.ClipPct = round1p(st.ClipFrac * 100)
		if st.ClipFrac > 0 && st.ClipFrac < 0.001 {
			v := math.Round(st.ClipFrac*1e5) / 1e3
			s.ClipPct = &v
		}
		s.Stereo = st.Stereo
		if st.PilotAmp > 0.005 {
			s.PilotDB = round1p(20 * math.Log10(st.PilotAmp))
		}
		s.PilotSNRDB = round1p(st.PilotSNR)
		s.StereoBlend = round1p(st.Blend)
		if !m.sweeping {
			if perBin, binHz, ok := m.spec.noiseFloor(); ok {
				m.noiseChan = perBin / 1.5 * (2 * 118_000 / binHz)
			}
		}
		if m.noiseChan > 0 {
			nf := db10(m.noiseChan)
			ri.NoiseDBFS = round1p(nf)
			s.SNRDB = round1p(rssi - nf)
		}
	}
	if !running {
		s.RDS = RDSInfo{AF: []int64{}}
	}
	s.Receiver = ri
	return s
}

// ---- HTTP ----

func readJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 1<<14)).Decode(v)
}

func (m *Module) Mount(mux *http.ServeMux, p string) {
	mux.HandleFunc("GET "+p+"state", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("GET "+p+"stream", func(w http.ResponseWriter, r *http.Request) {
		iv := time.Duration(m.cfg.Get().FM.RateMS) * time.Millisecond
		if iv < 100*time.Millisecond {
			iv = 200 * time.Millisecond
		}
		core.ServeSSE(w, r, iv, func() any { return m.snapshot() })
	})
	mux.HandleFunc("GET "+p+"spectrum", func(w http.ResponseWriter, r *http.Request) {
		core.ServeSSE(w, r, time.Second/specRateHz, func() any { return m.spec.frame() })
	})
	mux.HandleFunc("GET "+p+"audio", func(w http.ResponseWriter, r *http.Request) {
		m.hub.serve(w, r, nil)
	})
	mux.HandleFunc("GET "+p+"stations", func(w http.ResponseWriter, r *http.Request) {
		core.WriteJSON(w, m.stations.get())
	})
	mux.HandleFunc("POST "+p+"tune", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			FreqHz *float64 `json:"freq_hz"`
		}
		if err := readJSON(r, &req); err != nil || req.FreqHz == nil {
			http.Error(w, "want {\"freq_hz\": N}", http.StatusBadRequest)
			return
		}
		m.cancelScan()
		_ = m.tune(int64(math.Round(*req.FreqHz)), true)
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"step", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			DeltaHz float64 `json:"delta_hz"`
		}
		if err := readJSON(r, &req); err != nil {
			http.Error(w, "want {\"delta_hz\": N}", http.StatusBadRequest)
			return
		}
		m.cancelScan()
		m.mu.Lock()
		f := m.freq + int64(math.Round(req.DeltaHz))
		m.mu.Unlock()
		_ = m.tune(f, true)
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
		g := normGain(raw)
		if g == "auto" && !strings.EqualFold(raw, "auto") && raw != "" && !strings.EqualFold(raw, "agc") {
			http.Error(w, "bad gain "+raw, http.StatusBadRequest)
			return
		}
		if err := m.cfg.Update(func(c *config.Config) { c.FM.Gain = g }); err != nil {
			log.Printf("fm: save gain: %v", err)
		}
		m.mu.Lock() // configChanged already applied it; re-apply in case it was equal
		m.gainSet = g
		m.applyGainLocked(false)
		m.mu.Unlock()
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"stereo", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := readJSON(r, &req); err != nil || req.Enabled == nil {
			http.Error(w, "want {\"enabled\": bool}", http.StatusBadRequest)
			return
		}
		on := *req.Enabled
		if err := m.cfg.Update(func(c *config.Config) { c.FM.Stereo = on }); err != nil {
			log.Printf("fm: save stereo: %v", err)
		}
		m.mu.Lock()
		m.stereoOn = on
		m.mu.Unlock()
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"scan", func(w http.ResponseWriter, r *http.Request) {
		if err := m.startScan("scan", 0); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("DELETE "+p+"scan", func(w http.ResponseWriter, r *http.Request) {
		m.cancelScan()
		core.WriteJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST "+p+"seek", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Dir int `json:"dir"`
		}
		_ = readJSON(r, &req)
		dir := 1
		if req.Dir < 0 {
			dir = -1
		}
		if err := m.startScan("seek", dir); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		core.WriteJSON(w, m.snapshot())
	})
}
