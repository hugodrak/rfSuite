package ais

import (
	"errors"
	"strings"
)

// Msg is a decoded AIS message (ITU-R M.1371-5). Only the fields used by
// the tracker are extracted; Has* flags mark fields that were present and
// not "not available".
type Msg struct {
	Type   int
	Repeat int
	MMSI   uint32

	HasPos   bool
	Lat, Lon float64
	Accuracy bool

	HasSOG bool
	SOG    float64 // knots
	HasCOG bool
	COG    float64 // degrees
	HasHdg bool
	Hdg    int
	HasROT bool
	ROT    float64 // deg/min (+ = starboard)
	HasNav bool
	Nav    int // navigational status 0..15
	HasAlt bool
	Alt    int // metres (type 9)

	// static / voyage
	Name     string
	Callsign string
	IMO      int // 0 = n/a
	HasType  bool
	ShipType int
	Bow      int
	Stern    int
	Port     int
	Stbd     int
	HasDim   bool
	Dest     string
	ETAMonth int // 0 = n/a
	ETADay   int
	ETAHour  int // 24 = n/a
	ETAMin   int // 60 = n/a
	Draught  float64
	PartNo   int // type 24: 0 = A, 1 = B

	// aids to navigation (type 21)
	AidType     int
	Virtual     bool
	OffPosition bool
}

var errShort = errors.New("ais: message too short")

// bitReader reads MSB-first bit fields from a byte-aligned payload.
type bitReader struct {
	b []byte
	n int // valid bits
}

func (r bitReader) u(start, length int) uint32 {
	if start+length > r.n {
		return 0
	}
	var v uint32
	for i := start; i < start+length; i++ {
		v = v<<1 | uint32(r.b[i>>3]>>(7-uint(i&7)))&1
	}
	return v
}

func (r bitReader) s(start, length int) int32 {
	v := r.u(start, length)
	if v&(1<<(length-1)) != 0 {
		v |= ^uint32(0) << length
	}
	return int32(v)
}

const sixbitChars = "@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_ !\"#$%&'()*+,-./0123456789:;<=>?"

// text reads up to length/6 six-bit characters (stops at the payload end)
// and trims '@' padding and spaces.
func (r bitReader) text(start, length int) string {
	var sb strings.Builder
	for i := start; i+6 <= start+length && i+6 <= r.n; i += 6 {
		sb.WriteByte(sixbitChars[r.u(i, 6)])
	}
	s := sb.String()
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// minBits is the minimum payload length accepted per message type.
var minBits = map[int]int{
	1: 168, 2: 168, 3: 168, 4: 168, 11: 168, 5: 420, 9: 168,
	18: 168, 19: 312, 21: 272, 24: 160, 27: 96,
}

// Decode parses an AIS payload of nbits bits. Unsupported types return a
// Msg with only Type/Repeat/MMSI set.
func Decode(b []byte, nbits int) (Msg, error) {
	r := bitReader{b: b, n: min(nbits, len(b)*8)}
	var m Msg
	if r.n < 38 {
		return m, errShort
	}
	m.Type = int(r.u(0, 6))
	m.Repeat = int(r.u(6, 2))
	m.MMSI = r.u(8, 30)
	if need, ok := minBits[m.Type]; ok && r.n < need {
		return m, errShort
	}
	switch m.Type {
	case 1, 2, 3:
		m.HasNav, m.Nav = true, int(r.u(38, 4))
		m.setROT(r.s(42, 8))
		m.setSOG(r.u(50, 10))
		m.Accuracy = r.u(60, 1) == 1
		m.setPos(r.s(61, 28), r.s(89, 27), 600000)
		m.setCOG(r.u(116, 12))
		m.setHdg(r.u(128, 9))
	case 4, 11:
		m.Accuracy = r.u(78, 1) == 1
		m.setPos(r.s(79, 28), r.s(107, 27), 600000)
	case 5:
		m.IMO = int(r.u(40, 30))
		m.Callsign = r.text(70, 42)
		m.Name = r.text(112, 120)
		m.HasType, m.ShipType = true, int(r.u(232, 8))
		m.setDim(r, 240)
		m.ETAMonth, m.ETADay = int(r.u(274, 4)), int(r.u(278, 5))
		m.ETAHour, m.ETAMin = int(r.u(283, 5)), int(r.u(288, 6))
		m.Draught = float64(r.u(294, 8)) / 10
		m.Dest = r.text(302, 120)
	case 9:
		if alt := r.u(38, 12); alt != 4095 {
			m.HasAlt, m.Alt = true, int(alt)
		}
		if sog := r.u(50, 10); sog != 1023 { // whole knots for SAR aircraft
			m.HasSOG, m.SOG = true, float64(sog)
		}
		m.Accuracy = r.u(60, 1) == 1
		m.setPos(r.s(61, 28), r.s(89, 27), 600000)
		m.setCOG(r.u(116, 12))
	case 18, 19:
		m.setSOG(r.u(46, 10))
		m.Accuracy = r.u(56, 1) == 1
		m.setPos(r.s(57, 28), r.s(85, 27), 600000)
		m.setCOG(r.u(112, 12))
		m.setHdg(r.u(124, 9))
		if m.Type == 19 {
			m.Name = r.text(143, 120)
			m.HasType, m.ShipType = true, int(r.u(263, 8))
			m.setDim(r, 271)
		}
	case 21:
		m.AidType = int(r.u(38, 5))
		m.Name = r.text(43, 120)
		m.Accuracy = r.u(163, 1) == 1
		m.setPos(r.s(164, 28), r.s(192, 27), 600000)
		m.setDim(r, 219)
		m.OffPosition = r.u(259, 1) == 1
		m.Virtual = r.u(269, 1) == 1
		if r.n > 272 && len(m.Name) == 20 {
			m.Name += r.text(272, (r.n-272)/6*6)
		}
	case 24:
		m.PartNo = int(r.u(38, 2))
		switch m.PartNo {
		case 0:
			m.Name = r.text(40, 120)
		case 1:
			if r.n < 162 {
				return m, errShort
			}
			m.HasType, m.ShipType = true, int(r.u(40, 8))
			m.Callsign = r.text(90, 42)
			if m.MMSI/10000000 != 98 { // auxiliary craft carry the mothership MMSI here
				m.setDim(r, 132)
			}
		default:
			return m, errors.New("ais: bad type 24 part")
		}
	case 27:
		m.Accuracy = r.u(38, 1) == 1
		m.HasNav, m.Nav = true, int(r.u(40, 4))
		m.setPos(r.s(44, 18), r.s(62, 17), 600)
		if sog := r.u(79, 6); sog != 63 {
			m.HasSOG, m.SOG = true, float64(sog)
		}
		if cog := r.u(85, 9); cog != 511 && cog < 360 {
			m.HasCOG, m.COG = true, float64(cog)
		}
	}
	return m, nil
}

// setPos converts raw lon/lat in 1/scale degrees, dropping the
// "not available" sentinels (lon 181, lat 91) and invalid values.
func (m *Msg) setPos(lon, lat int32, scale float64) {
	lo, la := float64(lon)/scale, float64(lat)/scale
	if lo < -180 || lo > 180 || la < -90 || la > 90 {
		return // includes 181 / 91 = not available
	}
	if lo == 0 && la == 0 {
		return // common default from unconfigured GPS
	}
	m.HasPos, m.Lat, m.Lon = true, la, lo
}

func (m *Msg) setSOG(v uint32) {
	if v != 1023 {
		m.HasSOG, m.SOG = true, float64(v)/10
	}
}

func (m *Msg) setCOG(v uint32) {
	if v < 3600 {
		m.HasCOG, m.COG = true, float64(v)/10
	}
}

func (m *Msg) setHdg(v uint32) {
	if v < 360 { // 511 = not available
		m.HasHdg, m.Hdg = true, int(v)
	}
}

// setROT decodes the ROT_AIS indicator: ±126 -> ±708 deg/min via
// ROT = (v/4.733)^2. ±127 (turning, no indicator) and -128 (n/a) are
// treated as unknown.
func (m *Msg) setROT(v int32) {
	if v < -126 || v > 126 {
		return
	}
	r := float64(v) / 4.733
	r *= r
	if v < 0 {
		r = -r
	}
	m.HasROT, m.ROT = true, float64(int(r*10+copysignHalf(r)))/10
}

func copysignHalf(v float64) float64 {
	if v < 0 {
		return -0.5
	}
	return 0.5
}

func (m *Msg) setDim(r bitReader, off int) {
	m.Bow, m.Stern = int(r.u(off, 9)), int(r.u(off+9, 9))
	m.Port, m.Stbd = int(r.u(off+18, 6)), int(r.u(off+24, 6))
	m.HasDim = m.Bow+m.Stern > 0 || m.Port+m.Stbd > 0
}
