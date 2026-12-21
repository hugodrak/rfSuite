package fm

import (
	"fmt"
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

// RDS (IEC 62106): 57 kHz DSB-SC subcarrier, differentially encoded
// biphase symbols at 1187.5 bit/s, 26-bit blocks (16 data + 10 check bits
// with an offset word per block position A/B/C/C'/D), 4 blocks per group.

const (
	rdsBitRate = 1187.5
	rdsPoly    = 0x5B9 // g(x) = x^10 + x^8 + x^7 + x^5 + x^4 + x^3 + 1
	rdsDecim   = 20    // 240 kS/s MPX -> 12 kS/s complex baseband
)

// Offset words, indexed by offA..offD.
const (
	offA = iota
	offB
	offC
	offCp
	offD
)

var offsetWords = [5]uint16{0x0FC, 0x198, 0x168, 0x350, 0x1B4}

// blockOf maps an offset type to its block position in the group.
var blockOf = [5]int{0, 1, 2, 2, 3}

// rdsSyndrome is the remainder of the 26-bit block polynomial mod g(x).
// A block with check word (m(x)·x^10 mod g) xor offset leaves exactly the
// offset word as remainder, so syndrome == offset identifies the block.
func rdsSyndrome(block uint32) uint16 {
	reg := block & 0x3FFFFFF
	for i := 25; i >= 10; i-- {
		if reg&(1<<i) != 0 {
			reg ^= rdsPoly << (i - 10)
		}
	}
	return uint16(reg & 0x3FF)
}

// rdsBlock encodes 16 data bits with the check word for offset type off.
func rdsBlock(data uint16, off int) uint32 {
	chk := rdsSyndrome(uint32(data)<<10) ^ offsetWords[off]
	return uint32(data)<<10 | uint32(chk)
}

// burst error table: syndrome of an error pattern -> pattern (bursts <= 2 bits).
var rdsCorr = func() map[uint16]uint32 {
	m := map[uint16]uint32{}
	for i := range 26 {
		m[rdsSyndrome(1<<i)] = 1 << i
	}
	for i := range 25 {
		e := uint32(3) << i
		if _, dup := m[rdsSyndrome(e)]; !dup {
			m[rdsSyndrome(e)] = e
		}
	}
	return m
}()

// ---------------------------------------------------------------------
// Bit demodulator: MPX (240 kS/s) -> 57 kHz downmix -> lowpass/decimate to
// 12 kS/s -> Costas loop -> biphase matched filter -> Gardner timing ->
// differential decoding.

type rdsDemod struct {
	ncoIdx     int
	cosT, sinT [80]float32 // 57 kHz at 240 kS/s repeats every 80 samples
	fi, fq     *dsp.FIRDecim
	mi, mq     []float32
	oi, oq     []float32

	phi, integ float32 // Costas phase/frequency
	amp        float32 // smoothed |z|

	tmpl  []float32
	rring [32]float32 // recent real baseband samples
	mring [64]float32 // recent matched-filter outputs
	n     int64       // index of the latest baseband sample
	sps   float64
	next  float64 // stream time (samples) of the next symbol strobe
	prevY float32
	mfPow float32
	lastD bool
	init  bool
}

func newRDSDemod() *rdsDemod {
	d := &rdsDemod{sps: float64(MPXRate) / rdsDecim / rdsBitRate}
	for i := range d.cosT {
		a := 2 * math.Pi * 57000 * float64(i) / MPXRate
		d.cosT[i], d.sinT[i] = float32(math.Cos(a)), float32(math.Sin(a))
	}
	fs := float64(MPXRate)
	taps := dsp.KaiserLowpass(dsp.KaiserTaps(60, 3000, fs), 3000, fs, 60)
	d.fi, d.fq = dsp.NewFIRDecim(taps, rdsDecim), dsp.NewFIRDecim(taps, rdsDecim)
	L := int(math.Round(d.sps))
	d.tmpl = make([]float32, L)
	for k := range d.tmpl {
		d.tmpl[k] = float32(math.Sin(2 * math.Pi * (float64(k) + 0.5) / d.sps))
	}
	d.reset()
	return d
}

func (d *rdsDemod) reset() {
	d.fi.Reset()
	d.fq.Reset()
	d.phi, d.integ, d.amp = 0, 0, 0
	d.rring, d.mring = [32]float32{}, [64]float32{}
	d.n = 0
	d.next = d.sps * 2
	d.prevY, d.mfPow = 0, 0
	d.init = false
}

// process consumes MPX samples and calls bit for every decoded data bit.
func (d *rdsDemod) process(mpx []float32, bit func(uint8)) {
	if cap(d.mi) < len(mpx) {
		d.mi, d.mq = make([]float32, len(mpx)), make([]float32, len(mpx))
	}
	mi, mq := d.mi[:len(mpx)], d.mq[:len(mpx)]
	k := d.ncoIdx
	for i, x := range mpx {
		mi[i] = x * d.cosT[k]
		mq[i] = -x * d.sinT[k]
		if k++; k == 80 {
			k = 0
		}
	}
	d.ncoIdx = k
	d.oi = d.fi.Process(mi, d.oi[:0])
	d.oq = d.fq.Process(mq, d.oq[:0])

	const (
		kp = 0.015
		ki = 1.1e-4
	)
	L := len(d.tmpl)
	for i := range d.oi {
		zi, zq := d.oi[i], d.oq[i]
		s, c := math.Sincos(float64(d.phi))
		cs, sn := float32(c), float32(s)
		ri := zi*cs + zq*sn
		rq := zq*cs - zi*sn
		mag := float32(math.Sqrt(float64(ri*ri + rq*rq)))
		d.amp += 0.002 * (mag - d.amp)
		// decision-directed Costas error
		var e float32
		if d.amp > 1e-6 {
			if ri >= 0 {
				e = rq / d.amp
			} else {
				e = -rq / d.amp
			}
		}
		e = max(-1, min(1, e))
		d.integ += ki * e
		d.phi += kp*e + d.integ
		if d.phi > math.Pi {
			d.phi -= 2 * math.Pi
		} else if d.phi < -math.Pi {
			d.phi += 2 * math.Pi
		}

		d.n++
		d.rring[d.n&31] = ri
		// biphase matched filter over the last L samples
		var mf float32
		for j := range L {
			mf += d.tmpl[j] * d.rring[(d.n-int64(L-1)+int64(j))&31]
		}
		d.mring[d.n&63] = mf

		for d.next < float64(d.n) {
			y := d.interp(d.next)
			mid := d.interp(d.next - d.sps/2)
			d.mfPow += 0.05 * (y*y - d.mfPow)
			if d.init && d.mfPow > 1e-12 {
				te := mid * (y - d.prevY) / d.mfPow
				te = max(-1, min(1, te))
				d.next -= 0.15 * float64(te)
			}
			d.init = true
			d.prevY = y
			dd := y > 0
			if dd != d.lastD {
				bit(1)
			} else {
				bit(0)
			}
			d.lastD = dd
			d.next += d.sps
		}
	}
}

func (d *rdsDemod) interp(t float64) float32 {
	if t < float64(d.n-60) {
		t = float64(d.n - 60)
	}
	i := int64(math.Floor(t))
	f := float32(t - float64(i))
	a, b := d.mring[i&63], d.mring[(i+1)&63]
	return a + f*(b-a)
}

// ---------------------------------------------------------------------
// Block synchroniser and group assembly.

type rdsSync struct {
	reg    uint32
	nbits  int64
	synced bool
	blkPos int
	expect int
	recent [8]struct {
		pos int64
		blk int
	}
	nrec   int
	group  [4]uint16
	ok     [4]bool
	cprime bool
	badRun int

	win    [128]bool // recent block validity
	winN   int
	winPos int

	corrected uint64
	onGroup   func(g [4]uint16, ok [4]bool, cprime bool)
}

func (s *rdsSync) reset() {
	cb := s.onGroup
	*s = rdsSync{onGroup: cb}
}

func (s *rdsSync) record(valid bool) {
	s.win[s.winPos] = valid
	s.winPos = (s.winPos + 1) % len(s.win)
	if s.winN < len(s.win) {
		s.winN++
	}
}

// blockRate is the fraction of valid blocks over the recent window
// (-1 if no blocks yet).
func (s *rdsSync) blockRate() float64 {
	if s.winN < 8 {
		return -1
	}
	n := 0
	for i := range s.winN {
		if s.win[i] {
			n++
		}
	}
	return float64(n) / float64(s.winN)
}

func (s *rdsSync) push(b uint8) {
	s.reg = (s.reg<<1 | uint32(b&1)) & 0x3FFFFFF
	s.nbits++
	if !s.synced {
		if s.nbits < 26 {
			return
		}
		syn := rdsSyndrome(s.reg)
		for t, ow := range offsetWords {
			if syn != ow {
				continue
			}
			blk := blockOf[t]
			for i := range min(s.nrec, len(s.recent)) {
				r := s.recent[i]
				dist := s.nbits - r.pos
				if dist > 0 && dist%26 == 0 && dist/26 <= 6 && (r.blk+int(dist/26))%4 == blk {
					s.synced = true
				}
			}
			s.recent[s.nrec%len(s.recent)] = struct {
				pos int64
				blk int
			}{s.nbits, blk}
			s.nrec++
			if s.synced {
				s.blkPos, s.badRun = 0, 0
				s.ok = [4]bool{}
				s.group[blk], s.ok[blk] = uint16(s.reg>>10), true
				s.cprime = t == offCp
				s.record(true)
				if blk == 3 {
					s.emit()
				}
				s.expect = (blk + 1) % 4
			}
			break
		}
		return
	}
	s.blkPos++
	if s.blkPos < 26 {
		return
	}
	s.blkPos = 0
	syn := rdsSyndrome(s.reg)
	blk := s.expect
	valid, cprime := false, false
	switch {
	case blk == 2 && syn == offsetWords[offC]:
		valid = true
	case blk == 2 && syn == offsetWords[offCp]:
		valid, cprime = true, true
	case blk != 2 && syn == offsetWords[[4]int{offA, offB, offC, offD}[blk]]:
		valid = true
	default:
		offs := []int{[4]int{offA, offB, offC, offD}[blk]}
		if blk == 2 {
			offs = append(offs, offCp)
		}
		for _, o := range offs {
			if e, ok := rdsCorr[syn^offsetWords[o]]; ok {
				s.reg ^= e
				valid, cprime = true, o == offCp
				s.corrected++
				break
			}
		}
	}
	s.record(valid)
	if valid {
		s.badRun = 0
	} else if s.badRun++; s.badRun >= 12 {
		s.synced, s.nrec = false, 0
		return
	}
	if blk == 0 {
		s.ok = [4]bool{}
	}
	s.group[blk], s.ok[blk] = uint16(s.reg>>10), valid
	if blk == 2 {
		s.cprime = cprime
	}
	if blk == 3 {
		s.emit()
	}
	s.expect = (blk + 1) % 4
}

func (s *rdsSync) emit() {
	if s.onGroup != nil {
		s.onGroup(s.group, s.ok, s.cprime)
	}
	s.ok = [4]bool{}
}

// ---------------------------------------------------------------------
// Group decoding (0A/0B PS/AF/TA/TP/MS, 1A ECC, 2A/2B RadioText, 4A CT).

// RDSInfo is the "rds" object of the FM state.
type RDSInfo struct {
	PI        *string  `json:"pi"`
	PS        string   `json:"ps"`
	RT        string   `json:"rt"`
	PTY       int      `json:"pty"`
	PTYText   string   `json:"pty_text"`
	CT        *string  `json:"ct"`
	AF        []int64  `json:"af"`
	TP        bool     `json:"tp"`
	TA        bool     `json:"ta"`
	MS        bool     `json:"ms"`
	BlockRate *float64 `json:"block_rate"`
	// additive fields
	Synced  bool    `json:"synced"`
	Groups  uint64  `json:"groups"`
	ECC     *string `json:"ecc"`
	Country string  `json:"country,omitempty"`
}

type rdsState struct {
	mu sync.Mutex
	rdsData
}

type rdsData struct {
	pi, piCand uint16
	piCount    int
	hasPI      bool

	ps     [8]byte
	psSeen uint8
	psOut  string

	rt     [64]byte
	rtSeen uint32
	rtAB   int // -1 unknown
	rtOut  string
	rtB    bool // last RT came from 2B (32 chars)

	pty    int
	hasPTY bool
	tp, ta bool
	ms     bool
	ct     string
	ctAt   time.Time
	af     []int64
	ecc    int // -1 unknown
	groups uint64

	blockRate float64
	synced    bool
}

func newRDSState() *rdsState {
	s := &rdsState{}
	s.reset()
	return s
}

func (s *rdsState) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rdsData = rdsData{rtAB: -1, ecc: -1, blockRate: -1, af: s.af[:0]}
	for i := range s.ps {
		s.ps[i] = ' '
	}
	for i := range s.rt {
		s.rt[i] = ' '
	}
}

func (s *rdsState) setQuality(rate float64, synced bool) {
	s.mu.Lock()
	s.blockRate, s.synced = rate, synced
	s.mu.Unlock()
}

func (s *rdsState) group(g [4]uint16, ok [4]bool, cprime bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok[0] {
		s.notePI(g[0])
	}
	if !ok[1] {
		return
	}
	s.groups++
	b := g[1]
	gtype := int(b >> 12)
	verB := b&0x0800 != 0
	s.tp = b&0x0400 != 0
	s.pty, s.hasPTY = int(b>>5)&0x1F, true
	if verB && ok[2] && cprime {
		s.notePI(g[2])
	}
	switch gtype {
	case 0:
		s.ta = b&0x10 != 0
		s.ms = b&0x08 != 0
		seg := int(b & 3)
		if !verB && ok[2] {
			s.addAF(int(g[2] >> 8))
			s.addAF(int(g[2] & 0xFF))
		}
		if ok[3] {
			s.ps[seg*2], s.ps[seg*2+1] = byte(g[3]>>8), byte(g[3])
			s.psSeen |= 1 << seg
			if s.psSeen == 0x0F {
				s.psOut = rdsString(s.ps[:])
				s.psSeen = 0
			}
		}
	case 1:
		if !verB && ok[2] && (g[2]>>12)&7 == 0 {
			s.ecc = int(g[2] & 0xFF)
		}
	case 2:
		ab := int(b>>4) & 1
		seg := int(b & 0x0F)
		if s.rtAB >= 0 && ab != s.rtAB || s.rtB != verB {
			for i := range s.rt {
				s.rt[i] = ' '
			}
			s.rtSeen = 0
		}
		s.rtAB, s.rtB = ab, verB
		if !verB {
			if ok[2] && ok[3] {
				p := seg * 4
				s.rt[p], s.rt[p+1], s.rt[p+2], s.rt[p+3] = byte(g[2]>>8), byte(g[2]), byte(g[3]>>8), byte(g[3])
				s.rtSeen |= 1 << seg
				s.checkRT(64, 4)
			}
		} else if ok[3] {
			p := seg * 2
			s.rt[p], s.rt[p+1] = byte(g[3]>>8), byte(g[3])
			s.rtSeen |= 1 << seg
			s.checkRT(32, 2)
		}
	case 4:
		if !verB && ok[2] && ok[3] {
			s.decodeCT(g[1], g[2], g[3])
		}
	}
}

func (s *rdsState) notePI(pi uint16) {
	if pi == s.piCand {
		s.piCount++
	} else {
		s.piCand, s.piCount = pi, 1
	}
	if s.piCount >= 2 || (s.hasPI && pi == s.pi) {
		s.pi, s.hasPI = pi, true
	}
}

// checkRT publishes the RadioText once every segment up to the end marker
// (CR) or the full length has been received.
func (s *rdsState) checkRT(length, per int) {
	end := length
	for i := 0; i < length; i++ {
		if s.rt[i] == '\r' {
			end = i
			break
		}
	}
	need := (end + per - 1) / per
	if end < length {
		need = end/per + 1 // the segment holding the CR
	}
	mask := uint32(1)<<need - 1
	if s.rtSeen&mask == mask {
		s.rtOut = strings.TrimRight(rdsString(s.rt[:end]), " ")
		s.rtSeen = 0
	}
}

func (s *rdsState) addAF(code int) {
	if code < 1 || code > 204 {
		return
	}
	f := int64(87_500_000 + code*100_000)
	if slices.Contains(s.af, f) || len(s.af) >= 25 {
		return
	}
	s.af = append(s.af, f)
	slices.Sort(s.af)
}

func (s *rdsState) decodeCT(b, c, d uint16) {
	mjd := int(b&3)<<15 | int(c>>1)
	hour := int(c&1)<<4 | int(d>>12)
	minute := int(d>>6) & 0x3F
	off := int(d & 0x1F)
	if d&0x20 != 0 {
		off = -off
	}
	if hour > 23 || minute > 59 || mjd < 50000 {
		return
	}
	y, m, day := mjdToDate(mjd)
	utc := time.Date(y, time.Month(m), day, hour, minute, 0, 0, time.UTC)
	loc := time.FixedZone("", off*30*60)
	s.ct = utc.In(loc).Format(time.RFC3339)
	s.ctAt = time.Now()
}

func mjdToDate(mjd int) (y, m, d int) {
	fm := float64(mjd)
	yp := int((fm - 15078.2) / 365.25)
	mp := int((fm - 14956.1 - float64(int(float64(yp)*365.25))) / 30.6001)
	d = mjd - 14956 - int(float64(yp)*365.25) - int(float64(mp)*30.6001)
	k := 0
	if mp == 14 || mp == 15 {
		k = 1
	}
	return yp + k + 1900, mp - 1 - k*12, d
}

func (s *rdsState) info() RDSInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := RDSInfo{PS: s.psOut, RT: s.rtOut, TP: s.tp, TA: s.ta, MS: s.ms, AF: slices.Clone(s.af),
		Synced: s.synced, Groups: s.groups}
	if r.AF == nil {
		r.AF = []int64{}
	}
	if s.hasPI {
		p := fmt.Sprintf("%04X", s.pi)
		r.PI = &p
	}
	if s.hasPTY {
		r.PTY, r.PTYText = s.pty, ptyNames[s.pty]
	}
	if s.ct != "" {
		c := s.ct
		r.CT = &c
	}
	if s.blockRate >= 0 {
		v := math.Round(s.blockRate*1000) / 1000
		r.BlockRate = &v
	}
	if s.ecc >= 0 {
		e := fmt.Sprintf("%02X", s.ecc)
		r.ECC = &e
		if s.hasPI {
			r.Country = countryOf(s.pi, s.ecc)
		}
	}
	return r
}

// ptyNames is the European RDS programme type table.
var ptyNames = [32]string{
	"None", "News", "Current Affairs", "Information", "Sport", "Education", "Drama", "Culture",
	"Science", "Varied", "Pop Music", "Rock Music", "Easy Listening", "Light Classical",
	"Serious Classical", "Other Music", "Weather", "Finance", "Children's Programmes",
	"Social Affairs", "Religion", "Phone-in", "Travel", "Leisure", "Jazz Music",
	"Country Music", "National Music", "Oldies Music", "Folk Music", "Documentary",
	"Alarm Test", "Alarm",
}

// countryOf resolves a few European countries from the PI country nibble
// and the extended country code.
func countryOf(pi uint16, ecc int) string {
	key := [2]int{int(pi >> 12), ecc}
	return map[[2]int]string{
		{0xE, 0xE3}: "SE", {0xF, 0xE2}: "NO", {0x6, 0xE1}: "FI", {0x9, 0xE1}: "DK",
		{0xD, 0xE0}: "DE", {0x1, 0xE0}: "DE", {0xC, 0xE1}: "GB", {0x2, 0xE3}: "EE",
		{0x9, 0xE3}: "LV", {0xC, 0xE2}: "LT", {0x3, 0xE2}: "PL", {0x8, 0xE3}: "NL",
		{0xF, 0xE1}: "FR", {0x4, 0xE1}: "CH", {0xA, 0xE0}: "AT", {0x5, 0xE0}: "IT",
		{0xE, 0xE2}: "ES", {0x6, 0xE3}: "BE", {0xA, 0xE1}: "IS",
	}[key]
}

// rdsCharset maps RDS basic character set codes 0x80..0xFF (EBU Latin).
var rdsCharset = [128]rune{
	'á', 'à', 'é', 'è', 'í', 'ì', 'ó', 'ò', 'ú', 'ù', 'Ñ', 'Ç', 'Ş', 'ß', '¡', 'Ĳ',
	'â', 'ä', 'ê', 'ë', 'î', 'ï', 'ô', 'ö', 'û', 'ü', 'ñ', 'ç', 'ş', 'ğ', 'ı', 'ĳ',
	'ª', 'α', '©', '‰', 'Ğ', 'ě', 'ň', 'ő', 'π', '€', '£', '$', '←', '↑', '→', '↓',
	'º', '¹', '²', '³', '±', 'İ', 'ń', 'ű', 'µ', '¿', '÷', '°', '¼', '½', '¾', '§',
	'Á', 'À', 'É', 'È', 'Í', 'Ì', 'Ó', 'Ò', 'Ú', 'Ù', 'Ř', 'Č', 'Š', 'Ž', 'Ð', 'Ŀ',
	'Â', 'Ä', 'Ê', 'Ë', 'Î', 'Ï', 'Ô', 'Ö', 'Û', 'Ü', 'ř', 'č', 'š', 'ž', 'đ', 'ŀ',
	'Ã', 'Å', 'Æ', 'Œ', 'ŷ', 'Ý', 'Õ', 'Ø', 'Þ', 'Ŋ', 'Ŕ', 'Ć', 'Ś', 'Ź', 'Ŧ', 'ð',
	'ã', 'å', 'æ', 'œ', 'ŵ', 'ý', 'õ', 'ø', 'þ', 'ŋ', 'ŕ', 'ć', 'ś', 'ź', 'ŧ', ' ',
}

func rdsString(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		switch {
		case c >= 0x20 && c < 0x7F:
			sb.WriteByte(c)
		case c >= 0x80:
			sb.WriteRune(rdsCharset[c-0x80])
		default:
			sb.WriteByte(' ')
		}
	}
	return sb.String()
}
