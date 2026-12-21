package atc

import (
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// AM channel demodulation. The tuner delivers u8 IQ at IQRate; each
// decoded channel is mixed to baseband, decimated in two stages
// (IQRate -> 96 kS/s -> 16 kS/s, the second stage being the channel
// filter: ±3.5 kHz for 8.33 kHz channels, ±7.5 kHz for 25 kHz channels),
// envelope-detected, normalised by its own carrier (carrier AGC, removes
// DC), voice band-passed (300–3000 Hz) and level-AGC'd. The channel mix is
// interpolated to 48 kHz once for all channels.

const (
	IQRate    = 2_400_000
	midRate   = 96_000
	ChanRate  = 16_000
	AudioRate = 48_000
	dec1      = IQRate / midRate   // 25
	dec2      = midRate / ChanRate // 6
	interpL   = AudioRate / ChanRate
	blockLen  = ChanRate / 100 // 10 ms squelch blocks
	// usableFrac is the half-width of the usable tuner window as a
	// fraction of the sample rate (the RTL2832 anti-alias filter rolls off
	// near ±fs/2); dcGuard keeps channels away from the DC spike.
	usableFrac = 0.42
	dcGuard    = 15_000
	// parallelMin channels and more are demodulated on several cores
	parallelMin = 6
)

var (
	taps1      = dsp.KaiserLowpass(dsp.KaiserTaps(70, 80_000, IQRate), 48_000, IQRate, 70)
	taps833    = dsp.KaiserLowpass(dsp.KaiserTaps(60, 1_600, midRate), 3_600, midRate, 60)
	taps25     = dsp.KaiserLowpass(dsp.KaiserTaps(60, 2_000, midRate), 7_500, midRate, 60)
	tapsInterp = dsp.KaiserLowpass(dsp.KaiserTaps(60, 9_000, AudioRate), 8_000, AudioRate, 60) // flat to 3.5 kHz, images (>12.5 kHz) -60 dB
)

// chanMeta is the per-channel configuration the bank needs.
type chanMeta struct {
	ID       string
	FreqHz   int64
	Spacing  float64
	Name     string
	Priority bool
	Muted    bool
	Manual   *float64 // effective manual squelch (channel or global), nil = auto
}

// chanDemod demodulates one channel.
type chanDemod struct {
	meta chanMeta
	off  float64 // carrier offset from the tuner centre (Hz)

	oscR, oscI   float64 // mixer oscillator
	stR, stI     float64 // per-sample rotation
	s1i, s1q     *dsp.FIRDecim
	s2i, s2q     *dsp.FIRDecim
	m1i, m1q     []float32
	bi, bq       []float32
	halfBW       float64
	car          float32 // carrier (mean envelope)
	aCar         float32
	hp1, hp2     dsp.Biquad
	lp1, lp2     dsp.Biquad
	agcEnv, agcG float32
	gate         float32
	out          []float32 // gated audio of the last chunk (ChanRate)
	pre          []float32 // test tap: band-passed audio before AGC/gate
	keepPre      bool

	blkPow  float64
	blkN    int
	levelSm float64 // smoothed block power (linear)
	sq      squelch

	rec recording // open recording, or nil
	evs []sqEvent // squelch transitions of the last chunk
}

type sqEvent struct {
	open bool
	t    int64
}

func newChanDemod(meta chanMeta, center int64) *chanDemod {
	c := &chanDemod{meta: meta}
	taps2 := taps25
	c.halfBW = 7500
	if meta.Spacing == Spacing833 {
		taps2, c.halfBW = taps833, 3500
	}
	c.s1i, c.s1q = dsp.NewFIRDecim(taps1, dec1), dsp.NewFIRDecim(taps1, dec1)
	c.s2i, c.s2q = dsp.NewFIRDecim(taps2, dec2), dsp.NewFIRDecim(taps2, dec2)
	c.setCenter(center)
	c.aCar = float32(1 - math.Exp(-1/(ChanRate*0.02)))
	const q1, q2 = 0.5412, 1.3066 // 4th-order Butterworth sections
	c.hp1, c.hp2 = dsp.NewHighpass(300, ChanRate, q1), dsp.NewHighpass(300, ChanRate, q2)
	c.lp1, c.lp2 = dsp.NewLowpass(3000, ChanRate, q1), dsp.NewLowpass(3000, ChanRate, q2)
	c.agcG = 1
	c.sq.manual = meta.Manual
	return c
}

func (c *chanDemod) setCenter(center int64) {
	c.off = float64(c.meta.FreqHz - center)
	w := -2 * math.Pi * c.off / IQRate
	c.stR, c.stI = math.Cos(w), math.Sin(w)
	c.oscR, c.oscI = 1, 0
}

// noiseBW is the channel's equivalent noise bandwidth (Hz).
func (c *chanDemod) noiseBW() float64 { return 2 * c.halfBW }

// process demodulates one chunk of baseband IQ (float, IQRate) and fills
// c.out with gated audio at ChanRate. tStart is the wall time (ms) of the
// first sample; cap the wideband noise floor in this channel (dBFS, NaN
// if unknown). Squelch transitions are queued in c.evs.
func (c *chanDemod) process(xi, xq []float32, mi, mq []float32, tStart int64, cap float64) {
	n := len(xi)
	or, oi, sr, si := c.oscR, c.oscI, c.stR, c.stI
	for k := range n {
		x, y := xi[k], xq[k]
		fr, fi := float32(or), float32(oi)
		mi[k] = x*fr - y*fi
		mq[k] = x*fi + y*fr
		or, oi = or*sr-oi*si, or*si+oi*sr
	}
	g := 1 / math.Sqrt(or*or+oi*oi)
	c.oscR, c.oscI = or*g, oi*g
	c.m1i = c.s1i.Process(mi[:n], c.m1i[:0])
	c.m1q = c.s1q.Process(mq[:n], c.m1q[:0])
	c.bi = c.s2i.Process(c.m1i, c.bi[:0])
	c.bq = c.s2q.Process(c.m1q, c.bq[:0])

	m := min(len(c.bi), len(c.bq))
	c.out = dsp.Grow(c.out, m)
	if c.keepPre {
		c.pre = dsp.Grow(c.pre, m)
	}
	const (
		agcTarget = 0.3
		agcAtk    = 1 - 0.9969 // ~20 ms at 16 kHz
		agcRel    = 1 - 0.99980
		gateStep  = 1.0 / (0.005 * ChanRate) // 5 ms fade
	)
	for k := range m {
		i, q := c.bi[k], c.bq[k]
		p := i*i + q*q
		env := float32(math.Sqrt(float64(p)))
		c.car += c.aCar * (env - c.car)
		x := (env - c.car) / max(c.car, 1e-6)
		x = c.lp2.Step(c.lp1.Step(c.hp2.Step(c.hp1.Step(x))))
		if c.keepPre {
			c.pre[k] = x
		}
		ax := x
		if ax < 0 {
			ax = -ax
		}
		if ax > c.agcEnv {
			c.agcEnv += agcAtk * (ax - c.agcEnv)
		} else {
			c.agcEnv += agcRel * (ax - c.agcEnv)
		}
		if c.sq.open {
			c.agcG = min(8, max(0.5, agcTarget/max(c.agcEnv, 1e-4)))
			c.gate = min(1, c.gate+gateStep)
		} else {
			c.gate = max(0, c.gate-gateStep)
		}
		c.out[k] = x * c.agcG * c.gate

		c.blkPow += float64(p)
		if c.blkN++; c.blkN == blockLen {
			bp := c.blkPow / blockLen
			if c.levelSm == 0 {
				c.levelSm = bp
			} else {
				c.levelSm += 0.3 * (bp - c.levelSm)
			}
			c.blkPow, c.blkN = 0, 0
			t := tStart + int64(k)*1000/ChanRate
			if o, cl := c.sq.step(dsp.DB10(c.levelSm), cap, 0.01, t); o || cl {
				c.evs = append(c.evs, sqEvent{open: o, t: t})
			}
		}
	}
}

// bank decodes a set of channels inside one tuner window and mixes their
// audio.
type bank struct {
	center int64
	chans  []*chanDemod
	xi, xq []float32      // DC-removed float IQ
	scr    [][2][]float32 // mixer scratch per worker
	dcI    float32
	dcQ    float32
	mix    []float32
	interp *dsp.Interp
	up     []float32
	pcm    []int16

	total int64 // IQ samples processed (keeps new channels' decimators in phase)

	// stats of the last chunk
	clipFrac float64
	widePow  float64
	statInit bool
}

func newBank(center int64, metas []chanMeta, noise map[string]float64) *bank {
	b := &bank{center: center, interp: dsp.NewInterp(tapsInterp, interpL)}
	for _, mt := range metas {
		c := newChanDemod(mt, center)
		if nz, ok := noise[mt.ID]; ok {
			c.sq.noise, c.sq.init = nz, true
		}
		b.chans = append(b.chans, c)
	}
	return b
}

// reconcile switches the bank to a new channel set at the same centre:
// kept channels keep their filter/squelch state, removed ones are
// force-closed (ev) and new ones start in decimation phase with the rest
// so every channel yields the same number of audio samples per chunk.
func (b *bank) reconcile(metas []chanMeta, noise map[string]float64, now int64, ev func(c *chanDemod, opened bool, t int64)) {
	want := map[string]chanMeta{}
	for _, mt := range metas {
		want[mt.ID] = mt
	}
	kept := b.chans[:0:0]
	have := map[string]bool{}
	for _, c := range b.chans {
		mt, ok := want[c.meta.ID]
		if ok && mt.FreqHz == c.meta.FreqHz && mt.Spacing == c.meta.Spacing {
			kept = append(kept, c)
			have[c.meta.ID] = true
			continue
		}
		if c.sq.forceClose() {
			ev(c, false, now)
		}
	}
	phase := int(b.total % (dec1 * dec2))
	var zeros []float32
	for _, mt := range metas {
		if have[mt.ID] {
			continue
		}
		c := newChanDemod(mt, b.center)
		if nz, ok := noise[mt.ID]; ok {
			c.sq.noise, c.sq.init = nz, true
		}
		if phase > 0 {
			if zeros == nil {
				zeros = make([]float32, phase)
			}
			c.m1i = c.s1i.Process(zeros, c.m1i[:0])
			c.m1q = c.s1q.Process(zeros, c.m1q[:0])
			c.bi = c.s2i.Process(c.m1i, c.bi[:0])
			c.bq = c.s2q.Process(c.m1q, c.bq[:0])
		}
		kept = append(kept, c)
	}
	b.chans = kept
	b.updateMeta(want)
}

// shiftGain handles a tuner gain change of db: squelch decisions are held
// until the change has reached the data, then the noise floors are
// re-learned (open channels shift by db instead).
func (b *bank) shiftGain(db float64, holdUntil int64) {
	for _, c := range b.chans {
		c.sq.holdUntil, c.sq.reseed = holdUntil, c.sq.init
		c.sq.shift += db
		c.levelSm = 0 // re-seed the level smoother
	}
}

// closeAll force-closes every open channel (retune, stop).
func (b *bank) closeAll(now int64, ev func(c *chanDemod, opened bool, t int64)) {
	for _, c := range b.chans {
		if c.sq.forceClose() {
			ev(c, false, now)
		}
	}
}

// updateMeta applies name/priority/muted/squelch changes without
// resetting filters.
func (b *bank) updateMeta(metas map[string]chanMeta) {
	for _, c := range b.chans {
		if mt, ok := metas[c.meta.ID]; ok {
			c.meta.Name, c.meta.Priority, c.meta.Muted, c.meta.Manual = mt.Name, mt.Priority, mt.Muted, mt.Manual
			c.sq.manual = mt.Manual
		}
	}
}

// process decodes a chunk of u8 IQ. now is the wall time of the chunk's
// end; capPerHz is the wideband noise density (linear power per Hz of
// channel bandwidth, 0 = unknown). It returns the 16 kHz mono mix.
func (b *bank) process(iq []byte, now time.Time, capPerHz float64, ev func(c *chanDemod, opened bool, t int64)) []float32 {
	n := len(iq) / 2
	b.xi, b.xq = dsp.Grow(b.xi, n), dsp.Grow(b.xq, n)
	var clip int
	var sumI, sumQ, pow float64
	dcI, dcQ := b.dcI, b.dcQ
	for k := range n {
		ui, uq := iq[2*k], iq[2*k+1]
		if ui == 0 || ui == 255 {
			clip++
		}
		if uq == 0 || uq == 255 {
			clip++
		}
		x, y := dsp.U8LUT[ui], dsp.U8LUT[uq]
		sumI += float64(x)
		sumQ += float64(y)
		pow += float64(x*x + y*y)
		b.xi[k], b.xq[k] = x-dcI, y-dcQ
	}
	if n > 0 {
		a := float32(math.Min(1, float64(n)/(0.2*IQRate)))
		b.dcI += a * (float32(sumI/float64(n)) - b.dcI)
		b.dcQ += a * (float32(sumQ/float64(n)) - b.dcQ)
		cf, wp := float64(clip)/float64(2*n), pow/float64(n)
		if !b.statInit {
			b.clipFrac, b.widePow, b.statInit = cf, wp, true
		} else {
			s := math.Min(1, float64(n)/(0.3*IQRate))
			b.clipFrac += s * (cf - b.clipFrac)
			b.widePow += s * (wp - b.widePow)
		}
	}
	b.total += int64(n)
	tStart := now.UnixMilli() - int64(n)*1000/IQRate
	nw := 1
	if len(b.chans) >= parallelMin {
		nw = min(runtime.GOMAXPROCS(0), (len(b.chans)+2)/3)
	}
	for len(b.scr) < nw {
		b.scr = append(b.scr, [2][]float32{})
	}
	for w := range nw {
		b.scr[w][0], b.scr[w][1] = dsp.Grow(b.scr[w][0], n), dsp.Grow(b.scr[w][1], n)
	}
	work := func(w int) {
		for i := w; i < len(b.chans); i += nw {
			c := b.chans[i]
			cap := math.NaN()
			if capPerHz > 0 {
				cap = dsp.DB10(capPerHz * c.noiseBW())
			}
			c.process(b.xi, b.xq, b.scr[w][0], b.scr[w][1], tStart, cap)
		}
	}
	if nw == 1 {
		work(0)
	} else {
		var wg sync.WaitGroup
		for w := range nw {
			wg.Add(1)
			go func() { defer wg.Done(); work(w) }()
		}
		wg.Wait()
	}
	m := -1
	for _, c := range b.chans {
		for _, e := range c.evs {
			ev(c, e.open, e.t)
		}
		c.evs = c.evs[:0]
		if m < 0 || len(c.out) < m {
			m = len(c.out)
		}
	}
	if m < 0 {
		m = n / (dec1 * dec2)
	}
	b.mix = dsp.Grow(b.mix, m)
	clear(b.mix)
	prio := false
	nOpen := 0
	for _, c := range b.chans {
		if c.sq.open && !c.meta.Muted {
			nOpen++
			prio = prio || c.meta.Priority
		}
	}
	for _, c := range b.chans {
		if c.meta.Muted || (c.gate == 0 && !c.sq.open) {
			continue
		}
		g := float32(1)
		if prio && !c.meta.Priority {
			g = 0.15 // duck non-priority channels
		}
		for k := range m {
			b.mix[k] += g * c.out[k]
		}
	}
	if nOpen > 1 {
		s := float32(1 / math.Sqrt(float64(nOpen)))
		for k := range b.mix {
			b.mix[k] *= s
		}
	}
	for k, x := range b.mix { // soft limiter
		if x > 3 {
			x = 3
		} else if x < -3 {
			x = -3
		}
		b.mix[k] = x * (27 + x*x) / (27 + 9*x*x)
	}
	return b.mix
}

// toPCM interpolates a 16 kHz mono mix to 48 kHz stereo s16 (valid until
// the next call).
func (b *bank) toPCM(mix []float32) []int16 {
	b.up = b.interp.Process(mix, b.up[:0])
	if cap(b.pcm) < 2*len(b.up) {
		b.pcm = make([]int16, 2*len(b.up), 2*len(b.up)+len(b.up)/2)
	}
	b.pcm = b.pcm[:2*len(b.up)]
	for k, v := range b.up {
		s := dsp.ToS16(v * 0.8 * 32767)
		b.pcm[2*k], b.pcm[2*k+1] = s, s
	}
	return b.pcm
}
