package adsb

import (
	"github.com/hugodrak/rfSuite/internal/acdb"
	"math"
	"sort"
	"sync"
	"time"
)

// Aircraft is the tracked state exposed to the UI. Pointer fields are
// omitted when unknown so the JSON stays compact.
type Aircraft struct {
	Hex       string   `json:"hex"`
	Callsign  string   `json:"flight,omitempty"`
	Category  string   `json:"cat,omitempty"`
	Squawk    string   `json:"sqk,omitempty"`
	Lat       *float64 `json:"lat,omitempty"`
	Lon       *float64 `json:"lon,omitempty"`
	AltFt     *int     `json:"alt,omitempty"`
	GS        *float64 `json:"gs,omitempty"`
	Track     *float64 `json:"trk,omitempty"`
	VR        *int     `json:"vr,omitempty"`
	OnGround  bool     `json:"gnd,omitempty"`
	Emergency string   `json:"emerg,omitempty"`
	Country   string   `json:"cc,omitempty"`
	DistNM    *float64 `json:"dist,omitempty"`
	Messages  int      `json:"msgs"`
	Seen      float64  `json:"seen"`           // seconds since last message
	SeenPos   float64  `json:"seen_pos"`       // seconds since last position
	RSSI      *float64 `json:"rssi,omitempty"` // dBFS (uncalibrated), smoothed
	Military  bool     `json:"mil,omitempty"`

	// Metadata: offline aircraft DB / airline table, else online enrichment.
	Reg       string `json:"reg,omitempty"`
	Type      string `json:"type,omitempty"` // ICAO type designator
	Desc      string `json:"desc,omitempty"` // model description
	Operator  string `json:"op,omitempty"`
	Airline   string `json:"airline,omitempty"`
	AirlineCC string `json:"airline_country,omitempty"`
	AirlineRT string `json:"airline_cs,omitempty"` // radio callsign, e.g. SCANDINAVIAN
}

type cprFrame struct {
	lat, lon int
	t        time.Time
}

type track struct {
	icao       uint32
	metaGen    int
	airlineFor string
	a          Aircraft
	lastSeen   time.Time
	lastPos    time.Time
	even, odd  cprFrame
	hasPos     bool
	lat, lon   float64
	trail      [][3]float64 // lat, lon, alt
	verified   bool
	weakHits   int     // weakly protected frames seen while unverified
	sigPow     float64 // smoothed signal power (linear, 0..1)
	hasSig     bool
}

type Tracker struct {
	mu       sync.RWMutex
	tracks   map[uint32]*track
	refLat   float64
	refLon   float64
	hasRef   bool
	msgTotal uint64
	maxTrail int
	expire   time.Duration
	enrich   func(hex string) (reg, typ, op string, ok bool)
	meta     *acdb.DB

	// session statistics (reset by ResetSession)
	received, valid, fixed uint64
	unique                 map[uint32]struct{}
	maxRange               float64
	bucketRange            float64 // max range since last TakeBucketRange
	rangeBearing           [36]float64
}

// SessionStats are counters for the receiver stats panel.
type SessionStats struct {
	Received, Valid, Fixed uint64
	Unique                 int
	MaxRangeNM             float64
	RangeByBearing         [36]float64
	HasRef                 bool
}

func NewTracker() *Tracker {
	return &Tracker{
		tracks:   make(map[uint32]*track),
		maxTrail: 300,
		expire:   60 * time.Second,
		unique:   make(map[uint32]struct{}),
	}
}

// ResetSession clears session statistics (called when the module starts).
func (t *Tracker) ResetSession() {
	t.mu.Lock()
	t.received, t.valid, t.fixed = 0, 0, 0
	t.unique = make(map[uint32]struct{})
	t.maxRange, t.bucketRange = 0, 0
	t.rangeBearing = [36]float64{}
	t.mu.Unlock()
}

func (t *Tracker) Session() SessionStats {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return SessionStats{Received: t.received, Valid: t.valid, Fixed: t.fixed, Unique: len(t.unique),
		MaxRangeNM: t.maxRange, RangeByBearing: t.rangeBearing, HasRef: t.hasRef}
}

// TakeBucketRange returns the max range seen since the previous call.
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

func (t *Tracker) SetEnricher(fn func(hex string) (string, string, string, bool)) {
	t.mu.Lock()
	t.enrich = fn
	t.mu.Unlock()
}

// Ingest processes one raw frame (raw may be modified). signal is the
// message power relative to full scale (0..1) or -1 if unknown. It reports
// whether the frame was valid and applied to a track.
func (t *Tracker) Ingest(raw []byte, signal float64) bool {
	f, ok := Decode(raw)
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.received++
	if !ok {
		return false
	}
	t.msgTotal++

	// A track becomes visible ("verified") on one CRC-clean DF11/17/18
	// frame, or on two weakly protected frames: DF11 with a nonzero
	// interrogator ID (the IID absorbs 7 parity bits) or a DF17/18 that
	// needed a single-bit repair (~112x the false-accept rate of a clean
	// CRC). Address/parity frames (DF0/4/5/16/20/21) can only update
	// tracks that already exist.
	strong := f.AddrVerified && !f.Corrected
	weak := (f.DF == 11 && !f.AddrVerified) || (f.AddrVerified && f.Corrected)
	tr := t.tracks[f.ICAO]
	if tr == nil {
		if !strong && !weak {
			return false // address/parity frame for unknown aircraft: likely noise
		}
		tr = &track{icao: f.ICAO}
		tr.a.Hex = hex6(f.ICAO)
		tr.a.Country, tr.a.Military = lookupCountry(f.ICAO)
		t.tracks[f.ICAO] = tr
	}
	if strong {
		tr.verified = true
	} else if weak && !tr.verified {
		tr.weakHits++
		if tr.weakHits >= 2 {
			tr.verified = true
		}
	}
	if tr.verified {
		t.valid++
		if f.Corrected {
			t.fixed++
		}
		if _, seen := t.unique[f.ICAO]; !seen {
			t.unique[f.ICAO] = struct{}{}
		}
	}
	tr.lastSeen = now
	tr.a.Messages++
	if signal >= 0 {
		if tr.hasSig {
			tr.sigPow = tr.sigPow*0.8 + signal*0.2
		} else {
			tr.sigPow, tr.hasSig = signal, true
		}
		v := max(dbfs(tr.sigPow), -60)
		tr.a.RSSI = &v
	}
	if f.HasCallsign {
		tr.a.Callsign = f.Callsign
	}
	if f.Category != "" {
		tr.a.Category = f.Category
	}
	if f.HasSquawk {
		tr.a.Squawk = f.Squawk
	}
	if f.HasAlt {
		v := f.AltFt
		tr.a.AltFt = &v
	}
	if f.HasGS {
		v := f.GS
		tr.a.GS = &v
	}
	if f.HasTrack {
		v := f.Track
		tr.a.Track = &v
	} else if f.HasHeading && tr.a.Track == nil {
		v := f.Heading
		tr.a.Track = &v
	}
	if f.HasVR {
		v := f.VR
		tr.a.VR = &v
	}
	if f.HasOnGround {
		tr.a.OnGround = f.OnGround
	}
	if f.DF == 17 {
		tr.a.Emergency = f.Emergency
	}
	if f.HasCPR {
		t.updatePosition(tr, &f, now)
	}
	return tr.verified
}

func (t *Tracker) updatePosition(tr *track, f *Frame, now time.Time) {
	cf := cprFrame{f.CPRLat, f.CPRLon, now}
	if f.CPROdd {
		tr.odd = cf
	} else {
		tr.even = cf
	}
	var lat, lon float64
	ok := false
	if f.Surface {
		// surface positions need a reference; use last pos or receiver
		switch {
		case tr.hasPos:
			lat, lon = cprLocal(f.CPRLat, f.CPRLon, f.CPROdd, tr.lat, tr.lon, true)
			ok = true
		case t.hasRef:
			lat, lon = cprLocal(f.CPRLat, f.CPRLon, f.CPROdd, t.refLat, t.refLon, true)
			ok = true
		}
	} else {
		if !tr.even.t.IsZero() && !tr.odd.t.IsZero() && absDur(tr.even.t.Sub(tr.odd.t)) < 10*time.Second {
			lat, lon, ok = cprGlobalAirborne(tr.even.lat, tr.even.lon, tr.odd.lat, tr.odd.lon, f.CPROdd)
		}
		if !ok && tr.hasPos && now.Sub(tr.lastPos) < 30*time.Second {
			lat, lon = cprLocal(f.CPRLat, f.CPRLon, f.CPROdd, tr.lat, tr.lon, false)
			ok = true
		}
	}
	if !ok {
		return
	}
	// sanity: reject jumps implausible for elapsed time, and positions
	// absurdly far from the receiver.
	if tr.hasPos {
		dt := now.Sub(tr.lastPos).Seconds()
		maxNM := 2 + dt*(1000.0/3600)*1.5
		if distanceNM(tr.lat, tr.lon, lat, lon) > maxNM {
			// reset pairing; wait for a fresh global decode
			tr.hasPos = false
			return
		}
	}
	if t.hasRef {
		d := distanceNM(t.refLat, t.refLon, lat, lon)
		if d > 450 {
			return
		}
		// range statistics only from CPR-pair-confirmed, verified tracks
		if tr.verified && tr.hasPos {
			t.maxRange = max(t.maxRange, d)
			t.bucketRange = max(t.bucketRange, d)
			b := int(bearingDeg(t.refLat, t.refLon, lat, lon)/10) % 36
			t.rangeBearing[b] = max(t.rangeBearing[b], d)
		}
	}
	tr.lat, tr.lon, tr.hasPos, tr.lastPos = lat, lon, true, now
	la, lo := lat, lon
	tr.a.Lat, tr.a.Lon = &la, &lo
	alt := 0.0
	if tr.a.AltFt != nil {
		alt = float64(*tr.a.AltFt)
	}
	if n := len(tr.trail); n == 0 || distanceNM(tr.trail[n-1][0], tr.trail[n-1][1], lat, lon) > 0.05 {
		tr.trail = append(tr.trail, [3]float64{round5(lat), round5(lon), alt})
		if len(tr.trail) > t.maxTrail {
			tr.trail = tr.trail[len(tr.trail)-t.maxTrail:]
		}
	}
}

// Snapshot returns the current aircraft list and prunes expired tracks.
func (t *Tracker) Snapshot() ([]Aircraft, Stats) {
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]Aircraft, 0, len(t.tracks))
	withPos := 0
	for id, tr := range t.tracks {
		age := now.Sub(tr.lastSeen)
		if age > t.expire || (!tr.verified && age > 10*time.Second) {
			delete(t.tracks, id)
			continue
		}
		if !tr.verified {
			continue
		}
		a := tr.a
		a.Seen = round1(age.Seconds())
		if tr.hasPos {
			a.SeenPos = round1(now.Sub(tr.lastPos).Seconds())
			withPos++
			if t.hasRef {
				d := round1(distanceNM(t.refLat, t.refLon, tr.lat, tr.lon))
				a.DistNM = &d
			}
		} else {
			a.Lat, a.Lon = nil, nil
		}
		t.applyMeta(tr)
		a.Reg, a.Type, a.Desc, a.Operator = tr.a.Reg, tr.a.Type, tr.a.Desc, tr.a.Operator
		a.Airline, a.AirlineCC, a.AirlineRT, a.Military = tr.a.Airline, tr.a.AirlineCC, tr.a.AirlineRT, tr.a.Military
		if t.enrich != nil && a.Reg == "" {
			if reg, typ, op, ok := t.enrich(a.Hex); ok {
				tr.a.Reg, tr.a.Type, tr.a.Operator = reg, typ, op
				a.Reg, a.Type, a.Operator = reg, typ, op
			}
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hex < out[j].Hex })
	st := Stats{Aircraft: len(out), WithPos: withPos, Messages: t.msgTotal}
	return out, st
}

// Trail returns the position history for one aircraft.
func (t *Tracker) Trail(hexID string) [][3]float64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, tr := range t.tracks {
		if tr.a.Hex == hexID {
			cp := make([][3]float64, len(tr.trail))
			copy(cp, tr.trail)
			return cp
		}
	}
	return nil
}

// Trails returns all trails (for the "show all trails" view).
func (t *Tracker) Trails() map[string][][3]float64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	m := make(map[string][][3]float64, len(t.tracks))
	for _, tr := range t.tracks {
		if tr.verified && len(tr.trail) > 1 {
			cp := make([][3]float64, len(tr.trail))
			copy(cp, tr.trail)
			m[tr.a.Hex] = cp
		}
	}
	return m
}

type Stats struct {
	Aircraft int     `json:"aircraft"`
	WithPos  int     `json:"with_pos"`
	Messages uint64  `json:"messages"`
	Rate     float64 `json:"rate"`
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

const hexdigits = "0123456789abcdef"

func hex6(v uint32) string {
	b := make([]byte, 6)
	for i := 5; i >= 0; i-- {
		b[i] = hexdigits[v&0xF]
		v >>= 4
	}
	return string(b)
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round5(v float64) float64 {
	if v < 0 {
		return -float64(int64(-v*1e5+0.5)) / 1e5
	}
	return float64(int64(v*1e5+0.5)) / 1e5
}

// SetMetaDB attaches the offline aircraft/airline database.
func (t *Tracker) SetMetaDB(db *acdb.DB) {
	t.mu.Lock()
	t.meta = db
	t.mu.Unlock()
}

// applyMeta fills registration/type/airline from the offline DB. Lookups
// are cached per track and redone when the DB reloads or the callsign
// changes. Caller holds t.mu.
func (t *Tracker) applyMeta(tr *track) {
	if t.meta == nil {
		return
	}
	if gen := t.meta.Generation(); tr.metaGen != gen {
		tr.metaGen = gen
		if ac, ok := t.meta.LookupAircraft(tr.icao); ok {
			tr.a.Reg, tr.a.Type, tr.a.Desc = ac.Reg, ac.Type, ac.Desc
			if ac.Military {
				tr.a.Military = true
			}
		}
	}
	if tr.a.Callsign != tr.airlineFor {
		tr.airlineFor = tr.a.Callsign
		tr.a.Airline, tr.a.AirlineCC, tr.a.AirlineRT = "", "", ""
		if al, ok := t.meta.LookupAirline(tr.a.Callsign); ok {
			tr.a.Airline, tr.a.AirlineCC, tr.a.AirlineRT = al.Name, al.Country, al.Callsign
		}
	}
}
