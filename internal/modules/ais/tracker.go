package ais

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

// Vessel is the tracked state exposed to the UI. Pointer fields are omitted
// when unknown.
type Vessel struct {
	MMSI          string   `json:"mmsi"` // 9 digits, keeps leading zeros
	Name          string   `json:"name,omitempty"`
	Callsign      string   `json:"callsign,omitempty"`
	IMO           *int     `json:"imo,omitempty"`
	ShipType      *int     `json:"shiptype,omitempty"`
	ShipTypeText  string   `json:"shiptype_text,omitempty"`
	Class         string   `json:"class"` // A | B | base | aton | sar
	Kind          string   `json:"kind,omitempty"`
	Lat           *float64 `json:"lat,omitempty"`
	Lon           *float64 `json:"lon,omitempty"`
	SOG           *float64 `json:"sog,omitempty"` // knots
	COG           *float64 `json:"cog,omitempty"` // degrees
	Hdg           *int     `json:"hdg,omitempty"` // degrees true
	ROT           *float64 `json:"rot,omitempty"` // deg/min, + = starboard
	NavStatus     *int     `json:"nav_status,omitempty"`
	NavStatusText string   `json:"nav_status_text,omitempty"`
	Dest          string   `json:"dest,omitempty"`
	ETA           string   `json:"eta,omitempty"`     // "MM-DD HH:MM" (UTC, no year)
	Draught       *float64 `json:"draught,omitempty"` // metres
	Length        *int     `json:"length,omitempty"`  // metres
	Beam          *int     `json:"beam,omitempty"`    // metres
	AltM          *int     `json:"alt,omitempty"`     // SAR aircraft altitude, metres
	AidType       *int     `json:"aid_type,omitempty"`
	AidTypeText   string   `json:"aid_type_text,omitempty"`
	Virtual       bool     `json:"virtual,omitempty"`
	OffPosition   bool     `json:"off_position,omitempty"`
	Country       string   `json:"cc,omitempty"`
	DistNM        *float64 `json:"dist,omitempty"`
	Messages      int      `json:"msgs"`
	Seen          float64  `json:"seen"`               // s since last message
	SeenPos       *float64 `json:"seen_pos,omitempty"` // s since last position
	RSSI          *float64 `json:"rssi,omitempty"`     // dBFS, smoothed
	Channel       string   `json:"channel,omitempty"`  // A | B (last message)
}

type vtrack struct {
	mmsi     uint32
	v        Vessel
	lastSeen time.Time
	lastPos  time.Time
	hasPos   bool
	lat, lon float64
	sog      float64
	rejects  int // consecutive implausible position jumps
	trail    [][3]float64
	sigPow   float64
	hasSig   bool
}

// Tracker maintains vessel state keyed by MMSI.
type Tracker struct {
	mu       sync.RWMutex
	tracks   map[uint32]*vtrack
	refLat   float64
	refLon   float64
	hasRef   bool
	msgTotal uint64
	maxTrail int

	// session statistics
	received, valid uint64
	unique          map[uint32]struct{}
	maxRange        float64
	bucketRange     float64
	rangeBearing    [36]float64
}

// SessionStats are counters for the receiver stats panel.
type SessionStats struct {
	Received, Valid uint64
	Unique          int
	MaxRangeNM      float64
	RangeByBearing  [36]float64
	HasRef          bool
}

// Expiry per class: base stations and AtoN report rarely (AtoN every
// 3 min) and are fixed, so they persist longer.
var expiry = map[string]time.Duration{
	"A": 20 * time.Minute, "B": 20 * time.Minute, "sar": 10 * time.Minute,
	"base": 60 * time.Minute, "aton": 60 * time.Minute,
}

func NewTracker() *Tracker {
	return &Tracker{tracks: map[uint32]*vtrack{}, maxTrail: 500, unique: map[uint32]struct{}{}}
}

func (t *Tracker) ResetSession() {
	t.mu.Lock()
	t.received, t.valid = 0, 0
	t.unique = map[uint32]struct{}{}
	t.maxRange, t.bucketRange = 0, 0
	t.rangeBearing = [36]float64{}
	t.mu.Unlock()
}

func (t *Tracker) Session() SessionStats {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return SessionStats{Received: t.received, Valid: t.valid, Unique: len(t.unique),
		MaxRangeNM: t.maxRange, RangeByBearing: t.rangeBearing, HasRef: t.hasRef}
}

func (t *Tracker) TakeBucketRange() float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.bucketRange
	t.bucketRange = 0
	return r
}

func (t *Tracker) SetReceiver(lat, lon float64, ok bool) {
	t.mu.Lock()
	t.refLat, t.refLon, t.hasRef = lat, lon, ok
	t.mu.Unlock()
}

// CountReceived counts a frame that failed to decode.
func (t *Tracker) CountReceived() {
	t.mu.Lock()
	t.received++
	t.mu.Unlock()
}

func classFor(typ int) string {
	switch typ {
	case 1, 2, 3, 5, 27:
		return "A"
	case 18, 19, 24:
		return "B"
	case 4, 11:
		return "base"
	case 21:
		return "aton"
	case 9:
		return "sar"
	}
	return ""
}

// Ingest applies a decoded message. ch is 'A'/'B'/0, signal the power
// relative to full scale or < 0 if unknown. It reports whether the message
// updated a vessel.
func (t *Tracker) Ingest(m *Msg, ch byte, signal float64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.received++
	cls := classFor(m.Type)
	if cls == "" || m.MMSI == 0 {
		return false // unsupported type (still a valid frame, but no vessel state)
	}
	if m.Type == 11 {
		return false // UTC/date response: base station fields, but sent by ships too
	}
	tr := t.tracks[m.MMSI]
	if tr == nil {
		tr = &vtrack{mmsi: m.MMSI}
		tr.v.MMSI = FormatMMSI(m.MMSI)
		tr.v.Kind, tr.v.Country = mmsiInfo(m.MMSI)
		tr.v.Class = cls
		t.tracks[m.MMSI] = tr
	}
	// Class: position/static reports define it; type 27 and 5 don't
	// override an existing class B/SAR etc.
	switch m.Type {
	case 1, 2, 3, 18, 19, 4, 21, 9:
		tr.v.Class = cls
	}
	t.msgTotal++
	t.valid++
	t.unique[m.MMSI] = struct{}{}
	tr.lastSeen = now
	tr.v.Messages++
	if ch != 0 {
		tr.v.Channel = string(ch)
	}
	if signal >= 0 {
		if tr.hasSig {
			tr.sigPow = tr.sigPow*0.8 + signal*0.2
		} else {
			tr.sigPow, tr.hasSig = signal, true
		}
		v := max(dbfs(tr.sigPow), -80)
		tr.v.RSSI = &v
	}
	v := &tr.v
	if m.HasNav {
		n := m.Nav
		v.NavStatus, v.NavStatusText = &n, NavStatusText(n)
	}
	if m.HasSOG {
		s := m.SOG
		v.SOG = &s
		tr.sog = s
	} else if isPosType(m.Type) {
		v.SOG = nil
	}
	if m.HasCOG {
		c := m.COG
		v.COG = &c
	} else if isPosType(m.Type) {
		v.COG = nil
	}
	if m.HasHdg {
		h := m.Hdg
		v.Hdg = &h
	} else if m.Type <= 3 || m.Type == 18 || m.Type == 19 {
		v.Hdg = nil
	}
	if m.HasROT {
		r := m.ROT
		v.ROT = &r
	} else if m.Type <= 3 {
		v.ROT = nil
	}
	if m.HasAlt {
		a := m.Alt
		v.AltM = &a
	}
	switch m.Type {
	case 5, 19, 24:
		if m.Name != "" {
			v.Name = m.Name
		}
	case 21:
		if m.Name != "" {
			v.Name = m.Name
		}
		a := m.AidType
		v.AidType, v.AidTypeText = &a, AidTypeText(a)
		v.Virtual, v.OffPosition = m.Virtual, m.OffPosition
	}
	if m.Callsign != "" {
		v.Callsign = m.Callsign
	}
	if m.IMO > 0 {
		i := m.IMO
		v.IMO = &i
	}
	if m.HasType && m.ShipType > 0 {
		s := m.ShipType
		v.ShipType, v.ShipTypeText = &s, ShipTypeText(s)
	}
	if m.HasDim {
		if l := m.Bow + m.Stern; l > 0 {
			v.Length = &l
		}
		if b := m.Port + m.Stbd; b > 0 {
			v.Beam = &b
		}
	}
	if m.Type == 5 {
		v.Dest = m.Dest
		v.ETA = formatETA(m.ETAMonth, m.ETADay, m.ETAHour, m.ETAMin)
		if m.Draught > 0 {
			d := m.Draught
			v.Draught = &d
		} else {
			v.Draught = nil
		}
	}
	if m.HasPos {
		t.updatePosition(tr, m, now)
	}
	return true
}

func isPosType(typ int) bool {
	switch typ {
	case 1, 2, 3, 9, 18, 19, 27:
		return true
	}
	return false
}

func formatETA(mo, d, h, mi int) string {
	if mo < 1 || mo > 12 || d < 1 || d > 31 {
		return ""
	}
	if h > 23 || mi > 59 {
		return fmt.Sprintf("%02d-%02d", mo, d)
	}
	return fmt.Sprintf("%02d-%02d %02d:%02d", mo, d, h, mi)
}

func (t *Tracker) updatePosition(tr *vtrack, m *Msg, now time.Time) {
	lat, lon := m.Lat, m.Lon
	if tr.hasPos {
		// plausibility: allow 1.5x the reported speed (min 50 kn, 600 kn
		// for SAR aircraft) plus 0.5 NM slack; accept a new position after
		// 3 consistent rejects (vessel relocated / long gap).
		dt := now.Sub(tr.lastPos).Seconds()
		vmax := max(tr.sog*1.5, 50)
		if tr.v.Class == "sar" {
			vmax = 600
		}
		if d := distanceNM(tr.lat, tr.lon, lat, lon); d > 0.5+dt*vmax/3600 {
			if tr.rejects++; tr.rejects < 3 {
				return
			}
			tr.trail = tr.trail[:0]
		}
	}
	tr.rejects = 0
	if t.hasRef {
		d := distanceNM(t.refLat, t.refLon, lat, lon)
		if d < 500 {
			t.maxRange = max(t.maxRange, d)
			t.bucketRange = max(t.bucketRange, d)
			b := int(bearingDeg(t.refLat, t.refLon, lat, lon)/10) % 36
			t.rangeBearing[b] = max(t.rangeBearing[b], d)
		}
	}
	tr.lat, tr.lon, tr.hasPos, tr.lastPos = lat, lon, true, now
	la, lo := round6(lat), round6(lon)
	tr.v.Lat, tr.v.Lon = &la, &lo
	sog := 0.0
	if tr.v.SOG != nil {
		sog = *tr.v.SOG
	}
	if n := len(tr.trail); n == 0 || distanceNM(tr.trail[n-1][0], tr.trail[n-1][1], lat, lon) > 0.02 {
		tr.trail = append(tr.trail, [3]float64{round5(lat), round5(lon), sog})
		if len(tr.trail) > t.maxTrail {
			tr.trail = tr.trail[len(tr.trail)-t.maxTrail:]
		}
	}
}

// Stats is the summary in the snapshot.
type Stats struct {
	Vessels  int            `json:"vessels"`
	WithPos  int            `json:"with_pos"`
	Messages uint64         `json:"messages"`
	Rate     float64        `json:"rate"`
	ByClass  map[string]int `json:"by_class"`
}

// Snapshot returns the vessel list and prunes expired tracks.
func (t *Tracker) Snapshot() ([]Vessel, Stats) {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Vessel, 0, len(t.tracks))
	st := Stats{ByClass: map[string]int{}}
	for id, tr := range t.tracks {
		age := now.Sub(tr.lastSeen)
		exp, ok := expiry[tr.v.Class]
		if !ok {
			exp = 20 * time.Minute
		}
		if age > exp {
			delete(t.tracks, id)
			continue
		}
		v := tr.v
		v.Seen = round1(age.Seconds())
		if tr.hasPos {
			sp := round1(now.Sub(tr.lastPos).Seconds())
			v.SeenPos = &sp
			st.WithPos++
			if t.hasRef {
				d := round1(distanceNM(t.refLat, t.refLon, tr.lat, tr.lon))
				v.DistNM = &d
			}
		}
		st.ByClass[v.Class]++
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MMSI < out[j].MMSI })
	st.Vessels, st.Messages = len(out), t.msgTotal
	return out, st
}

func (t *Tracker) find(mmsi string) *vtrack {
	for _, tr := range t.tracks {
		if tr.v.MMSI == mmsi {
			return tr
		}
	}
	return nil
}

// Trail returns the position history [lat, lon, sog] of one vessel.
func (t *Tracker) Trail(mmsi string) [][3]float64 {
	if len(mmsi) < 9 && len(mmsi) > 0 {
		mmsi = fmt.Sprintf("%09s", mmsi)
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	tr := t.find(mmsi)
	if tr == nil {
		return [][3]float64{}
	}
	cp := make([][3]float64, len(tr.trail))
	copy(cp, tr.trail)
	return cp
}

// Trails returns all trails with at least two points.
func (t *Tracker) Trails() map[string][][3]float64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	m := make(map[string][][3]float64, len(t.tracks))
	for _, tr := range t.tracks {
		if len(tr.trail) > 1 {
			cp := make([][3]float64, len(tr.trail))
			copy(cp, tr.trail)
			m[tr.v.MMSI] = cp
		}
	}
	return m
}

func distanceNM(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 3440.065
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp := p2 - p1
	dl := (lon2 - lon1) * math.Pi / 180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(a)))
}

func bearingDeg(lat1, lon1, lat2, lon2 float64) float64 {
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dl := (lon2 - lon1) * math.Pi / 180
	y := math.Sin(dl) * math.Cos(p2)
	x := math.Cos(p1)*math.Sin(p2) - math.Sin(p1)*math.Cos(p2)*math.Cos(dl)
	return math.Mod(math.Atan2(y, x)*180/math.Pi+360, 360)
}

func round5(v float64) float64 { return math.Round(v*1e5) / 1e5 }
func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }
