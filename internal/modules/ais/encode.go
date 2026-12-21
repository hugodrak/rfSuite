package ais

import (
	"math"
	"math/rand/v2"
	"strings"
)

// AIS encoder for tests and tools/aissim: builds payloads, HDLC frames and
// GMSK-modulated IQ.

// BitWriter writes MSB-first bit fields.
type BitWriter struct {
	B []byte
	N int
}

func (w *BitWriter) U(v uint64, length int) {
	for i := length - 1; i >= 0; i-- {
		if w.N>>3 >= len(w.B) {
			w.B = append(w.B, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.B[w.N>>3] |= 0x80 >> uint(w.N&7)
		}
		w.N++
	}
}

func (w *BitWriter) S(v int64, length int) { w.U(uint64(v)&(1<<uint(length)-1), length) }

// Text writes s as 6-bit characters padded with '@' to length bits.
func (w *BitWriter) Text(s string, length int) {
	s = strings.ToUpper(s)
	for i := 0; i < length/6; i++ {
		var v uint64
		if i < len(s) {
			if k := strings.IndexByte(sixbitChars, s[i]); k >= 0 {
				v = uint64(k)
			}
		}
		w.U(v, 6)
	}
}

// Pad appends zero bits up to a multiple of 8.
func (w *BitWriter) Pad() {
	for w.N&7 != 0 {
		w.U(0, 1)
	}
}

// Position is the dynamic part of a position report. Use NaN for "not
// available" values (Lat/Lon/SOG/COG/ROT); Hdg < 0 means not available.
type Position struct {
	MMSI     uint32
	Nav      int
	ROT      float64 // deg/min
	SOG, COG float64
	Hdg      int
	Lat, Lon float64
	Second   int
}

func encLatLon(w *BitWriter, lon, lat float64, bitsLon, bitsLat int, scale float64) {
	if math.IsNaN(lon) || math.IsNaN(lat) {
		w.S(181*int64(scale), bitsLon)
		w.S(91*int64(scale), bitsLat)
		return
	}
	w.S(int64(math.Round(lon*scale)), bitsLon)
	w.S(int64(math.Round(lat*scale)), bitsLat)
}

func encSOG(v float64) uint64 {
	if math.IsNaN(v) {
		return 1023
	}
	return uint64(min(math.Round(v*10), 1022))
}

func encCOG(v float64) uint64 {
	if math.IsNaN(v) {
		return 3600
	}
	return uint64(math.Mod(math.Round(v*10)+3600, 3600))
}

func encHdg(h int) uint64 {
	if h < 0 || h > 359 {
		return 511
	}
	return uint64(h)
}

func encROT(r float64) int64 {
	if math.IsNaN(r) {
		return -128
	}
	v := 4.733 * math.Sqrt(math.Abs(r))
	if r < 0 {
		v = -v
	}
	return int64(max(-126, min(126, math.Round(v))))
}

// EncodeType1 builds a class A position report (type 1, 2 or 3).
func EncodeType1(typ int, p Position) *BitWriter {
	w := &BitWriter{}
	w.U(uint64(typ), 6)
	w.U(0, 2)
	w.U(uint64(p.MMSI), 30)
	w.U(uint64(p.Nav), 4)
	w.S(encROT(p.ROT), 8)
	w.U(encSOG(p.SOG), 10)
	w.U(1, 1)
	encLatLon(w, p.Lon, p.Lat, 28, 27, 600000)
	w.U(encCOG(p.COG), 12)
	w.U(encHdg(p.Hdg), 9)
	w.U(uint64(p.Second%60), 6)
	w.U(0, 2+3+1)
	w.U(0x1234, 19) // radio status
	return w
}

// EncodeType18 builds a class B position report.
func EncodeType18(p Position) *BitWriter {
	w := &BitWriter{}
	w.U(18, 6)
	w.U(0, 2)
	w.U(uint64(p.MMSI), 30)
	w.U(0, 8)
	w.U(encSOG(p.SOG), 10)
	w.U(0, 1)
	encLatLon(w, p.Lon, p.Lat, 28, 27, 600000)
	w.U(encCOG(p.COG), 12)
	w.U(encHdg(p.Hdg), 9)
	w.U(uint64(p.Second%60), 6)
	w.U(0, 2)
	w.U(1, 1) // CS unit
	w.U(0, 1+1+1+1+1+1)
	w.U(0, 20)
	return w
}

// Static holds static and voyage data.
type Static struct {
	MMSI                   uint32
	IMO                    int
	Callsign, Name, Dest   string
	ShipType               int
	Bow, Stern, Port, Stbd int
	ETAMonth, ETADay       int
	ETAHour, ETAMin        int
	Draught                float64
	Vendor                 string
}

func encDim(w *BitWriter, s Static) {
	w.U(uint64(s.Bow), 9)
	w.U(uint64(s.Stern), 9)
	w.U(uint64(s.Port), 6)
	w.U(uint64(s.Stbd), 6)
}

// EncodeType5 builds static and voyage related data (424 bits).
func EncodeType5(s Static) *BitWriter {
	w := &BitWriter{}
	w.U(5, 6)
	w.U(0, 2)
	w.U(uint64(s.MMSI), 30)
	w.U(0, 2)
	w.U(uint64(s.IMO), 30)
	w.Text(s.Callsign, 42)
	w.Text(s.Name, 120)
	w.U(uint64(s.ShipType), 8)
	encDim(w, s)
	w.U(1, 4) // GPS
	w.U(uint64(s.ETAMonth), 4)
	w.U(uint64(s.ETADay), 5)
	w.U(uint64(s.ETAHour), 5)
	w.U(uint64(s.ETAMin), 6)
	w.U(uint64(math.Round(s.Draught*10)), 8)
	w.Text(s.Dest, 120)
	w.U(0, 2)
	return w
}

// EncodeType19 builds an extended class B report (312 bits).
func EncodeType19(p Position, s Static) *BitWriter {
	w := &BitWriter{}
	w.U(19, 6)
	w.U(0, 2)
	w.U(uint64(p.MMSI), 30)
	w.U(0, 8)
	w.U(encSOG(p.SOG), 10)
	w.U(0, 1)
	encLatLon(w, p.Lon, p.Lat, 28, 27, 600000)
	w.U(encCOG(p.COG), 12)
	w.U(encHdg(p.Hdg), 9)
	w.U(uint64(p.Second%60), 6)
	w.U(0, 4)
	w.Text(s.Name, 120)
	w.U(uint64(s.ShipType), 8)
	encDim(w, s)
	w.U(1, 4)
	w.U(0, 1+1+1+4)
	return w
}

// EncodeType24 builds class B static data part A (0) or B (1).
func EncodeType24(part int, s Static) *BitWriter {
	w := &BitWriter{}
	w.U(24, 6)
	w.U(0, 2)
	w.U(uint64(s.MMSI), 30)
	w.U(uint64(part), 2)
	if part == 0 {
		w.Text(s.Name, 120)
		return w // 160 bits
	}
	w.U(uint64(s.ShipType), 8)
	w.Text(s.Vendor, 18)
	w.U(1, 4)
	w.U(12345, 20)
	w.Text(s.Callsign, 42)
	encDim(w, s)
	w.U(0, 6)
	return w // 168 bits
}

// EncodeType4 builds a base station report.
func EncodeType4(mmsi uint32, lat, lon float64, y, mo, d, h, mi, sec int) *BitWriter {
	w := &BitWriter{}
	w.U(4, 6)
	w.U(0, 2)
	w.U(uint64(mmsi), 30)
	w.U(uint64(y), 14)
	w.U(uint64(mo), 4)
	w.U(uint64(d), 5)
	w.U(uint64(h), 5)
	w.U(uint64(mi), 6)
	w.U(uint64(sec), 6)
	w.U(1, 1)
	encLatLon(w, lon, lat, 28, 27, 600000)
	w.U(7, 4) // surveyed
	w.U(0, 10+1)
	w.U(0, 19)
	return w
}

// EncodeType21 builds an aid-to-navigation report.
func EncodeType21(mmsi uint32, aidType int, name string, lat, lon float64, virtual bool) *BitWriter {
	w := &BitWriter{}
	w.U(21, 6)
	w.U(0, 2)
	w.U(uint64(mmsi), 30)
	w.U(uint64(aidType), 5)
	w.Text(name, 120)
	w.U(1, 1)
	encLatLon(w, lon, lat, 28, 27, 600000)
	w.U(0, 30) // dimensions
	w.U(7, 4)
	w.U(60, 6) // timestamp n/a
	w.U(0, 1)  // on position
	w.U(0, 8)
	w.U(0, 1)
	v := uint64(0)
	if virtual {
		v = 1
	}
	w.U(v, 1)
	w.U(0, 2)
	if len(name) > 20 {
		ext := name[20:]
		w.Text(ext, len(ext)*6)
		w.Pad()
	}
	return w
}

// EncodeType9 builds a SAR aircraft position report.
func EncodeType9(mmsi uint32, altM int, sog, cog, lat, lon float64, sec int) *BitWriter {
	w := &BitWriter{}
	w.U(9, 6)
	w.U(0, 2)
	w.U(uint64(mmsi), 30)
	w.U(uint64(altM), 12)
	w.U(uint64(math.Round(sog)), 10)
	w.U(0, 1)
	encLatLon(w, lon, lat, 28, 27, 600000)
	w.U(encCOG(cog), 12)
	w.U(uint64(sec%60), 6)
	w.U(0, 8+1+3+1+1+1)
	w.U(0, 19)
	return w
}

// EncodeType27 builds a long-range broadcast (96 bits).
func EncodeType27(mmsi uint32, nav int, lat, lon, sog, cog float64) *BitWriter {
	w := &BitWriter{}
	w.U(27, 6)
	w.U(0, 2)
	w.U(uint64(mmsi), 30)
	w.U(0, 1)
	w.U(0, 1)
	w.U(uint64(nav), 4)
	encLatLon(w, lon, lat, 18, 17, 600)
	w.U(uint64(min(math.Round(sog), 62)), 6)
	w.U(uint64(math.Mod(math.Round(cog)+360, 360)), 9)
	w.U(0, 2)
	return w
}

// HDLCBits returns the on-air bit sequence (before NRZI) of one AIS burst:
// ramp-up, 24-bit training sequence, start flag, bit-stuffed payload + FCS
// (each byte LSB first), end flag and a few trailing bits.
func HDLCBits(payload []byte) []byte { return hdlcBits(payload, crc16(payload)) }

func hdlcBits(payload []byte, fcs uint16) []byte {
	var bits []byte
	for i := 0; i < 8; i++ {
		bits = append(bits, 1)
	}
	for i := 0; i < 24; i++ {
		bits = append(bits, byte(i&1))
	}
	flag := func() {
		for i := 0; i < 8; i++ {
			bits = append(bits, byte(0x7E>>uint(i)&1))
		}
	}
	flag()
	data := append(append([]byte{}, payload...), byte(fcs), byte(fcs>>8))
	ones := 0
	for _, b := range data {
		for i := 0; i < 8; i++ {
			bit := b >> uint(i) & 1
			bits = append(bits, bit)
			if bit == 1 {
				if ones++; ones == 5 {
					bits = append(bits, 0)
					ones = 0
				}
			} else {
				ones = 0
			}
		}
	}
	flag()
	for i := 0; i < 8; i++ {
		bits = append(bits, 1)
	}
	return bits
}

// Modulator synthesizes GMSK (BT 0.4, h 0.5, 9600 bd) bursts as 8-bit IQ at
// SampleRate centred on CenterHz.
type Modulator struct {
	gauss []float64
	phase float64
	Rand  *rand.Rand
}

const modSPS = SampleRate / Baud // 30

func NewModulator(seed uint64) *Modulator {
	bt := 0.4
	sigma := math.Sqrt(math.Ln2) / (2 * math.Pi * bt) * modSPS
	half := 2 * modSPS
	g := make([]float64, 2*half+1)
	var sum float64
	for i := range g {
		t := float64(i - half)
		g[i] = math.Exp(-t * t / (2 * sigma * sigma))
		sum += g[i]
	}
	for i := range g {
		g[i] /= sum
	}
	return &Modulator{gauss: g, Rand: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

// Burst returns complex baseband samples (I,Q interleaved, float) of an
// NRZI+GMSK burst carrying bits, offset by freqHz from the tuned centre,
// with amplitude amp (1.0 = full scale).
func (m *Modulator) Burst(bits []byte, freqHz, amp float64) []float64 {
	n := len(bits) * modSPS
	nrz := make([]float64, n)
	level := 1.0
	for i, b := range bits {
		if b == 0 { // NRZI: 0 = transition
			level = -level
		}
		for k := 0; k < modSPS; k++ {
			nrz[i*modSPS+k] = level
		}
	}
	half := len(m.gauss) / 2
	out := make([]float64, 2*n)
	for i := 0; i < n; i++ {
		var f float64
		for k, g := range m.gauss {
			j := i + k - half
			j = max(0, min(n-1, j))
			f += g * nrz[j]
		}
		m.phase += 2 * math.Pi * (freqHz + f*deviation) / SampleRate
		// short amplitude ramps (~1 symbol) at both ends
		a := amp
		if r := min(i, n-1-i); r < modSPS {
			a *= float64(r) / modSPS
		}
		out[2*i] = a * math.Cos(m.phase)
		out[2*i+1] = a * math.Sin(m.phase)
	}
	m.phase = math.Mod(m.phase, 2*math.Pi)
	return out
}

// Quantize converts float IQ (full scale ±1) to rtl_sdr 8-bit unsigned IQ,
// adding Gaussian noise with the given per-component standard deviation.
func (m *Modulator) Quantize(iq []float64, noiseStd float64) []byte {
	out := make([]byte, len(iq))
	for i, v := range iq {
		v += m.Rand.NormFloat64() * noiseStd
		q := math.Round(v*128 + 127.4)
		out[i] = byte(max(0, min(255, q)))
	}
	return out
}
