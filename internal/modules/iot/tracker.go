package iot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/wmbus"
)

// HistPoint is one sample of a numeric field.
type HistPoint struct {
	T int64   `json:"t"` // unix ms
	V float64 `json:"v"`
}

// Device is a tracked sensor/transmitter as exposed to the UI.
type Device struct {
	Key       string         `json:"key"`
	Model     string         `json:"model"`
	ID        string         `json:"id"`
	Channel   string         `json:"channel,omitempty"`
	Category  string         `json:"category"`
	Label     string         `json:"label"`
	Mine      bool           `json:"mine"`
	Protocol  int            `json:"protocol,omitempty"`
	FreqHz    int64          `json:"freq_hz,omitempty"`
	RSSI      *float64       `json:"rssi"`
	SNR       *float64       `json:"snr"`
	Noise     *float64       `json:"noise,omitempty"`
	BatteryOK *bool          `json:"battery_ok"`
	Count     int            `json:"count"`
	FirstSeen int64          `json:"first_seen"` // unix ms
	LastSeen  int64          `json:"last_seen"`  // unix ms
	Fields    map[string]any `json:"fields"`     // latest payload (header-only for others' meters)
	Meter     *wmbus.Meter   `json:"meter"`
	// HistFields lists the fields with history (for sparklines).
	HistFields []string `json:"hist_fields,omitempty"`
}

// LogEntry is one event of GET /api/iot/events.
type LogEntry struct {
	T        int64          `json:"t"`
	Key      string         `json:"key"`
	Model    string         `json:"model"`
	ID       string         `json:"id"`
	Channel  string         `json:"channel,omitempty"`
	Category string         `json:"category"`
	RSSI     *float64       `json:"rssi"`
	SNR      *float64       `json:"snr"`
	FreqHz   int64          `json:"freq_hz,omitempty"`
	Fields   map[string]any `json:"fields"`
}

const (
	histMine   = 1440 // points kept per field for own devices
	histOther  = 240
	histMinGap = 5 * time.Second
	logSize    = 500
)

type ring struct{ pts []HistPoint }

func (r *ring) add(p HistPoint, max int) {
	if n := len(r.pts); n > 0 && p.T-r.pts[n-1].T < histMinGap.Milliseconds() {
		r.pts[n-1] = p
		return
	}
	r.pts = append(r.pts, p)
	if len(r.pts) > max {
		r.pts = append(r.pts[:0:0], r.pts[len(r.pts)-max:]...)
	}
}

type dev struct {
	d    Device
	hist map[string]*ring
}

// KeyFunc returns the user's AES key for a meter ID (normalised, 8
// digits), or nil. It must only return keys the user configured.
type KeyFunc func(id string) []byte

// Tracker keeps the device table, a short event log and statistics.
type Tracker struct {
	mu      sync.RWMutex
	devs    map[string]*dev
	keys    KeyFunc
	log     [logSize]LogEntry
	logN    int
	total   uint64
	session uint64
	dirty   bool
	rate    rateWin
	noise   float64
	noiseOK bool
}

func NewTracker(keys KeyFunc) *Tracker {
	if keys == nil {
		keys = func(string) []byte { return nil }
	}
	return &Tracker{devs: map[string]*dev{}, keys: keys}
}

var keyClean = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// DeviceKey builds the URL-safe device key from model, channel and id.
func DeviceKey(model, channel, id string) string {
	parts := []string{model}
	if channel != "" {
		parts = append(parts, "ch"+channel)
	}
	if id != "" {
		parts = append(parts, id)
	}
	return strings.Trim(keyClean.ReplaceAllString(strings.Join(parts, "-"), "_"), "_")
}

// wM-Bus header fields that may be shown for any meter.
var mbusHeaderKeys = map[string]bool{"model": true, "mode": true, "M": true, "id": true, "version": true, "type": true,
	"type_string": true, "C": true, "CI": true, "mic": true, "data_length": true}

func isMBus(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "mbus") || strings.Contains(m, "m-bus")
}

func headerOnly(f map[string]any) map[string]any {
	out := make(map[string]any, len(mbusHeaderKeys))
	for k, v := range f {
		if mbusHeaderKeys[k] {
			out[k] = v
		}
	}
	return out
}

// Ingest adds one event and returns its log entry.
func (t *Tracker) Ingest(e *Event) LogEntry {
	now := e.T
	if now.IsZero() {
		now = time.Now()
	}
	ms := now.UnixMilli()
	fields := e.Fields
	var meter *wmbus.Meter
	key := DeviceKey(e.Model, e.Channel, e.ID)
	id := e.ID
	category := ""
	hasKey := false // a configured meter key marks the meter as the user's own
	if isMBus(e.Model) {
		category = "meter"
		var fr *wmbus.Frame
		if s, ok := fields["data"].(string); ok {
			fr, _ = wmbus.ParseHex(s)
		}
		if fr != nil {
			hdr := wmbus.Decode(fr, nil, false)
			id = hdr.ID
			key = DeviceKey("wMBus-"+hdr.Manufacturer, "", hdr.ID)
		}
		t.mu.RLock()
		d := t.devs[key]
		mine := d != nil && d.d.Mine
		t.mu.RUnlock()
		k := t.keys(id)
		hasKey = k != nil
		own := mine || hasKey
		if fr != nil {
			m := wmbus.Decode(fr, k, own)
			meter = &m
		}
		if !own {
			fields = headerOnly(fields) // never keep others' meter content
		}
	}
	if category == "" {
		category = Categorize(e.Model, fields)
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.devs[key]
	if d == nil {
		d = &dev{d: Device{Key: key, Model: e.Model, ID: id, Channel: e.Channel, FirstSeen: ms}, hist: map[string]*ring{}}
		t.devs[key] = d
	}
	dd := &d.d
	dd.Category, dd.Protocol, dd.LastSeen = category, e.Protocol, ms
	dd.Model = e.Model
	if hasKey {
		dd.Mine = true
	}
	dd.Count++
	if e.FreqHz != 0 {
		dd.FreqHz = e.FreqHz
	}
	dd.RSSI, dd.SNR, dd.Noise = e.RSSI, e.SNR, e.Noise
	if b, ok := num(fields["battery_ok"]); ok {
		v := b >= 0.5
		dd.BatteryOK = &v
	}
	dd.Fields = fields
	if meter != nil {
		dd.Meter = meter
	}
	max := histOther
	if dd.Mine {
		max = histMine
	}
	for k, v := range fields {
		if f, ok := v.(float64); ok && numericField(k) {
			d.addHist(k, HistPoint{ms, f}, max)
		}
	}
	if meter != nil { // values exist only for own meters
		for _, v := range meter.Values {
			if f, ok := v.Value.(float64); ok && v.Storage == 0 && v.Function == "" && v.Tariff == 0 {
				d.addHist("meter."+v.Name, HistPoint{ms, f}, max)
			}
		}
	}
	if e.RSSI != nil {
		d.addHist("rssi", HistPoint{ms, *e.RSSI}, max)
	}
	if e.Noise != nil {
		if !t.noiseOK {
			t.noise, t.noiseOK = *e.Noise, true
		}
		t.noise += 0.1 * (*e.Noise - t.noise)
	}
	t.total++
	t.session++
	t.dirty = true
	t.rate.add(now)
	le := LogEntry{T: ms, Key: key, Model: e.Model, ID: id, Channel: e.Channel, Category: category, RSSI: e.RSSI, SNR: e.SNR, FreqHz: e.FreqHz, Fields: fields}
	t.log[t.logN%logSize] = le
	t.logN++
	return le
}

func (d *dev) addHist(k string, p HistPoint, max int) {
	r := d.hist[k]
	if r == nil {
		r = &ring{}
		d.hist[k] = r
	}
	r.add(p, max)
}

func (d *dev) snapshot() Device {
	c := d.d
	c.HistFields = make([]string, 0, len(d.hist))
	for k, r := range d.hist {
		if len(r.pts) > 1 {
			c.HistFields = append(c.HistFields, k)
		}
	}
	sort.Strings(c.HistFields)
	return c
}

// Stats is the summary in the state snapshot.
type Stats struct {
	Devices    int            `json:"devices"`
	Events     uint64         `json:"events"` // this session
	Total      uint64         `json:"total"`  // since the tracker was created
	Rate       float64        `json:"rate"`   // events/s over the last minute
	ByCategory map[string]int `json:"by_category"`
	Mine       int            `json:"mine"`
}

// Snapshot returns all devices (category order, then most recent first).
func (t *Tracker) Snapshot(now time.Time) ([]Device, Stats) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	st := Stats{ByCategory: map[string]int{}, Events: t.session, Total: t.total, Rate: t.rate.rate(now)}
	for _, c := range Categories {
		st.ByCategory[c] = 0
	}
	out := make([]Device, 0, len(t.devs))
	for _, d := range t.devs {
		out = append(out, d.snapshot())
		st.ByCategory[d.d.Category]++
		if d.d.Mine {
			st.Mine++
		}
	}
	st.Devices = len(out)
	order := map[string]int{}
	for i, c := range Categories {
		order[c] = i
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Category != b.Category {
			return order[a.Category] < order[b.Category]
		}
		if a.LastSeen != b.LastSeen {
			return a.LastSeen > b.LastSeen
		}
		return a.Key < b.Key
	})
	return out, st
}

// NoiseDB is the smoothed noise level reported with events (-M level).
func (t *Tracker) NoiseDB() *float64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if !t.noiseOK {
		return nil
	}
	v := float64(int(t.noise*10)) / 10
	return &v
}

// Events returns the last n log entries (oldest first), optionally for one key.
func (t *Tracker) Events(n int, key string) []LogEntry {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if n <= 0 || n > logSize {
		n = 200
	}
	out := []LogEntry{}
	lo := max(0, t.logN-logSize)
	for i := t.logN - 1; i >= lo && len(out) < n; i-- {
		e := t.log[i%logSize]
		if key == "" || e.Key == key {
			out = append(out, e)
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// History returns the samples of one field (nil if unknown).
func (t *Tracker) History(key, field string) ([]HistPoint, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	d := t.devs[key]
	if d == nil {
		return nil, false
	}
	r := d.hist[field]
	if r == nil {
		return []HistPoint{}, true
	}
	return append([]HistPoint{}, r.pts...), true
}

// Get returns one device.
func (t *Tracker) Get(key string) (Device, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	d := t.devs[key]
	if d == nil {
		return Device{}, false
	}
	return d.snapshot(), true
}

// SetMeta updates the user label and/or "mine" flag. Unmarking a meter
// that has no configured key drops its payload-derived data.
func (t *Tracker) SetMeta(key string, label *string, mine *bool) (Device, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.devs[key]
	if d == nil {
		return Device{}, false
	}
	if label != nil {
		l := strings.TrimSpace(*label)
		if len(l) > 64 {
			l = l[:64]
		}
		d.d.Label = l
	}
	if mine != nil {
		d.d.Mine = *mine
		if !*mine && isMBus(d.d.Model) && t.keys(d.d.ID) == nil {
			d.d.Fields = headerOnly(d.d.Fields)
			if d.d.Meter != nil {
				m := *d.d.Meter
				m.Values, m.Decrypted = []wmbus.Value{}, false
				d.d.Meter = &m
			}
			for k := range d.hist {
				if k != "rssi" {
					delete(d.hist, k)
				}
			}
		}
	}
	t.dirty = true
	return d.snapshot(), true
}

// Delete forgets a device.
func (t *Tracker) Delete(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.devs[key]; !ok {
		return false
	}
	delete(t.devs, key)
	t.dirty = true
	return true
}

// Expire drops devices not heard for maxAge (own devices are kept).
func (t *Tracker) Expire(now time.Time, maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	cut := now.Add(-maxAge).UnixMilli()
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for k, d := range t.devs {
		if !d.d.Mine && d.d.LastSeen < cut {
			delete(t.devs, k)
			n++
		}
	}
	if n > 0 {
		t.dirty = true
	}
	return n
}

// ResetSession zeroes the per-run counters.
func (t *Tracker) ResetSession() {
	t.mu.Lock()
	t.session = 0
	t.rate = rateWin{}
	t.mu.Unlock()
}

// ---------- persistence ----------

type savedDevice struct {
	Device
	History map[string][]HistPoint `json:"history,omitempty"`
}

type savedFile struct {
	Version int           `json:"version"`
	SavedAt int64         `json:"saved_at"`
	Devices []savedDevice `json:"devices"`
}

// Save writes the device table to path if it changed. History is kept
// only for the user's own devices.
func (t *Tracker) Save(path string, force bool) error {
	t.mu.Lock()
	if !t.dirty && !force {
		t.mu.Unlock()
		return nil
	}
	f := savedFile{Version: 1, SavedAt: time.Now().UnixMilli()}
	for _, d := range t.devs {
		sd := savedDevice{Device: d.d}
		if d.d.Mine {
			sd.History = map[string][]HistPoint{}
			for k, r := range d.hist {
				sd.History[k] = append([]HistPoint{}, r.pts...)
			}
		}
		f.Devices = append(f.Devices, sd)
	}
	t.dirty = false
	t.mu.Unlock()
	sort.Slice(f.Devices, func(i, j int) bool { return f.Devices[i].Key < f.Devices[j].Key })
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Load reads a saved device table (missing file = empty).
func (t *Tracker) Load(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var f savedFile
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, sd := range f.Devices {
		if sd.Key == "" {
			continue
		}
		d := &dev{d: sd.Device, hist: map[string]*ring{}}
		d.d.HistFields = nil
		if d.d.Fields == nil {
			d.d.Fields = map[string]any{}
		}
		for k, pts := range sd.History {
			d.hist[k] = &ring{pts: pts}
		}
		t.devs[sd.Key] = d
	}
	return nil
}

// ---------- rate ----------

type rateWin struct {
	buckets [60]uint32
	stamp   [60]int64
}

func (r *rateWin) add(now time.Time) {
	s := now.Unix()
	i := s % 60
	if r.stamp[i] != s {
		r.stamp[i], r.buckets[i] = s, 0
	}
	r.buckets[i]++
}

func (r *rateWin) rate(now time.Time) float64 {
	s := now.Unix()
	var n uint32
	for i := range r.buckets {
		if s-r.stamp[i] < 60 && s-r.stamp[i] >= 0 {
			n += r.buckets[i]
		}
	}
	return float64(int(float64(n)/60*100)) / 100
}
