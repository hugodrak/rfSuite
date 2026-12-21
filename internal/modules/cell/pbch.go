package cell

// LTE PBCH / MIB channel coding (36.212 5.3.1, 5.1.3.1, 5.1.4.2):
// 24 MIB bits + CRC-16 (masked by the antenna-port count) → tail-biting
// convolutional code (K=7, rate 1/3) → sub-block interleaving and circular
// rate matching to 1920 bits (normal CP), scrambled with c_init = PCI and
// sent as 4 × 480 bits, one quarter per radio frame (SFN mod 4).

const (
	mibBits    = 24
	pbchK      = 40 // MIB + CRC
	pbchCoded  = 3 * pbchK
	pbchE      = 1920 // normal CP
	pbchPerFrm = 480
	pbchREs    = 240
)

// MIB is a decoded master information block.
type MIB struct {
	BWRB          int    `json:"bw_rb"`          // DL bandwidth in resource blocks
	SFN           int    `json:"sfn"`            // system frame number of the decoded frame
	PHICHDuration string `json:"phich_duration"` // "normal" | "extended"
	PHICHNg       string `json:"phich_ng"`       // "1/6" | "1/2" | "1" | "2"
	Ports         int    `json:"ports"`          // eNB antenna ports (from the CRC mask)
}

var (
	mibBW    = [8]int{6, 15, 25, 50, 75, 100, 0, 0}
	mibNg    = [4]string{"1/6", "1/2", "1", "2"}
	antMasks = map[int]uint16{1: 0x0000, 2: 0xFFFF, 4: 0x5555}
)

// crc16 computes gCRC16 = D^16 + D^12 + D^5 + 1 over bits (MSB first).
func crc16(bits []uint8) uint16 {
	var r uint16
	for _, b := range bits {
		fb := uint16(b&1) ^ (r >> 15)
		r <<= 1
		if fb != 0 {
			r ^= 0x1021
		}
	}
	return r
}

// mibPayload packs MIB fields into 24 bits (ASN.1 UPER order).
func mibPayload(bwRB int, phichExt bool, ng int, sfn int) [mibBits]uint8 {
	var a [mibBits]uint8
	bw := 0
	for i, v := range mibBW {
		if v == bwRB {
			bw = i
		}
	}
	put := func(pos, n, v int) {
		for i := range n {
			a[pos+i] = uint8(v >> (n - 1 - i) & 1)
		}
	}
	put(0, 3, bw)
	if phichExt {
		a[3] = 1
	}
	put(4, 2, ng)
	put(6, 8, sfn>>2)
	return a
}

// mibAttach appends the CRC (masked for the port count).
func mibAttach(a [mibBits]uint8, ports int) [pbchK]uint8 {
	var c [pbchK]uint8
	copy(c[:], a[:])
	p := crc16(a[:]) ^ antMasks[ports]
	for i := range 16 {
		c[mibBits+i] = uint8(p >> (15 - i) & 1)
	}
	return c
}

// Generators 133, 171, 165 (octal); register bit 6 = c(k), bit 0 = c(k-6).
var tbccG = [3]uint8{0o133, 0o171, 0o165}

func parity8(v uint8) uint8 {
	v ^= v >> 4
	v ^= v >> 2
	v ^= v >> 1
	return v & 1
}

// tbccEncode is the tail-biting convolutional encoder.
func tbccEncode(c [pbchK]uint8) [3][pbchK]uint8 {
	var d [3][pbchK]uint8
	// state = c(k-1)..c(k-6) in bits 5..0, initialised with the last 6 bits
	var st uint8
	for i := 1; i <= 6; i++ {
		st |= c[pbchK-i] << (6 - i)
	}
	for k := range pbchK {
		reg := c[k]<<6 | st
		for i, g := range tbccG {
			d[i][k] = parity8(reg & g)
		}
		st = reg >> 1
	}
	return d
}

// rmEntry maps a position of the non-NULL circular buffer to (stream, bit).
type rmEntry struct{ s, n uint8 }

var convPerm = [32]int{1, 17, 9, 25, 5, 21, 13, 29, 3, 19, 11, 27, 7, 23, 15, 31,
	0, 16, 8, 24, 4, 20, 12, 28, 2, 18, 10, 26, 6, 22, 14, 30}

// rmTable is the sub-block interleaver + bit collection for D = 40.
var rmTable = func() (t [pbchCoded]rmEntry) {
	const cols = 32
	rows := (pbchK + cols - 1) / cols
	nd := rows*cols - pbchK
	i := 0
	for s := range 3 {
		for j := range cols {
			for r := range rows {
				y := r*cols + convPerm[j]
				if y < nd {
					continue // <NULL>
				}
				t[i] = rmEntry{uint8(s), uint8(y - nd)}
				i++
			}
		}
	}
	return
}()

// pbchEncode returns the 1920 scrambled PBCH bits of a 40 ms TTI.
func pbchEncode(c [pbchK]uint8, pci int) []uint8 {
	d := tbccEncode(c)
	scr := pbchScrambling(pci)
	e := make([]uint8, pbchE)
	for k := range e {
		r := rmTable[k%pbchCoded]
		e[k] = d[r.s][r.n] ^ scr[k]
	}
	return e
}

func pbchScrambling(pci int) []uint8 { return goldSeq(uint32(pci), pbchE) }

// tbccOut[reg] holds the three code bits (bit i = generator i) for the
// 7-bit register value reg.
var tbccOut = func() (t [128]uint8) {
	for reg := range 128 {
		for i, g := range tbccG {
			t[reg] |= parity8(uint8(reg)&g) << i
		}
	}
	return
}()

// pbchDecoder decodes PBCH soft bits; it owns its scratch buffers.
type pbchDecoder struct {
	acc  [3][pbchK]float32
	pm   [64]float32
	npm  [64]float32
	prev [3 * pbchK][64]uint8
}

// combine adds 480 soft bits (positive = 0) of frame segment seg, already
// descrambled, into the code-bit accumulators.
func (d *pbchDecoder) combine(llr []float32, seg int) {
	for k, v := range llr {
		r := rmTable[(k+seg*pbchPerFrm)%pbchCoded]
		d.acc[r.s][r.n] += v
	}
}

func (d *pbchDecoder) reset() { d.acc = [3][pbchK]float32{} }

// viterbi decodes the tail-biting code with a wrap-around Viterbi: the
// trellis runs three times around the circular code word from an
// all-equal start, and the bits are taken from the middle lap.
func (d *pbchDecoder) viterbi() (bits [pbchK]uint8, metric float32) {
	d.pm = [64]float32{}
	const steps = 3 * pbchK
	for t := range steps {
		k := t % pbchK
		l0, l1, l2 := d.acc[0][k], d.acc[1][k], d.acc[2][k]
		// branch metric per output pattern
		var bmT [8]float32
		for o := range 8 {
			v := l0 + l1 + l2
			if o&1 != 0 {
				v -= 2 * l0
			}
			if o&2 != 0 {
				v -= 2 * l1
			}
			if o&4 != 0 {
				v -= 2 * l2
			}
			bmT[o] = v
		}
		// next state ns = b<<5 | s>>1: predecessors s = (ns<<1)&63 | {0,1}
		for ns := range 64 {
			b := ns >> 5
			s0 := (ns << 1) & 63
			s1 := s0 | 1
			m0 := d.pm[s0] + bmT[tbccOut[b<<6|s0]]
			m1 := d.pm[s1] + bmT[tbccOut[b<<6|s1]]
			if m1 > m0 {
				d.npm[ns], d.prev[t][ns] = m1, uint8(s1)
			} else {
				d.npm[ns], d.prev[t][ns] = m0, uint8(s0)
			}
		}
		d.pm, d.npm = d.npm, d.pm
	}
	st := 0
	for s := range 64 {
		if d.pm[s] > d.pm[st] {
			st = s
		}
	}
	metric = d.pm[st]
	for t := steps - 1; t >= pbchK; t-- {
		if t < 2*pbchK {
			bits[t%pbchK] = uint8(st >> 5 & 1)
		}
		st = int(d.prev[t][st])
	}
	return bits, metric
}

// checkMIB verifies the CRC against the antenna masks and parses the MIB.
func checkMIB(c [pbchK]uint8, seg int) (MIB, bool) {
	var p uint16
	for i := range 16 {
		p = p<<1 | uint16(c[mibBits+i])
	}
	crc := crc16(c[:mibBits])
	for _, ports := range []int{1, 2, 4} {
		if crc^antMasks[ports] != p {
			continue
		}
		get := func(pos, n int) int {
			v := 0
			for i := range n {
				v = v<<1 | int(c[pos+i])
			}
			return v
		}
		bw := mibBW[get(0, 3)]
		if bw == 0 {
			return MIB{}, false
		}
		dur := "normal"
		if c[3] == 1 {
			dur = "extended"
		}
		return MIB{BWRB: bw, SFN: get(6, 8)<<2 | seg, PHICHDuration: dur, PHICHNg: mibNg[get(4, 2)], Ports: ports}, true
	}
	return MIB{}, false
}

// pbchREs lists the PBCH resource elements (symbol 0..3 of slot 1, local
// subcarrier 0..71) in mapping order, skipping the REs reserved for the
// CRS of four antenna ports.
func pbchREList(vshift int) [pbchREs][2]uint8 {
	var out [pbchREs][2]uint8
	i := 0
	for l := range 4 {
		for kk := range 72 {
			if l < 2 && kk%3 == vshift%3 {
				continue
			}
			out[i] = [2]uint8{uint8(l), uint8(kk)}
			i++
		}
	}
	return out
}
