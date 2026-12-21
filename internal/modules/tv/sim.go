package tv

import (
	"math"
	"math/cmplx"
	"math/rand/v2"
	"sync"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// Sim renders the u8 IQ an RTL-SDR at 16/7 MS/s would deliver when tuned
// into a synthetic UHF band. Each multiplex is rendered only where the
// detectors look: OFDM symbols with cyclic prefix (random QPSK data), the
// DVB-T continual pilots and TPS (with BCH parity and cell ID), and the
// DVB-T2 P1 preamble (C-A-B with the real S1/S2 sequences). Only the
// carriers inside the tuned slice are synthesised; frequency offsets are
// applied physically (integer carrier shift + per-symbol phase + residual
// rotation), so CFO estimation is exercised too. It is not a conformant
// modulator: no FEC, no T2 P2/L1, no scattered pilots.

// SimMux is one synthetic multiplex (not a real network).
type SimMux struct {
	Channel   int
	T2        bool
	K         int // FFT size in K
	GN, GD    int // guard interval
	S1        int // T2: 0 SISO, 1 MISO, 3 T2-Lite SISO, 4 T2-Lite MISO
	Mixed     bool
	FrameSyms int // T2 data symbols per frame
	// DVB-T TPS
	Const, Hier, CRHP, CRLP int
	CellID                  int     // -1: not signalled
	DB                      float64 // power of a fully occupied slice at the reference gain (dBFS)
	Offset                  int64   // timing offset (samples)
}

// DefaultSimMuxes is the synthetic band.
var DefaultSimMuxes = []SimMux{
	{Channel: 22, T2: true, K: 32, GN: 1, GD: 128, S1: 0, FrameSyms: 36, DB: -22, Offset: 1234},
	{Channel: 29, K: 8, GN: 1, GD: 8, Const: 2, CRHP: 1, CellID: 0x0451, DB: -24, Offset: 777},
	{Channel: 37, T2: true, K: 16, GN: 19, GD: 256, S1: 1, FrameSyms: 64, DB: -27, Offset: 40_000},
	{Channel: 43, K: 2, GN: 1, GD: 4, Const: 1, CRHP: 2, CellID: -1, DB: -26, Offset: 99},
	{Channel: 47, T2: true, K: 8, GN: 1, GD: 16, S1: 3, Mixed: true, FrameSyms: 120, DB: -30, Offset: 5000},
}

const (
	SimTrueErrPPM = 1.7   // frequency error of the simulated dongle
	simRefGainDB  = 29.7  // gain at which SimMux.DB applies
	simNoiseDB    = -44.0 // noise floor (dBFS over the slice) at the reference gain
	simInSlice    = 1_020_000.0
)

// s2Of returns the S2 value of a T2 mux.
func (m SimMux) s2() int {
	t2gi := (m.GN == 1 && m.GD == 128) || m.GN == 19
	f := map[int]int{2: 0, 8: 1, 4: 2, 1: 3, 16: 4, 32: 5}[m.K]
	if t2gi && m.K == 8 {
		f = 6
	} else if t2gi && m.K == 32 {
		f = 7
	}
	v := f << 1
	if m.Mixed {
		v |= 1
	}
	return v
}

type simMux struct {
	m       SimMux
	mode    ofdmMode
	fft     *dsp.CFFT
	p1      [384]float32
	wk      []float32 // 1-2w_k
	tpsSign [4][68]float32
	isCP    map[int]bool
	isTPS   map[int]bool
	cur     int64
	curLo   float64
	buf     []complex64
	rng     *rand.Rand
}

func newSimMux(m SimMux, seed uint64) *simMux {
	s := &simMux{m: m, mode: ofdmMode{K: m.K, GN: m.GN, GD: m.GD}, cur: math.MinInt64,
		rng: rand.New(rand.NewPCG(seed, uint64(m.Channel)))}
	s.fft = dsp.NewCFFT(s.mode.N())
	if m.T2 {
		s.p1 = p1Symbols(m.S1, m.s2())
		return s
	}
	kmax, _ := s.mode.carriers()
	s.wk = make([]float32, kmax)
	reg := 0x7ff
	for k := range s.wk {
		s.wk[k] = 1 - 2*float32(reg&1)
		nb := (reg>>2 ^ reg) & 1
		reg = reg>>1 | nb<<10
	}
	cps, tpss := tpsCarrierSets(m.K)
	s.isCP, s.isTPS = map[int]bool{}, map[int]bool{}
	for _, k := range cps {
		s.isCP[int(k)] = true
	}
	for _, k := range tpss {
		s.isTPS[int(k)] = true
	}
	for f := range 4 {
		bits := simTPSBits(m, f)
		sg := float32(1)
		for l := range 68 {
			if l > 0 && bits[l] == 1 {
				sg = -sg
			}
			s.tpsSign[f][l] = sg
		}
	}
	return s
}

// simTPSBits builds the 68 TPS bits of frame f (0..3) for m.
func simTPSBits(m SimMux, f int) []byte {
	s := make([]byte, 68)
	set := func(hi, lo, v int) {
		for i := hi; i >= lo; i-- {
			s[i] = byte(v & 1)
			v >>= 1
		}
	}
	if f%2 == 0 {
		set(16, 1, 0x35ee)
	} else {
		set(16, 1, 0xca11)
	}
	if m.CellID >= 0 {
		set(22, 17, 0x1f)
	} else {
		set(22, 17, 0x17)
	}
	set(24, 23, f)
	set(26, 25, m.Const)
	set(29, 27, m.Hier)
	set(32, 30, m.CRHP)
	set(35, 33, m.CRLP)
	set(37, 36, map[int]int{32: 0, 16: 1, 8: 2, 4: 3}[m.GD])
	set(39, 38, map[int]int{2: 0, 8: 1}[m.K])
	if m.CellID >= 0 {
		if f%2 == 0 {
			set(47, 40, m.CellID>>8&0xff)
		} else {
			set(47, 40, m.CellID&0xff)
		}
	}
	p := tpsParity(s)
	for i := range 14 {
		s[54+i] = byte(p >> i & 1)
	}
	return s
}

func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// add adds the mux signal for absolute sample times [t0, t0+len(dst)) as
// seen by an LO at lo Hz.
func (s *simMux) add(dst []complex64, t0 int64, lo float64) {
	fm := float64(ChannelHz(s.m.Channel))
	if math.Abs(fm-lo) > 3.81e6+simInSlice {
		return
	}
	i1 := math.Round((fm - lo) / fSH)
	resid := (fm - lo) - i1*fSH
	amp := math.Pow(10, s.m.DB/20)
	ns := int64(s.mode.Ns())
	frame := ns
	if s.m.T2 {
		frame = 512 + int64(s.m.FrameSyms)*ns
	}
	w := 2 * math.Pi * resid / fs
	for i := range dst {
		at := t0 + int64(i) - s.m.Offset
		var unit, pos, start int64
		isP1 := false
		if s.m.T2 {
			fr := floorDiv(at, frame)
			p := at - fr*frame
			if p < 512 {
				unit, pos, start, isP1 = fr*int64(s.m.FrameSyms+1), p, fr*frame, true
			} else {
				j := (p - 512) / ns
				unit, pos, start = fr*int64(s.m.FrameSyms+1)+1+j, (p-512)%ns, fr*frame+512+j*ns
			}
		} else {
			unit = floorDiv(at, ns)
			pos, start = at-unit*ns, unit*ns
		}
		if unit != s.cur || lo != s.curLo {
			s.cur, s.curLo = unit, lo
			if isP1 {
				s.renderP1(int(i1), start+s.m.Offset, amp)
			} else {
				s.renderSym(unit, int(i1), start+s.m.Offset, amp)
			}
		}
		ph := w * float64(t0+int64(i))
		dst[i] += s.buf[pos] * complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
	}
}

// renderSym renders OFDM symbol `unit` (CP + useful part) whose CP starts
// at absolute sample ts, shifted by i1 P1 bins (= i1·K data bins).
func (s *simMux) renderSym(unit int64, i1 int, ts int64, amp float64) {
	n, l := s.mode.N(), s.mode.L()
	kmax, kc := s.mode.carriers()
	df := s.mode.df()
	ish := i1 * s.m.K
	X := make([]complex64, n)
	q := float32(1 / math.Sqrt2)
	tf, tl := 0, 0
	if !s.m.T2 {
		tl = int(((unit % 68) + 68) % 68)
		tf = int(((floorDiv(unit, 68) % 4) + 4) % 4)
	}
	for k := range kmax {
		rel := k - kc + ish
		if math.Abs(float64(rel)*df) > simInSlice {
			continue
		}
		var v complex64
		switch {
		case s.isCP[k]:
			v = complex(4.0/3*s.wk[k], 0)
		case s.isTPS[k]:
			v = complex(s.wk[k]*s.tpsSign[tf][tl], 0)
		default:
			v = complex(q*float32(1-2*s.rng.IntN(2)), q*float32(1-2*s.rng.IntN(2)))
		}
		X[((rel%n)+n)%n] = v
	}
	s.fft.Inverse(X)
	tu := ts + int64(l)
	c := cmplx.Rect(amp/math.Sqrt(float64(n)), 2*math.Pi*float64(int64(i1)*tu%256)/256)
	sc := complex64(c)
	if cap(s.buf) < n+l {
		s.buf = make([]complex64, n+l)
	}
	s.buf = s.buf[:n+l]
	copy(s.buf[:l], X[n-l:])
	copy(s.buf[l:], X)
	for i := range s.buf {
		s.buf[i] *= sc
	}
}

// renderP1 renders the P1 symbol starting at absolute sample ts.
func (s *simMux) renderP1(i1 int, ts int64, amp float64) {
	X := make([]complex64, 1024)
	S := make([]complex64, 1024)
	for i, k := range p1Carriers {
		rel := int(k) - 426
		if math.Abs(float64(rel+i1)*fSH) > simInSlice {
			continue
		}
		X[(rel+1024)%1024] = complex(s.p1[i], 0)
		S[(rel+1+1024)%1024] = complex(s.p1[i], 0)
	}
	f := dsp.NewCFFT(1024)
	f.Inverse(X)
	f.Inverse(S)
	tx := make([]complex64, 0, 2048) // T-rate: C A B
	tx = append(tx, S[:542]...)
	tx = append(tx, X...)
	tx = append(tx, S[542:]...)
	if cap(s.buf) < 512 {
		s.buf = make([]complex64, 512)
	}
	s.buf = s.buf[:512]
	var p float64
	for j := range 512 {
		ph := 2 * math.Pi * float64(i1) * float64(4*j) / 1024
		v := tx[4*j] * complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
		s.buf[j] = v
		p += float64(dsp.Abs2(v))
	}
	// match the data symbols' power in the slice
	target := amp * amp * 2 * simInSlice / fs
	sc := complex64(cmplx.Rect(math.Sqrt(target/(p/512)), 2*math.Pi*float64(int64(i1)*ts%256)/256))
	for j := range s.buf {
		s.buf[j] *= sc
	}
}

// Sim implements sdr.SimGen.
type Sim struct {
	mu      sync.Mutex
	rng     *rand.Rand
	center  int64
	gainDB  float64
	ppm     int
	trueErr float64
	t       int64
	muxes   []*simMux
	sig     []complex64
}

// NewSim creates a simulator for muxes.
func NewSim(muxes []SimMux, seed uint64) *Sim {
	s := &Sim{rng: rand.New(rand.NewPCG(seed, 0x7e1e)), gainDB: simRefGainDB, trueErr: SimTrueErrPPM, center: ChannelHz(FirstCh)}
	for i, m := range muxes {
		s.muxes = append(s.muxes, newSimMux(m, seed+uint64(i)))
	}
	return s
}

func (s *Sim) SetCenter(hz int64) { s.mu.Lock(); s.center = hz; s.mu.Unlock() }
func (s *Sim) SetGain(db float64) { s.mu.Lock(); s.gainDB = db; s.mu.Unlock() }
func (s *Sim) SetPPM(ppm int)     { s.mu.Lock(); s.ppm = ppm; s.mu.Unlock() }

// complexBlock renders n complex samples (full scale 1 at the reference gain).
func (s *Sim) complexBlock(n int) []complex64 {
	if cap(s.sig) < n {
		s.sig = make([]complex64, n)
	}
	sig := s.sig[:n]
	sd := float32(math.Sqrt(math.Pow(10, simNoiseDB/10) / 2))
	for i := range sig {
		sig[i] = complex(sd*float32(s.rng.NormFloat64()), sd*float32(s.rng.NormFloat64()))
	}
	lo := float64(s.center) * (1 + (s.trueErr-float64(s.ppm))*1e-6)
	for _, m := range s.muxes {
		m.add(sig, s.t, lo)
	}
	s.t += int64(n)
	return sig
}

// Generate fills p with u8 IQ.
func (s *Sim) Generate(p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sig := s.complexBlock(len(p) / 2)
	g := float32(math.Pow(10, (s.gainDB-simRefGainDB)/20)) * 127.5
	for i, v := range sig {
		p[2*i], p[2*i+1] = q8(real(v)*g+127.5), q8(imag(v)*g+127.5)
	}
}

func q8(v float32) byte {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return byte(v + 0.5)
}
