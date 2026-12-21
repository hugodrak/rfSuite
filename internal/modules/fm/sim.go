package fm

import (
	"math"
	"math/rand/v2"
	"sync"
	"time"
)

// Synthetic FM band: a handful of stations with stereo pilot, per-channel
// melodies and real RDS (PS, RT, PTY, PI, AF, CT, ECC), rendered as RTL-SDR
// style u8 IQ for whatever centre frequency / sample rate / gain the tuner
// is set to. Lets the whole pipeline (demod, RDS, spectrum, scan, audio)
// run without hardware.

// rdsEncoder generates the RDS group sequence for one station.
type rdsEncoder struct {
	PI     uint16
	PTY    int
	PS     string
	RT     string
	TP, TA bool
	MS     bool
	Stereo bool
	AF     []int64
	ECC    int

	seq, psSeg, rtSeg, afIdx int
	rtAB                     int
	bits                     []uint8
	bitPos                   int
	now                      func() time.Time
}

func (e *rdsEncoder) psBytes() [8]byte {
	var b [8]byte
	enc := rdsEncode(e.PS)
	for i := range b {
		b[i] = ' '
		if i < len(enc) {
			b[i] = enc[i]
		}
	}
	return b
}

func (e *rdsEncoder) rtBytes() []byte {
	b := rdsEncode(e.RT)
	if len(b) > 64 {
		b = b[:64]
	}
	if len(b) < 64 {
		b = append(b, '\r')
	}
	for len(b)%4 != 0 {
		b = append(b, ' ')
	}
	return b
}

func (e *rdsEncoder) afCodes() []int {
	codes := []int{224 + len(e.AF)}
	for _, f := range e.AF {
		codes = append(codes, int((f-87_500_000)/100_000))
	}
	if len(codes)%2 == 1 {
		codes = append(codes, 205)
	}
	return codes
}

func (e *rdsEncoder) common(gtype int, verB bool) uint16 {
	b := uint16(gtype) << 12
	if verB {
		b |= 0x0800
	}
	if e.TP {
		b |= 0x0400
	}
	return b | uint16(e.PTY&0x1F)<<5
}

// nextGroup returns the next group (blocks A..D) and whether block C uses C'.
func (e *rdsEncoder) nextGroup() ([4]uint16, bool) {
	now := time.Now
	if e.now != nil {
		now = e.now
	}
	e.seq++
	g := [4]uint16{e.PI}
	switch {
	case e.seq%40 == 0: // 4A clock-time
		t := now().UTC()
		mjd := int(t.Unix()/86400) + 40587
		g[1] = e.common(4, false) | uint16(mjd>>15)&3
		g[2] = uint16(mjd&0x7FFF)<<1 | uint16(t.Hour()>>4)
		_, offs := now().Zone()
		half := offs / 1800
		d := uint16(t.Hour()&0xF)<<12 | uint16(t.Minute())<<6
		if half < 0 {
			d |= 0x20
			half = -half
		}
		g[3] = d | uint16(half&0x1F)
	case e.seq%40 == 20 && e.ECC > 0: // 1A extended country code
		g[1] = e.common(1, false)
		g[2] = uint16(e.ECC & 0xFF)
		g[3] = 0
	case e.seq%2 == 1: // 0A basic tuning: PS, AF, TA/MS/DI
		seg := e.psSeg
		e.psSeg = (e.psSeg + 1) % 4
		b := e.common(0, false) | uint16(seg)
		if e.TA {
			b |= 0x10
		}
		if e.MS {
			b |= 0x08
		}
		if seg == 3 && e.Stereo { // DI d0: stereo
			b |= 0x04
		}
		g[1] = b
		codes := e.afCodes()
		if len(e.AF) == 0 {
			codes = []int{224, 205}
		}
		i := (e.afIdx * 2) % len(codes)
		e.afIdx++
		g[2] = uint16(codes[i])<<8 | uint16(codes[i+1])
		ps := e.psBytes()
		g[3] = uint16(ps[seg*2])<<8 | uint16(ps[seg*2+1])
	default: // 2A RadioText
		rt := e.rtBytes()
		nseg := len(rt) / 4
		seg := e.rtSeg % nseg
		e.rtSeg = (seg + 1) % nseg
		g[1] = e.common(2, false) | uint16(e.rtAB&1)<<4 | uint16(seg)
		g[2] = uint16(rt[seg*4])<<8 | uint16(rt[seg*4+1])
		g[3] = uint16(rt[seg*4+2])<<8 | uint16(rt[seg*4+3])
	}
	return g, false
}

// nextBit returns the next data bit of the group stream.
func (e *rdsEncoder) nextBit() uint8 {
	if e.bitPos >= len(e.bits) {
		g, cp := e.nextGroup()
		e.bits = e.bits[:0]
		offs := [4]int{offA, offB, offC, offD}
		if cp {
			offs[2] = offCp
		}
		for i, data := range g {
			blk := rdsBlock(data, offs[i])
			for b := 25; b >= 0; b-- {
				e.bits = append(e.bits, uint8(blk>>b)&1)
			}
		}
		e.bitPos = 0
	}
	b := e.bits[e.bitPos]
	e.bitPos++
	return b
}

// rdsEncode maps a string to the RDS basic character set.
func rdsEncode(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		if r >= 0x20 && r < 0x7F {
			out = append(out, byte(r))
			continue
		}
		c := byte(' ')
		for i, x := range rdsCharset {
			if x == r {
				c = byte(0x80 + i)
				break
			}
		}
		out = append(out, c)
	}
	return out
}

// SimStation describes one synthetic station.
type SimStation struct {
	FreqHz  int64
	LevelDB float64 // channel power in dBFS at 20 dB gain
	Stereo  bool
	PI      uint16
	PS      string
	RT      string
	PTY     int
	TA      bool
	AF      []int64
	// melodies: note frequencies in Hz (0 = rest), one note per NoteSec
	Left, Right []float64
	NoteSec     float64
}

// DefaultSimStations is the synthetic band used by source "sim".
var DefaultSimStations = []SimStation{
	{FreqHz: 89_500_000, LevelDB: -24, Stereo: true, PI: 0xE3A5, PS: "MIXSIM", PTY: 10,
		RT:   "Now playing: Test Pattern - left 440 Hz / right 660 Hz",
		Left: []float64{440}, Right: []float64{660}, NoteSec: 1},
	{FreqHz: 93_800_000, LevelDB: -30, Stereo: false, PI: 0xE211, PS: "P1 SIM", PTY: 3,
		RT:   "Nyheter och samhälle från P1 SIM",
		Left: []float64{392, 0, 523, 0}, NoteSec: 0.25},
	{FreqHz: 99_300_000, LevelDB: -20, Stereo: true, PI: 0xE001, PS: "RFSUITE", PTY: 10,
		RT:   "rfSuite synthetic FM: melody left, bass right. Välkommen!",
		AF:   []int64{99_300_000, 101_900_000},
		Left: []float64{523.3, 587.3, 659.3, 698.5, 784, 698.5, 659.3, 587.3}, Right: []float64{130.8, 0, 196, 0, 174.6, 0, 196, 0}, NoteSec: 0.3},
	{FreqHz: 101_900_000, LevelDB: -32, Stereo: true, PI: 0xE002, PS: "JAZZSIM", PTY: 24,
		RT:   "Smooth synthetic jazz on 101.9",
		Left: []float64{349.2, 415.3, 466.2, 523.3}, Right: []float64{233.1, 0, 311.1, 0}, NoteSec: 0.45},
	{FreqHz: 104_700_000, LevelDB: -47, Stereo: false, PI: 0xE0FF, PS: "WEAK SIM", PTY: 9,
		RT:   "A weak station near the noise floor",
		Left: []float64{300, 0}, NoteSec: 0.5},
	{FreqHz: 106_300_000, LevelDB: -26, Stereo: true, PI: 0xE424, PS: "NEWS 24", PTY: 1, TA: true,
		RT:   "Traffic: synthetic congestion on the E4 northbound",
		Left: []float64{880, 0, 0, 0}, Right: []float64{0, 0, 1760, 0}, NoteSec: 0.2},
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

type simStation struct {
	SimStation
	enc     *rdsEncoder
	fmPh    uint32
	pilotPh uint32
	lPh     uint32
	rPh     uint32
	rdsPh   float64
	rdsSym  float32
	rdsD    uint8
	t       float64 // seconds since start
}

// Sim renders the synthetic band.
type Sim struct {
	mu       sync.Mutex
	stations []*simStation
	center   int64
	rate     int
	gainDB   float64
	noise    []float32
	noiseIdx int
	acc      []float32
	NoiseDB  float64 // per-sample noise power at 20 dB gain (dBFS)
}

func NewSim(stations []SimStation) *Sim {
	s := &Sim{rate: IQRate, gainDB: 20, NoiseDB: -52}
	for _, st := range stations {
		ss := &simStation{SimStation: st}
		ss.enc = &rdsEncoder{PI: st.PI, PTY: st.PTY, PS: st.PS, RT: st.RT, TA: st.TA, TP: st.TA,
			MS: true, Stereo: st.Stereo, AF: st.AF, ECC: 0xE3}
		s.stations = append(s.stations, ss)
	}
	r := rand.New(rand.NewPCG(1, 2))
	s.noise = make([]float32, 1<<16)
	for i := range s.noise {
		s.noise[i] = float32(r.NormFloat64())
	}
	return s
}

func (s *Sim) SetCenter(hz int64) { s.mu.Lock(); s.center = hz; s.mu.Unlock() }
func (s *Sim) SetRate(r int)      { s.mu.Lock(); s.rate = r; s.mu.Unlock() }
func (s *Sim) SetGain(db float64) { s.mu.Lock(); s.gainDB = db; s.mu.Unlock() }

// Generate fills buf (even length) with u8 IQ for the current settings.
// All stations advance in time, audible or not.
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
	for _, st := range s.stations {
		off := float64(st.FreqHz - s.center)
		visible := math.Abs(off) < fs/2-50_000
		st.render(acc, n, fs, off, visible, float32(g*math.Pow(10, st.LevelDB/20)))
	}
	ns := float32(g * math.Pow(10, s.NoiseDB/20) / math.Sqrt2)
	idx := s.noiseIdx
	for i := range acc {
		v := acc[i] + ns*s.noise[idx]
		if idx++; idx == len(s.noise) {
			idx = 0
		}
		q := math.Round(float64(v)*127.5 + 127.5)
		buf[i] = byte(max(0, min(255, q)))
	}
	s.noiseIdx = (idx + 7919) % len(s.noise)
}

func note(m []float64, t, dur float64) (f, env float64) {
	if len(m) == 0 || dur <= 0 {
		return 0, 0
	}
	k := int(t / dur)
	frac := t/dur - float64(k)
	f = m[k%len(m)]
	if f == 0 {
		return 0, 0
	}
	env = math.Min(1, frac*50) * (1 - 0.6*frac) // fast attack, gentle decay
	return f, env
}

// render adds this station's IQ (amplitude amp) to acc.
func (st *simStation) render(acc []float32, n int, fs, off float64, visible bool, amp float32) {
	const twoTo32 = 4294967296.0
	pilotInc := uint32(19000 / fs * twoTo32)
	dt := 1 / fs
	// melodies change slowly: evaluate per block of 256 samples
	for i0 := 0; i0 < n; i0 += 256 {
		i1 := min(n, i0+256)
		fl, el := note(st.Left, st.t, st.NoteSec)
		fr, er := fl, el
		if st.Stereo {
			fr, er = note(st.Right, st.t, st.NoteSec)
		}
		lInc, rInc := uint32(fl/fs*twoTo32), uint32(fr/fs*twoTo32)
		la, ra := float32(0.8*el), float32(0.8*er)
		st.t += float64(i1-i0) * dt
		if !visible {
			st.lPh += lInc * uint32(i1-i0)
			st.rPh += rInc * uint32(i1-i0)
			st.pilotPh += pilotInc * uint32(i1-i0)
			// keep the RDS bit stream in real time
			st.rdsPh += float64(i1-i0) * rdsBitRate / fs
			for st.rdsPh >= 1 {
				st.rdsPh--
				st.enc.nextBit()
			}
			continue
		}
		for i := i0; i < i1; i++ {
			st.lPh += lInc
			st.rPh += rInc
			st.pilotPh += pilotInc
			l := la * lsin(st.lPh)
			r := ra * lsin(st.rPh)
			var mpx float32
			if st.Stereo {
				mpx = 0.9*(0.5*(l+r)+0.5*(l-r)*lsin(2*st.pilotPh)) + 0.09*lsin(st.pilotPh)
			} else {
				mpx = 0.9 * l
			}
			st.rdsPh += rdsBitRate / fs
			if st.rdsPh >= 1 {
				st.rdsPh--
				st.rdsD ^= st.enc.nextBit() // differential encoding
				st.rdsSym = float32(2*int(st.rdsD) - 1)
			}
			rds := st.rdsSym * lsin(uint32(st.rdsPh*twoTo32))
			mpx += 0.04 * rds * lsin(3*st.pilotPh)
			st.fmPh += uint32(int64((off + deviation*float64(mpx)) / fs * twoTo32))
			acc[2*i] += amp * lcos(st.fmPh)
			acc[2*i+1] += amp * lsin(st.fmPh)
		}
	}
}
