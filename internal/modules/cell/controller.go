package cell

import (
	"context"
	"errors"
	"fmt"
	"github.com/hugodrak/rfSuite/internal/sdr"
	"log"
	"math"
	"sort"
	"time"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// The controller goroutine runs the modes: idle (the tuner stays where it
// is; the live spectrum keeps running), scan (sweep the bands, then search
// every carrier found) and monitor (re-search one carrier ~2×/s).

func (m *Module) genChanged(gen uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen != gen
}

func (m *Module) poke() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// setMode switches the mode (bumping the command generation so running
// work stops).
func (m *Module) setMode(mode string, monitorID *string, bands []string) {
	m.mu.Lock()
	m.mode, m.monitorID = mode, monitorID
	if bands != nil {
		m.scanBands = bands
	}
	m.gen++
	m.clearScanLocked()
	m.mu.Unlock()
	m.poke()
}

func (m *Module) clearScanLocked() {
	m.scanProg, m.scanBand, m.scanFreq, m.scanPhase = 0, nil, nil, nil
}

func (m *Module) controller(ctx context.Context) {
	ls, ns := newLTESearcher(), newNRSearcher()
	cycle := 0
	for ctx.Err() == nil {
		m.mu.Lock()
		mode, gen := m.mode, m.gen
		rate := time.Duration(m.cfg.Get().Cell.RateMS) * time.Millisecond
		m.mu.Unlock()
		if rate < 200*time.Millisecond {
			rate = 500 * time.Millisecond
		}
		switch mode {
		case "scan":
			err := m.runScan(ctx, gen, ls, ns)
			if err != nil && !errors.Is(err, errCanceled) && ctx.Err() == nil {
				log.Printf("cell: scan: %v", err)
				m.life.SetWarn("scan: " + err.Error())
			}
			m.mu.Lock()
			if m.gen == gen { // finished (not replaced by another command)
				m.mode = "idle"
				m.gen++
				m.clearScanLocked()
			}
			m.mu.Unlock()
		case "monitor":
			t0 := time.Now()
			cycle++
			if err := m.monitorStep(ctx, gen, ls, ns, cycle%monitorMIB == 1); err != nil && !errors.Is(err, errCanceled) && ctx.Err() == nil {
				log.Printf("cell: monitor: %v", err)
				sdr.SleepCtx(ctx, time.Second)
			}
			if d := rate - time.Since(t0); d > 0 {
				select {
				case <-ctx.Done():
				case <-m.wake:
				case <-time.After(d):
				}
			}
		default:
			select {
			case <-ctx.Done():
			case <-m.wake:
			case <-time.After(time.Second):
			}
		}
	}
}

func (m *Module) progress(p float64, band *string, freq *int64, phase string) {
	m.mu.Lock()
	m.scanProg, m.scanBand, m.scanFreq = math.Min(1, p), band, freq
	m.scanPhase = &phase
	m.mu.Unlock()
}

// runScan sweeps the bands, detects carriers and searches them.
func (m *Module) runScan(ctx context.Context, gen uint64, ls *lteSearcher, ns *nrSearcher) error {
	m.mu.Lock()
	bands := m.scanBands
	if len(bands) == 0 {
		bands = m.bands
	}
	m.mu.Unlock()
	plans := make([]sweepPlan, len(bands))
	windows := 0
	for i, b := range bands {
		plans[i] = newSweepPlan(bandDefs[b])
		windows += len(plans[i].centers)
	}
	// progress: sweep windows count 1 each, carrier searches ~6 each
	total := float64(windows) + 6*float64(3*len(bands))
	done := 0.0
	var found []carrierDet
	est := newPSD()
	for _, p := range plans {
		band := p.band.Name
		var grid []float64
		var gain *float64
		for attempt := 0; ; attempt++ {
			grid = make([]float64, p.n)
			maxClip, maxPow := 0.0, 0.0
			m.mu.Lock()
			gain = m.gainDBLocked()
			m.mu.Unlock()
			for wi, c := range p.centers {
				f := c
				m.progress((done+float64(wi))/total, &band, &f, "sweep")
				b, err := m.capture(ctx, gen, c, sweepSamples, false)
				if err != nil {
					return err
				}
				x := make([]complex64, sweepSamples)
				clip, pow := dsp.IQToComplex(b, x)
				maxClip, maxPow = math.Max(maxClip, clip), math.Max(maxPow, pow)
				p.accumulate(grid, c, est.run(x))
			}
			// auto gain: redo the band if it clipped, raise for the next
			// band if the ADC idled
			if maxClip > 0.01 && attempt < 2 && m.autoStep(maxClip, dsp.DB10(maxPow)) {
				continue
			}
			if maxClip == 0 {
				m.autoStep(0, dsp.DB10(maxPow))
			}
			break
		}
		done += float64(len(p.centers))
		floor := percentileDB(grid, 0.05)
		dets := detectCarriers(&p, grid, floor)
		found = append(found, dets...)
		m.storeBand(p, grid, floor, gain, dets)
	}
	// search phase: strongest carriers first
	sort.SliceStable(found, func(i, j int) bool { return found[i].PowerDB > found[j].PowerDB })
	total = done + 6*float64(len(found))
	for _, d := range found {
		band := d.Band
		f := d.CenterHz
		m.progress(done/total, &band, &f, "search")
		if err := m.searchCarrier(ctx, gen, ls, ns, d, true); err != nil {
			return err
		}
		done += 6
	}
	m.mu.Lock()
	m.lastScan = time.Now().UnixMilli()
	m.mu.Unlock()
	m.slog.flush()
	return nil
}

func carrierID(band string, hz int64) string { return fmt.Sprintf("%s-%d", band, hz) }

// storeBand records a sweep and replaces the band's carrier list (keeping
// what earlier searches learned about carriers seen again).
func (m *Module) storeBand(p sweepPlan, grid []float64, floor float64, gain *float64, dets []carrierDet) {
	now := time.Now().UnixMilli()
	db := make([]float64, len(grid))
	for i, v := range grid {
		db[i] = math.Round(dsp.DB10(v)*10) / 10
	}
	fl := math.Round(floor*10) / 10
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bandscans[p.band.Name] = &BandScan{Band: p.band.Name, StartHz: p.start, StepHz: psdStepHz, DB: db, Updated: now,
		FloorDB: &fl, LoHz: p.band.SweepLo, HiHz: p.band.SweepHi, GainDB: gain}
	next := map[string]*carrier{}
	for id, c := range m.carriers {
		if c.Band != p.band.Name {
			next[id] = c
		}
	}
	for _, d := range dets {
		id := carrierID(d.Band, d.CenterHz)
		c := &carrier{ID: id, Band: d.Band, RAT: "?", CenterHz: d.CenterHz, LoHz: d.LoHz, HiHz: d.HiHz,
			BWHz: d.BWHz, PowerDB: d.PowerDB, LastSeen: now}
		if old, ok := m.carriers[id]; ok {
			c.RAT, c.SSBHz, c.GSCN = old.RAT, old.SSBHz, old.GSCN
			if c.BWHz == 0 {
				c.BWHz = old.BWHz
			}
		}
		next[id] = c
	}
	m.carriers = next
}

// nrCandidates groups the n28 GSCNs whose SSB fits in a carrier by
// capture centre (the middle of each 1.2 MHz triple), with the digital
// shift of each candidate.
type gscnCand struct {
	gscn  int
	ssref int64
	shift int64
}

func nrGroups(b bandDef, lo, hi int64) map[int64][]gscnCand {
	out := map[int64][]gscnCand{}
	if b.NRGSCNLo == 0 {
		return out
	}
	const half = 120 * 15_000 // SSB half width
	for g := b.NRGSCNLo; g <= b.NRGSCNHi; g++ {
		f := gscnFreq(g)
		if f-half < lo-50_000 || f+half > hi+50_000 {
			continue
		}
		n := (g + 1) / 3
		ctr := int64(n)*1_200_000 + 150_000
		out[ctr] = append(out[ctr], gscnCand{gscn: g, ssref: f, shift: f - ctr})
	}
	return out
}

// searchCarrier runs LTE (and, on n28 carriers without LTE, NR) search.
func (m *Module) searchCarrier(ctx context.Context, gen uint64, ls *lteSearcher, ns *nrSearcher, d carrierDet, wantMIB bool) error {
	id := carrierID(d.Band, d.CenterHz)
	if d.HiHz-d.LoHz < 1_000_000 {
		return nil // narrowband: not LTE/NR
	}
	x, _, _, err := m.captureAuto(ctx, gen, d.CenterHz+lteTuneOffset, lteCaptureLen)
	if err != nil {
		return err
	}
	dsp.Mix(x, lteTuneOffset, SampleRate)
	cells := ls.search(x, wantMIB)
	m.mu.Lock()
	ppm := m.ppm
	m.mu.Unlock()
	now := time.Now().UnixMilli()
	for _, c := range cells {
		m.upsertLTE(id, d, c, ppm, now)
	}
	if len(cells) > 0 {
		m.markCarrier(id, "LTE", 0, 0, cells[0].MIB)
		return nil
	}
	b := bandDefs[d.Band]
	if b.NRGSCNLo == 0 {
		m.markCarrier(id, "?", 0, 0, nil)
		return nil
	}
	groups := nrGroups(b, d.LoHz, d.HiHz)
	ctrs := make([]int64, 0, len(groups))
	for c := range groups {
		ctrs = append(ctrs, c)
	}
	// nearest the carrier centre first
	sort.Slice(ctrs, func(i, j int) bool { return absI64(ctrs[i]-d.CenterHz) < absI64(ctrs[j]-d.CenterHz) })
	// one SSB position per carrier: only cells at the GSCN of the
	// strongest detection are kept (the rest are sidelobes/false alarms
	// accumulated over the many GSCN hypotheses)
	type nrHit struct {
		cand gscnCand
		cell NRCell
	}
	var hits []nrHit
	var best *NRCell
	var bestCand gscnCand
	for _, ctr := range ctrs {
		f := ctr
		band := d.Band
		m.mu.Lock()
		if m.scanPhase != nil {
			m.scanFreq, m.scanBand = &f, &band
		}
		m.mu.Unlock()
		x, _, _, err := m.captureAuto(ctx, gen, ctr, nrCaptureLen)
		if err != nil {
			return err
		}
		for _, cand := range groups[ctr] {
			y := append([]complex64(nil), x...)
			dsp.Mix(y, -float64(cand.shift), SampleRate)
			for _, c := range ns.search(y) {
				hits = append(hits, nrHit{cand, c})
				if best == nil || c.SINR > best.SINR {
					cc := c
					best, bestCand = &cc, cand
				}
			}
		}
	}
	for _, h := range hits {
		if h.cand.gscn == bestCand.gscn {
			m.upsertNR(id, d, h.cand, h.cell, ppm, time.Now().UnixMilli())
		}
	}
	if best != nil {
		m.markCarrier(id, "NR", bestCand.ssref, bestCand.gscn, nil)
	} else {
		m.markCarrier(id, "?", 0, 0, nil)
	}
	return nil
}

func absI64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

func (m *Module) markCarrier(id, rat string, ssb int64, gscn int, mib *MIB) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.carriers[id]
	if !ok {
		return
	}
	c.RAT, c.Searched, c.LastSeen = rat, true, time.Now().UnixMilli()
	if ssb != 0 {
		c.SSBHz, c.GSCN = ssb, gscn
	}
	if mib != nil {
		// the MIB bandwidth is authoritative
		for _, b := range bwTable {
			for _, o := range b.occ[:1] {
				if int64(mib.BWRB)*180_000 == o {
					c.BWHz = b.nominal
				}
			}
		}
	}
}

func dB(v float64) float64 { return math.Round(dsp.DB10(v)*10) / 10 }

func (m *Module) upsertLTE(carrierID string, d carrierDet, c LTECell, ppmApplied int, now int64) {
	b := bandDefs[d.Band]
	ppm := float64(ppmApplied) - c.CFO/float64(d.CenterHz)*1e6
	id := fmt.Sprintf("LTE-%d-%d", d.CenterHz, c.PCI)
	m.mu.Lock()
	cs, ok := m.cells[id]
	if !ok {
		if len(m.cells) >= maxCells {
			m.pruneCellsLocked()
		}
		cs = &cellState{ID: id, RAT: "LTE", FirstSeen: now}
		m.cells[id] = cs
	}
	cs.PCI, cs.NID1, cs.NID2, cs.CenterHz, cs.Band, cs.CarrierID = c.PCI, c.NID1, c.NID2, d.CenterHz, d.Band, carrierID
	cs.RSRPdB, cs.SINRdB = dB(c.RSRP), dB(c.SINR)
	cs.CFOHz, cs.PPM, cs.ExtCP = math.Round(c.CFO*10)/10, math.Round(ppm*1000)/1000, c.ExtCP
	if c.MIB != nil {
		cs.MIB = c.MIB
	}
	cs.LastSeen = now
	cs.Seen++
	rsrp, sinr := cs.RSRPdB, cs.SINRdB
	m.mu.Unlock()
	e := earfcn(b, d.CenterHz)
	m.slog.observe("LTE", d.CenterHz, c.PCI, d.Band, &e, nil, operatorAt(d.Band, d.CenterHz), rsrp, sinr, now)
}

func (m *Module) upsertNR(carrierID string, d carrierDet, cand gscnCand, c NRCell, ppmApplied int, now int64) {
	ppm := float64(ppmApplied) - c.CFO/float64(cand.ssref)*1e6
	id := fmt.Sprintf("NR-%d-%d", cand.ssref, c.PCI)
	m.mu.Lock()
	cs, ok := m.cells[id]
	if !ok {
		if len(m.cells) >= maxCells {
			m.pruneCellsLocked()
		}
		cs = &cellState{ID: id, RAT: "NR", FirstSeen: now}
		m.cells[id] = cs
	}
	cs.PCI, cs.NID1, cs.NID2, cs.CenterHz, cs.Band, cs.CarrierID = c.PCI, c.NID1, c.NID2, d.CenterHz, d.Band, carrierID
	cs.RSRPdB, cs.SINRdB = dB(c.RSRP), dB(c.SINR)
	cs.CFOHz, cs.PPM = math.Round(c.CFO*10)/10, math.Round(ppm*1000)/1000
	cs.SSBHz, cs.GSCN = cand.ssref, cand.gscn
	cs.LastSeen = now
	cs.Seen++
	rsrp, sinr := cs.RSRPdB, cs.SINRdB
	m.mu.Unlock()
	a := nrarfcn(cand.ssref)
	m.slog.observe("NR", cand.ssref, c.PCI, d.Band, nil, &a, operatorAt(d.Band, d.CenterHz), rsrp, sinr, now)
}

// pruneCellsLocked drops the 10 % least recently seen cells.
func (m *Module) pruneCellsLocked() {
	all := make([]*cellState, 0, len(m.cells))
	for _, c := range m.cells {
		all = append(all, c)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].LastSeen < all[j].LastSeen })
	for _, c := range all[:len(all)/10+1] {
		delete(m.cells, c.ID)
	}
}

// monitorStep re-searches the monitored carrier once.
func (m *Module) monitorStep(ctx context.Context, gen uint64, ls *lteSearcher, ns *nrSearcher, mib bool) error {
	m.mu.Lock()
	var c *carrier
	if m.monitorID != nil {
		c = m.carriers[*m.monitorID]
	}
	ppm := m.ppm
	var cp carrier
	if c != nil {
		cp = *c
	}
	m.mu.Unlock()
	if c == nil {
		m.setMode("idle", nil, nil)
		return errors.New("monitored carrier is gone")
	}
	d := carrierDet{Band: cp.Band, CenterHz: cp.CenterHz, LoHz: cp.LoHz, HiHz: cp.HiHz, BWHz: cp.BWHz, PowerDB: cp.PowerDB}
	if cp.RAT == "NR" && cp.SSBHz != 0 {
		x, _, _, err := m.captureAuto(ctx, gen, cp.SSBHz, nrCaptureLen)
		if err != nil {
			return err
		}
		now := time.Now().UnixMilli()
		for _, cell := range ns.search(x) {
			m.upsertNR(cp.ID, d, gscnCand{gscn: cp.GSCN, ssref: cp.SSBHz}, cell, ppm, now)
		}
		m.touchCarrier(cp.ID, now)
		return nil
	}
	if cp.RAT != "LTE" {
		// not searched yet (or nothing found): run the full search
		return m.searchCarrier(ctx, gen, ls, ns, d, true)
	}
	x, _, _, err := m.captureAuto(ctx, gen, cp.CenterHz+lteTuneOffset, lteCaptureLen)
	if err != nil {
		return err
	}
	dsp.Mix(x, lteTuneOffset, SampleRate)
	now := time.Now().UnixMilli()
	cells := ls.search(x, mib)
	for _, cell := range cells {
		m.upsertLTE(cp.ID, d, cell, ppm, now)
	}
	m.touchCarrier(cp.ID, now)
	return nil
}

func (m *Module) touchCarrier(id string, now int64) {
	m.mu.Lock()
	if c, ok := m.carriers[id]; ok {
		c.LastSeen = now
	}
	m.mu.Unlock()
}
