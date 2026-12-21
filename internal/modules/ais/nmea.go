package ais

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// NMEA 0183 !AIVDM handling: 6-bit armoring, sentence parsing with
// optional NMEA 4 tag blocks, multi-sentence reassembly and encoding.
//
// Timestamped lines (recorder, aissim) carry a tag block:
//
//	\s:rfsuite,c:<unix ms>,i:<dBFS>*hh\!AIVDM,...
//
// c: in seconds (as written by other tools) is accepted too.

const maxPayloadChars = 60 // per sentence (keeps lines under 82 chars)

var errChecksum = errors.New("nmea: bad checksum")

// armor converts payload bits to 6-bit ASCII and returns the fill bits.
func armor(dst []byte, b []byte, nbits int) ([]byte, int) {
	nch := (nbits + 5) / 6
	r := bitReader{b: b, n: len(b) * 8}
	for i := 0; i < nch; i++ {
		var v uint32
		if (i+1)*6 <= nbits {
			v = r.u(i*6, 6)
		} else { // last partial char: pad with zeros
			k := nbits - i*6
			v = r.u(i*6, k) << (6 - k)
		}
		c := byte(v) + 48
		if c > 87 {
			c += 8
		}
		dst = append(dst, c)
	}
	return dst, nch*6 - nbits
}

// dearmor appends 6-bit payload characters to a bit buffer. It returns the
// new bit count or an error on invalid characters.
func dearmor(buf []byte, nbits int, payload string) ([]byte, int, error) {
	for i := 0; i < len(payload); i++ {
		c := payload[i]
		if c < 48 || c > 119 || (c > 87 && c < 96) {
			return buf, nbits, errors.New("nmea: bad payload character")
		}
		v := c - 48
		if v > 40 {
			v -= 8
		}
		for k := 5; k >= 0; k-- {
			if nbits>>3 >= len(buf) {
				buf = append(buf, 0)
			}
			if v>>uint(k)&1 != 0 {
				buf[nbits>>3] |= 0x80 >> uint(nbits&7)
			}
			nbits++
		}
	}
	return buf, nbits, nil
}

func nmeaChecksum(s string) byte {
	var c byte
	for i := 0; i < len(s); i++ {
		c ^= s[i]
	}
	return c
}

const hexUpper = "0123456789ABCDEF"

// EncodeNMEA renders a payload as one or more !AIVDM sentences. seq is the
// sequential message id used for multi-sentence messages (0..9).
func EncodeNMEA(b []byte, nbits int, channel byte, seq int) []string {
	chars, fill := armor(nil, b, nbits)
	total := (len(chars) + maxPayloadChars - 1) / maxPayloadChars
	if total == 0 {
		total = 1
	}
	ch := "A"
	switch channel {
	case 'B':
		ch = "B"
	case 0:
		ch = ""
	}
	out := make([]string, 0, total)
	for i := 0; i < total; i++ {
		part := chars[i*maxPayloadChars : min(len(chars), (i+1)*maxPayloadChars)]
		f := 0
		if i == total-1 {
			f = fill
		}
		sid := ""
		if total > 1 {
			sid = strconv.Itoa(seq % 10)
		}
		body := "AIVDM," + strconv.Itoa(total) + "," + strconv.Itoa(i+1) + "," + sid + "," + ch + "," + string(part) + "," + strconv.Itoa(f)
		cs := nmeaChecksum(body)
		out = append(out, "!"+body+"*"+string([]byte{hexUpper[cs>>4], hexUpper[cs&15]}))
	}
	return out
}

// TagBlock renders an NMEA 4 tag block with a unix-ms timestamp and an
// optional signal level (dBFS); sig <= -100 omits it.
func TagBlock(t time.Time, sigDBFS float64) string {
	body := "s:rfsuite,c:" + strconv.FormatInt(t.UnixMilli(), 10)
	if sigDBFS > -100 {
		body += ",i:" + strconv.FormatFloat(sigDBFS, 'f', 1, 64)
	}
	cs := nmeaChecksum(body)
	return "\\" + body + "*" + string([]byte{hexUpper[cs>>4], hexUpper[cs&15]}) + "\\"
}

// sentence is one parsed !xxVDM / !xxVDO line.
type sentence struct {
	total, num int
	seq        string
	channel    byte
	payload    string
	fill       int
	own        bool      // VDO (own ship)
	ts         time.Time // from tag block c: or a trailing unix time; zero if none
	sig        float64   // from tag block i: (power), -1 if none
}

// parseSentence parses a line. ok=false (with err nil) means the line is
// not an AIS sentence (comments, other NMEA) and should be ignored.
func parseSentence(line string) (s sentence, ok bool, err error) {
	s.sig = -1
	line = strings.TrimSpace(line)
	if strings.HasPrefix(line, "\\") {
		end := strings.IndexByte(line[1:], '\\')
		if end < 0 {
			return s, false, nil
		}
		parseTagBlock(line[1:1+end], &s)
		line = line[end+2:]
	}
	i := strings.IndexByte(line, '!')
	if i < 0 {
		return s, false, nil
	}
	line = line[i:]
	if len(line) < 7 || (line[3:6] != "VDM" && line[3:6] != "VDO") {
		return s, false, nil
	}
	s.own = line[3:6] == "VDO"
	body := line[1:]
	if star := strings.IndexByte(body, '*'); star >= 0 {
		rest := body[star+1:]
		body = body[:star]
		if len(rest) < 2 {
			return s, true, errChecksum
		}
		want, perr := strconv.ParseUint(rest[:2], 16, 8)
		if perr != nil || byte(want) != nmeaChecksum(body) {
			return s, true, errChecksum
		}
		// some feeds append ",<unix time>" after the checksum
		if j := strings.IndexByte(rest, ','); j >= 0 && s.ts.IsZero() {
			s.ts = parseUnix(strings.TrimSpace(rest[j+1:]))
		}
	}
	f := strings.Split(body, ",")
	if len(f) < 7 {
		return s, true, errors.New("nmea: short sentence")
	}
	if s.total, err = strconv.Atoi(f[1]); err != nil || s.total < 1 || s.total > 9 {
		return s, true, errors.New("nmea: bad fragment count")
	}
	if s.num, err = strconv.Atoi(f[2]); err != nil || s.num < 1 || s.num > s.total {
		return s, true, errors.New("nmea: bad fragment number")
	}
	s.seq = f[3]
	switch f[4] {
	case "A", "1":
		s.channel = 'A'
	case "B", "2":
		s.channel = 'B'
	}
	s.payload = f[5]
	if s.fill, err = strconv.Atoi(f[6]); err != nil || s.fill < 0 || s.fill > 5 {
		return s, true, errors.New("nmea: bad fill bits")
	}
	return s, true, nil
}

func parseTagBlock(tb string, s *sentence) {
	if star := strings.IndexByte(tb, '*'); star >= 0 {
		tb = tb[:star]
	}
	for _, kv := range strings.Split(tb, ",") {
		if len(kv) < 3 || kv[1] != ':' {
			continue
		}
		v := kv[2:]
		switch kv[0] {
		case 'c':
			s.ts = parseUnix(v)
		case 'i':
			if f, err := strconv.ParseFloat(strings.TrimSuffix(v, "dB"), 64); err == nil && f <= 0 && f > -100 {
				s.sig = dbToPow(f)
			}
		}
	}
}

// parseUnix accepts unix seconds (optionally fractional) or milliseconds.
func parseUnix(v string) time.Time {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 {
		return time.Time{}
	}
	if f > 1e11 { // milliseconds
		return time.UnixMilli(int64(f))
	}
	return time.UnixMilli(int64(f * 1000))
}

// Assembler reassembles multi-sentence messages. Not safe for concurrent use.
type Assembler struct {
	parts   map[string]*partial
	buf     []byte
	frame   Frame
	lastGC  time.Time
	BadSums uint64 // sentences with bad checksums / malformed fields
}

type partial struct {
	total, next int
	payload     strings.Builder
	fill        int
	t           time.Time
	channel     byte
	sig         float64
}

func NewAssembler() *Assembler { return &Assembler{parts: map[string]*partial{}} }

// Line feeds one input line. When it completes a message, emit is called
// with the frame (valid only during the call). It returns the sentence's
// timestamp (zero if none) so replay can pace by it.
func (a *Assembler) Line(line string, emit func(*Frame)) (time.Time, error) {
	s, ok, err := parseSentence(line)
	if !ok {
		return time.Time{}, nil
	}
	if err != nil {
		a.BadSums++
		return s.ts, err
	}
	if s.total == 1 {
		return s.ts, a.emit(s.payload, s.fill, s.channel, s.sig, emit)
	}
	now := time.Now()
	if now.Sub(a.lastGC) > 5*time.Second {
		for k, p := range a.parts {
			if now.Sub(p.t) > 10*time.Second {
				delete(a.parts, k)
			}
		}
		a.lastGC = now
	}
	key := s.seq + "|" + string([]byte{s.channel}) + "|" + strconv.Itoa(s.total)
	p := a.parts[key]
	if s.num == 1 {
		if p == nil {
			p = &partial{}
			a.parts[key] = p
		}
		p.payload.Reset()
		p.total, p.next, p.t, p.channel, p.sig = s.total, 1, now, s.channel, s.sig
	}
	if p == nil || p.next != s.num {
		if p != nil {
			delete(a.parts, key)
		}
		return s.ts, errors.New("nmea: out-of-order fragment")
	}
	p.payload.WriteString(s.payload)
	p.next++
	if s.num < s.total {
		return s.ts, nil
	}
	delete(a.parts, key)
	return s.ts, a.emit(p.payload.String(), s.fill, p.channel, p.sig, emit)
}

func (a *Assembler) emit(payload string, fill int, ch byte, sig float64, emit func(*Frame)) error {
	buf, n, err := dearmor(a.buf[:0], 0, payload)
	a.buf = buf
	if err != nil {
		a.BadSums++
		return err
	}
	n -= fill
	if n < 38 {
		return errShort
	}
	a.frame = Frame{Data: buf[:(n+7)/8], Bits: n, Channel: ch, Signal: sig}
	emit(&a.frame)
	return nil
}
