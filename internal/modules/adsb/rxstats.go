package adsb

import (
	"sync"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// RxStats adds the ADS-B demodulator counters to the shared receiver
// stats (sdr.RxStats). Levels are dBFS (uncalibrated).
type RxStats struct {
	sdr.RxStats

	mu            sync.Mutex
	candidates    uint64
	frames        uint64 // frames fully demodulated and handed to the decoder
	hasCandidates bool
	noisePow      float64
	hasNoise      bool
}

func (r *RxStats) reset(source string) {
	r.RxStats.Reset(source)
	r.mu.Lock()
	r.candidates, r.frames, r.hasCandidates = 0, 0, false
	r.noisePow, r.hasNoise = 0, false
	r.mu.Unlock()
}

// AddFrames adds demodulated frames (passed preamble + bit-slicing scoring).
func (r *RxStats) AddFrames(n uint64) {
	r.mu.Lock()
	r.frames += n
	r.mu.Unlock()
}

// AddCandidates adds demodulator candidates (preambles) examined.
func (r *RxStats) AddCandidates(n uint64) {
	r.mu.Lock()
	r.candidates += n
	r.hasCandidates = true
	r.mu.Unlock()
}

// SetNoise updates the noise floor estimate (power relative to full scale).
func (r *RxStats) SetNoise(pow float64) {
	r.mu.Lock()
	if r.hasNoise {
		r.noisePow = r.noisePow*0.95 + pow*0.05
	} else {
		r.noisePow, r.hasNoise = pow, true
	}
	r.mu.Unlock()
}

func (r *RxStats) noiseDBFS() *float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.hasNoise {
		return nil
	}
	return sdr.DBFSPtr(r.noisePow)
}

// ReceiverInfo is the "receiver" object of the ADS-B snapshot. Levels are
// dBFS (uncalibrated, relative to ADC full scale). Nil = not applicable.
type ReceiverInfo struct {
	sdr.RxInfo
	NoiseDBFS      *float64  `json:"noise_dbfs"`          // demod noise floor estimate
	Preambles      *uint64   `json:"preambles,omitempty"` // demod preamble candidates (mostly noise; rtlsdr only)
	MsgsTotal      uint64    `json:"msgs_total"`          // frames demodulated / received
	MsgsValid      uint64    `json:"msgs_valid"`
	MsgsFixed      uint64    `json:"msgs_fixed"` // 1-bit corrected
	MsgsRejected   uint64    `json:"msgs_rejected"`
	Rate           float64   `json:"rate"` // valid msgs/s
	AircraftNow    int       `json:"aircraft_now"`
	AircraftUnique int       `json:"aircraft_unique"` // since start
	MaxRangeNM     *float64  `json:"max_range_nm"`    // this session
	RangeByBearing []float64 `json:"range_by_bearing,omitempty"`
}

func (r *RxStats) info(running bool) ReceiverInfo {
	ri := ReceiverInfo{RxInfo: r.RxStats.Info(running), NoiseDBFS: r.noiseDBFS()}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasCandidates {
		c := r.candidates
		ri.Preambles = &c
		ri.MsgsTotal = r.frames
	}
	return ri
}

func dbfs(pow float64) float64 { return sdr.DBFS(pow) }

// HistPoint is one bucket of /api/adsb/stats/history.
type HistPoint struct {
	T          int64    `json:"t"` // unix ms, bucket start
	Rate       float64  `json:"rate"`
	Aircraft   int      `json:"aircraft"`
	WithPos    int      `json:"with_pos"`
	SignalDBFS *float64 `json:"signal_dbfs"`
	NoiseDBFS  *float64 `json:"noise_dbfs"`
	MaxRangeNM *float64 `json:"max_range_nm"`
}

func histJSON(ps []sdr.HistPoint) []HistPoint {
	out := make([]HistPoint, len(ps))
	for i, p := range ps {
		out[i] = HistPoint{T: p.T, Rate: p.Rate, Aircraft: p.Count, WithPos: p.WithPos,
			SignalDBFS: p.SignalDBFS, NoiseDBFS: p.NoiseDBFS, MaxRangeNM: p.MaxRangeNM}
	}
	return out
}
