// Package acdb provides offline aircraft and airline metadata.
//
//   - Airlines: embedded table (OpenFlights, ODbL) keyed by ICAO 3-letter
//     designator, matched against the callsign prefix.
//   - Aircraft: tar1090-db CSV (icao;reg;type;flags;desc;...) stored in
//     <data_dir>/aircraft.csv.gz. It is downloaded once (explicit user
//     action, needs internet) and then used fully offline.
package acdb

import (
	"bufio"
	"compress/gzip"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed airlines.tsv
var airlinesTSV string

const DBURL = "https://github.com/wiedehopf/tar1090-db/raw/csv/aircraft.csv.gz"

type Airline struct {
	ICAO     string `json:"icao"`
	Name     string `json:"name"`
	Callsign string `json:"callsign,omitempty"` // radio telephony name
	Country  string `json:"country,omitempty"`
}

type Aircraft struct {
	Reg      string
	Type     string // ICAO type designator, e.g. A20N
	Desc     string // e.g. AIRBUS A-320neo
	Military bool
}

type DB struct {
	path     string
	airlines map[string]Airline

	mu       sync.RWMutex
	index    map[uint32]uint32 // icao -> offset into blob
	blob     []byte            // "reg;type;flags;desc\n" records
	loaded   time.Time
	count    int
	loadErr  string
	updating bool
	gen      int // bumped on every (re)load
}

func New(dataDir string) *DB {
	d := &DB{path: filepath.Join(dataDir, "aircraft.csv.gz"), airlines: map[string]Airline{}}
	for _, line := range strings.Split(airlinesTSV, "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		p := strings.Split(line, "\t")
		if len(p) >= 4 {
			d.airlines[p[0]] = Airline{p[0], p[1], p[2], p[3]}
		}
	}
	return d
}

// Load reads the aircraft DB from disk if present. Safe to call again
// after an update.
func (d *DB) Load() error {
	f, err := os.Open(d.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return d.fail(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return d.fail(err)
	}
	index := make(map[uint32]uint32, 600000)
	blob := make([]byte, 0, 24<<20)
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		// icao;reg;type;flags;desc;...
		p := strings.SplitN(sc.Text(), ";", 6)
		if len(p) < 5 || (p[1] == "" && p[2] == "") {
			continue
		}
		icao, err := strconv.ParseUint(p[0], 16, 32)
		if err != nil {
			continue
		}
		index[uint32(icao)] = uint32(len(blob))
		blob = append(blob, p[1]...)
		blob = append(blob, ';')
		blob = append(blob, p[2]...)
		blob = append(blob, ';')
		blob = append(blob, p[3]...)
		blob = append(blob, ';')
		blob = append(blob, strings.TrimSpace(p[4])...)
		blob = append(blob, '\n')
	}
	if err := sc.Err(); err != nil {
		return d.fail(err)
	}
	st, _ := os.Stat(d.path)
	d.mu.Lock()
	d.index, d.blob, d.count, d.loadErr = index, blob, len(index), ""
	d.gen++
	if st != nil {
		d.loaded = st.ModTime()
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

// Generation changes whenever the aircraft DB is (re)loaded.
func (d *DB) Generation() int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.gen
}

// LookupAircraft returns offline data for an ICAO address.
func (d *DB) LookupAircraft(icao uint32) (Aircraft, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	off, ok := d.index[icao]
	if !ok {
		return Aircraft{}, false
	}
	rec := d.blob[off:]
	if i := strings.IndexByte(string(rec[:min(len(rec), 256)]), '\n'); i >= 0 {
		rec = rec[:i]
	}
	p := strings.SplitN(string(rec), ";", 4)
	if len(p) < 4 {
		return Aircraft{}, false
	}
	return Aircraft{Reg: p[0], Type: p[1], Desc: titleCase(p[3]), Military: len(p[2]) > 0 && p[2][0] == '1'}, true
}

// LookupAirline matches the ICAO airline designator at the start of a
// callsign (3 letters followed by a digit or end), e.g. "SAS1417".
func (d *DB) LookupAirline(callsign string) (Airline, bool) {
	if len(callsign) < 4 {
		return Airline{}, false
	}
	pfx := callsign[:3]
	for i := 0; i < 3; i++ {
		if pfx[i] < 'A' || pfx[i] > 'Z' {
			return Airline{}, false
		}
	}
	if c := callsign[3]; c < '0' || c > '9' {
		return Airline{}, false // e.g. registrations like SERNG
	}
	a, ok := d.airlines[pfx]
	return a, ok
}

type Status struct {
	Present  bool      `json:"present"`
	Records  int       `json:"records"`
	Updated  time.Time `json:"updated,omitzero"`
	Error    string    `json:"error,omitempty"`
	Updating bool      `json:"updating"`
	Airlines int       `json:"airlines"`
	Source   string    `json:"source"`
}

func (d *DB) Status() Status {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return Status{Present: d.count > 0, Records: d.count, Updated: d.loaded, Error: d.loadErr,
		Updating: d.updating, Airlines: len(d.airlines), Source: DBURL}
}

// Update downloads the aircraft DB to disk and reloads it.
func (d *DB) Update() error {
	d.mu.Lock()
	if d.updating {
		d.mu.Unlock()
		return fmt.Errorf("update already in progress")
	}
	d.updating = true
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.updating = false; d.mu.Unlock() }()

	c := &http.Client{Timeout: 3 * time.Minute}
	resp, err := c.Get(DBURL)
	if err != nil {
		return d.fail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return d.fail(fmt.Errorf("download: %s", resp.Status))
	}
	_ = os.MkdirAll(filepath.Dir(d.path), 0o755)
	tmp := d.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return d.fail(err)
	}
	if _, err := io.Copy(f, io.LimitReader(resp.Body, 200<<20)); err != nil {
		f.Close()
		os.Remove(tmp)
		return d.fail(err)
	}
	f.Close()
	if err := os.Rename(tmp, d.path); err != nil {
		return d.fail(err)
	}
	return d.Load()
}

// titleCase turns "BOMBARDIER BD-700 Global 6000" style upper-case
// manufacturer prefixes into readable text while keeping model codes.
func titleCase(s string) string {
	w := strings.Fields(s)
	for i, x := range w {
		if len(x) > 3 && x == strings.ToUpper(x) && strings.IndexFunc(x, func(r rune) bool { return r >= '0' && r <= '9' }) < 0 {
			w[i] = x[:1] + strings.ToLower(x[1:])
		}
	}
	return strings.Join(w, " ")
}
