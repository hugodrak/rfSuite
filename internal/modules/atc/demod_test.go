package atc

import (
	"math"
	"strconv"
	"testing"
	"time"
)

// feed runs dur seconds of sim IQ through the bank in 20 ms chunks with a
// simulated clock; at(t) is called before each chunk.
func feed(s *Sim, b *bank, t0 time.Time, from, dur float64, at func(t float64), ev func(*chanDemod, bool, int64)) float64 {
	return feedCap(s, b, t0, from, dur, at, ev, 0)
}

// simCapPerHz approximates the sim's wideband noise density (analog noise
// plus u8 quantisation) at 20 dB gain.
var simCapPerHz = (math.Pow(10, -4.8) + 2*math.Pow(1/127.5, 2)/12) / IQRate

func feedCap(s *Sim, b *bank, t0 time.Time, from, dur float64, at func(t float64), ev func(*chanDemod, bool, int64), capPerHz float64) float64 {
	const chunk = IQRate / 50
	buf := make([]byte, 2*chunk)
	t := from
	for t < from+dur-1e-9 {
		if at != nil {
			at(t)
		}
		s.Generate(buf)
		t += float64(chunk) / IQRate
		b.process(buf, t0.Add(time.Duration(t*float64(time.Second))), capPerHz, ev)
	}
	return t
}

func noEv(*chanDemod, bool, int64) {}

func rms(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(max(1, len(x))))
}

// toneAmp returns the amplitude of the f Hz component of x (ChanRate).
func toneAmp(x []float32, f float64) float64 {
	var re, im float64
	for i, v := range x {
		a := 2 * math.Pi * f * float64(i) / ChanRate
		re += float64(v) * math.Cos(a)
		im += float64(v) * math.Sin(a)
	}
	return 2 * math.Hypot(re, im) / float64(len(x))
}

func TestAMDemodDepth(t *testing.T) {
	for _, tc := range []struct {
		label string
		depth float64
	}{{"118.505", 0.5}, {"118.725", 0.8}, {"119.410", 0.3}} {
		sc := SimChannel{Label: tc.label, LevelDB: -40, Manual: true, ToneHz: 1000, ToneDepth: tc.depth, OffsetHz: 150}
		s := NewSim([]SimChannel{sc}, 1)
		ch := sc.Chan()
		s.Key(ch.FreqHz, true)
		center := ch.FreqHz - 300_000
		s.SetCenter(center)
		b := newBank(center, []chanMeta{{ID: "x", FreqHz: ch.FreqHz, Spacing: ch.SpacingKHz}}, nil)
		c := b.chans[0]
		c.keepPre = true
		t0 := time.Unix(1_700_000_000, 0)
		// keyed from the start: only the wideband cap lets the squelch
		// learn that the carrier is not noise (continuous ATIS case)
		feedCap(s, b, t0, 0, 0.5, nil, noEv, simCapPerHz)
		var tail []float32
		for range 25 { // collect 0.5 s
			feedCap(s, b, t0, 0, 0.02, nil, noEv, simCapPerHz)
			tail = append(tail, c.pre...)
		}
		got := toneAmp(tail, 1000)
		if math.Abs(got-tc.depth) > 0.06*tc.depth+0.01 {
			t.Errorf("%s: demodulated depth %.3f, want %.2f", tc.label, got, tc.depth)
		}
		if !c.sq.open {
			t.Errorf("%s: squelch closed on a continuous -40 dBFS carrier (noise %.1f)", tc.label, c.sq.noise)
		}
	}
}

func TestSquelchOpensAndClosesIQ(t *testing.T) {
	sc := SimChannel{Label: "118.505", LevelDB: -52, Manual: true}
	s := NewSim([]SimChannel{sc}, 7)
	ch := sc.Chan()
	center := ch.FreqHz - 400_000
	s.SetCenter(center)
	b := newBank(center, []chanMeta{{ID: "a", FreqHz: ch.FreqHz, Spacing: ch.SpacingKHz}}, nil)
	t0 := time.Unix(1_700_000_000, 0)
	type event struct {
		open bool
		t    float64
		dur  float64
	}
	var evs []event
	ev := func(c *chanDemod, opened bool, tm int64) {
		e := event{open: opened, t: float64(tm-t0.UnixMilli()) / 1000}
		if !opened {
			e.dur = float64(c.sq.last-c.sq.since) / 1000
		}
		evs = append(evs, e)
	}
	feed(s, b, t0, 0, 7, func(tt float64) {
		switch {
		case tt >= 1 && tt < 4:
			s.Key(ch.FreqHz, true)
		default:
			s.Key(ch.FreqHz, false)
		}
	}, ev)
	c := b.chans[0]
	t.Logf("noise %.1f dBFS, events %+v", c.sq.noise, evs)
	if len(evs) != 2 || !evs[0].open || evs[1].open {
		t.Fatalf("want exactly one open and one close, got %+v", evs)
	}
	if evs[0].t < 1 || evs[0].t > 1.15 {
		t.Errorf("opened at %.3f s, want ~1.0", evs[0].t)
	}
	if evs[1].t < 5.4 || evs[1].t > 5.7 {
		t.Errorf("closed at %.3f s, want ~5.5 (unkey + 1.5 s hang)", evs[1].t)
	}
	if math.Abs(evs[1].dur-3) > 0.15 {
		t.Errorf("transmission %.2f s, want ~3", evs[1].dur)
	}
	if c.sq.noise > -60 || c.sq.noise < -85 {
		t.Errorf("noise floor %.1f dBFS implausible", c.sq.noise)
	}
}

func TestMonitorDecodesSimultaneousChannels(t *testing.T) {
	chs := []SimChannel{
		{Label: "118.505", LevelDB: -45, Manual: true, ToneHz: 500, ToneDepth: 0.6},
		{Label: "118.510", LevelDB: -40, Manual: true, ToneHz: 1300, ToneDepth: 0.6}, // adjacent 8.33 (+8.333 kHz)
		{Label: "118.725", LevelDB: -50, Manual: true, ToneHz: 800, ToneDepth: 0.6},  // 25 kHz
		{Label: "119.410", LevelDB: -55, Manual: true, ToneHz: 2100, ToneDepth: 0.6},
		{Label: "119.005", LevelDB: -45, Manual: true}, // stays unkeyed
		// more unkeyed channels: >= parallelMin exercises the parallel path
		{Label: "118.900", LevelDB: -45, Manual: true},
		{Label: "119.200", LevelDB: -45, Manual: true},
		{Label: "119.315", LevelDB: -45, Manual: true},
	}
	s := NewSim(chs, 3)
	var cc []Chan
	for _, c := range chs {
		cc = append(cc, c.Chan())
	}
	w := bestWindow(cc, IQRate)
	if len(w.Idx) != len(cc) {
		t.Fatalf("window covers %d of %d channels", len(w.Idx), len(cc))
	}
	s.SetCenter(w.Center)
	var metas []chanMeta
	for i, c := range cc {
		metas = append(metas, chanMeta{ID: chs[i].Label, FreqHz: c.FreqHz, Spacing: c.SpacingKHz})
	}
	b := newBank(w.Center, metas, nil)
	for _, c := range b.chans {
		c.keepPre = true
	}
	t0 := time.Unix(1_700_000_000, 0)
	feed(s, b, t0, 0, 0.5, nil, noEv)
	for i := range 4 {
		s.Key(cc[i].FreqHz, true)
	}
	feed(s, b, t0, 0.5, 0.6, nil, noEv)
	tails := make([][]float32, len(b.chans))
	var mixRMS float64
	for range 20 {
		feed(s, b, t0, 0, 0.02, nil, noEv)
		for i, c := range b.chans {
			tails[i] = append(tails[i], c.pre...)
		}
		mixRMS += rms(b.mix)
	}
	for i, c := range b.chans {
		want := i < 4
		if c.sq.open != want {
			t.Errorf("%s: open=%v, want %v (level %.1f noise %.1f)", c.meta.ID, c.sq.open, want, c.sq.level, c.sq.noise)
		}
		if !want {
			continue
		}
		own := toneAmp(tails[i], chs[i].ToneHz)
		for j := range 4 {
			if j == i {
				continue
			}
			if x := toneAmp(tails[i], chs[j].ToneHz); x > own/10 { // >20 dB isolation
				t.Errorf("%s: crosstalk from %s: %.3f vs own %.3f", c.meta.ID, chs[j].Label, x, own)
			}
		}
		if own < 0.4 {
			t.Errorf("%s: own tone %.3f, want ~0.6", c.meta.ID, own)
		}
	}
	if mixRMS/20 < 0.05 {
		t.Errorf("mix rms %.3f: no audio", mixRMS/20)
	}
}

func BenchmarkChannel(b *testing.B) {
	s := NewSim(DefaultSimChannels, 1)
	ch := DefaultSimChannels[0].Chan()
	center := ch.FreqHz - 300_000
	s.SetCenter(center)
	const chunk = IQRate / 50
	buf := make([]byte, 2*chunk)
	s.Generate(buf)
	for _, n := range []int{1, 8, 40} {
		b.Run(strconv.Itoa(n)+"ch", func(b *testing.B) {
			var metas []chanMeta
			for i := range n {
				f := ch.FreqHz + int64(i)*25_000
				metas = append(metas, chanMeta{ID: chanID(f), FreqHz: f, Spacing: Spacing833})
			}
			bk := newBank(center, metas, nil)
			now := time.Now()
			b.SetBytes(int64(len(buf)))
			b.ResetTimer()
			for range b.N {
				bk.process(buf, now, 0, noEv)
				bk.toPCM(bk.mix)
			}
			// wall time per chunk as a fraction of real time (all channels,
			// parallel above parallelMin channels)
			perChunk := b.Elapsed().Seconds() / float64(b.N)
			b.ReportMetric(100*perChunk/0.02, "%realtime")
		})
	}
}

func BenchmarkSim(b *testing.B) {
	s := NewSim(DefaultSimChannels, 1)
	s.SetCenter(118_900_000)
	buf := make([]byte, 2*IQRate/50)
	b.SetBytes(int64(len(buf)))
	for range b.N {
		s.Generate(buf)
	}
	b.ReportMetric(100*b.Elapsed().Seconds()/float64(b.N)/0.02, "%cpu")
}

func TestGainChangeNoFalseOpen(t *testing.T) {
	var chs []SimChannel
	var metas []chanMeta
	for i := range 8 {
		sc := SimChannel{Label: Chan{FreqHz: 118_500_000 + int64(i)*50_000, SpacingKHz: 25}.Label(), LevelDB: -50, Manual: true}
		chs = append(chs, sc)
		c := sc.Chan()
		metas = append(metas, chanMeta{ID: chanID(c.FreqHz), FreqHz: c.FreqHz, Spacing: c.SpacingKHz})
	}
	s := NewSim(chs, 5)
	center := int64(118_700_000)
	s.SetCenter(center)
	b := newBank(center, metas, nil)
	t0 := time.Unix(1_700_000_000, 0)
	opens := 0
	ev := func(c *chanDemod, o bool, _ int64) {
		if o {
			opens++
		}
	}
	tt := feed(s, b, t0, 0, 2, nil, ev)
	for _, step := range []float64{12, -15, 9} { // dB
		s.SetGain(20 + step)
		b.shiftGain(step, t0.Add(time.Duration(tt*float64(time.Second))).UnixMilli()+300)
		tt = feed(s, b, t0, tt, 2, nil, ev)
		s.SetGain(20)
		b.shiftGain(-step, t0.Add(time.Duration(tt*float64(time.Second))).UnixMilli()+300)
		tt = feed(s, b, t0, tt, 2, nil, ev)
	}
	if opens != 0 {
		t.Fatalf("%d false openings after gain changes", opens)
	}
}

func TestGainChangeKeepsTransmission(t *testing.T) {
	sc := SimChannel{Label: "118.505", LevelDB: -50, Manual: true}
	s := NewSim([]SimChannel{sc}, 9)
	ch := sc.Chan()
	center := ch.FreqHz - 300_000
	s.SetCenter(center)
	b := newBank(center, []chanMeta{{ID: "a", FreqHz: ch.FreqHz, Spacing: ch.SpacingKHz}}, nil)
	t0 := time.Unix(1_700_000_000, 0)
	var evs []bool
	ev := func(_ *chanDemod, o bool, _ int64) { evs = append(evs, o) }
	tt := feed(s, b, t0, 0, 1, nil, ev)
	s.Key(ch.FreqHz, true)
	tt = feed(s, b, t0, tt, 1, nil, ev)
	s.SetGain(26)
	b.shiftGain(6, t0.Add(time.Duration(tt*float64(time.Second))).UnixMilli()+300)
	tt = feed(s, b, t0, tt, 2, nil, ev)
	s.Key(ch.FreqHz, false)
	feed(s, b, t0, tt, 3, nil, ev)
	if len(evs) != 2 || !evs[0] || evs[1] {
		t.Fatalf("events %v, want one open and one close", evs)
	}
}
