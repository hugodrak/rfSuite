package cell

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"math/rand/v2"
	"sync"
)

// Sim renders the u8 IQ an RTL-SDR at 1.92 MS/s would deliver when tuned
// to a synthetic set of LTE / NR downlink carriers. Only the part a
// receiver can decode is real: the central 1.08 MHz of LTE carriers
// (PSS/SSS/CRS/PBCH with a known MIB) and the PSS/SSS of NR SS blocks;
// the rest of each carrier is noise with the carrier's spectral density.
// The simulated dongle has a frequency error (TrueErrPPM) that the
// configured ppm correction partly cancels, like librtlsdr's.

// SimLTECell is a synthetic LTE cell on a carrier.
type SimLTECell struct {
	Params LTECellParams
	RelDB  float64 // per-RE level relative to the carrier
	Offset int     // frame timing offset (samples)
}

// SimNRCell is a synthetic NR cell (SSB) on a carrier.
type SimNRCell struct {
	PCI    int
	RelDB  float64
	Offset int
}

// SimCarrier is one synthetic downlink carrier.
type SimCarrier struct {
	Band     string
	CenterHz int64
	OccHz    int64   // occupied bandwidth
	DBRE     float64 // per-RE power at the reference gain (dBFS)
	LTE      []SimLTECell
	NR       *SimNRCell
	SSBHz    int64 // NR SS_REF
}

// SimTrueErrPPM is the frequency error of the simulated dongle.
const SimTrueErrPPM = 3.2

// simRefGainDB is the gain at which DBRE levels apply.
const simRefGainDB = 29.7

// DefaultSimCarriers is the synthetic band layout (not a real network).
var DefaultSimCarriers = []SimCarrier{
	{Band: "B28", CenterHz: 763_000_000, OccHz: 9_000_000, DBRE: -54,
		LTE: []SimLTECell{{Params: LTECellParams{PCI: 88, BWRB: 50, Ports: 2, Load: 0.6, SFN0: 17}, Offset: 3100}}},
	{Band: "B28", CenterHz: 773_000_000, OccHz: 9_360_000, DBRE: -57, SSBHz: 772_950_000,
		NR: &SimNRCell{PCI: 517, Offset: 11_000}},
	{Band: "B20", CenterHz: 796_000_000, OccHz: 9_000_000, DBRE: -48,
		LTE: []SimLTECell{
			{Params: LTECellParams{PCI: 123, BWRB: 50, Ports: 2, Load: 0.6, SFN0: 400}, Offset: 5000},
			{Params: LTECellParams{PCI: 124, BWRB: 50, Ports: 2, Load: 0.6, SFN0: 400}, RelDB: -7, Offset: 5000},
			{Params: LTECellParams{PCI: 301, BWRB: 50, Ports: 1, Load: 0.6, SFN0: 77, PHICHNg: 2}, RelDB: -4, Offset: 13_333},
		}},
	{Band: "B20", CenterHz: 806_000_000, OccHz: 9_000_000, DBRE: -58,
		LTE: []SimLTECell{{Params: LTECellParams{PCI: 57, BWRB: 50, Ports: 4, Load: 0.6, SFN0: 900, PHICHExt: true}, Offset: 700}}},
	{Band: "B20", CenterHz: 816_000_000, OccHz: 9_000_000, DBRE: -59,
		LTE: []SimLTECell{{Params: LTECellParams{PCI: 412, BWRB: 50, Ports: 2, Load: 0.6, SFN0: 3}, Offset: 16_000}}},
	{Band: "B8", CenterHz: 947_600_000, OccHz: 4_500_000, DBRE: -56,
		LTE: []SimLTECell{{Params: LTECellParams{PCI: 225, BWRB: 25, Ports: 2, Load: 0.6, SFN0: 640, PHICHNg: 1}, Offset: 9000}}},
	{Band: "B8", CenterHz: 958_400_000, OccHz: 180_000, DBRE: -50}, // narrowband carrier (no LTE)
}

const (
	simLoad    = 0.6
	simFloorRE = -80.0 // thermal floor per RE at the reference gain
	olaN       = 512
)

type simCell struct {
	gen    *lteGen
	nr     *nrGen
	amp    float32
	offset int
	cur    int64 // index of the cached frame/period
	buf    []complex64
}

type simCarrierState struct {
	c     SimCarrier
	cells []*simCell
	ph    float64 // mixer phase (rad)
}

// Sim is safe for concurrent SetCenter/SetGain/SetPPM and Generate.
type Sim struct {
	mu      sync.Mutex
	rng     *rand.Rand
	center  int64
	gainDB  float64
	ppm     int
	trueErr float64
	t       int64 // samples generated

	carriers []*simCarrierState

	fft      *dsp.CFFT
	win      []float32
	mask     []float32 // per OLA bin amplitude
	maskKey  [3]float64
	olaTail  []complex64
	olaOut   []complex64 // ready samples
	scratch  []complex64
	sig      []complex64
	tmp      []complex64
	clipped  int64
	produced int64
}

// NewSim creates a simulator for carriers.
func NewSim(carriers []SimCarrier, seed uint64) *Sim {
	s := &Sim{rng: rand.New(rand.NewPCG(seed, 0x5eed)), gainDB: simRefGainDB, trueErr: SimTrueErrPPM,
		fft: dsp.NewCFFT(olaN), win: make([]float32, olaN), olaTail: make([]complex64, olaN/2), scratch: make([]complex64, olaN)}
	for i := range s.win {
		s.win[i] = float32(math.Sin(math.Pi * (float64(i) + 0.5) / olaN))
	}
	for ci, c := range carriers {
		st := &simCarrierState{c: c}
		base := math.Pow(10, c.DBRE/20)
		for j, lc := range c.LTE {
			st.cells = append(st.cells, &simCell{gen: newLTEGen(lc.Params, seed+uint64(ci*16+j)),
				amp: float32(base * math.Pow(10, lc.RelDB/20)), offset: lc.Offset, cur: math.MinInt64})
		}
		if c.NR != nil {
			st.cells = append(st.cells, &simCell{nr: newNRGen(c.NR.PCI, simLoad, seed+uint64(ci*16)),
				amp: float32(base * math.Pow(10, c.NR.RelDB/20)), offset: c.NR.Offset, cur: math.MinInt64})
		}
		s.carriers = append(s.carriers, st)
	}
	return s
}

func (s *Sim) SetCenter(hz int64)     { s.mu.Lock(); s.center = hz; s.mu.Unlock() }
func (s *Sim) SetGain(db float64)     { s.mu.Lock(); s.gainDB = db; s.mu.Unlock() }
func (s *Sim) SetPPM(ppm int)         { s.mu.Lock(); s.ppm = ppm; s.mu.Unlock() }
func (s *Sim) Center() int64          { s.mu.Lock(); defer s.mu.Unlock(); return s.center }
func (s *Sim) setTrueErr(ppm float64) { s.mu.Lock(); s.trueErr = ppm; s.mu.Unlock() }

// loActual is the real LO frequency including the residual ppm error.
func (s *Sim) loActual() float64 {
	return float64(s.center) * (1 + (s.trueErr-float64(s.ppm))*1e-6)
}

// realActive reports whether a carrier's decodable part is rendered in
// the current window (else its whole band is noise).
func (s *Sim) realActive(c *SimCarrier) (bool, float64, float64) {
	if len(c.LTE) > 0 {
		return math.Abs(float64(c.CenterHz-s.center)) <= 420_000, float64(c.CenterHz), 540_000
	}
	if c.NR != nil {
		return math.Abs(float64(c.SSBHz-s.center)) <= 120_000, float64(c.SSBHz), 960_000
	}
	return false, 0, 0
}

// updateMask recomputes the per-bin noise amplitude for the tuning.
func (s *Sim) updateMask() {
	lo := s.loActual()
	key := [3]float64{lo, 0, 0}
	if s.mask != nil && key == s.maskKey {
		return
	}
	s.maskKey = key
	if s.mask == nil {
		s.mask = make([]float32, olaN)
	}
	binHz := float64(SampleRate) / olaN
	floor := math.Pow(10, simFloorRE/10)
	for k := range olaN {
		off := k
		if k >= olaN/2 {
			off = k - olaN
		}
		f := lo + float64(off)*binHz
		d := floor
		for _, cs := range s.carriers {
			c := &cs.c
			if math.Abs(f-float64(c.CenterHz)) > float64(c.OccHz)/2 {
				continue
			}
			if act, rc, half := s.realActive(c); act && math.Abs(f-rc) <= half {
				continue
			}
			d += math.Pow(10, c.DBRE/10) * simLoad
		}
		// d is power per 15 kHz RE; per OLA bin: d·binHz/15 kHz
		s.mask[k] = float32(math.Sqrt(d * binHz / scHz / 2))
	}
}

// noise appends n samples of shaped noise (sine-window overlap-add).
func (s *Sim) noise(n int) {
	for len(s.olaOut) < n {
		buf := s.scratch
		for k := range buf {
			a := s.mask[k]
			buf[k] = complex(a*float32(s.rng.NormFloat64()), a*float32(s.rng.NormFloat64()))
		}
		s.fft.Inverse(buf)
		// window (normalised so OLA of w² sums to 1); per-bin variance
		// already gives the time-domain power
		for i := range buf {
			buf[i] *= complex(s.win[i], 0)
		}
		h := olaN / 2
		for i := range h {
			s.olaOut = append(s.olaOut, s.olaTail[i]+buf[i])
		}
		copy(s.olaTail, buf[h:])
	}
}

// cellSamples adds cell samples for absolute times [t, t+n) to dst.
func (c *simCell) add(dst []complex64, t int64) {
	blk := int64(frameLen)
	if c.nr != nil {
		blk = nrPeriod
	}
	if c.buf == nil {
		c.buf = make([]complex64, blk)
	}
	for i := range dst {
		at := t + int64(i) - int64(c.offset)
		idx := floorDiv(at, blk)
		if idx != c.cur {
			c.cur = idx
			if c.gen != nil {
				c.gen.frame(int((idx%1024+1024+int64(c.gen.p.SFN0))%1024), c.buf)
			} else {
				c.nr.period(c.buf)
			}
		}
		dst[i] += c.buf[at-idx*blk] * complex(c.amp, 0)
	}
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// Generate fills p with u8 IQ (len(p)/2 samples).
func (s *Sim) Generate(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p) / 2
	s.updateMask()
	s.noise(n)
	if cap(s.sig) < n {
		s.sig = make([]complex64, n)
	}
	sig := s.sig[:n]
	copy(sig, s.olaOut[:n])
	s.olaOut = append(s.olaOut[:0], s.olaOut[n:]...)
	lo := s.loActual()
	if cap(s.tmp) < n {
		s.tmp = make([]complex64, n)
	}
	tmp := s.tmp[:n]
	for _, cs := range s.carriers {
		act, rc, _ := s.realActive(&cs.c)
		if !act || len(cs.cells) == 0 {
			continue
		}
		clear(tmp)
		for _, c := range cs.cells {
			c.add(tmp, s.t)
		}
		w := 2 * math.Pi * (rc - lo) / SampleRate
		rot := complex(math.Cos(cs.ph), math.Sin(cs.ph))
		step := complex(math.Cos(w), math.Sin(w))
		for i, v := range tmp {
			if i&1023 == 0 { // renormalise the recurrence
				rot /= complex(math.Hypot(real(rot), imag(rot)), 0)
			}
			sig[i] += v * complex64(rot)
			rot *= step
		}
		cs.ph = math.Mod(cs.ph+w*float64(n), 2*math.Pi)
	}
	g := float32(math.Pow(10, (s.gainDB-simRefGainDB)/20)) * 127.5
	for i, v := range sig {
		re := real(v)*g + 127.5
		im := imag(v)*g + 127.5
		p[2*i], p[2*i+1] = s.q(re), s.q(im)
	}
	s.produced += int64(n)
	s.t += int64(n)
}

func (s *Sim) q(v float32) byte {
	if v <= 0 {
		s.clipped++
		return 0
	}
	if v >= 255 {
		s.clipped++
		return 255
	}
	return byte(v + 0.5)
}
