package atc

import (
	"math"
	"math/rand/v2"
	"sync"
)

// Synthetic airband: a handful of AM channels on the 8.33 and 25 kHz
// grids with randomly keyed transmissions of voice-like audio (a glottal
// pulse train through moving formant resonators, in syllables and words),
// a continuous ATIS and one weak channel, rendered as RTL-SDR style u8 IQ
// for whatever centre / sample rate / gain the tuner is set to. The
// frequencies are made up for testing; they are not a real frequency plan.

// SimChannel describes one synthetic channel.
type SimChannel struct {
	Label      string  // channel designator (8.33 name or 25 kHz frequency), MHz
	Name       string  //
	LevelDB    float64 // carrier power at 20 dB gain (dBFS)
	MeanGapS   float64 // mean idle time between transmissions
	Continuous bool    // always keyed (ATIS)
	OffsetHz   float64 // transmitter frequency error
	// test hooks
	Manual    bool    // keyed only through Sim.Key
	ToneHz    float64 // modulate a tone instead of voice
	ToneDepth float64 // AM depth of the tone (0..1)
}

// DefaultSimChannels is the synthetic band used by source "sim".
var DefaultSimChannels = []SimChannel{
	{Label: "118.505", Name: "ESSA TWR", LevelDB: -38, MeanGapS: 9, OffsetHz: 120},
	{Label: "119.410", Name: "ESSA APP", LevelDB: -46, MeanGapS: 12, OffsetHz: -250},
	{Label: "118.725", Name: "STOCKHOLM CTL", LevelDB: -50, MeanGapS: 15, OffsetHz: 400},
	{Label: "118.255", Name: "ESSA ATIS", LevelDB: -47, Continuous: true, OffsetHz: 60},
	{Label: "119.165", Name: "ESSB TWR", LevelDB: -58, MeanGapS: 16, OffsetHz: -80},
	{Label: "121.705", Name: "ESSA GND", LevelDB: -41, MeanGapS: 11, OffsetHz: 200},
	{Label: "121.500", Name: "GUARD", LevelDB: -44, MeanGapS: 40, OffsetHz: -500},
}

// Chan resolves the channel's label.
func (s SimChannel) Chan() Chan {
	c, _ := Resolve(parseMHz(s.Label)*1e6, 0)
	return c
}

func parseMHz(s string) float64 {
	var v, frac float64
	div := 0.0
	for _, r := range s {
		switch {
		case r == '.':
			div = 1
		case r >= '0' && r <= '9':
			if div == 0 {
				v = v*10 + float64(r-'0')
			} else {
				div *= 10
				frac += float64(r-'0') / div
			}
		}
	}
	return v + frac
}

const (
	lutBits = 14
	lutSize = 1 << lutBits
)

var sinLUT = func() (t [lutSize]float32) {
	for i := range t {
		t[i] = float32(math.Sin(2 * math.Pi * float64(i) / lutSize))
	}
	return
}()

func lsin(ph uint32) float32 { return sinLUT[ph>>(32-lutBits)] }
func lcos(ph uint32) float32 { return sinLUT[(ph+1<<30)>>(32-lutBits)] }

// voice synthesises speech-like audio at ChanRate.
type voice struct {
	r       *rand.Rand
	f0      float64
	pitchPh float64
	syl     int // samples left in the syllable
	sylLen  int
	pause   bool
	res     [3]resonator
	amp     float64
	fric    bool
	hp      float32
}

type resonator struct{ a1, a2, y1, y2 float32 }

func (r *resonator) set(f, bw float64) {
	rad := math.Exp(-math.Pi * bw / ChanRate)
	r.a1 = float32(2 * rad * math.Cos(2*math.Pi*f/ChanRate))
	r.a2 = float32(-rad * rad)
}

func (r *resonator) step(x float32) float32 {
	y := x + r.a1*r.y1 + r.a2*r.y2
	r.y2, r.y1 = r.y1, y
	return y
}

func newVoice(seed uint64) *voice {
	v := &voice{r: rand.New(rand.NewPCG(seed, seed*7+3)), f0: 110}
	v.f0 = 95 + 70*v.r.Float64()
	v.nextSyllable()
	return v
}

func (v *voice) nextSyllable() {
	v.sylLen = int((0.09 + 0.18*v.r.Float64()) * ChanRate)
	v.pause = v.r.Float64() < 0.18
	if v.pause {
		v.sylLen = int((0.05 + 0.25*v.r.Float64()) * ChanRate)
	}
	v.syl = v.sylLen
	v.fric = !v.pause && v.r.Float64() < 0.2
	v.res[0].set(280+550*v.r.Float64(), 90)
	v.res[1].set(850+1500*v.r.Float64(), 120)
	v.res[2].set(2300+600*v.r.Float64(), 180)
	v.amp = 0.6 + 0.4*v.r.Float64()
	v.f0 += (v.r.Float64() - 0.5) * 12
	v.f0 = math.Max(85, math.Min(200, v.f0))
}

// fill writes len(out) samples of normalised audio (about ±1).
func (v *voice) fill(out []float32) {
	for i := range out {
		if v.syl <= 0 {
			v.nextSyllable()
		}
		v.syl--
		if v.pause {
			out[i] = 0
			continue
		}
		pos := 1 - float64(v.syl)/float64(v.sylLen)
		env := float32(v.amp * math.Sin(math.Pi*pos))
		var x float32
		if v.fric {
			x = float32(v.r.NormFloat64()) * 0.15
		} else {
			v.pitchPh += v.f0 / ChanRate
			if v.pitchPh >= 1 {
				v.pitchPh--
				x = 1
			}
		}
		y := v.res[0].step(x)*0.5 + v.res[1].step(x)*0.3 + v.res[2].step(x)*0.15
		// remove DC, scale
		v.hp += 0.01 * (y - v.hp)
		out[i] = (y - v.hp) * env * 0.12
	}
}

type simChan struct {
	SimChannel
	ch     Chan
	v      *voice
	r      *rand.Rand
	keyed  bool
	key    float32 // carrier envelope 0..1 (ramps)
	left   int     // samples (ChanRate) left in the current state
	ph     uint32
	aud    []float32
	audPos float64 // fractional position between aud[0] and aud[1]
	prev   float32
	tonePh float64
}

// Sim renders the synthetic airband.
type Sim struct {
	mu       sync.Mutex
	chans    []*simChan
	center   int64
	rate     int
	gainDB   float64
	noise    []float32
	noiseIdx int
	acc      []float32
	NoiseDB  float64 // analog noise per sample at 20 dB gain (dBFS)
}

// NewSim builds a synthetic band; seed makes the traffic reproducible.
func NewSim(chs []SimChannel, seed uint64) *Sim {
	s := &Sim{rate: IQRate, gainDB: 20, NoiseDB: -48}
	r := rand.New(rand.NewPCG(seed, 99))
	for i, c := range chs {
		sc := &simChan{SimChannel: c, ch: c.Chan(), v: newVoice(seed + uint64(i)*1000 + 1),
			r: rand.New(rand.NewPCG(seed+uint64(i), 17))}
		if c.Continuous {
			sc.keyed, sc.key = true, 1
		} else if !c.Manual {
			sc.left = int(sc.r.ExpFloat64() * c.MeanGapS * 0.5 * ChanRate)
		}
		s.chans = append(s.chans, sc)
	}
	s.noise = make([]float32, 1<<16)
	for i := range s.noise {
		s.noise[i] = float32(r.NormFloat64())
	}
	return s
}

func (s *Sim) SetCenter(hz int64) { s.mu.Lock(); s.center = hz; s.mu.Unlock() }
func (s *Sim) SetRate(r int)      { s.mu.Lock(); s.rate = r; s.mu.Unlock() }
func (s *Sim) SetGain(db float64) { s.mu.Lock(); s.gainDB = db; s.mu.Unlock() }

// Keyed reports which channels are transmitting (by carrier frequency).
func (s *Sim) Keyed() map[int64]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int64]bool{}
	for _, c := range s.chans {
		out[c.ch.FreqHz] = c.keyed
	}
	return out
}

// Key keys or unkeys the channel with carrier freq (Manual channels).
func (s *Sim) Key(freq int64, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.chans {
		if c.ch.FreqHz == freq {
			c.keyed = on
		}
	}
}

// advance moves a channel's keying state by one audio sample.
func (c *simChan) advance() {
	if c.Continuous || c.Manual {
		return
	}
	if c.left--; c.left > 0 {
		return
	}
	c.keyed = !c.keyed
	if c.keyed {
		c.left = int((2 + 6*c.r.Float64()) * ChanRate)
	} else {
		c.left = int((2.5 + c.r.ExpFloat64()*c.MeanGapS) * ChanRate)
	}
}

// Generate fills buf (even length) with u8 IQ for the current settings.
// All channels advance in time, visible or not.
func (s *Sim) Generate(buf []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(buf) / 2
	fs := float64(s.rate)
	g := math.Pow(10, (s.gainDB-20)/20)
	if cap(s.acc) < 2*n {
		s.acc = make([]float32, 2*n)
	}
	acc := s.acc[:2*n]
	clear(acc)
	step := ChanRate / fs // audio samples per IQ sample
	for _, c := range s.chans {
		// aud[0] is the last sample of the previous call; generate the
		// samples needed to interpolate up to the end of this chunk
		newS := int(c.audPos+float64(n-1)*step) + 1
		if cap(c.aud) < newS+1 {
			c.aud = make([]float32, newS+1)
		}
		aud := c.aud[:newS+1]
		aud[0] = c.prev
		off := float64(c.ch.FreqHz) + c.OffsetHz - float64(s.center)
		visible := math.Abs(off) < fs/2-20_000
		// per audio sample: keying, envelope, modulation
		var v [1]float32
		for k := 1; k <= newS; k++ {
			c.advance()
			target := float32(0)
			if c.keyed {
				target = 1
			}
			c.key += (target - c.key) * 0.05
			aud[k] = 0
			if c.key > 0.001 {
				if c.ToneHz > 0 {
					c.tonePh += c.ToneHz / ChanRate
					c.tonePh -= math.Floor(c.tonePh)
					aud[k] = c.key * float32(1+c.ToneDepth*math.Sin(2*math.Pi*c.tonePh))
				} else {
					c.v.fill(v[:])
					aud[k] = c.key * (1 + 0.85*max(-1, min(1, v[0])))
				}
			}
		}
		end := c.audPos + float64(n)*step
		c.prev = aud[int(end)]
		if !visible {
			c.audPos = end - math.Floor(end)
			continue
		}
		amp := float32(g * math.Pow(10, c.LevelDB/20))
		dph := uint32(int64(math.Round(off / fs * (1 << 32))))
		pos := c.audPos
		ph := c.ph
		for i := range n {
			k := int(pos)
			fr := float32(pos - float64(k))
			a := (aud[k] + fr*(aud[k+1]-aud[k])) * amp
			if a != 0 {
				acc[2*i] += a * lcos(ph)
				acc[2*i+1] += a * lsin(ph)
			}
			ph += dph
			pos += step
		}
		c.ph = ph
		c.audPos = end - math.Floor(end)
	}
	ns := float32(g * math.Pow(10, s.NoiseDB/20) / math.Sqrt2)
	idx := s.noiseIdx
	for i := range acc {
		v := acc[i] + ns*s.noise[idx]
		if idx++; idx == len(s.noise) {
			idx = 0
		}
		q := int(v*127.5 + 128)
		if v*127.5+128 < 0 {
			q = 0
		}
		buf[i] = byte(max(0, min(255, q)))
	}
	s.noiseIdx = (idx + 7919) % len(s.noise)
}
