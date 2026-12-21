package adsb

// Mode S CRC-24, generator polynomial 0xFFF409 (MSB first).

var crcTable [256]uint32

// syndromes for single-bit errors in a 112-bit frame: syndrome -> bit index.
var singleBitSyndrome = map[uint32]int{}

func init() {
	for i := 0; i < 256; i++ {
		c := uint32(i) << 16
		for j := 0; j < 8; j++ {
			c <<= 1
			if c&0x1000000 != 0 {
				c ^= 0x1FFF409
			}
		}
		crcTable[i] = c & 0xFFFFFF
	}
	var msg [14]byte
	for bit := 0; bit < 112; bit++ {
		msg = [14]byte{}
		msg[bit/8] ^= 1 << (7 - bit%8)
		singleBitSyndrome[Syndrome(msg[:])] = bit
	}
}

func crc24(data []byte) uint32 {
	var c uint32
	for _, b := range data {
		c = ((c << 8) ^ crcTable[byte(c>>16)^b]) & 0xFFFFFF
	}
	return c
}

// Syndrome returns CRC(data) XOR parity. 0 for a valid DF11/17/18 frame;
// for address/parity frames (DF0/4/5/16/20/21) it equals the ICAO address.
func Syndrome(msg []byte) uint32 {
	n := len(msg)
	parity := uint32(msg[n-3])<<16 | uint32(msg[n-2])<<8 | uint32(msg[n-1])
	return crc24(msg[:n-3]) ^ parity
}

// fixSingleBit attempts to repair a single bit error in a 112-bit frame.
// It never touches the first 5 bits (DF field). Returns true if repaired.
func fixSingleBit(msg []byte) bool {
	if len(msg) != 14 {
		return false
	}
	bit, ok := singleBitSyndrome[Syndrome(msg)]
	if !ok || bit < 5 {
		return false
	}
	msg[bit/8] ^= 1 << (7 - bit%8)
	return true
}
