package fm

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
)

// Signal chain (all rates exact integers):
//
//	u8 IQ 1.2 MS/s -> mix station (+250 kHz) to 0 Hz -> channel FIR ÷5 ->
//	240 kS/s complex -> polar discriminator -> MPX (1.0 = 75 kHz deviation)
//	MPX -> 19 kHz pilot PLL (stereo detect, 38 kHz reference)
//	MPX -> 15 kHz lowpass ÷5 -> L+R ; MPX·2sin(2θ) -> 15 kHz lowpass ÷5 -> L−R
//	-> blend -> 50 µs de-emphasis -> 48 kHz s16 stereo
//	MPX -> RDS (57 kHz) -> groups
const (
	IQRate     = 1_200_000
	MPXRate    = 240_000
	AudioRate  = 48_000
	chanDecim  = IQRate / MPXRate
	audioDecim = MPXRate / AudioRate
	// TuneOffset: the tuner centre sits this far below the station so the
	// station is clear of the DC spike.
	TuneOffset = 250_000
	deviation  = 75_000
)

// DemodStats is a snapshot of the demodulator meters.
type DemodStats struct {
	ChanPow   float64 // mean |z|² of the station channel (full scale = 1)
	WidePow   float64 // mean |z|² of the whole IQ band
	ClipFrac  float64 // fraction of I/Q bytes at 0 or 255
	PilotAmp  float64 // pilot amplitude relative to 75 kHz deviation
	PilotSNR  float64 // dB, pilot vs noise in the PLL bandwidth
	Locked    bool    // pilot PLL locked
	Blend     float64 // 0 = mono, 1 = full stereo
	Stereo    bool    // stereo output active
	RDSSynced bool
	Valid     bool // at least one chunk processed since reset
}

type pilotPLL struct {
	theta, freq float64 // rad, rad/sample
	nominal     float64
	eLP         float64
	iLP, qLP    float64 // pilot in-phase (amplitude/2) and quadrature
	qVar        float64 // variance of qLP (noise)
	n           int
}

func (p *pilotPLL) reset() {
	p.nominal = 2 * math.Pi * 19000 / MPXRate
	p.theta, p.freq = 0, p.nominal
	p.eLP, p.iLP, p.qLP, p.qVar, p.n = 0, 0, 0, 1e-6, 0
}

const (
	pllA    = 2 * math.Pi * 300 / MPXRate // detector pre-filter
	pllLPA  = 2 * math.Pi * 15 / MPXRate  // amplitude / lock filters
	pllVarA = 2 * math.Pi * 1 / MPXRate
	pllWn   = 2 * math.Pi * 12 / MPXRate // loop natural frequency
	pllKp   = 2 * 0.707 * pllWn
	pllKi   = pllWn * pllWn
)

// step advances the PLL by one MPX sample and returns sin(2θ) (the 38 kHz
// reference) and sin(θ)/cos(θ).
func (p *pilotPLL) step(x float32) (s2 float32) {
	s, c := math.Sincos(p.theta)
	xf := float64(x)
	pd := xf * c // ≈ (A/2)·sin(θp − θ)
	p.iLP += pllLPA * (xf*s - p.iLP)
	p.qLP += pllLPA * (pd - p.qLP)
	p.qVar += pllVarA * (p.qLP*p.qLP - p.qVar)
	norm := max(p.iLP, 0.004)
	p.eLP += pllA * (pd/norm - p.eLP)
	e := max(-1, min(1, p.eLP))
	p.freq += pllKi * e
	if d := p.freq - p.nominal; d > 0.002 || d < -0.002 { // ±76 Hz pull range
		p.freq = p.nominal + max(-0.002, min(0.002, d))
	}
	p.theta += p.freq + pllKp*e
	if p.theta > math.Pi {
		p.theta -= 2 * math.Pi
	}
	return float32(2 * s * c)
}

// Demod demodulates one FM station from 1.2 MS/s u8 IQ.
type Demod struct {
	mixRe, mixIm [24]float32 // e^{-j2π·250k·n/1.2M}; period 24 samples
	mixIdx       int
	wi, wq       []float32
	chI, chQ     *dsp.FIRDecim
	di, dq       []float32
	prevI, prevQ float32
	mpx, side    []float32
	pll          pilotPLL
	monoF, sideF *dsp.FIRDecim
	mono, sideO  []float32
	deL, deR     deemph
	pcm          []int16
	rdsd         *rdsDemod
	sync         rdsSync
	RDS          *rdsState

	stereoOn bool
	tauSec   float64
	blend    float64

	stats DemodStats
	init  bool
}

// NewDemod creates a demodulator; tauUS is the de-emphasis time constant
// in µs (50 in Europe, 75 in the Americas, 0 = off).
func NewDemod(tauUS int) *Demod {
	d := &Demod{stereoOn: true, RDS: newRDSState()}
	for i := range d.mixRe {
		a := -2 * math.Pi * TuneOffset * float64(i) / IQRate
		d.mixRe[i], d.mixIm[i] = float32(math.Cos(a)), float32(math.Sin(a))
	}
	fs := float64(IQRate)
	ct := dsp.KaiserLowpass(dsp.KaiserTaps(60, 40_000, fs), 118_000, fs, 60)
	d.chI, d.chQ = dsp.NewFIRDecim(ct, chanDecim), dsp.NewFIRDecim(ct, chanDecim)
	ms := float64(MPXRate)
	at := dsp.KaiserLowpass(dsp.KaiserTaps(65, 3_400, ms), 16_600, ms, 65)
	d.monoF, d.sideF = dsp.NewFIRDecim(at, audioDecim), dsp.NewFIRDecim(at, audioDecim)
	d.rdsd = newRDSDemod()
	d.sync.onGroup = d.RDS.group
	d.SetDeemphasis(tauUS)
	d.Reset()
	return d
}

// SetDeemphasis sets the de-emphasis time constant in µs.
func (d *Demod) SetDeemphasis(tauUS int) {
	d.tauSec = float64(tauUS) * 1e-6
	d.deL, d.deR = newDeemph(d.tauSec, AudioRate), newDeemph(d.tauSec, AudioRate)
}

// SetStereo enables or disables stereo decoding (mono output when off).
func (d *Demod) SetStereo(on bool) { d.stereoOn = on }

// Reset clears all filter/PLL/RDS state (after a retune).
func (d *Demod) Reset() {
	d.mixIdx = 0
	d.chI.Reset()
	d.chQ.Reset()
	d.monoF.Reset()
	d.sideF.Reset()
	d.prevI, d.prevQ = 0, 0
	d.pll.reset()
	d.rdsd.reset()
	d.sync.reset()
	d.RDS.reset()
	d.blend = 0
	d.stats = DemodStats{}
	d.init = false
	d.deL.y, d.deR.y = 0, 0
}

// Stats returns the current meters.
func (d *Demod) Stats() DemodStats { return d.stats }

func grow(b []float32, n int) []float32 {
	if cap(b) < n {
		return make([]float32, n, n+n/4)
	}
	return b[:n]
}

// Process demodulates a chunk of u8 IQ (even length). When wantAudio is
// set, the 48 kHz stereo PCM produced from this chunk is returned
// (interleaved L,R; valid until the next call), else audio filtering is
// skipped and nil is returned.
func (d *Demod) Process(iq []byte, wantAudio bool) []int16 {
	n := len(iq) / 2
	if n == 0 {
		return nil
	}
	d.wi, d.wq = grow(d.wi, n), grow(d.wq, n)
	wi, wq := d.wi, d.wq
	var clip int
	var wpow float64
	k := d.mixIdx
	for i := range n {
		bi, bq := iq[2*i], iq[2*i+1]
		if bi == 0 || bi == 255 {
			clip++
		}
		if bq == 0 || bq == 255 {
			clip++
		}
		x, y := dsp.U8LUT[bi], dsp.U8LUT[bq]
		wpow += float64(x*x + y*y)
		c, s := d.mixRe[k], d.mixIm[k]
		wi[i] = x*c - y*s
		wq[i] = x*s + y*c
		if k++; k == 24 {
			k = 0
		}
	}
	d.mixIdx = k
	d.di = d.chI.Process(wi, d.di[:0])
	d.dq = d.chQ.Process(wq, d.dq[:0])

	m := len(d.di)
	d.mpx = grow(d.mpx, m)
	if wantAudio {
		d.side = grow(d.side, m)
	}
	var cpow float64
	const scale = MPXRate / (2 * math.Pi * deviation)
	pi, pq := d.prevI, d.prevQ
	for i := range m {
		zi, zq := d.di[i], d.dq[i]
		cpow += float64(zi*zi + zq*zq)
		// z·conj(prev)
		re := float64(zi*pi + zq*pq)
		im := float64(zq*pi - zi*pq)
		d.mpx[i] = float32(math.Atan2(im, re) * scale)
		pi, pq = zi, zq
	}
	d.prevI, d.prevQ = pi, pq

	for i, x := range d.mpx {
		s2 := d.pll.step(x)
		if wantAudio {
			d.side[i] = x * 2 * s2
		}
	}
	d.pll.n += m
	p := &d.pll

	d.rdsd.process(d.mpx, d.sync.push)
	br := d.sync.blockRate()
	d.RDS.setQuality(br, d.sync.synced)

	// meters (smoothed over ~0.3 s)
	cp, wp, cf := cpow/float64(max(m, 1)), wpow/float64(n), float64(clip)/float64(2*n)
	if !d.init {
		d.stats.ChanPow, d.stats.WidePow, d.stats.ClipFrac = cp, wp, cf
		d.init = true
	} else {
		a := math.Min(1, float64(n)/(0.3*IQRate))
		d.stats.ChanPow += a * (cp - d.stats.ChanPow)
		d.stats.WidePow += a * (wp - d.stats.WidePow)
		d.stats.ClipFrac += a * (cf - d.stats.ClipFrac)
	}
	amp := 2 * p.iLP
	snr := 10 * math.Log10(math.Max(p.iLP*p.iLP, 1e-12)/math.Max(p.qVar, 1e-12))
	locked := p.n > MPXRate/4 && amp > 0.02 && math.Abs(p.qLP) < 0.5*p.iLP && snr > 6
	target := 0.0
	if locked && d.stereoOn {
		target = math.Max(0, math.Min(1, (snr-8)/12))
	}
	// blend moves at most ~2/s to avoid pumping
	step := 2 * float64(n) / IQRate
	d.blend += math.Max(-step, math.Min(step, target-d.blend))
	d.stats.PilotAmp, d.stats.PilotSNR, d.stats.Locked = amp, snr, locked
	d.stats.Blend = d.blend
	d.stats.Stereo = locked && d.stereoOn && d.blend > 0.3
	d.stats.RDSSynced = d.sync.synced
	d.stats.Valid = true

	if !wantAudio {
		return nil
	}
	d.mono = d.monoF.Process(d.mpx, d.mono[:0])
	d.sideO = d.sideF.Process(d.side, d.sideO[:0])
	na := min(len(d.mono), len(d.sideO))
	if cap(d.pcm) < 2*na {
		d.pcm = make([]int16, 2*na, 2*na+2*na/4)
	}
	d.pcm = d.pcm[:2*na]
	b := float32(d.blend)
	const gain = 32767 * 1.0
	for i := range na {
		mo, si := d.mono[i], d.sideO[i]*b
		l := d.deL.step(mo + si)
		r := d.deR.step(mo - si)
		d.pcm[2*i] = toS16(l * gain)
		d.pcm[2*i+1] = toS16(r * gain)
	}
	return d.pcm
}

func toS16(v float32) int16 {
	if v > 32767 {
		return 32767
	}
	if v < -32768 {
		return -32768
	}
	return int16(v)
}
