// Package ocid is an offline OpenCelliD tower database for one country
// (MCC 240, Sweden). The per-country export is downloaded once with the
// user's API token (an explicit action that needs online access) to
// <data_dir>/opencellid-240.csv.gz and then used fully offline: a compact
// in-memory index with a spatial grid answers bounding-box and nearest
// queries, grouping cells into sites.
//
// The token is a secret: it is never logged and never appears in errors
// or the status (the source URL is reported without it).
package ocid

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	MCC = 240
	// DownloadURL is OpenCelliD's per-country export (token added at
	// request time). Each file may be downloaded twice per day.
	DownloadURL = "https://opencellid.org/ocid/downloads?type=mcc&file=240.csv.gz"
	FileName    = "opencellid-240.csv.gz"
	gridDeg     = 0.05 // spatial grid cell size
	maxDownload = 300 << 20
)

// Radio technologies.
const (
	RadioGSM uint8 = iota + 1
	RadioUMTS
	RadioLTE
	RadioNR
	RadioCDMA
)

var radioNames = map[uint8]string{RadioGSM: "GSM", RadioUMTS: "UMTS", RadioLTE: "LTE", RadioNR: "NR", RadioCDMA: "CDMA"}

// ParseRadio maps a radio name to its code (0 if unknown).
func ParseRadio(s string) uint8 {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "GSM":
		return RadioGSM
	case "UMTS", "WCDMA":
		return RadioUMTS
	case "LTE":
		return RadioLTE
	case "NR", "5G":
		return RadioNR
	case "CDMA":
		return RadioCDMA
	}
	return 0
}

// RadioName returns the name of a radio code.
func RadioName(r uint8) string { return radioNames[r] }

// Rec is one cell (compact).
type Rec struct {
	Lat, Lon float32
	Cell     uint64 // cell id (LTE ECI 28 bit, NR NCI 36 bit)
	Area     uint32 // LAC / TAC
	Range    uint32 // m
	Samples  uint32
	Updated  uint32 // unix seconds
	MNC      uint16
	Radio    uint8
}

// Status is GET /api/cell/ocid.
type Status struct {
	Present   bool   `json:"present"`
	Records   int    `json:"records"`
	Updated   *int64 `json:"updated"` // ms: file time of the installed DB
	Error     string `json:"error,omitempty"`
	Updating  bool   `json:"updating"`
	Synthetic bool   `json:"synthetic"` // the synthetic sim fixture is in use
	Source    string `json:"source"`
	// additive
	TokenSet bool   `json:"token_set"`
	Path     string `json:"path"`
	License  string `json:"license"`
}

// DB is the tower database. Real data, once loaded, always wins over the
// synthetic fixture.
type DB struct {
	path      string
	synthetic func() bool // use the fixture when no real DB is present
	token     func() string

	mu       sync.RWMutex
	real     *index
	fixture  *index
	updated  time.Time
	loadErr  string
	updating bool
	client   *http.Client
}

type index struct {
	recs []Rec
	grid map[int64][]uint32
}

// New creates a DB stored in dataDir. synthetic reports whether the sim
// fixture should be served when no real DB is installed; token returns
// the user's API token.
func New(dataDir string, synthetic func() bool, token func() string) *DB {
	return &DB{path: filepath.Join(dataDir, FileName), synthetic: synthetic, token: token,
		client: &http.Client{Timeout: 5 * time.Minute}}
}

func gridKey(lat, lon float64) int64 {
	return int64(math.Floor(lat/gridDeg))<<32 | int64(uint32(int32(math.Floor(lon/gridDeg))))
}

func newIndex(recs []Rec) *index {
	ix := &index{recs: recs, grid: map[int64][]uint32{}}
	for i, r := range recs {
		k := gridKey(float64(r.Lat), float64(r.Lon))
		ix.grid[k] = append(ix.grid[k], uint32(i))
	}
	return ix
}

// Load reads the installed DB (no-op if absent).
func (d *DB) Load() error {
	f, err := os.Open(d.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return d.fail(err)
	}
	defer f.Close()
	recs, err := Parse(f)
	if err != nil {
		return d.fail(err)
	}
	st, _ := f.Stat()
	d.mu.Lock()
	d.real, d.loadErr = newIndex(recs), ""
	if st != nil {
		d.updated = st.ModTime()
	}
	d.mu.Unlock()
	return nil
}

func (d *DB) fail(err error) error {
	d.mu.Lock()
	d.loadErr = err.Error()
	d.mu.Unlock()
	return err
}

// Parse reads a gzip'd OpenCelliD CSV (radio,mcc,net,area,cell,unit,lon,
// lat,range,samples,changeable,created,updated,averageSignal), with or
// without a header line, keeping MCC 240 rows.
func Parse(r io.Reader) ([]Rec, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("not a gzip file: %w", err)
	}
	defer gz.Close()
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var recs []Rec
	bad := 0
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "radio") {
			continue
		}
		p := strings.Split(line, ",")
		if len(p) < 13 {
			bad++
			continue
		}
		mcc, _ := strconv.Atoi(p[1])
		if mcc != MCC {
			continue
		}
		mnc, e1 := strconv.Atoi(p[2])
		area, e2 := strconv.ParseUint(p[3], 10, 32)
		cell, e3 := strconv.ParseUint(p[4], 10, 64)
		lon, e4 := strconv.ParseFloat(p[6], 64)
		lat, e5 := strconv.ParseFloat(p[7], 64)
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || mnc < 0 || mnc > 999 {
			bad++
			continue
		}
		rng, _ := strconv.ParseUint(p[8], 10, 32)
		smp, _ := strconv.ParseUint(p[9], 10, 32)
		upd, _ := strconv.ParseUint(p[12], 10, 32)
		recs = append(recs, Rec{Lat: float32(lat), Lon: float32(lon), Cell: cell, Area: uint32(area),
			Range: uint32(rng), Samples: uint32(smp), Updated: uint32(upd), MNC: uint16(mnc), Radio: ParseRadio(p[0])})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(recs) == 0 && bad > 0 {
		return nil, errors.New("no valid OpenCelliD rows")
	}
	return recs, nil
}

// current returns the index to query and whether it is the fixture.
func (d *DB) current() (*index, bool) {
	d.mu.RLock()
	real := d.real
	d.mu.RUnlock()
	if real != nil {
		return real, false
	}
	if d.synthetic == nil || !d.synthetic() {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fixture == nil {
		d.fixture = newIndex(Fixture())
	}
	return d.fixture, true
}

// Status reports the DB state.
func (d *DB) Status() Status {
	ix, synth := d.current()
	d.mu.RLock()
	defer d.mu.RUnlock()
	st := Status{Error: d.loadErr, Updating: d.updating, Synthetic: synth, Source: DownloadURL,
		TokenSet: d.token != nil && d.token() != "", Path: d.path,
		License: "OpenCelliD data, CC BY-SA 4.0 (credit OpenCelliD)"}
	if ix != nil {
		st.Present, st.Records = true, len(ix.recs)
	}
	if synth {
		st.Source = "synthetic fixture around Stockholm (not real towers)"
	} else if !d.updated.IsZero() {
		ms := d.updated.UnixMilli()
		st.Updated = &ms
	}
	return st
}

// ErrBusy is returned when an update is already running.
var ErrBusy = errors.New("update already in progress")

// Update downloads the country file with the token and reloads it. The
// caller checks online.enabled.
func (d *DB) Update() error {
	tok := ""
	if d.token != nil {
		tok = strings.TrimSpace(d.token())
	}
	if tok == "" {
		return d.fail(errors.New("no OpenCelliD token configured (Settings → Cellular)"))
	}
	d.mu.Lock()
	if d.updating {
		d.mu.Unlock()
		return ErrBusy
	}
	d.updating = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.updating = false; d.mu.Unlock() }()
	err := d.download(DownloadURL + "&token=" + url.QueryEscape(tok))
	if err != nil {
		return d.fail(err)
	}
	return d.Load()
}

// download fetches u to the DB path. Errors never contain the URL (it
// carries the token).
func (d *DB) download(u string) error {
	resp, err := d.client.Get(u)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("download: %v", err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(io.LimitReader(resp.Body, maxDownload))
	head, _ := br.Peek(2)
	if resp.StatusCode != http.StatusOK || len(head) < 2 || head[0] != 0x1f || head[1] != 0x8b {
		msg, _ := io.ReadAll(io.LimitReader(br, 300))
		text := strings.Join(strings.Fields(string(msg)), " ")
		if tok := d.token(); tok != "" {
			text = strings.ReplaceAll(text, tok, "<token>")
		}
		if len(text) > 160 {
			text = text[:160] + "…"
		}
		return fmt.Errorf("download: %s: %s", resp.Status, text)
	}
	_ = os.MkdirAll(filepath.Dir(d.path), 0o755)
	tmp := d.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, br); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("download: %v", err)
	}
	f.Close()
	// validate before replacing the installed DB
	vf, err := os.Open(tmp)
	if err == nil {
		_, err = Parse(vf)
		vf.Close()
	}
	if err != nil {
		os.Remove(tmp)
		return fmt.Errorf("downloaded file is invalid: %v", err)
	}
	return os.Rename(tmp, d.path)
}

// ---- queries ----

// Filter selects records.
type Filter struct {
	Radios map[uint8]bool // empty = all
	MNCs   map[int]bool   // empty = all
}

func (f Filter) match(r *Rec) bool {
	return (len(f.Radios) == 0 || f.Radios[r.Radio]) && (len(f.MNCs) == 0 || f.MNCs[int(r.MNC)])
}

// OperatorCount is one operator's cell count at a site.
type OperatorCount struct {
	MNC  int    `json:"mnc"`
	Name string `json:"name"`
	N    int    `json:"n"`
}

// Site is cells grouped by rounded coordinates (~50 m).
type Site struct {
	Lat       float64         `json:"lat"`
	Lon       float64         `json:"lon"`
	Cells     int             `json:"cells"`
	Radios    map[string]int  `json:"radios"`
	Operators []OperatorCount `json:"operators"`
	RangeM    int             `json:"range_m"` // max
	Samples   int             `json:"samples"`
	Updated   int64           `json:"updated"` // ms
	// set by Near
	DistanceM *float64 `json:"distance_m,omitempty"`
}

// Cell is one record in API form.
type Cell struct {
	Radio    string  `json:"radio"`
	MCC      int     `json:"mcc"`
	MNC      int     `json:"mnc"`
	Operator string  `json:"operator"`
	Area     uint32  `json:"area"`
	Cell     uint64  `json:"cell"`
	Lat      float64 `json:"lat"`
	Lon      float64 `json:"lon"`
	RangeM   int     `json:"range_m"`
	Samples  int     `json:"samples"`
	Updated  int64   `json:"updated"` // ms
	// set by Near
	DistanceM *float64 `json:"distance_m,omitempty"`
}

// Names maps an MNC to an operator name (set by the caller).
type Names func(mnc int) string

func (ix *index) each(s, w, n, e float64, f Filter, fn func(*Rec)) {
	for la := math.Floor(s / gridDeg); la <= math.Floor(n/gridDeg); la++ {
		for lo := math.Floor(w / gridDeg); lo <= math.Floor(e/gridDeg); lo++ {
			k := int64(la)<<32 | int64(uint32(int32(lo)))
			for _, i := range ix.grid[k] {
				r := &ix.recs[i]
				lat, lon := float64(r.Lat), float64(r.Lon)
				if lat >= s && lat <= n && lon >= w && lon <= e && f.match(r) {
					fn(r)
				}
			}
		}
	}
}

const siteDeg = 0.00045 // ~50 m in latitude

func siteKey(lat, lon float64) [2]int32 {
	c := math.Max(0.2, math.Cos(lat*math.Pi/180))
	return [2]int32{int32(math.Round(lat / siteDeg)), int32(math.Round(lon * c / siteDeg))}
}

type siteAcc struct {
	latSum, lonSum float64
	n              int
	radios         map[string]int
	ops            map[int]int
	rng, samples   int
	updated        uint32
}

func groupSites(recs []*Rec, names Names) []Site {
	acc := map[[2]int32]*siteAcc{}
	var order [][2]int32
	for _, r := range recs {
		k := siteKey(float64(r.Lat), float64(r.Lon))
		a := acc[k]
		if a == nil {
			a = &siteAcc{radios: map[string]int{}, ops: map[int]int{}}
			acc[k] = a
			order = append(order, k)
		}
		a.latSum += float64(r.Lat)
		a.lonSum += float64(r.Lon)
		a.n++
		a.radios[RadioName(r.Radio)]++
		a.ops[int(r.MNC)]++
		a.rng = max(a.rng, int(r.Range))
		a.samples += int(r.Samples)
		a.updated = max(a.updated, r.Updated)
	}
	out := make([]Site, 0, len(acc))
	for _, k := range order {
		a := acc[k]
		s := Site{Lat: round6(a.latSum / float64(a.n)), Lon: round6(a.lonSum / float64(a.n)), Cells: a.n,
			Radios: a.radios, RangeM: a.rng, Samples: a.samples, Updated: int64(a.updated) * 1000}
		for mnc, n := range a.ops {
			s.Operators = append(s.Operators, OperatorCount{MNC: mnc, Name: names(mnc), N: n})
		}
		sort.Slice(s.Operators, func(i, j int) bool {
			if s.Operators[i].N != s.Operators[j].N {
				return s.Operators[i].N > s.Operators[j].N
			}
			return s.Operators[i].MNC < s.Operators[j].MNC
		})
		out = append(out, s)
	}
	return out
}

func round6(v float64) float64 { return math.Round(v*1e6) / 1e6 }

func toCell(r *Rec, names Names) Cell {
	return Cell{Radio: RadioName(r.Radio), MCC: MCC, MNC: int(r.MNC), Operator: names(int(r.MNC)), Area: r.Area,
		Cell: r.Cell, Lat: round6(float64(r.Lat)), Lon: round6(float64(r.Lon)), RangeM: int(r.Range),
		Samples: int(r.Samples), Updated: int64(r.Updated) * 1000}
}

// ErrNoDB is returned by queries when no database is available.
var ErrNoDB = errors.New("no OpenCelliD database installed")

// Sites returns the sites in a bounding box, most-sampled first.
func (d *DB) Sites(s, w, n, e float64, f Filter, limit int, names Names) ([]Site, int, error) {
	ix, _ := d.current()
	if ix == nil {
		return nil, 0, ErrNoDB
	}
	var recs []*Rec
	ix.each(s, w, n, e, f, func(r *Rec) { recs = append(recs, r) })
	sites := groupSites(recs, names)
	sort.Slice(sites, func(i, j int) bool { return sites[i].Samples > sites[j].Samples })
	total := len(sites)
	if limit > 0 && len(sites) > limit {
		sites = sites[:limit]
	}
	return sites, total, nil
}

// Cells returns the cells in a bounding box, most-sampled first.
func (d *DB) Cells(s, w, n, e float64, f Filter, limit int, names Names) ([]Cell, int, error) {
	ix, _ := d.current()
	if ix == nil {
		return nil, 0, ErrNoDB
	}
	var recs []*Rec
	ix.each(s, w, n, e, f, func(r *Rec) { recs = append(recs, r) })
	sort.Slice(recs, func(i, j int) bool { return recs[i].Samples > recs[j].Samples })
	total := len(recs)
	if limit > 0 && len(recs) > limit {
		recs = recs[:limit]
	}
	out := make([]Cell, len(recs))
	for i, r := range recs {
		out[i] = toCell(r, names)
	}
	return out, total, nil
}

// Distance returns the great-circle distance in metres.
func Distance(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371008.8
	p1, p2 := lat1*math.Pi/180, lat2*math.Pi/180
	dp, dl := p2-p1, (lon2-lon1)*math.Pi/180
	a := math.Sin(dp/2)*math.Sin(dp/2) + math.Cos(p1)*math.Cos(p2)*math.Sin(dl/2)*math.Sin(dl/2)
	return 2 * r * math.Asin(math.Min(1, math.Sqrt(a)))
}

// Near returns the n nearest sites to (lat, lon) within maxKm.
func (d *DB) Near(lat, lon float64, f Filter, n int, maxKm float64, names Names) ([]Site, error) {
	ix, _ := d.current()
	if ix == nil {
		return nil, ErrNoDB
	}
	// grow the search box until it holds enough sites (or hits maxKm)
	var sites []Site
	for km := 2.0; ; km *= 2 {
		km = math.Min(km, maxKm)
		dLat := km / 111.32
		dLon := km / (111.32 * math.Max(0.05, math.Cos(lat*math.Pi/180)))
		var recs []*Rec
		ix.each(lat-dLat, lon-dLon, lat+dLat, lon+dLon, f, func(r *Rec) { recs = append(recs, r) })
		sites = groupSites(recs, names)
		inRange := 0
		for i := range sites {
			dist := math.Round(Distance(lat, lon, sites[i].Lat, sites[i].Lon))
			sites[i].DistanceM = &dist
			if dist <= km*1000 {
				inRange++
			}
		}
		if inRange >= n || km >= maxKm {
			break
		}
	}
	sort.Slice(sites, func(i, j int) bool { return *sites[i].DistanceM < *sites[j].DistanceM })
	var out []Site
	for _, s := range sites {
		if *s.DistanceM <= maxKm*1000 && len(out) < n {
			out = append(out, s)
		}
	}
	return out, nil
}
