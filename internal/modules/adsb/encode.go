package adsb

import (
	"math"
	"strings"
)

// Mode S frame encoder. Used to synthesize replay files and IQ test
// vectors; it is the inverse of Decode for the message types it supports.

// setBits writes v into the 1-indexed inclusive bit range [start,end].
func setBits(msg []byte, start, end int, v uint64) {
	for i := end; i >= start; i-- {
		b := i - 1
		mask := byte(1) << (7 - b%8)
		if v&1 != 0 {
			msg[b/8] |= mask
		} else {
			msg[b/8] &^= mask
		}
		v >>= 1
	}
}

// setParity fills the last 24 bits with CRC(data) XOR ap (ap = 0 for
// DF11/17/18, the ICAO address for address/parity formats, or the
// interrogator ID for DF11).
func setParity(msg []byte, ap uint32) {
	n := len(msg)
	p := crc24(msg[:n-3]) ^ ap
	msg[n-3], msg[n-2], msg[n-1] = byte(p>>16), byte(p>>8), byte(p)
}

func newDF17(icao uint32, ca int) []byte {
	msg := make([]byte, 14)
	setBits(msg, 1, 5, 17)
	setBits(msg, 6, 8, uint64(ca))
	setBits(msg, 9, 32, uint64(icao))
	return msg
}

// EncodeIdent builds a DF17 TC1-4 identification message. cat is an
// emitter category such as "A3" (A..D maps to TC 4..1).
func EncodeIdent(icao uint32, cat, callsign string) []byte {
	msg := newDF17(icao, 5)
	tc, sub := 4, 0
	if len(cat) == 2 && cat[0] >= 'A' && cat[0] <= 'D' && cat[1] >= '0' && cat[1] <= '7' {
		tc = 4 - int(cat[0]-'A')
		sub = int(cat[1] - '0')
	}
	setBits(msg, 33, 37, uint64(tc))
	setBits(msg, 38, 40, uint64(sub))
	cs := strings.ToUpper(callsign)
	for i := 0; i < 8; i++ {
		c := byte(' ')
		if i < len(cs) {
			c = cs[i]
		}
		idx := strings.IndexByte(callsignChars, c)
		if idx < 0 || c == '#' {
			idx = 32 // space
		}
		setBits(msg, 41+i*6, 46+i*6, uint64(idx))
	}
	setParity(msg, 0)
	return msg
}

// cprEncode returns the 17-bit CPR lat/lon for an airborne position.
func cprEncode(lat, lon float64, odd bool) (int, int) {
	const scale = 131072.0
	i := 0.0
	if odd {
		i = 1
	}
	dLat := 360.0 / (60 - i)
	yz := math.Floor(scale*mod(lat, dLat)/dLat + 0.5)
	rlat := dLat * (yz/scale + math.Floor(lat/dLat))
	nl := float64(cprNL(rlat)) - i
	if nl < 1 {
		nl = 1
	}
	dLon := 360.0 / nl
	xz := math.Floor(scale*mod(lon, dLon)/dLon + 0.5)
	return int(yz) & 0x1FFFF, int(xz) & 0x1FFFF
}

// encodeAlt12 encodes a barometric altitude with 25 ft resolution (Q=1)
// into the 12-bit ME altitude field.
func encodeAlt12(altFt int) uint64 {
	n := (altFt + 1000 + 12) / 25
	n = min(max(n, 0), 0x7FF)
	return uint64(((n & 0x7F0) << 1) | 0x10 | (n & 0xF))
}

// encodeAC13 encodes altitude (25 ft, Q=1) into the 13-bit AC field.
func encodeAC13(altFt int) uint64 {
	n := (altFt + 1000 + 12) / 25
	n = min(max(n, 0), 0x7FF)
	return uint64(((n & 0x7E0) << 2) | ((n & 0x10) << 1) | 0x10 | (n & 0xF))
}

// EncodeAirbornePos builds a DF17 TC11 airborne position message.
func EncodeAirbornePos(icao uint32, lat, lon float64, altFt int, odd bool) []byte {
	msg := newDF17(icao, 5)
	setBits(msg, 33, 37, 11)
	setBits(msg, 41, 52, encodeAlt12(altFt))
	if odd {
		setBits(msg, 54, 54, 1)
	}
	la, lo := cprEncode(lat, lon, odd)
	setBits(msg, 55, 71, uint64(la))
	setBits(msg, 72, 88, uint64(lo))
	setParity(msg, 0)
	return msg
}

// EncodeVelocity builds a DF17 TC19 subtype 1 ground-speed message.
func EncodeVelocity(icao uint32, gsKt, trackDeg float64, vrFpm int) []byte {
	msg := newDF17(icao, 5)
	setBits(msg, 33, 37, 19)
	setBits(msg, 38, 40, 1)
	t := trackDeg * math.Pi / 180
	vx := gsKt * math.Sin(t)
	vy := gsKt * math.Cos(t)
	if vx < 0 {
		setBits(msg, 46, 46, 1)
	}
	if vy < 0 {
		setBits(msg, 57, 57, 1)
	}
	setBits(msg, 47, 56, uint64(min(int(math.Abs(vx)+0.5), 1021)+1))
	setBits(msg, 58, 67, uint64(min(int(math.Abs(vy)+0.5), 1021)+1))
	setBits(msg, 68, 68, 1) // baro vertical rate
	if vrFpm < 0 {
		setBits(msg, 69, 69, 1)
		vrFpm = -vrFpm
	}
	setBits(msg, 70, 78, uint64(min((vrFpm+32)/64, 510)+1))
	setParity(msg, 0)
	return msg
}

// EncodeEmergency builds a DF17 TC28 subtype 1 emergency/priority status.
// emerg is an index into emergencyNames (1 = general).
func EncodeEmergency(icao uint32, emerg int, squawk string) []byte {
	msg := newDF17(icao, 5)
	setBits(msg, 33, 37, 28)
	setBits(msg, 38, 40, 1)
	setBits(msg, 41, 43, uint64(emerg))
	setBits(msg, 44, 56, uint64(encodeID13(squawk)))
	setParity(msg, 0)
	return msg
}

// EncodeDF11 builds an all-call reply. iid is the interrogator ID (0..127).
func EncodeDF11(icao uint32, iid int, airborne bool) []byte {
	msg := make([]byte, 7)
	setBits(msg, 1, 5, 11)
	ca := 4
	if airborne {
		ca = 5
	}
	setBits(msg, 6, 8, uint64(ca))
	setBits(msg, 9, 32, uint64(icao))
	setParity(msg, uint32(iid&0x7F))
	return msg
}

// EncodeDF4 builds a surveillance altitude reply (address/parity).
func EncodeDF4(icao uint32, altFt int) []byte {
	msg := make([]byte, 7)
	setBits(msg, 1, 5, 4)
	setBits(msg, 20, 32, encodeAC13(altFt))
	setParity(msg, icao)
	return msg
}

// EncodeDF5 builds a surveillance identity reply (address/parity).
func EncodeDF5(icao uint32, squawk string) []byte {
	msg := make([]byte, 7)
	setBits(msg, 1, 5, 5)
	setBits(msg, 20, 32, uint64(encodeID13(squawk)))
	setParity(msg, icao)
	return msg
}

// encodeID13 is the inverse of decodeID13 for a 4-digit octal squawk.
func encodeID13(squawk string) int {
	g := 0
	for i := 0; i < 4 && i < len(squawk); i++ {
		d := int(squawk[i]-'0') & 7
		g |= d << (4 * (3 - i))
	}
	id := 0
	pairs := [][2]int{
		{0x0010, 0x1000}, {0x1000, 0x0800}, {0x0020, 0x0400}, {0x2000, 0x0200},
		{0x0040, 0x0100}, {0x4000, 0x0080}, {0x0100, 0x0020}, {0x0001, 0x0010},
		{0x0200, 0x0008}, {0x0002, 0x0004}, {0x0400, 0x0002}, {0x0004, 0x0001},
	}
	for _, p := range pairs {
		if g&p[0] != 0 {
			id |= p[1]
		}
	}
	return id
}
