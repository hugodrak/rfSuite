package atc

import (
	"context"
	"fmt"
	"github.com/hugodrak/rfSuite/internal/config"
	"log"
	"math"
	"path/filepath"
	"strconv"
	"time"
)

// session opens the tuner and runs the receiver until an error.
func (m *Module) session(ctx context.Context, c config.ATC) error {
	idx := 0
	if m.devIdx != nil {
		idx = *m.devIdx
	}
	m.mu.Lock()
	center, _ := m.planLocked()
	m.mu.Unlock()
	logf := func(s string) { log.Printf("atc: rtl_tcp: %s", s) }
	tun, sim, err := openTuner(ctx, m.srcName, idx, center, c.PPM, c.BiasTee, logf)
	if err != nil {
		return err
	}
	defer tun.Close()
	m.mu.Lock()
	m.tun, m.sim, m.tunerName, m.gains = tun, sim, tun.TunerName(), tun.Gains()
	m.center, m.curCenter, m.skip, m.settled = center, center, 0, true
	m.winSince = time.Now()
	m.gainIdx = nearestGain(m.gains, autoStartTenths)
	m.gainApplied, m.gainShift = 0, 0
	m.applyGainLocked(false)
	desc := "rtl_tcp"
	if m.srcName == "sim" {
		desc = "synthetic airband"
	} else if m.tunerName != "" {
		desc += " " + m.tunerName
	}
	m.detail = desc + " running"
	m.mu.Unlock()
	log.Printf("atc: %s, centre %.4f MHz", desc, float64(center)/1e6)

	var b *bank
	var bankPlan, bankMeta uint64
	ev := func(ch *chanDemod, opened bool, t int64) { m.squelchEvent(ch, opened, t) }
	defer func() {
		if b != nil {
			b.closeAll(time.Now().UnixMilli(), ev)
		}
		m.mu.Lock()
		m.tun, m.sim = nil, nil
		m.mu.Unlock()
	}()

	buf := make([]byte, 128<<10)
	have := 0
	stuckChecked := false
	var pllSeen, pllBase int64
	sessStart := time.Now()
	lastAuto, lastCap := time.Now(), time.Time{}
	quiet := 0
	anyOpen := false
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
		now := time.Now()

		m.mu.Lock()
		// scan: hop to the next window when the current one is quiet
		if m.mode == "scan" && len(m.windows) > 1 && m.settled && !anyOpen && now.Sub(m.winSince) >= scanDwellMin {
			m.winIdx = (m.winIdx + 1) % len(m.windows)
			m.planGen++
		}
		planGen, metaGen := m.planGen, m.metaGen
		var metas []chanMeta
		if b == nil || planGen != bankPlan || metaGen != bankMeta {
			var ctr int64
			ctr, metas = m.planLocked()
			m.retuneLocked(ctr)
		}
		if m.skip > 0 {
			k := min(m.skip, len(data))
			m.skip -= k
			data = data[k:]
			if m.skip == 0 {
				m.curCenter, m.settled, m.winSince = m.center, true, now
			}
		}
		curCenter, wantAudio := m.curCenter, m.hub.Active()
		capPerHz := m.capPerHz
		gainShift := m.gainShift
		m.gainShift = 0
		if gainShift != 0 {
			m.capPerHz = 0 // the spectrum floor is stale until it re-measures
			capPerHz = 0
		}
		m.mu.Unlock()
		if gainShift != 0 && b != nil {
			b.shiftGain(gainShift, now.Add(gainHold).UnixMilli())
		}

		if len(data) > 0 {
			if !stuckChecked && len(data) >= 4*stuckPeriod+2 {
				stuckChecked = true
				if isStuckPattern(data) {
					m.setWarn("warning: dongle returns a repeating 3760-byte pattern (tuner PLL not locked?) - replug it")
					log.Printf("atc: IQ stream repeats every %d bytes (stuck dongle)", stuckPeriod)
				}
			}
			m.spec.Feed(data, curCenter, IQRate)
			// (re)build the bank for the settled centre / new plan
			if metas != nil || b == nil || b.center != curCenter {
				m.mu.Lock()
				if metas == nil {
					_, metas = m.planLocked()
				}
				target := m.center
				m.mu.Unlock()
				if target == curCenter {
					nowMs := now.UnixMilli()
					if b == nil || b.center != curCenter {
						if b != nil {
							b.closeAll(nowMs, ev)
							m.rememberNoise(b)
						}
						m.mu.Lock()
						noise := copyNoise(m.noiseMem)
						m.mu.Unlock()
						b = newBank(curCenter, metas, noise)
					} else {
						m.rememberNoise(b)
						m.mu.Lock()
						noise := copyNoise(m.noiseMem)
						m.mu.Unlock()
						b.reconcile(metas, noise, nowMs, ev)
					}
					bankPlan, bankMeta = planGen, metaGen
					m.mu.Lock()
					clear(m.decoded)
					clear(m.status)
					for _, ch := range b.chans {
						m.decoded[ch.meta.ID] = true
					}
					m.mu.Unlock()
				}
			}
			if b != nil && b.center == curCenter {
				mix := b.process(data, now, capPerHz, ev)
				anyOpen = false
				nowMs := now.UnixMilli()
				for _, ch := range b.chans {
					if ch.sq.open {
						// continuous carriers (ATIS, stuck mics, spurs) don't hold the scanner
						if nowMs-ch.sq.since < scanHoldMax.Milliseconds() {
							anyOpen = true
						}
						if ch.rec != nil {
							ch.rec.write(ch.out)
						}
					}
				}
				if wantAudio {
					m.hub.Publish(b.toPCM(mix))
				}
				m.publishStatus(b, now)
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
		if gainShift != 0 {
			lastCap = now.Add(gainHold) // let the spectrum re-measure first
		}
		if now.Sub(lastCap) >= 250*time.Millisecond {
			lastCap = now
			if perBin, binHz, ok := m.spec.NoiseFloor(); ok {
				m.mu.Lock()
				if m.settled {
					m.capPerHz = perBin / 1.5 / binHz
				}
				m.mu.Unlock()
			}
		}
		if now.Sub(lastAuto) >= time.Second {
			lastAuto = now
			quiet = m.autoRange(quiet)
		}
	}
	return nil
}

func copyNoise(src map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// rememberNoise stores the channels' noise floors so they survive window
// changes (scan) and plan rebuilds.
func (m *Module) rememberNoise(b *bank) {
	m.mu.Lock()
	for _, c := range b.chans {
		if c.sq.init {
			m.noiseMem[c.meta.ID] = c.sq.noise
		}
	}
	m.mu.Unlock()
}

// publishStatus copies the bank's channel state for the API.
func (m *Module) publishStatus(b *bank, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.clipFrac, m.widePow, m.statsValid = b.clipFrac, b.widePow, true
	for _, c := range b.chans {
		op, _ := c.sq.thresholds()
		st := chanStatus{level: c.sq.level, noise: c.sq.noise, hasLevel: c.sq.hasLevel, open: c.sq.open, since: c.sq.since, effOpen: op}
		m.status[c.meta.ID] = st
		if c.sq.open {
			m.lastActive[c.meta.ID] = c.sq.last
		}
		if c.sq.init {
			m.noiseMem[c.meta.ID] = c.sq.noise
		}
	}
}

// squelchEvent runs on the DSP goroutine for every open/close.
func (m *Module) squelchEvent(c *chanDemod, opened bool, t int64) {
	m.mu.Lock()
	record, dataDir := m.record, m.dataDir
	m.mu.Unlock()
	ch := Chan{FreqHz: c.meta.FreqHz, SpacingKHz: c.meta.Spacing}
	if opened {
		if record && dataDir != "" {
			r, err := startRecording(filepath.Join(dataDir, recSubdir), time.UnixMilli(t), ch.Label(), c.meta.Name)
			if err != nil {
				log.Printf("atc: recording: %v", err)
			} else {
				c.rec = r
			}
		}
		return
	}
	dur := c.sq.last - c.sq.since
	keep := dur >= minTxMS
	var recPath *string
	if c.rec != nil {
		if p := c.rec.finish(keep); p != "" {
			recPath = &p
		}
		c.rec = nil
	}
	m.mu.Lock()
	m.lastActive[c.meta.ID] = c.sq.last
	m.mu.Unlock()
	if !keep {
		return
	}
	e := Entry{TStart: c.sq.since, TEnd: c.sq.last, DurS: math.Round(float64(dur)/100) / 10, FreqHz: c.meta.FreqHz,
		Name: c.meta.Name, PeakDBFS: math.Round(c.sq.peak*10) / 10, Recording: recPath, Label: ch.Label()}
	m.log.add(e)
}

// ---- gain ----

// autoRange steps the gain down while the ADC clips and slowly back up
// while it has headroom (gain "auto" only).
func (m *Module) autoRange(quiet int) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gainSet != "auto" || !m.statsValid || len(m.gains) == 0 {
		return 0
	}
	clip := m.clipFrac
	switch {
	case clip > clipHigh && m.gainIdx > 0:
		step := 1
		if clip > 0.05 {
			step = 3
		}
		m.gainIdx = max(0, m.gainIdx-step)
		m.applyGainLocked(false)
		return 0
	case clip < clipLow && m.widePow < widePowMax && m.gainIdx+1 < len(m.gains) && m.gains[m.gainIdx+1] <= autoMaxTenths:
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
		if absInt(g-tenths) < absInt(gains[best]-tenths) {
			best = i
		}
	}
	return best
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// currentGainTenthsLocked resolves the gain setting to a tuner step.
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
			log.Printf("atc: set gain: %v", err)
		}
		if m.gainApplied != 0 && t != m.gainApplied {
			d := float64(t-m.gainApplied) / 10
			m.gainShift += d
			clear(m.noiseMem) // floors of channels outside the bank are stale now
		}
		m.gainApplied = t
	}
}
