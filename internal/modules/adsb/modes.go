package adsb

import (
	"fmt"
	"math"
	"strings"
)

// Frame is a decoded Mode S message. Fields are only meaningful when the
// corresponding Has* flag is set.
type Frame struct {
	DF   int
	ICAO uint32
	// AddrVerified means the address came from a CRC-clean DF11/17/18.
	// Otherwise it was recovered from address/parity and must be checked
	// against known aircraft.
	AddrVerified bool
	Corrected    bool    // a single-bit error was repaired
	Signal       float64 // 0..1 when known, else -1

	HasCallsign bool
	Callsign    string
	Category    string

	HasAlt bool
	AltFt  int
	GNSS   bool

	HasSquawk bool
	Squawk    string

	HasCPR      bool
	CPROdd      bool
	CPRLat      int
	CPRLon      int
	Surface     bool
	HasGS       bool
	GS          float64 // knots
	HasTrack    bool
	Track       float64 // degrees
	HasVR       bool
	VR          int // ft/min
	HasIAS      bool
	IAS         int
	HasTAS      bool
	TAS         int
	HasHeading  bool
	Heading     float64
	Emergency   string
	OnGround    bool
	HasOnGround bool
}

// bits returns the value of 1-indexed inclusive bit range [start,end].
func bits(msg []byte, start, end int) uint64 {
	var v uint64
	for i := start; i <= end; i++ {
		b := i - 1
		v = v<<1 | uint64((msg[b/8]>>(7-b%8))&1)
	}
	return v
}

func frameLen(df int) int {
	if df >= 16 {
		return 14
	}
	return 7
}

const callsignChars = "#ABCDEFGHIJKLMNOPQRSTUVWXYZ##### ###############0123456789######"

var emergencyNames = []string{"", "general", "medical", "minfuel", "nordo", "unlawful", "downed", "reserved"}

// Decode parses a raw Mode S frame. It returns false for frames that fail
// CRC (DF11/17/18) or have an unsupported length.
func Decode(msg []byte) (Frame, bool) {
	f := Frame{Signal: -1}
	if len(msg) != 7 && len(msg) != 14 {
		return f, false
	}
	f.DF = int(msg[0] >> 3)
	if f.DF > 24 {
		f.DF = 24
	}
	if frameLen(f.DF) != len(msg) {
		return f, false
	}
	switch f.DF {
	case 17, 18:
		if Syndrome(msg) != 0 {
			if !fixSingleBit(msg) {
				return f, false
			}
			f.Corrected = true
		}
		f.ICAO = uint32(bits(msg, 9, 32))
		f.AddrVerified = true
		if f.DF == 18 && bits(msg, 6, 8) > 1 { // non-ICAO / TIS-B anon addresses: still show
			f.AddrVerified = true
		}
		ca := bits(msg, 6, 8)
		if f.DF == 17 {
			switch ca {
			case 4:
				f.HasOnGround, f.OnGround = true, true
			case 5:
				f.HasOnGround, f.OnGround = true, false
			}
		}
		decodeME(&f, msg)
	case 11:
		s := Syndrome(msg)
		if s&^0x7F != 0 { // allow interrogator ID in low bits
			return f, false
		}
		f.ICAO = uint32(bits(msg, 9, 32))
		f.AddrVerified = s == 0
		ca := bits(msg, 6, 8)
		if ca == 4 {
			f.HasOnGround, f.OnGround = true, true
		} else if ca == 5 {
			f.HasOnGround, f.OnGround = true, false
		}
	case 0, 4, 16, 20:
		f.ICAO = Syndrome(msg)
		if alt, ok := decodeAC13(int(bits(msg, 20, 32))); ok {
			f.HasAlt, f.AltFt = true, alt
		}
		if f.DF == 4 || f.DF == 20 {
			fs := bits(msg, 6, 8)
			if fs == 1 || fs == 3 {
				f.HasOnGround, f.OnGround = true, true
			} else if fs == 0 || fs == 2 {
				f.HasOnGround, f.OnGround = true, false
			}
		}
		if f.DF == 20 {
			decodeCommB(&f, msg)
		}
	case 5, 21:
		f.ICAO = Syndrome(msg)
		f.HasSquawk = true
		f.Squawk = fmt.Sprintf("%04x", decodeID13(int(bits(msg, 20, 32))))
		if f.DF == 21 {
			decodeCommB(&f, msg)
		}
	default:
		return f, false
	}
	return f, true
}

func decodeCallsign(msg []byte, start int) (string, bool) {
	var sb strings.Builder
	for i := 0; i < 8; i++ {
		c := callsignChars[bits(msg, start+i*6, start+i*6+5)]
		if c == '#' {
			return "", false
		}
		sb.WriteByte(c)
	}
	s := strings.TrimSpace(sb.String())
	return s, s != ""
}

// decodeCommB extracts the BDS 2,0 identification when present.
func decodeCommB(f *Frame, msg []byte) {
	if bits(msg, 33, 40) == 0x20 {
		if cs, ok := decodeCallsign(msg, 41); ok {
			f.HasCallsign, f.Callsign = true, cs
		}
	}
}

func decodeME(f *Frame, msg []byte) {
	tc := int(bits(msg, 33, 37))
	switch {
	case tc >= 1 && tc <= 4:
		if cs, ok := decodeCallsign(msg, 41); ok {
			f.HasCallsign, f.Callsign = true, cs
		}
		f.Category = fmt.Sprintf("%c%d", 'A'+(4-tc), bits(msg, 38, 40))
	case tc >= 5 && tc <= 8:
		f.Surface = true
		f.HasOnGround, f.OnGround = true, true
		f.HasCPR = true
		f.CPROdd = bits(msg, 54, 54) == 1
		f.CPRLat = int(bits(msg, 55, 71))
		f.CPRLon = int(bits(msg, 72, 88))
		mov := int(bits(msg, 38, 44))
		if gs, ok := surfaceSpeed(mov); ok {
			f.HasGS, f.GS = true, gs
		}
		if bits(msg, 45, 45) == 1 {
			f.HasTrack, f.Track = true, float64(bits(msg, 46, 52))*360/128
		}
	case (tc >= 9 && tc <= 18) || (tc >= 20 && tc <= 22):
		f.HasCPR = true
		f.CPROdd = bits(msg, 54, 54) == 1
		f.CPRLat = int(bits(msg, 55, 71))
		f.CPRLon = int(bits(msg, 72, 88))
		raw := int(bits(msg, 41, 52))
		if tc >= 20 {
			if raw != 0 {
				f.HasAlt, f.AltFt, f.GNSS = true, int(float64(raw)*3.28084), true
			}
		} else if raw != 0 {
			ac13 := ((raw & 0x0FC0) << 1) | (raw & 0x003F)
			if alt, ok := decodeAC13(ac13); ok {
				f.HasAlt, f.AltFt = true, alt
			}
		}
		if tc != 0 {
			f.HasOnGround, f.OnGround = true, false
		}
	case tc == 19:
		decodeVelocity(f, msg)
	case tc == 28:
		if bits(msg, 38, 40) == 1 {
			if e := int(bits(msg, 41, 43)); e > 0 {
				f.Emergency = emergencyNames[e]
			}
			id := int(bits(msg, 44, 56))
			if id != 0 {
				f.HasSquawk, f.Squawk = true, fmt.Sprintf("%04x", decodeID13(id))
			}
		}
	}
}

func decodeVelocity(f *Frame, msg []byte) {
	st := bits(msg, 38, 40)
	switch st {
	case 1, 2:
		vew := int(bits(msg, 47, 56))
		vns := int(bits(msg, 58, 67))
		if vew != 0 && vns != 0 {
			mult := 1.0
			if st == 2 {
				mult = 4
			}
			vx := float64(vew-1) * mult
			vy := float64(vns-1) * mult
			if bits(msg, 46, 46) == 1 {
				vx = -vx
			}
			if bits(msg, 57, 57) == 1 {
				vy = -vy
			}
			f.HasGS, f.GS = true, math.Hypot(vx, vy)
			trk := math.Atan2(vx, vy) * 180 / math.Pi
			if trk < 0 {
				trk += 360
			}
			f.HasTrack, f.Track = true, trk
		}
	case 3, 4:
		if bits(msg, 46, 46) == 1 {
			f.HasHeading, f.Heading = true, float64(bits(msg, 47, 56))*360/1024
		}
		as := int(bits(msg, 58, 67))
		if as != 0 {
			v := as - 1
			if st == 4 {
				v *= 4
			}
			if bits(msg, 57, 57) == 0 {
				f.HasIAS, f.IAS = true, v
			} else {
				f.HasTAS, f.TAS = true, v
			}
		}
	default:
		return
	}
	vr := int(bits(msg, 70, 78))
	if vr != 0 {
		v := (vr - 1) * 64
		if bits(msg, 69, 69) == 1 {
			v = -v
		}
		f.HasVR, f.VR = true, v
	}
}

func surfaceSpeed(m int) (float64, bool) {
	switch {
	case m == 0 || m > 124:
		return 0, false
	case m == 1:
		return 0, true
	case m <= 8:
		return 0.125 + float64(m-2)*0.125, true
	case m <= 12:
		return 1 + float64(m-9)*0.25, true
	case m <= 38:
		return 2 + float64(m-13)*0.5, true
	case m <= 93:
		return 15 + float64(m-39), true
	case m <= 108:
		return 70 + float64(m-94)*2, true
	case m <= 123:
		return 100 + float64(m-109)*5, true
	default:
		return 175, true
	}
}

// decodeID13 converts a 13-bit identity field into hex-encoded Gillham
// (0xABCD with each nibble an octal digit), as used for squawks.
func decodeID13(id int) int {
	g := 0
	if id&0x1000 != 0 {
		g |= 0x0010 // C1
	}
	if id&0x0800 != 0 {
		g |= 0x1000 // A1
	}
	if id&0x0400 != 0 {
		g |= 0x0020 // C2
	}
	if id&0x0200 != 0 {
		g |= 0x2000 // A2
	}
	if id&0x0100 != 0 {
		g |= 0x0040 // C4
	}
	if id&0x0080 != 0 {
		g |= 0x4000 // A4
	}
	if id&0x0020 != 0 {
		g |= 0x0100 // B1
	}
	if id&0x0010 != 0 {
		g |= 0x0001 // D1
	}
	if id&0x0008 != 0 {
		g |= 0x0200 // B2
	}
	if id&0x0004 != 0 {
		g |= 0x0002 // D2
	}
	if id&0x0002 != 0 {
		g |= 0x0400 // B4
	}
	if id&0x0001 != 0 {
		g |= 0x0004 // D4
	}
	return g
}

// gillhamToAlt converts hex Gillham to altitude in 100 ft units.
func gillhamToAlt(a int) (int, bool) {
	if a&0xFFFF8889 != 0 || a&0xF0 == 0 {
		return 0, false
	}
	one, five := 0, 0
	if a&0x0010 != 0 {
		one ^= 7
	}
	if a&0x0020 != 0 {
		one ^= 3
	}
	if a&0x0040 != 0 {
		one ^= 1
	}
	if one&5 == 5 {
		one ^= 2
	}
	if one > 5 {
		return 0, false
	}
	if a&0x0002 != 0 {
		five ^= 0x0FF
	}
	if a&0x0004 != 0 {
		five ^= 0x07F
	}
	if a&0x1000 != 0 {
		five ^= 0x03F
	}
	if a&0x2000 != 0 {
		five ^= 0x01F
	}
	if a&0x4000 != 0 {
		five ^= 0x00F
	}
	if a&0x0100 != 0 {
		five ^= 0x007
	}
	if a&0x0200 != 0 {
		five ^= 0x003
	}
	if a&0x0400 != 0 {
		five ^= 0x001
	}
	if five&1 != 0 {
		one = 6 - one
	}
	return five*5 + one - 13, true
}

func decodeAC13(ac int) (int, bool) {
	if ac == 0 {
		return 0, false
	}
	if ac&0x0040 != 0 { // metric
		n := ((ac & 0x1F80) >> 1) | (ac & 0x003F)
		return int(float64(n) * 3.28084), true
	}
	if ac&0x0010 != 0 { // 25 ft
		n := ((ac & 0x1F80) >> 2) | ((ac & 0x0020) >> 1) | (ac & 0x000F)
		return n*25 - 1000, true
	}
	n, ok := gillhamToAlt(decodeID13(ac))
	if !ok || n < -12 {
		return 0, false
	}
	return n * 100, true
}
