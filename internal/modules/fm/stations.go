package fm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// Station is one entry of the band-scan station list (GET /api/fm/stations).
type Station struct {
	FreqHz   int64    `json:"freq_hz"`
	RSSIDBFS *float64 `json:"rssi_dbfs"`
	SNRDB    *float64 `json:"snr_db"`
	PS       string   `json:"ps"`
	PI       *string  `json:"pi"`
	PTYText  string   `json:"pty_text"`
	RT       string   `json:"rt"`
	Stereo   bool     `json:"stereo"`
	LastSeen int64    `json:"last_seen"` // unix ms
}

type stationList struct {
	mu   sync.Mutex
	path string
	list []Station
}

func loadStations(dataDir string) *stationList {
	s := &stationList{path: filepath.Join(dataDir, "fm-stations.json"), list: []Station{}}
	if b, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(b, &s.list)
	}
	return s
}

func (s *stationList) get() []Station {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

// replace sets the scan result, keeping RDS names from the previous list
// for stations whose RDS didn't decode during this scan.
func (s *stationList) replace(found []Station) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := map[int64]Station{}
	for _, st := range s.list {
		prev[st.FreqHz] = st
	}
	for i, st := range found {
		if p, ok := prev[st.FreqHz]; ok {
			if st.PS == "" {
				found[i].PS = p.PS
			}
			if st.PI == nil {
				found[i].PI = p.PI
			}
			if st.PTYText == "" {
				found[i].PTYText = p.PTYText
			}
			if st.RT == "" {
				found[i].RT = p.RT
			}
		}
	}
	slices.SortFunc(found, func(a, b Station) int { return int(a.FreqHz - b.FreqHz) })
	if found == nil {
		found = []Station{}
	}
	s.list = found
	return s.saveLocked()
}

func (s *stationList) saveLocked() error {
	if dir := filepath.Dir(s.path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	b, _ := json.MarshalIndent(s.list, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
