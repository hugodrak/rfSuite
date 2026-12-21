package mpegts

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Text decodes a DVB SI string (EN 300 468 annex A): the first byte
// selects the character table (none = ISO/IEC 6937, 0x01-0x0B = ISO 8859-5..15,
// 0x10 = ISO 8859-n, 0x11 = UCS-2, 0x15 = UTF-8). Latin tables are decoded
// as Latin-1 (exact for 8859-1 and nearly so for 8859-9/15 in Swedish);
// 6937 diacritic prefixes are composed for the common letters.
func Text(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	var s string
	switch c := b[0]; {
	case c >= 0x20:
		s = iso6937(b)
	case c == 0x15:
		s = string(b[1:])
		if !utf8.ValidString(s) {
			s = strings.ToValidUTF8(s, "?")
		}
	case c == 0x11:
		u := make([]uint16, 0, len(b)/2)
		for i := 1; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		}
		s = string(utf16.Decode(u))
	case c == 0x10:
		if len(b) < 3 {
			return ""
		}
		s = latin1(b[3:])
	case c >= 0x01 && c <= 0x0b:
		s = latin1(b[1:])
	default:
		s = latin1(b[1:])
	}
	return clean(s)
}

func latin1(b []byte) string {
	r := make([]rune, 0, len(b))
	for _, c := range b {
		r = append(r, rune(c))
	}
	return string(r)
}

// clean drops DVB control codes (0x80-0x9F; CR/LF 0x8A becomes a space).
func clean(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == 0x8a:
			sb.WriteByte(' ')
		case r >= 0x80 && r <= 0x9f, r < 0x20 && r != '\n':
		default:
			sb.WriteRune(r)
		}
	}
	return strings.TrimSpace(sb.String())
}

// ISO 6937 non-spacing diacritics (0xC1-0xCF) followed by a base letter.
var compose = map[byte]string{
	0xc1: "AÀEÈIÌOÒUÙaàeèiìoòuù",
	0xc2: "AÁEÉIÍOÓUÚYÝaáeéiíoóuúyýCĆcćNŃnńSŚsśZŹzź",
	0xc3: "AÂEÊIÎOÔUÛaâeêiîoôuû",
	0xc4: "AÃNÑOÕaãnñoõ",
	0xc8: "AÄEËIÏOÖUÜYŸaäeëiïoöuüyÿ",
	0xca: "AÅaåUŮuů",
	0xcb: "CÇcçSŞsş",
	0xcf: "CČcčSŠsšZŽzžRŘrřEĚeěNŇnň",
}

var combining = map[byte]rune{0xc1: 0x300, 0xc2: 0x301, 0xc3: 0x302, 0xc4: 0x303, 0xc5: 0x304, 0xc6: 0x306,
	0xc7: 0x307, 0xc8: 0x308, 0xca: 0x30a, 0xcb: 0x327, 0xcd: 0x30b, 0xce: 0x328, 0xcf: 0x30c}

var iso6937Single = map[byte]rune{0xa0: ' ', 0xa1: '¡', 0xa2: '¢', 0xa3: '£', 0xa5: '¥', 0xa7: '§', 0xab: '«', 0xb0: '°',
	0xb1: '±', 0xb2: '²', 0xb3: '³', 0xb5: 'µ', 0xb7: '·', 0xbb: '»', 0xbc: '¼', 0xbd: '½', 0xbe: '¾', 0xbf: '¿',
	0xd0: '―', 0xd1: '¹', 0xd2: '®', 0xd3: '©', 0xd4: '™', 0xe1: 'Æ', 0xe2: 'Đ', 0xe9: 'Ø', 0xea: 'Œ', 0xf1: 'æ',
	0xf2: 'đ', 0xf9: 'ø', 0xfa: 'œ', 0xfb: 'ß', 0xa4: '$', 0xa6: '#'}

func iso6937(b []byte) string {
	var sb strings.Builder
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case c < 0x80:
			sb.WriteByte(c)
		case c >= 0xc1 && c <= 0xcf && i+1 < len(b):
			base := rune(b[i+1])
			i++
			done := false
			if t, ok := compose[c]; ok {
				rs := []rune(t)
				for j := 0; j+1 < len(rs); j += 2 {
					if rs[j] == base {
						sb.WriteRune(rs[j+1])
						done = true
						break
					}
				}
			}
			if !done {
				sb.WriteRune(base)
				if cm, ok := combining[c]; ok {
					sb.WriteRune(cm)
				}
			}
		case c >= 0x80 && c <= 0x9f:
			sb.WriteRune(rune(c)) // control codes, dropped by clean
		default:
			if r, ok := iso6937Single[c]; ok {
				sb.WriteRune(r)
			}
		}
	}
	return sb.String()
}
