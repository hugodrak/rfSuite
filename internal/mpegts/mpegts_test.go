package mpegts

import (
	"testing"
	"time"
)

func sec(tid byte, ext int, body []byte) []byte {
	n := 5 + len(body) + 4
	b := []byte{tid, 0xb0 | byte(n>>8), byte(n), byte(ext >> 8), byte(ext), 0xc1, 0, 0}
	b = append(b, body...)
	c := CRC32(b)
	return append(b, byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
}

// packets splits a section into TS packets of pid (pointer_field 0).
func packets(pid int, s []byte, cc *int) []byte {
	var out []byte
	data := append([]byte{0}, s...)
	first := true
	for len(data) > 0 {
		p := make([]byte, 188)
		for i := range p {
			p[i] = 0xff
		}
		p[0], p[1], p[2], p[3] = 0x47, byte(pid>>8), byte(pid), 0x10|byte(*cc&15)
		if first {
			p[1] |= 0x40
		}
		*cc++
		first = false
		n := copy(p[4:], data)
		data = data[n:]
		out = append(out, p...)
	}
	return out
}

func desc(tag byte, v ...byte) []byte { return append([]byte{tag, byte(len(v))}, v...) }

func TestPSISI(t *testing.T) {
	var ts []byte
	cc := map[int]int{}
	add := func(pid int, s []byte) { c := cc[pid]; ts = append(ts, packets(pid, s, &c)...); cc[pid] = c }

	add(0, sec(0x00, 0x0401, []byte{0, 0, 0xe0, 0x10, 0, 1, 0xe1, 0x00})) // NIT on 0x10, program 1 → PMT 0x100
	es := []byte{0x1b, 0xe1, 0x01, 0xf0, 0x00}
	lang := desc(0x0a, 's', 'w', 'e', 0)
	es = append(es, 0x11, 0xe1, 0x02, 0xf0, byte(len(lang)))
	es = append(es, lang...)
	add(0x100, sec(0x02, 1, append([]byte{0xe1, 0x01, 0xf0, 0x00}, es...)))

	// SDT: provider "Teracom", name "SVT1 HD" (ISO 6937 default table)
	sd := desc(0x48, append(append([]byte{0x19, 7}, "Teracom"...), append([]byte{7}, "SVT1 HD"...)...)...)
	sdt := []byte{0x22, 0x0f, 0xff, 0, 1, 0xfc, 0x80 | byte(len(sd)>>8), byte(len(sd))}
	add(0x11, sec(0x42, 0x0401, append(sdt, sd...)))

	// NIT: network name + DVB-T delivery 538 MHz, 8 MHz, 64-QAM, 2/3, GI 1/8, 8K
	nn := desc(0x40, []byte("Teracom")...)
	dl := desc(0x5a, 0x03, 0x34, 0xec, 0x40, 0x00, 0x81, 0x12, 0xff, 0xff, 0xff, 0xff)
	nit := append([]byte{0xf0, byte(len(nn))}, nn...)
	loop := append([]byte{0x04, 0x01, 0x22, 0x0f, 0xf0, byte(len(dl))}, dl...)
	nit = append(nit, 0xf0, byte(len(loop)))
	add(0x10, sec(0x40, 0x22f1, append(nit, loop...)))

	// EIT p/f present: "Rapport" 2026-12-21 19:30:00 UTC, 30 min (MJD 61395)
	se := desc(0x4d, append(append([]byte{'s', 'w', 'e', 7}, "Rapport"...), 0)...)
	ev := []byte{0x12, 0x34, 0xef, 0xd3, 0x19, 0x30, 0x00, 0x00, 0x30, 0x00, 0x80 | byte(len(se)>>8), byte(len(se))}
	add(0x12, sec(0x4e, 1, append(append([]byte{0x04, 0x01, 0x22, 0x0f, 0, 0x4e}, ev...), se...)))

	d := New()
	d.Write(ts[:500]) // unaligned writes
	d.Write(ts[500:])
	s := d.Snapshot()
	if s.CRCErrors != 0 || len(s.Services) != 1 {
		t.Fatalf("crc errors %d, services %d", s.CRCErrors, len(s.Services))
	}
	sv := s.Services[0]
	if sv.ID != 1 || sv.Name != "SVT1 HD" || sv.Provider != "Teracom" || sv.PMTPID != 0x100 || len(sv.Streams) != 2 || sv.Streams[1].Lang != "swe" || sv.Streams[0].Kind != "video" {
		t.Fatalf("service %+v", sv)
	}
	if s.NetworkName != "Teracom" || len(s.Muxes) != 1 || len(s.Muxes[0].Delivery) != 1 {
		t.Fatalf("nit %q %+v", s.NetworkName, s.Muxes)
	}
	dv := s.Muxes[0].Delivery[0]
	if dv.FreqHz[0] != 538_000_000 || dv.Constellation != "64-QAM" || dv.CodeRateHP != "2/3" || dv.GuardInterval != "1/8" || dv.Mode != "8K" {
		t.Fatalf("delivery %+v", dv)
	}
	want := time.Date(2026, 12, 21, 19, 30, 0, 0, time.UTC).UnixMilli()
	if sv.Now == nil || sv.Now.Name != "Rapport" || sv.Now.Start != want || sv.Now.DurS != 1800 {
		t.Fatalf("now %+v", sv.Now)
	}
	if got := Text([]byte{'K', 0xc8, 'o', 'r', 'v', 0xca, 'a'}); got != "Körvå" {
		t.Fatalf("6937: %q", got)
	}
}
