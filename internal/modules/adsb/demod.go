package adsb

import (
	"math"
	"sync"
)

// Native Mode S demodulator for 8-bit unsigned IQ at 2.4 MS/s, modelled on
// dump1090-fa's demod_2400: at 2.4 MS/s one half-bit (0.5 us) spans 1.2
// samples, so the bit grid drifts by 1/5 sample per half-bit. Each bit is
// sliced with weights matching its sub-sample phase, and every preamble is
// tried at 5 phase offsets with the best-scoring decode kept.

const (
	DemodSampleRate = 2400000
	// samples needed after a preamble start to hold a full 112-bit frame
	demodSpan = 19 + 2 + 112*12/5 + 4
)

var (
	magOnce sync.Once
	magLUT  []uint16 // (I<<8|Q) -> magnitude scaled so full scale = 65535
)

func initMagLUT() {
	magOnce.Do(func() {
		magLUT = make([]uint16, 65536)
		for i := 0; i < 256; i++ {
			for q := 0; q < 256; q++ {
				fi := (float64(i) - 127.4) / 128
				fq := (float64(q) - 127.4) / 128
				m := math.Sqrt(fi*fi+fq*fq) * 65535
				if m > 65535 {
					m = 65535
				}
				magLUT[i<<8|q] = uint16(m + 0.5)
			}
		}
	})
}

// Demod is a streaming demodulator. It is not safe for concurrent use.
type Demod struct {
	mag  []uint16
	tail int // samples carried over from the previous chunk
	skip int // samples of the carried tail already consumed by a message

	cand [5][14]byte
	out  [14]byte

	known     map[uint32]int64 // ICAO -> last-seen chunk counter (address/parity filter)
	chunks    int64
	lastPrune int64

	// Counters (cumulative). Read them from the goroutine calling Process.
	Preambles uint64 // preambles that passed the shape/SNR checks
	Emitted   uint64 // frames handed to the sink
	Samples   uint64 // samples processed
	// NoisePow is the mean magnitude^2 of the last chunk relative to full
	// scale (1.0 = 0 dBFS); dominated by the noise floor.
	NoisePow float64
}

func NewDemod() *Demod {
	initMagLUT()
	return &Demod{known: make(map[uint32]int64)}
}

// MarkKnown seeds the address filter (e.g. from tracked aircraft).
func (d *Demod) MarkKnown(icao uint32) { d.known[icao] = d.chunks }

// Process demodulates a chunk of interleaved unsigned 8-bit IQ. emit is
// called for each frame; the slice is only valid during the call. sigPow is
// the mean signal power over the frame relative to full scale (0..1).
func (d *Demod) Process(iq []byte, emit func(frame []byte, sigPow float64)) {
	n := len(iq) / 2
	if n == 0 {
		return
	}
	d.chunks++
	need := d.tail + n
	if cap(d.mag) < need {
		nm := make([]uint16, need)
		copy(nm, d.mag[:d.tail])
		d.mag = nm
	}
	m := d.mag[:need]
	lut := magLUT
	var sum uint64
	dst := m[d.tail:]
	_ = dst[n-1]
	for k := 0; k < n; k++ {
		v := lut[uint16(iq[2*k])<<8|uint16(iq[2*k+1])]
		dst[k] = v
		sum += uint64(v) * uint64(v)
	}
	d.Samples += uint64(n)
	d.NoisePow = float64(sum) / float64(n) / (65535.0 * 65535.0)

	limit := need - demodSpan
	j := d.skip
	for ; j < limit; j++ {
		p := m[j : j+20 : j+20]
		if !(p[0] < p[1] && p[12] > p[13]) {
			continue
		}
		var high, baseSig, baseNoise uint32
		switch {
		case p[1] > p[2] && p[2] < p[3] && p[3] > p[4] && p[8] < p[9] && p[9] > p[10] && p[10] < p[11]:
			// peaks at 1,3,9,11-12: phase 3
			high = (uint32(p[1]) + uint32(p[3]) + uint32(p[9]) + uint32(p[11]) + uint32(p[12])) / 4
			baseSig = uint32(p[1]) + uint32(p[3]) + uint32(p[9])
			baseNoise = uint32(p[5]) + uint32(p[6]) + uint32(p[7])
		case p[1] > p[2] && p[2] < p[3] && p[3] > p[4] && p[8] < p[9] && p[9] > p[10] && p[11] < p[12]:
			// peaks at 1,3,9,12: phase 4
			high = (uint32(p[1]) + uint32(p[3]) + uint32(p[9]) + uint32(p[12])) / 4
			baseSig = uint32(p[1]) + uint32(p[3]) + uint32(p[9]) + uint32(p[12])
			baseNoise = uint32(p[5]) + uint32(p[6]) + uint32(p[7]) + uint32(p[8])
		case p[1] > p[2] && p[2] < p[3] && p[4] > p[5] && p[8] < p[9] && p[10] > p[11] && p[11] < p[12]:
			// peaks at 1,3-4,9-10,12: phase 5
			high = (uint32(p[1]) + uint32(p[3]) + uint32(p[4]) + uint32(p[9]) + uint32(p[10]) + uint32(p[12])) / 4
			baseSig = uint32(p[1]) + uint32(p[12])
			baseNoise = uint32(p[6]) + uint32(p[7])
		case p[1] > p[2] && p[3] < p[4] && p[4] > p[5] && p[9] < p[10] && p[10] > p[11] && p[11] < p[12]:
			// peaks at 1,4,10,12: phase 6
			high = (uint32(p[1]) + uint32(p[4]) + uint32(p[10]) + uint32(p[12])) / 4
			baseSig = uint32(p[1]) + uint32(p[4]) + uint32(p[10]) + uint32(p[12])
			baseNoise = uint32(p[5]) + uint32(p[6]) + uint32(p[7]) + uint32(p[8])
		case p[2] > p[3] && p[3] < p[4] && p[4] > p[5] && p[9] < p[10] && p[10] > p[11] && p[11] < p[12]:
			// peaks at 1-2,4,10,12: phase 7
			high = (uint32(p[1]) + uint32(p[2]) + uint32(p[4]) + uint32(p[10]) + uint32(p[12])) / 4
			baseSig = uint32(p[4]) + uint32(p[10]) + uint32(p[12])
			baseNoise = uint32(p[6]) + uint32(p[7]) + uint32(p[8])
		default:
			continue
		}
		if baseSig*2 < 3*baseNoise { // ~3.5 dB SNR
			continue
		}
		h := uint16(min(high, 65535))
		if p[5] >= h || p[6] >= h || p[7] >= h || p[8] >= h ||
			p[14] >= h || p[15] >= h || p[16] >= h || p[17] >= h || p[18] >= h {
			continue
		}
		d.Preambles++

		best, bestScore, bestLen := -1, 0, 0
		for tp := 4; tp <= 8; tp++ {
			msg := &d.cand[tp-4]
			u0 := (j+19)*5 + tp
			nbytes := sliceFrame(m, u0, msg)
			if nbytes == 0 {
				continue
			}
			if sc := d.score(msg[:nbytes]); sc > bestScore {
				best, bestScore, bestLen = tp-4, sc, nbytes
			}
		}
		if best < 0 {
			continue
		}
		msg := d.cand[best][:bestLen]
		copy(d.out[:], msg)
		frame := d.out[:bestLen]
		if bestScore >= 500 && (frame[0]>>3 == 11 || frame[0]>>3 >= 17) {
			d.known[uint32(frame[1])<<16|uint32(frame[2])<<8|uint32(frame[3])] = d.chunks
		}
		// signal power over the frame samples
		ns := bestLen * 8 * 12 / 5
		var sp uint64
		for _, v := range m[j+19 : j+19+ns] {
			sp += uint64(v) * uint64(v)
		}
		pow := float64(sp) / float64(ns) / (65535.0 * 65535.0)
		d.Emitted++
		emit(frame, pow)
		j += 8 + ns
	}
	// carry the unprocessed tail into the next chunk
	keep := min(demodSpan, need)
	start := need - keep
	if j > start {
		d.skip = j - start
	} else {
		d.skip = 0
	}
	copy(m, m[start:need])
	d.tail = keep
	// expire address filter entries (~60 s at 2.4 MS/s with 128K-sample chunks)
	if d.chunks-d.lastPrune > 256 {
		d.lastPrune = d.chunks
		horizon := int64(60*DemodSampleRate) / int64(max(n, 1))
		for k, v := range d.known {
			if d.chunks-v > horizon {
				delete(d.known, k)
			}
		}
	}
}

// slicePhase returns >0 for a 1 bit whose start lies at unit offset ph
// (1/5 sample) within sample m[0].
func slicePhase(m []uint16, s, ph int) int {
	m0, m1, m2 := int(m[s]), int(m[s+1]), int(m[s+2])
	switch ph {
	case 0:
		return 5*m0 - 3*m1 - 2*m2
	case 1:
		return 4*m0 - m1 - 3*m2
	case 2:
		return 3*m0 + m1 - 4*m2
	case 3:
		return 2*m0 + 3*m1 - 5*m2
	default:
		return m0 + 5*m1 - 5*m2 - int(m[s+3])
	}
}

// sliceFrame decodes up to 112 bits starting at unit offset u0 (units of
// 1/5 sample). Returns the frame length in bytes, or 0 for unknown DFs.
func sliceFrame(m []uint16, u0 int, msg *[14]byte) int {
	nbytes := 14
	u := u0
	for i := 0; i < nbytes; i++ {
		var b byte
		for k := 0; k < 8; k++ {
			b <<= 1
			if slicePhase(m, u/5, u%5) > 0 {
				b |= 1
			}
			u += 12
		}
		msg[i] = b
		if i == 0 {
			switch b >> 3 {
			case 0, 4, 5, 11:
				nbytes = 7
			case 16, 17, 18, 20, 21:
			default:
				return 0
			}
		}
	}
	return nbytes
}

// score rates a candidate frame; <=0 means reject.
func (d *Demod) score(msg []byte) int {
	df := msg[0] >> 3
	switch df {
	case 17, 18:
		s := Syndrome(msg)
		if s == 0 {
			return 1000
		}
		if bit, ok := singleBitSyndrome[s]; ok && bit >= 5 {
			return 500
		}
	case 11:
		s := Syndrome(msg)
		if s == 0 {
			return 750
		}
		if s&^0x7F == 0 {
			if _, ok := d.known[uint32(msg[1])<<16|uint32(msg[2])<<8|uint32(msg[3])]; ok {
				return 700
			}
			return 300
		}
	case 0, 4, 5, 16, 20, 21:
		if _, ok := d.known[Syndrome(msg)]; ok {
			return 400
		}
	}
	return 0
}
