package ais

import "math"

// Native AIS demodulator for 8-bit unsigned IQ from rtl_sdr.
//
// The dongle is tuned to 162.000 MHz at 288 kS/s, which puts AIS 1
// (161.975 MHz, "A") at -25 kHz and AIS 2 (162.025 MHz, "B") at +25 kHz,
// both clear of the DC spike. Each channel is extracted by one complex
// band-pass FIR evaluated only at every 6th input sample (the mixer is
// folded into the taps), giving 48 kS/s = 5 samples per 9600 bd symbol.
//
// Per channel: FM discriminator (phase difference) -> 3-tap smoothing ->
// slow DC (frequency offset) removal -> hard slicer. Symbol timing uses
// phase diversity: five slicers sample at each of the five sub-symbol
// phases in parallel, each with its own NRZI/HDLC state, and the first
// CRC-valid copy of a frame wins (duplicates from neighbouring phases are
// dropped). At 5 sps the worst-case timing error is 0.1 symbol, and the
// TX bit clock (±50 ppm) drifts < 0.07 symbol over a 5-slot frame, so no
// per-frame timing loop is needed.

const (
	SampleRate  = 288000    // rtl_sdr sample rate (S/s)
	CenterHz    = 162000000 // tuned frequency
	ChanOffset  = 25000     // channel offset from center (Hz)
	FreqA       = CenterHz - ChanOffset
	FreqB       = CenterHz + ChanOffset
	decim       = 6
	ChanRate    = SampleRate / decim // 48 kS/s
	Baud        = 9600
	sps         = ChanRate / Baud // 5 samples per symbol
	firTaps     = 64
	rotPeriod   = 48     // outputs per mixer period: 6*25k/288k = 25/48 cycle per output
	powRingSize = 8192   // >= longest frame in samples
	deviation   = 2400.0 // GMSK h=0.5 at 9600 bd
	// discriminator scale: phase step at peak deviation -> 1.0
	discScale = ChanRate / (2 * math.Pi * deviation)

	minFrameBytes = 11  // 72-bit msg (type 7/10/13) + FCS
	maxFrameBytes = 160 // up to 5 slots incl. FCS
)

// Frame is one decoded AIS message (payload without FCS). Data is only
// valid during the sink callback.
type Frame struct {
	Data    []byte
	Bits    int     // payload length in bits
	Channel byte    // 'A' or 'B' (0 if unknown)
	Signal  float64 // mean power relative to full scale (0..1), -1 = unknown
}

// Demod is a streaming two-channel AIS demodulator. Not safe for
// concurrent use.
type Demod struct {
	lut  [256]float32
	x    []float32 // interleaved IQ: firTaps-1 history + current chunk
	next int       // index (in samples) of the next decimation point
	rot  int       // mixer phase index 0..rotPeriod-1

	// Reversed band-pass taps per channel (index 0 multiplies the oldest
	// sample of the window).
	tr, ti [2][firTaps]float32
	// Output rotation e^{-jωn} per output index mod rotPeriod.
	rr, ri [2][rotPeriod]float32

	ch [2]channel

	Samples uint64 // input samples processed
}

// NewDemod returns a demodulator for SampleRate IQ centred on CenterHz.
func NewDemod() *Demod {
	d := &Demod{}
	for i := range d.lut {
		d.lut[i] = (float32(i) - 127.4) / 128
	}
	// Low-pass prototype: windowed sinc (Blackman), cutoff 7.2 kHz (best
	// sensitivity in tests; still tolerant of ±1 kHz carrier error).
	var h [firTaps]float64
	fc := 7200.0 / SampleRate
	var sum float64
	for k := range h {
		t := float64(k) - float64(firTaps-1)/2
		s := 2 * fc
		if t != 0 {
			s = math.Sin(2*math.Pi*fc*t) / (math.Pi * t)
		}
		w := 0.42 - 0.5*math.Cos(2*math.Pi*float64(k)/float64(firTaps-1)) + 0.08*math.Cos(4*math.Pi*float64(k)/float64(firTaps-1))
		h[k] = s * w
		sum += h[k]
	}
	for c := 0; c < 2; c++ {
		off := -float64(ChanOffset)
		if c == 1 {
			off = ChanOffset
		}
		w := 2 * math.Pi * off / SampleRate
		// y[n] = sum_k h[k] x[n-k] e^{-jw(n-k)} = e^{-jwn} sum_k (h[k] e^{jwk}) x[n-k]
		for k := 0; k < firTaps; k++ {
			g := h[k] / sum
			d.tr[c][firTaps-1-k] = float32(g * math.Cos(w*float64(k)))
			d.ti[c][firTaps-1-k] = float32(g * math.Sin(w*float64(k)))
		}
		for m := 0; m < rotPeriod; m++ {
			ph := -w * float64(m*decim)
			d.rr[c][m] = float32(math.Cos(ph))
			d.ri[c][m] = float32(math.Sin(ph))
		}
		d.ch[c].id = 'A' + byte(c)
		d.ch[c].init()
	}
	d.x = make([]float32, 2*(firTaps-1), 2*(firTaps-1+131072))
	d.next = firTaps - 1
	return d
}

// Process demodulates a chunk of interleaved unsigned 8-bit IQ and calls
// emit for each CRC-valid frame.
func (d *Demod) Process(iq []byte, emit func(*Frame)) {
	n := len(iq) / 2
	if n == 0 {
		return
	}
	d.Samples += uint64(n)
	hist := firTaps - 1
	x := d.x[:2*hist]
	lut := &d.lut
	if cap(x) < 2*(hist+n) {
		nx := make([]float32, 2*hist, 2*(hist+n))
		copy(nx, x)
		x = nx
	}
	x = x[:2*(hist+n)]
	dst := x[2*hist:]
	for i, b := range iq[:2*n] {
		dst[i] = lut[b]
	}
	d.x = x
	total := hist + n
	pos := d.next
	for ; pos < total; pos += decim {
		win := x[2*(pos-hist) : 2*(pos+1)]
		var ar, ai, br, bi float32
		tar, tai := &d.tr[0], &d.ti[0]
		tbr, tbi := &d.tr[1], &d.ti[1]
		for k := 0; k < firTaps; k++ {
			xr, xi := win[2*k], win[2*k+1]
			ar += tar[k]*xr - tai[k]*xi
			ai += tar[k]*xi + tai[k]*xr
			br += tbr[k]*xr - tbi[k]*xi
			bi += tbr[k]*xi + tbi[k]*xr
		}
		r := d.rot
		d.ch[0].sample(ar*d.rr[0][r]-ai*d.ri[0][r], ar*d.ri[0][r]+ai*d.rr[0][r], emit)
		d.ch[1].sample(br*d.rr[1][r]-bi*d.ri[1][r], br*d.ri[1][r]+bi*d.rr[1][r], emit)
		if r++; r == rotPeriod {
			r = 0
		}
		d.rot = r
	}
	// keep the last hist samples for the next chunk
	copy(d.x, x[2*(total-hist):2*total])
	d.x = d.x[:2*hist]
	d.next = pos - (total - hist)
	d.ch[0].flushReject()
	d.ch[1].flushReject()
}

// ChannelStats are cumulative per-channel counters.
type ChannelStats struct {
	Frames   uint64  // CRC-valid frames emitted
	Rejected uint64  // bursts with an HDLC frame that failed the CRC
	NoisePow float64 // noise floor, power relative to full scale
}

// Stats returns cumulative counters for channel 0 (A) or 1 (B).
func (d *Demod) Stats(c int) ChannelStats {
	ch := &d.ch[c]
	return ChannelStats{Frames: ch.frames, Rejected: ch.rejected, NoisePow: ch.noise}
}

// channel is the per-channel 48 kS/s chain.
type channel struct {
	id             byte
	prevRe, prevIm float32
	d1, d2         float32 // discriminator history (smoothing)
	dc             float32
	phase          int
	idx            int64 // absolute 48 kS/s sample index
	sl             [sps]slicer

	cum     float64 // cumulative power
	cumRing [powRingSize]float64

	noise      float64
	hasNoise   bool
	blockSum   float64
	blockN     int
	frames     uint64
	rejected   uint64
	lastValid  int64 // end index of the last emitted frame
	lastLen    int
	lastFCS    uint16
	pendReject int64 // end index of an uncommitted CRC failure, -1 = none
	lastReject int64

	frame Frame
}

func (c *channel) init() {
	for i := range c.sl {
		c.sl[i].ch = c
	}
	c.lastValid, c.pendReject, c.lastReject = -1e9, -1, -1e9
}

func (c *channel) sample(re, im float32, emit func(*Frame)) {
	p := float64(re*re + im*im)
	c.cum += p
	c.cumRing[c.idx&(powRingSize-1)] = c.cum
	c.blockSum += p
	if c.blockN++; c.blockN == 480 { // 10 ms
		b := c.blockSum / 480
		switch {
		case !c.hasNoise:
			c.noise, c.hasNoise = b, true
		case b < c.noise:
			c.noise += 0.3 * (b - c.noise)
		default:
			c.noise += 0.005 * (b - c.noise)
		}
		c.blockSum, c.blockN = 0, 0
	}

	// FM discriminator: arg(y[n] * conj(y[n-1]))
	dr := re*c.prevRe + im*c.prevIm
	di := im*c.prevRe - re*c.prevIm
	c.prevRe, c.prevIm = re, im
	v := float32(math.Atan2(float64(di), float64(dr))) * discScale
	s := 0.25*c.d2 + 0.5*c.d1 + 0.25*v
	c.d2, c.d1 = c.d1, v
	// frequency offset (DC) tracking only while a signal is present, so
	// noise between bursts doesn't pull it back to zero
	if p > 4*c.noise {
		c.dc += (s - c.dc) * (1.0 / 128)
	}
	c.sl[c.phase].symbol(s > c.dc, emit)
	if c.phase++; c.phase == sps {
		c.phase = 0
	}
	c.idx++
}

// meanPow returns the mean power over sample indices (from, to].
func (c *channel) meanPow(from, to int64) float64 {
	if to <= from || c.idx-from >= powRingSize {
		return -1
	}
	a := c.cumRing[from&(powRingSize-1)]
	b := c.cumRing[to&(powRingSize-1)]
	return (b - a) / float64(to-from)
}

const dupWindow = 8 * sps * 3 // samples (~3 bytes) for cross-phase duplicates

func (c *channel) emitFrame(buf []byte, start int64, emit func(*Frame)) {
	end := c.idx
	n := len(buf) - 2
	fcs := uint16(buf[n]) | uint16(buf[n+1])<<8
	if end-c.lastValid < dupWindow && c.lastLen == n && c.lastFCS == fcs {
		return // same frame from another sampling phase
	}
	sig := c.meanPow(start, end)
	if c.hasNoise && sig >= 0 && sig < 2*c.noise {
		return // CRC passed on (near) noise: almost certainly false
	}
	c.lastValid, c.lastLen, c.lastFCS = end, n, fcs
	if c.pendReject >= 0 && end-c.pendReject < 4*dupWindow {
		c.pendReject = -1
	}
	c.frames++
	c.frame = Frame{Data: buf[:n], Bits: n * 8, Channel: c.id, Signal: sig}
	emit(&c.frame)
}

// crcFail notes a byte-aligned, plausibly sized frame that failed the CRC.
// It counts only if the whole frame was well above the noise floor (a real
// burst rather than noise between flags), once per burst across phases,
// and not when another phase decoded the same burst.
func (c *channel) crcFail(start int64) {
	end := c.idx
	if end-c.lastValid < 4*dupWindow || end-c.lastReject < 4*dupWindow {
		return
	}
	if c.pendReject >= 0 && end-c.pendReject < 4*dupWindow {
		return
	}
	q := (end - start) / 4
	if !c.hasNoise || q <= 0 {
		return
	}
	thr := 4 * c.noise // 6 dB
	if c.meanPow(start, start+q) < thr || c.meanPow(end-q, end) < thr {
		return
	}
	c.flushRejectForce()
	c.pendReject = end
}

func (c *channel) flushRejectForce() {
	if c.pendReject >= 0 {
		c.rejected++
		c.lastReject = c.pendReject
		c.pendReject = -1
	}
}

// flushReject commits a pending CRC failure once no phase decoded it.
func (c *channel) flushReject() {
	if c.pendReject >= 0 && c.idx-c.pendReject > 8*dupWindow {
		c.flushRejectForce()
	}
}

// slicer is one sampling phase: NRZI decode, HDLC flags, de-stuffing,
// LSB-first byte assembly and the CRC check.
type slicer struct {
	ch      *channel
	level   bool
	ones    int
	inFrame bool
	nbits   int
	start   int64
	buf     [maxFrameBytes + 1]byte
}

func (s *slicer) symbol(level bool, emit func(*Frame)) {
	bit := level == s.level // NRZI: no transition = 1
	s.level = level
	if bit {
		s.ones++
		switch {
		case s.ones == 6: // flag or abort; decided by the next bit
			return
		case s.ones > 6: // abort / idle
			s.inFrame = false
			return
		}
		s.push(1)
		return
	}
	switch s.ones {
	case 6: // flag 01111110 complete
		s.ones = 0
		if s.inFrame && s.nbits >= 6 {
			s.nbits -= 6 // drop the flag's leading 0 + five 1s already pushed
			s.finish(emit)
		}
		s.inFrame, s.nbits, s.start = true, 0, s.ch.idx
		return
	case 5: // stuffed zero
		s.ones = 0
		return
	}
	s.ones = 0
	s.push(0)
}

func (s *slicer) push(b byte) {
	if !s.inFrame {
		return
	}
	i := s.nbits >> 3
	if i >= len(s.buf) {
		s.inFrame = false
		return
	}
	m := byte(1) << (s.nbits & 7)
	if b != 0 {
		s.buf[i] |= m
	} else {
		s.buf[i] &^= m
	}
	s.nbits++
}

func (s *slicer) finish(emit func(*Frame)) {
	if s.nbits&7 != 0 {
		return
	}
	n := s.nbits >> 3
	if n < minFrameBytes || n > maxFrameBytes {
		return
	}
	buf := s.buf[:n]
	if crc16(buf[:n-2]) == uint16(buf[n-2])|uint16(buf[n-1])<<8 {
		s.ch.emitFrame(buf, s.start, emit)
		return
	}
	s.ch.crcFail(s.start)
}

var crcTable = func() (t [256]uint16) {
	for i := range t {
		c := uint16(i)
		for k := 0; k < 8; k++ {
			if c&1 != 0 {
				c = c>>1 ^ 0x8408
			} else {
				c >>= 1
			}
		}
		t[i] = c
	}
	return
}()

// crc16 is the HDLC FCS (CRC-16-CCITT, reflected, init 0xFFFF, inverted).
func crc16(b []byte) uint16 {
	c := uint16(0xFFFF)
	for _, v := range b {
		c = c>>8 ^ crcTable[byte(c)^v]
	}
	return ^c
}
