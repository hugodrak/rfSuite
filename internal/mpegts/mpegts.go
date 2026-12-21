// Package mpegts demultiplexes the PSI/SI of a DVB MPEG transport stream
// (ISO/IEC 13818-1, ETSI EN 300 468): PAT, PMT, SDT, NIT (with terrestrial
// and T2 delivery descriptors) and EIT present/following. It is fed raw TS
// bytes from any source (a DVB-T2 tuner over UDP/HTTP, or a file).
package mpegts

import (
	"sort"
	"sync"
	"time"
)

const PacketSize = 188

// Stream is an elementary stream of a service (from the PMT).
type Stream struct {
	PID  int    `json:"pid"`
	Type int    `json:"type"`
	Kind string `json:"kind"` // video | audio | subtitles | teletext | data
	Lang string `json:"lang,omitempty"`
}

// Event is an EIT event (present or following).
type Event struct {
	ID      int    `json:"id"`
	Start   int64  `json:"start_ms"` // UTC, ms since epoch (0 = undefined)
	DurS    int    `json:"duration_s"`
	Name    string `json:"name"`
	Text    string `json:"text,omitempty"`
	Lang    string `json:"lang,omitempty"`
	Running int    `json:"running"` // running_status (4 = running)
}

// Service is one programme of the multiplex.
type Service struct {
	ID       int      `json:"sid"`
	Name     string   `json:"name"`
	Provider string   `json:"provider"`
	Type     int      `json:"type"` // service_type (1 SD TV, 2 radio, 0x16/0x19/0x1F HD/UHD TV ...)
	PMTPID   int      `json:"pmt_pid"`
	PCRPID   int      `json:"pcr_pid"`
	CA       bool     `json:"scrambled"` // free_CA_mode
	Streams  []Stream `json:"streams"`
	Now      *Event   `json:"now"`
	Next     *Event   `json:"next"`
}

// Delivery is a terrestrial (0x5A) or T2 (0x7F/0x04) delivery descriptor.
type Delivery struct {
	System        string  `json:"system"` // DVB-T | DVB-T2
	FreqHz        []int64 `json:"freq_hz"`
	BandwidthMHz  float64 `json:"bandwidth_mhz,omitempty"`
	Constellation string  `json:"constellation,omitempty"`
	Hierarchy     string  `json:"hierarchy,omitempty"`
	CodeRateHP    string  `json:"code_rate_hp,omitempty"`
	CodeRateLP    string  `json:"code_rate_lp,omitempty"`
	GuardInterval string  `json:"guard_interval,omitempty"`
	Mode          string  `json:"mode,omitempty"`
	PLP           *int    `json:"plp_id,omitempty"`
	T2SystemID    *int    `json:"t2_system_id,omitempty"`
	SISOMISO      string  `json:"siso_miso,omitempty"`
	CellIDs       []int   `json:"cell_ids,omitempty"`
}

// NITMux is a transport stream listed in the NIT.
type NITMux struct {
	TSID     int        `json:"tsid"`
	ONID     int        `json:"onid"`
	Delivery []Delivery `json:"delivery"`
}

// Snapshot is the demuxer's current view.
type Snapshot struct {
	TSID        *int      `json:"tsid"`
	ONID        *int      `json:"onid"`
	NetworkID   *int      `json:"network_id"`
	NetworkName string    `json:"network_name"`
	Services    []Service `json:"services"`
	Muxes       []NITMux  `json:"nit_muxes"`
	Packets     int64     `json:"packets"`
	CCErrors    int64     `json:"cc_errors"`
	CRCErrors   int64     `json:"crc_errors"`
	SyncLosses  int64     `json:"sync_losses"`
	BitrateKbps float64   `json:"bitrate_kbps"`
	TDT         int64     `json:"tdt_ms,omitempty"` // stream time (TDT/TOT), UTC ms
}

type section struct {
	buf    []byte
	active bool
}

// Demux reassembles sections and keeps the parsed tables. Safe for
// concurrent Feed and Snapshot.
type Demux struct {
	mu       sync.Mutex
	carry    []byte
	secs     map[int]*section
	cc       map[int]int
	pmtPIDs  map[int]int // PID -> program number
	nitPID   int
	tsid     *int
	onid     *int
	netID    *int
	netName  string
	svcs     map[int]*Service
	muxes    map[[2]int]*NITMux
	packets  int64
	ccErr    int64
	crcErr   int64
	syncLoss int64
	tdt      int64
	rateT    time.Time
	rateB    int64
	rate     float64
}

func New() *Demux {
	return &Demux{secs: map[int]*section{}, cc: map[int]int{}, pmtPIDs: map[int]int{}, nitPID: 0x10,
		svcs: map[int]*Service{}, muxes: map[[2]int]*NITMux{}}
}

// Write feeds raw TS bytes (any alignment; RTP headers on UDP datagrams
// are handled by the reader).
func (d *Demux) Write(b []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	if d.rateT.IsZero() {
		d.rateT = now
	}
	d.rateB += int64(len(b))
	if dt := now.Sub(d.rateT); dt >= 2*time.Second {
		d.rate = float64(d.rateB) * 8 / dt.Seconds() / 1000
		d.rateT, d.rateB = now, 0
	}
	data := b
	if len(d.carry) > 0 {
		data = append(d.carry, b...)
		d.carry = nil
	}
	i := 0
	for i+PacketSize <= len(data) {
		if data[i] != 0x47 || (i+2*PacketSize <= len(data) && data[i+PacketSize] != 0x47) {
			d.syncLoss++
			j := i + 1
			for j < len(data) && data[j] != 0x47 {
				j++
			}
			i = j
			continue
		}
		d.packet(data[i : i+PacketSize])
		i += PacketSize
	}
	if i < len(data) {
		d.carry = append([]byte(nil), data[i:]...)
	}
	return len(b), nil
}

func (d *Demux) wanted(pid int) bool {
	switch pid {
	case 0x00, 0x11, 0x12, 0x14:
		return true
	}
	if pid == d.nitPID {
		return true
	}
	_, ok := d.pmtPIDs[pid]
	return ok
}

func (d *Demux) packet(p []byte) {
	d.packets++
	if p[1]&0x80 != 0 { // transport_error_indicator
		return
	}
	pid := int(p[1]&0x1f)<<8 | int(p[2])
	if pid == 0x1fff {
		return
	}
	afc := p[3] >> 4 & 3
	cc := int(p[3] & 0x0f)
	if afc&1 != 0 {
		if last, ok := d.cc[pid]; ok && cc != (last+1)&0x0f && cc != last {
			d.ccErr++
		}
		d.cc[pid] = cc
	}
	if !d.wanted(pid) || afc&1 == 0 {
		return
	}
	pl := p[4:]
	if afc == 3 {
		if int(pl[0])+1 > len(pl) {
			return
		}
		pl = pl[1+int(pl[0]):]
	}
	s := d.secs[pid]
	if s == nil {
		s = &section{}
		d.secs[pid] = s
	}
	if p[1]&0x40 != 0 { // PUSI: pointer_field
		if len(pl) == 0 {
			return
		}
		ptr := int(pl[0])
		pl = pl[1:]
		if ptr > len(pl) {
			s.active = false
			return
		}
		if s.active {
			s.buf = append(s.buf, pl[:ptr]...)
			d.tryComplete(pid, s)
		}
		s.buf, s.active = s.buf[:0], true
		pl = pl[ptr:]
	} else if !s.active {
		return
	}
	s.buf = append(s.buf, pl...)
	d.tryComplete(pid, s)
}

// tryComplete emits every complete section at the start of s.buf.
func (d *Demux) tryComplete(pid int, s *section) {
	for s.active {
		if len(s.buf) < 3 || s.buf[0] == 0xff {
			if len(s.buf) > 0 && s.buf[0] == 0xff {
				s.active = false
			}
			return
		}
		n := 3 + (int(s.buf[1]&0x0f)<<8 | int(s.buf[2]))
		if len(s.buf) < n {
			return
		}
		sec := append([]byte(nil), s.buf[:n]...)
		s.buf = append(s.buf[:0], s.buf[n:]...)
		d.section(pid, sec)
	}
}

func (d *Demux) section(pid int, b []byte) {
	tid := b[0]
	if tid == 0x70 { // TDT (no CRC)
		if len(b) >= 8 {
			d.tdt = mjdTime(b[3:8])
		}
		return
	}
	if b[1]&0x80 == 0 || len(b) < 12 { // long sections only
		return
	}
	if CRC32(b) != 0 {
		d.crcErr++
		return
	}
	body := b[8 : len(b)-4]
	ext := int(b[3])<<8 | int(b[4])
	switch {
	case pid == 0 && tid == 0x00:
		d.parsePAT(ext, body)
	case tid == 0x02:
		d.parsePMT(ext, body)
	case tid == 0x42:
		d.parseSDT(ext, body)
	case tid == 0x40:
		d.parseNIT(ext, body)
	case tid == 0x4e:
		d.parseEIT(ext, int(b[6]), body)
	case tid == 0x73 && len(b) >= 8: // TOT
		d.tdt = mjdTime(b[3:8])
	}
}

func (d *Demux) svc(id int) *Service {
	s := d.svcs[id]
	if s == nil {
		s = &Service{ID: id, Streams: []Stream{}}
		d.svcs[id] = s
	}
	return s
}

func (d *Demux) parsePAT(tsid int, b []byte) {
	d.tsid = &tsid
	for i := 0; i+4 <= len(b); i += 4 {
		prog := int(b[i])<<8 | int(b[i+1])
		pid := int(b[i+2]&0x1f)<<8 | int(b[i+3])
		if prog == 0 {
			d.nitPID = pid
			continue
		}
		d.pmtPIDs[pid] = prog
		d.svc(prog).PMTPID = pid
	}
}

func (d *Demux) parsePMT(prog int, b []byte) {
	if len(b) < 4 {
		return
	}
	s := d.svc(prog)
	s.PCRPID = int(b[0]&0x1f)<<8 | int(b[1])
	pil := int(b[2]&0x0f)<<8 | int(b[3])
	i := 4 + pil
	var st []Stream
	for i+5 <= len(b) {
		typ := int(b[i])
		pid := int(b[i+1]&0x1f)<<8 | int(b[i+2])
		el := int(b[i+3]&0x0f)<<8 | int(b[i+4])
		i += 5
		if i+el > len(b) {
			break
		}
		x := Stream{PID: pid, Type: typ, Kind: streamKind(typ)}
		eachDesc(b[i:i+el], func(tag byte, v []byte) {
			switch tag {
			case 0x0a:
				if len(v) >= 3 {
					x.Lang = string(v[:3])
				}
			case 0x6a, 0x7a, 0x7c:
				x.Kind = "audio"
			case 0x59:
				x.Kind = "subtitles"
				if len(v) >= 3 {
					x.Lang = string(v[:3])
				}
			case 0x56:
				x.Kind = "teletext"
			}
		})
		st = append(st, x)
		i += el
	}
	s.Streams = st
}

func streamKind(t int) string {
	switch t {
	case 0x01, 0x02, 0x10, 0x1b, 0x24, 0x42:
		return "video"
	case 0x03, 0x04, 0x0f, 0x11, 0x81, 0x87:
		return "audio"
	}
	return "data"
}

func eachDesc(b []byte, fn func(tag byte, v []byte)) {
	for i := 0; i+2 <= len(b); {
		l := int(b[i+1])
		if i+2+l > len(b) {
			return
		}
		fn(b[i], b[i+2:i+2+l])
		i += 2 + l
	}
}

func (d *Demux) parseSDT(tsid int, b []byte) {
	if len(b) < 3 {
		return
	}
	onid := int(b[0])<<8 | int(b[1])
	d.onid = &onid
	if d.tsid == nil {
		d.tsid = &tsid
	}
	for i := 3; i+5 <= len(b); {
		sid := int(b[i])<<8 | int(b[i+1])
		ca := b[i+3]&0x10 != 0
		dl := int(b[i+3]&0x0f)<<8 | int(b[i+4])
		i += 5
		if i+dl > len(b) {
			return
		}
		s := d.svc(sid)
		s.CA = ca
		eachDesc(b[i:i+dl], func(tag byte, v []byte) {
			if tag != 0x48 || len(v) < 2 {
				return
			}
			s.Type = int(v[0])
			pl := int(v[1])
			if 2+pl >= len(v) {
				return
			}
			s.Provider = Text(v[2 : 2+pl])
			nl := int(v[2+pl])
			if 3+pl+nl <= len(v) {
				s.Name = Text(v[3+pl : 3+pl+nl])
			}
		})
		i += dl
	}
}

func (d *Demux) parseNIT(netID int, b []byte) {
	d.netID = &netID
	if len(b) < 2 {
		return
	}
	nl := int(b[0]&0x0f)<<8 | int(b[1])
	if 2+nl+2 > len(b) {
		return
	}
	eachDesc(b[2:2+nl], func(tag byte, v []byte) {
		if tag == 0x40 {
			d.netName = Text(v)
		}
	})
	i := 2 + nl + 2
	for i+6 <= len(b) {
		tsid := int(b[i])<<8 | int(b[i+1])
		onid := int(b[i+2])<<8 | int(b[i+3])
		dl := int(b[i+4]&0x0f)<<8 | int(b[i+5])
		i += 6
		if i+dl > len(b) {
			return
		}
		m := &NITMux{TSID: tsid, ONID: onid}
		eachDesc(b[i:i+dl], func(tag byte, v []byte) {
			if dv, ok := parseDelivery(tag, v); ok {
				m.Delivery = append(m.Delivery, dv)
			}
		})
		d.muxes[[2]int{tsid, onid}] = m
		i += dl
	}
}

var (
	tConst = []string{"QPSK", "16-QAM", "64-QAM", "reserved"}
	tHier  = []string{"none", "α=1", "α=2", "α=4", "none (in-depth)", "α=1 (in-depth)", "α=2 (in-depth)", "α=4 (in-depth)"}
	tCR    = []string{"1/2", "2/3", "3/4", "5/6", "7/8", "reserved", "reserved", "reserved"}
	tGI    = []string{"1/32", "1/16", "1/8", "1/4"}
	tMode  = []string{"2K", "8K", "4K", "reserved"}
	t2GI   = []string{"1/32", "1/16", "1/8", "1/4", "1/128", "19/128", "19/256", "reserved"}
	t2Mode = []string{"2K", "8K", "4K", "1K", "16K", "32K", "reserved", "reserved"}
	t2BW   = []float64{8, 7, 6, 5, 10, 1.712}
	tBW    = []float64{8, 7, 6, 5}
)

func parseDelivery(tag byte, v []byte) (Delivery, bool) {
	switch {
	case tag == 0x5a && len(v) >= 7:
		f := int64(v[0])<<24 | int64(v[1])<<16 | int64(v[2])<<8 | int64(v[3])
		dv := Delivery{System: "DVB-T", FreqHz: []int64{f * 10}}
		if bw := int(v[4] >> 5); bw < len(tBW) {
			dv.BandwidthMHz = tBW[bw]
		}
		dv.Constellation = tConst[v[5]>>6]
		dv.Hierarchy = tHier[v[5]>>3&7]
		dv.CodeRateHP = tCR[v[5]&7]
		dv.CodeRateLP = tCR[v[6]>>5]
		dv.GuardInterval = tGI[v[6]>>3&3]
		dv.Mode = tMode[v[6]>>1&3]
		return dv, true
	case tag == 0x7f && len(v) >= 4 && v[0] == 0x04: // T2 delivery system descriptor
		plp := int(v[1])
		sys := int(v[2])<<8 | int(v[3])
		dv := Delivery{System: "DVB-T2", PLP: &plp, T2SystemID: &sys}
		if len(v) < 6 {
			return dv, true
		}
		dv.SISOMISO = []string{"SISO", "MISO", "reserved", "reserved"}[v[4]>>6]
		if bw := int(v[4] >> 2 & 0x0f); bw < len(t2BW) {
			dv.BandwidthMHz = t2BW[bw]
		}
		dv.GuardInterval = t2GI[v[5]>>5]
		dv.Mode = t2Mode[v[5]>>2&7]
		tfs := v[5]&1 != 0
		for i := 6; i+2 <= len(v); {
			cell := int(v[i])<<8 | int(v[i+1])
			dv.CellIDs = append(dv.CellIDs, cell)
			i += 2
			if tfs {
				if i >= len(v) {
					break
				}
				fl := int(v[i])
				for j := i + 1; j+4 <= i+1+fl && j+4 <= len(v); j += 4 {
					dv.FreqHz = append(dv.FreqHz, (int64(v[j])<<24|int64(v[j+1])<<16|int64(v[j+2])<<8|int64(v[j+3]))*10)
				}
				i += 1 + fl
			} else {
				if i+4 > len(v) {
					break
				}
				dv.FreqHz = append(dv.FreqHz, (int64(v[i])<<24|int64(v[i+1])<<16|int64(v[i+2])<<8|int64(v[i+3]))*10)
				i += 4
			}
			if i >= len(v) {
				break
			}
			sl := int(v[i])
			i += 1 + sl // subcells (transposers)
		}
		return dv, true
	}
	return Delivery{}, false
}

func (d *Demux) parseEIT(sid, secNum int, b []byte) {
	if len(b) < 6 || secNum > 1 {
		return
	}
	s := d.svc(sid)
	var ev *Event
	for i := 6; i+12 <= len(b); {
		e := &Event{ID: int(b[i])<<8 | int(b[i+1]), Start: mjdTime(b[i+2 : i+7]), DurS: bcdDur(b[i+7 : i+10]), Running: int(b[i+10] >> 5)}
		dl := int(b[i+10]&0x0f)<<8 | int(b[i+11])
		i += 12
		if i+dl > len(b) {
			break
		}
		eachDesc(b[i:i+dl], func(tag byte, v []byte) {
			if tag != 0x4d || len(v) < 5 {
				return
			}
			e.Lang = string(v[:3])
			nl := int(v[3])
			if 4+nl > len(v) {
				return
			}
			e.Name = Text(v[4 : 4+nl])
			if 4+nl < len(v) {
				tl := int(v[4+nl])
				if 5+nl+tl <= len(v) {
					e.Text = Text(v[5+nl : 5+nl+tl])
				}
			}
		})
		i += dl
		ev = e
		break // one event per p/f section
	}
	if secNum == 0 {
		s.Now = ev
	} else {
		s.Next = ev
	}
}

func bcd(b byte) int { return int(b>>4)*10 + int(b&0x0f) }

func bcdDur(b []byte) int { return bcd(b[0])*3600 + bcd(b[1])*60 + bcd(b[2]) }

// mjdTime decodes a 40-bit MJD + BCD UTC time (EN 300 468 annex C).
func mjdTime(b []byte) int64 {
	mjd := int(b[0])<<8 | int(b[1])
	if mjd == 0xffff {
		return 0
	}
	yp := int((float64(mjd) - 15078.2) / 365.25)
	mp := int((float64(mjd) - 14956.1 - float64(int(float64(yp)*365.25))) / 30.6001)
	day := mjd - 14956 - int(float64(yp)*365.25) - int(float64(mp)*30.6001)
	k := 0
	if mp == 14 || mp == 15 {
		k = 1
	}
	y, m := yp+k+1900, mp-1-k*12
	t := time.Date(y, time.Month(m), day, bcd(b[2]), bcd(b[3]), bcd(b[4]), 0, time.UTC)
	return t.UnixMilli()
}

// Snapshot returns a copy of the current tables (services by SID).
func (d *Demux) Snapshot() Snapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := Snapshot{TSID: d.tsid, ONID: d.onid, NetworkID: d.netID, NetworkName: d.netName, Services: []Service{}, Muxes: []NITMux{},
		Packets: d.packets, CCErrors: d.ccErr, CRCErrors: d.crcErr, SyncLosses: d.syncLoss, BitrateKbps: float64(int(d.rate*10)) / 10, TDT: d.tdt}
	for _, v := range d.svcs {
		c := *v
		c.Streams = append([]Stream{}, v.Streams...)
		s.Services = append(s.Services, c)
	}
	sort.Slice(s.Services, func(i, j int) bool { return s.Services[i].ID < s.Services[j].ID })
	for _, m := range d.muxes {
		s.Muxes = append(s.Muxes, *m)
	}
	sort.Slice(s.Muxes, func(i, j int) bool { return s.Muxes[i].TSID < s.Muxes[j].TSID })
	return s
}

var crcTab = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return
}()

// CRC32 is the MPEG-2 CRC; it is 0 over a section including its CRC.
func CRC32(b []byte) uint32 {
	c := uint32(0xffffffff)
	for _, x := range b {
		c = c<<8 ^ crcTab[byte(c>>24)^x]
	}
	return c
}
