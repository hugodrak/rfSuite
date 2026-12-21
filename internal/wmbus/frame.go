// Package wmbus parses Wireless M-Bus telegrams (EN 13757-4 link layer,
// EN 13757-3 / OMS transport and application layer).
//
// Legal note (Sweden, LEK): message content not meant for you must not be
// used or spread. This package exposes header fields (manufacturer, ID,
// device type, version) for any telegram, but payload decryption needs an
// explicit key the user configured for that exact meter ID, and callers
// should only decode unencrypted payloads of the user's own meters.
package wmbus

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Frame is a link-layer telegram with the CRCs removed.
type Frame struct {
	L            byte   `json:"l"`
	C            byte   `json:"c"`
	MField       uint16 `json:"m_field"`
	Manufacturer string `json:"manufacturer"` // 3-letter FLAG code
	ID           string `json:"id"`           // 8 BCD digits, as printed on the meter
	Version      byte   `json:"version"`
	Type         byte   `json:"type"`
	TypeText     string `json:"type_text"`
	CI           byte   `json:"ci"`
	Format       string `json:"format,omitempty"` // "A", "B" or "" (CRCs already stripped)

	// Raw is the telegram without CRCs, starting with the L field.
	Raw []byte `json:"-"`
}

// header bytes M(2) + A(6) as transmitted (used for the AES IV).
func (f *Frame) addr() []byte { return f.Raw[2:10] }

// Payload is everything after the CI field.
func (f *Frame) Payload() []byte {
	if len(f.Raw) <= 11 {
		return nil
	}
	return f.Raw[11:]
}

var (
	ErrShort = errors.New("wmbus: telegram too short")
	ErrCRC   = errors.New("wmbus: CRC mismatch")
)

// CRC computes the EN 13757-4 CRC-16 (polynomial 0x3D65, init 0, final
// complement), transmitted MSB first.
func CRC(b []byte) uint16 {
	var crc uint16
	for _, x := range b {
		crc ^= uint16(x) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x3D65
			} else {
				crc <<= 1
			}
		}
	}
	return ^crc
}

func crcOK(block, crc []byte) bool {
	return len(crc) == 2 && CRC(block) == binary.BigEndian.Uint16(crc)
}

// ParseWithCRC parses a raw telegram as received over the air (L field
// first, CRCs included), trying frame format A, then format B.
func ParseWithCRC(b []byte) (*Frame, error) {
	if len(b) < 12 {
		return nil, ErrShort
	}
	if raw, err := stripA(b); err == nil {
		f, err := parse(raw)
		if f != nil {
			f.Format = "A"
		}
		return f, err
	}
	raw, err := stripB(b)
	if err != nil {
		return nil, err
	}
	f, err := parse(raw)
	if f != nil {
		f.Format = "B"
	}
	return f, err
}

// stripA checks and removes the format A block CRCs: block 1 is 10 bytes
// (L C M A), every following block 16 bytes (the last one shorter), each
// followed by a 2-byte CRC. L counts the data bytes after L, without CRCs.
func stripA(b []byte) ([]byte, error) {
	l := int(b[0])
	if l < 9 {
		return nil, ErrShort
	}
	nb := (l - 9 + 15) / 16
	if len(b) < l+1+2*(nb+1) {
		return nil, ErrShort
	}
	if !crcOK(b[:10], b[10:12]) {
		return nil, ErrCRC
	}
	out := append([]byte{}, b[:10]...)
	p, left := 12, l-9
	for left > 0 {
		n := min(16, left)
		if !crcOK(b[p:p+n], b[p+n:p+n+2]) {
			return nil, ErrCRC
		}
		out = append(out, b[p:p+n]...)
		p += n + 2
		left -= n
	}
	return out, nil
}

// stripB checks and removes the format B CRCs. L counts every byte after
// L including the CRCs; block 2 ends at byte 127 (CRC over blocks 1+2),
// an optional block 3 carries its own CRC.
func stripB(b []byte) ([]byte, error) {
	l := int(b[0])
	if len(b) < l+1 || l < 12 {
		return nil, ErrShort
	}
	b = b[:l+1]
	if l+1 <= 128 {
		if !crcOK(b[:l-1], b[l-1:]) {
			return nil, ErrCRC
		}
		out := append([]byte{}, b[:l-1]...)
		out[0] = byte(l - 2)
		return out, nil
	}
	if !crcOK(b[:126], b[126:128]) || !crcOK(b[128:l-1], b[l-1:]) {
		return nil, ErrCRC
	}
	out := append([]byte{}, b[:126]...)
	out = append(out, b[128:l-1]...)
	out[0] = byte(len(out) - 1)
	return out, nil
}

// ParseNoCRC parses a telegram whose CRCs were already removed (e.g. the
// "data" field of rtl_433's Wireless-MBus decoder, which starts with L).
// A mismatching L (format B output of some decoders) is tolerated: the
// bytes present are used.
func ParseNoCRC(b []byte) (*Frame, error) {
	if len(b) < 11 {
		return nil, ErrShort
	}
	raw := append([]byte{}, b...)
	if int(raw[0]) < len(raw)-1 {
		raw = raw[:int(raw[0])+1]
	}
	return parse(raw)
}

// ParseHex is ParseNoCRC on a hex string (spaces and '_' ignored).
func ParseHex(s string) (*Frame, error) {
	b, err := DecodeHex(s)
	if err != nil {
		return nil, err
	}
	return ParseNoCRC(b)
}

// DecodeHex decodes hex, ignoring whitespace, '_' and '|' separators.
func DecodeHex(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '_', '|', '\t', '\n', '\r':
			return -1
		}
		return r
	}, s)
	return hex.DecodeString(s)
}

func parse(raw []byte) (*Frame, error) {
	if len(raw) < 11 {
		return nil, ErrShort
	}
	f := &Frame{L: raw[0], C: raw[1], Raw: raw, CI: raw[10]}
	f.MField = binary.LittleEndian.Uint16(raw[2:4])
	f.Manufacturer = ManufacturerCode(f.MField)
	f.ID = bcdID(raw[4:8])
	f.Version = raw[8]
	f.Type = raw[9]
	f.TypeText = DeviceType(f.Type)
	return f, nil
}

// bcdID prints a 4-byte little-endian BCD address as 8 digits. Non-BCD
// nibbles are kept as hex digits so the ID stays unique.
func bcdID(b []byte) string {
	return fmt.Sprintf("%02x%02x%02x%02x", b[3], b[2], b[1], b[0])
}

// ManufacturerCode decodes the 16-bit M field into its 3-letter code.
func ManufacturerCode(m uint16) string {
	c := func(v uint16) byte {
		v &= 0x1F
		if v == 0 || v > 26 {
			return '?'
		}
		return byte(v) + 64
	}
	return string([]byte{c(m >> 10), c(m >> 5), c(m)})
}

var manufacturers = map[string]string{
	"APA": "Apator", "APT": "Apator", "BMT": "BMETERS", "DME": "Diehl Metering", "HYD": "Diehl (Hydrometer)",
	"EFE": "Engelmann", "ELS": "Elster", "ESY": "EasyMeter", "GAV": "Carlo Gavazzi", "HAG": "Hager",
	"IST": "ista", "ITW": "Itron", "ITR": "Itron", "KAM": "Kamstrup", "LAS": "Lansen", "LSE": "Landis+Gyr (Ultraheat)",
	"LUG": "Landis+Gyr", "MAD": "Maddalena", "NES": "Nordic Energy", "QDS": "Qundis", "RAD": "Radiocrafts",
	"SEN": "Sensus", "SON": "Sontex", "SPX": "Sensus", "TCH": "Techem", "WEH": "Wehrle", "ZRI": "Zenner",
	"ZEN": "Zenner", "BRA": "Brunata", "AMT": "Aquametro", "DWZ": "Lorenz", "EIE": "Electronic Instruments",
	"AXI": "Axioma", "SAP": "Sappel", "GWF": "GWF", "PIK": "Pikkerton", "ABB": "ABB", "EMH": "EMH Metering",
	"ADU": "Adunos", "WEP": "Weptech", "INV": "Invensys", "ACW": "Actaris (water)", "ACE": "Actaris (electricity)",
	"ACG": "Actaris (gas)", "MKS": "MAXX", "BEE": "Bentley", "ENE": "Enercon", "SBC": "Saia-Burgess", "TIP": "TIP",
}

// ManufacturerName returns a known name for a FLAG code, or "".
func ManufacturerName(code string) string { return manufacturers[code] }

var deviceTypes = map[byte]string{
	0x00: "other", 0x01: "oil", 0x02: "electricity", 0x03: "gas", 0x04: "heat (outlet)", 0x05: "steam",
	0x06: "warm water", 0x07: "water", 0x08: "heat cost allocator", 0x09: "compressed air",
	0x0A: "cooling (outlet)", 0x0B: "cooling (inlet)", 0x0C: "heat (inlet)", 0x0D: "heat/cooling",
	0x0E: "bus/system component", 0x0F: "unknown", 0x10: "irrigation water", 0x11: "water data logger",
	0x12: "gas data logger", 0x13: "gas converter", 0x14: "calorific value", 0x15: "hot water", 0x16: "cold water",
	0x17: "dual water", 0x18: "pressure", 0x19: "A/D converter", 0x1A: "smoke detector", 0x1B: "room sensor",
	0x1C: "gas detector", 0x1D: "reserved sensor", 0x20: "breaker (electricity)", 0x21: "valve (gas/water)",
	0x25: "customer unit (display)", 0x28: "waste water", 0x29: "garbage", 0x2A: "carbon dioxide",
	0x31: "communication controller", 0x32: "unidirectional repeater", 0x33: "bidirectional repeater",
	0x36: "radio converter (system)", 0x37: "radio converter (meter)",
}

// DeviceType returns the text for the A-field device type (medium).
func DeviceType(t byte) string {
	if s, ok := deviceTypes[t]; ok {
		return s
	}
	return fmt.Sprintf("type 0x%02X", t)
}

// Medium groups a device type: water, heat, gas, electricity, sensor, other.
func Medium(t byte) string {
	switch t {
	case 0x06, 0x07, 0x10, 0x11, 0x15, 0x16, 0x17, 0x28:
		return "water"
	case 0x04, 0x05, 0x08, 0x0A, 0x0B, 0x0C, 0x0D:
		return "heat"
	case 0x03, 0x12, 0x13:
		return "gas"
	case 0x02, 0x20:
		return "electricity"
	case 0x18, 0x1A, 0x1B, 0x1C, 0x2A:
		return "sensor"
	}
	return "other"
}
