package wmbus

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"fmt"
)

// Transport is the decoded EN 13757-3 / OMS transport layer header.
type Transport struct {
	CI     byte   `json:"ci"`
	Header string `json:"header"` // none | short | long | ell | ell-enc | afl | mfct | unknown
	Access byte   `json:"access"`
	Status byte   `json:"status"`
	Config uint16 `json:"config"`
	// Mode is the security mode from the configuration word: 0 none,
	// 5 AES-128-CBC (IV from address + access no), 7 AES-128-CBC with
	// derived key, 13 TLS. -1 = not applicable / unknown.
	Mode      int    `json:"mode"`
	ModeText  string `json:"mode_text"`
	EncBlocks int    `json:"enc_blocks,omitempty"` // encrypted 16-byte blocks (mode 5/7)
	Encrypted bool   `json:"encrypted"`

	// Long-header address (CI 0x72) overrides the link-layer address for
	// the application (the meter behind a repeater/converter).
	LongID           string `json:"long_id,omitempty"`
	LongManufacturer string `json:"long_manufacturer,omitempty"`
	LongVersion      byte   `json:"long_version,omitempty"`
	LongType         byte   `json:"long_type,omitempty"`

	iv   [8]byte // M(2) + A(6) for the mode 5 IV
	body []byte  // application data after the TPL header (maybe encrypted)
}

// StatusText describes the TPL status byte (EN 13757-3 table 8).
func StatusText(st byte) string {
	var s []string
	switch st & 3 {
	case 1:
		s = append(s, "busy")
	case 2:
		s = append(s, "application error")
	case 3:
		s = append(s, "abnormal condition")
	}
	if st&0x04 != 0 {
		s = append(s, "power low")
	}
	if st&0x08 != 0 {
		s = append(s, "permanent error")
	}
	if st&0x10 != 0 {
		s = append(s, "temporary error")
	}
	if len(s) == 0 {
		return "OK"
	}
	out := s[0]
	for _, x := range s[1:] {
		out += ", " + x
	}
	return out
}

func modeText(m int) string {
	switch m {
	case 0:
		return "none"
	case 5:
		return "AES-128-CBC (mode 5)"
	case 7:
		return "AES-128-CBC, derived key (mode 7)"
	case 13:
		return "TLS (mode 13)"
	case -1:
		return ""
	}
	return fmt.Sprintf("mode %d", m)
}

// ParseTransport decodes the transport header following the CI field.
// ELL (0x8C) and AFL (0x90) layers are skipped to the inner CI.
func ParseTransport(f *Frame) (*Transport, error) {
	p := f.Payload()
	ci := f.CI
	t := &Transport{CI: ci, Mode: -1}
	copy(t.iv[:], f.addr())
layers:
	for depth := 0; depth < 3; depth++ {
		switch {
		case ci == 0x8C: // ELL short: CC, ACC
			if len(p) < 3 {
				return t, ErrShort
			}
			t.Access = p[1]
			ci, p = p[2], p[3:]
			t.CI = ci
			continue
		case ci == 0x8D || ci == 0x8F: // ELL with session number: AES-CTR, payload encrypted
			t.Header, t.Encrypted, t.Mode, t.ModeText = "ell-enc", true, -1, "ELL AES-128-CTR"
			if len(p) >= 2 {
				t.Access = p[1]
			}
			return t, nil
		case ci == 0x90: // AFL: length + fields, then the inner CI
			if len(p) < 1 || len(p) < 1+int(p[0])+1 {
				return t, ErrShort
			}
			n := int(p[0])
			ci, p = p[1+n], p[2+n:]
			t.CI = ci
			continue
		}
		break layers
	}
	switch {
	case ci == 0x7A: // short header: ACC ST CW
		if len(p) < 4 {
			return t, ErrShort
		}
		t.Header = "short"
		t.Access, t.Status = p[0], p[1]
		t.Config = binary.LittleEndian.Uint16(p[2:4])
		t.body = p[4:]
	case ci == 0x72: // long header: ID(4) M(2) ver type ACC ST CW
		if len(p) < 12 {
			return t, ErrShort
		}
		t.Header = "long"
		t.LongID = bcdID(p[0:4])
		t.LongManufacturer = ManufacturerCode(binary.LittleEndian.Uint16(p[4:6]))
		t.LongVersion, t.LongType = p[6], p[7]
		t.Access, t.Status = p[8], p[9]
		t.Config = binary.LittleEndian.Uint16(p[10:12])
		// IV uses M, ID, version, type of the long header
		copy(t.iv[0:2], p[4:6])
		copy(t.iv[2:6], p[0:4])
		t.iv[6], t.iv[7] = p[6], p[7]
		t.body = p[12:]
	case ci == 0x78 || ci == 0x79: // no header (0x79: compact frame)
		t.Header = "none"
		t.Mode, t.ModeText = 0, modeText(0)
		t.body = p
		return t, nil
	case ci >= 0xA0 && ci <= 0xB7:
		t.Header = "mfct"
		t.body = p
		return t, nil
	default:
		t.Header = "unknown"
		t.body = p
		return t, nil
	}
	t.Mode = int(t.Config>>8) & 0x1F
	t.ModeText = modeText(t.Mode)
	if t.Mode == 5 || t.Mode == 7 {
		t.EncBlocks = int(t.Config>>4) & 0x0F
	}
	t.Encrypted = t.Mode != 0
	return t, nil
}

var (
	ErrNoKey       = errors.New("wmbus: no key configured for this meter")
	ErrUnsupported = errors.New("wmbus: encryption mode not supported")
	ErrBadKey      = errors.New("wmbus: decryption failed (wrong key?)")
)

// Decrypt returns the application data. Unencrypted payloads are returned
// as-is; mode 5 is decrypted with key (16 bytes) and verified by the
// 0x2F2F marker. Callers must only pass a key the user configured for this
// exact meter ID.
func (t *Transport) Decrypt(key []byte) ([]byte, error) {
	if !t.Encrypted {
		return t.body, nil
	}
	if t.Mode != 5 {
		return nil, ErrUnsupported
	}
	if len(key) != 16 {
		return nil, ErrNoKey
	}
	n := t.EncBlocks * 16
	if n == 0 {
		n = len(t.body) / 16 * 16
	}
	if n == 0 || n > len(t.body) {
		return nil, ErrShort
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, 16)
	copy(iv, t.iv[:])
	for i := 8; i < 16; i++ {
		iv[i] = t.Access
	}
	out := make([]byte, len(t.body))
	cipher.NewCBCDecrypter(blk, iv).CryptBlocks(out[:n], t.body[:n])
	copy(out[n:], t.body[n:])
	if out[0] != 0x2F || out[1] != 0x2F {
		return nil, ErrBadKey
	}
	return out, nil
}

// Encrypt5 is the inverse of Decrypt for mode 5 (used by the simulator and
// tests): body must start with 0x2F2F and is padded with 0x2F to whole
// blocks. It returns the ciphertext and the number of blocks.
func Encrypt5(key []byte, mAddr []byte, access byte, body []byte) ([]byte, int, error) {
	if len(key) != 16 || len(mAddr) != 8 {
		return nil, 0, errors.New("wmbus: bad key or address")
	}
	for len(body)%16 != 0 {
		body = append(body, 0x2F)
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, 0, err
	}
	iv := make([]byte, 16)
	copy(iv, mAddr)
	for i := 8; i < 16; i++ {
		iv[i] = access
	}
	out := make([]byte, len(body))
	cipher.NewCBCEncrypter(blk, iv).CryptBlocks(out, body)
	return out, len(body) / 16, nil
}
