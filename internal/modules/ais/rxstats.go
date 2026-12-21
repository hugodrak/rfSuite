package ais

import (
	"math"
	"sync"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// RxStats adds the per-channel AIS counters to the shared receiver stats
// (sdr.RxStats). Levels are dBFS (power relative to ADC full scale,
// uncalibrated).
type RxStats struct {
	sdr.RxStats

	mu sync.Mutex
	ch chanStats
}

type chanStats struct {
	noisePow     [2]float64
	hasNoise     bool
	chanMsgs     [2]uint64
	chanRejected [2]uint64  // feed errors / undecodable frames
	chanCRC      [2]uint64  // demodulator CRC failures (cumulative)
	chanSig      [2]float64 // smoothed signal power of valid msgs
	chanHasSig   [2]bool
}

func (r *RxStats) reset(source string) {
	r.RxStats.Reset(source)
	r.mu.Lock()
	r.ch = chanStats{}
	r.mu.Unlock()
}

// SetNoise sets the per-channel noise floor (power relative to full scale).
func (r *RxStats) SetNoise(a, b float64) {
	r.mu.Lock()
	r.ch.noisePow, r.ch.hasNoise = [2]float64{a, b}, true
	r.mu.Unlock()
}

// SetRejected sets the cumulative per-channel CRC failure counts.
func (r *RxStats) SetRejected(a, b uint64) {
	r.mu.Lock()
	r.ch.chanCRC = [2]uint64{a, b}
	r.mu.Unlock()
}

// AddRejected adds rejected messages on a channel (index 0/1, -1 unknown).
func (r *RxStats) AddRejected(c int) {
	if c < 0 {
		c = 0
	}
	r.mu.Lock()
	r.ch.chanRejected[c]++
	r.mu.Unlock()
}

// addValid records one valid message on channel c (0/1) with signal power
// pow (0..1, or < 0 if unknown).
func (r *RxStats) addValid(c int, pow float64) {
	r.mu.Lock()
	if c >= 0 {
		r.ch.chanMsgs[c]++
		if pow >= 0 {
			if r.ch.chanHasSig[c] {
				r.ch.chanSig[c] = r.ch.chanSig[c]*0.9 + pow*0.1
			} else {
				r.ch.chanSig[c], r.ch.chanHasSig[c] = pow, true
			}
		}
	}
	r.mu.Unlock()
	if pow >= 0 {
		r.RxStats.AddSignal(pow)
	}
}

func (r *RxStats) noiseDBFS() *float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.ch.hasNoise {
		return nil
	}
	return sdr.DBFSPtr((r.ch.noisePow[0] + r.ch.noisePow[1]) / 2)
}

// ChannelInfo is one entry of receiver.channels.
type ChannelInfo struct {
	FreqHz     int64    `json:"freq_hz"`
	Msgs       uint64   `json:"msgs"`
	Rejected   uint64   `json:"rejected"`
	SignalDBFS *float64 `json:"signal_dbfs"`
	NoiseDBFS  *float64 `json:"noise_dbfs"`
}

// ReceiverInfo is the "receiver" object of the AIS snapshot; same shape as
// the ADS-B one with vessels_* instead of aircraft_* and per-channel stats.
type ReceiverInfo struct {
	sdr.RxInfo
	NoiseDBFS      *float64               `json:"noise_dbfs"`
	SNRDB          *float64               `json:"snr_db"` // signal - noise (rtlsdr only)
	MsgsTotal      uint64                 `json:"msgs_total"`
	MsgsValid      uint64                 `json:"msgs_valid"`
	MsgsFixed      uint64                 `json:"msgs_fixed"` // always 0 (no bit repair for AIS)
	MsgsRejected   uint64                 `json:"msgs_rejected"`
	Rate           float64                `json:"rate"`
	VesselsNow     int                    `json:"vessels_now"`
	VesselsUnique  int                    `json:"vessels_unique"`
	MaxRangeNM     *float64               `json:"max_range_nm"`
	RangeByBearing []float64              `json:"range_by_bearing,omitempty"`
	Channels       map[string]ChannelInfo `json:"channels"`
}

func (r *RxStats) info(running bool) ReceiverInfo {
	ri := ReceiverInfo{RxInfo: r.RxStats.Info(running), NoiseDBFS: r.noiseDBFS()}
	if ri.SignalDBFS != nil && ri.NoiseDBFS != nil {
		s := round1(*ri.SignalDBFS - *ri.NoiseDBFS)
		ri.SNRDB = &s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	ri.Channels = make(map[string]ChannelInfo, 2)
	for c, name := range []string{"A", "B"} {
		ci := ChannelInfo{FreqHz: FreqA, Msgs: r.ch.chanMsgs[c], Rejected: r.ch.chanRejected[c] + r.ch.chanCRC[c]}
		if c == 1 {
			ci.FreqHz = FreqB
		}
		if r.ch.chanHasSig[c] {
			ci.SignalDBFS = sdr.DBFSPtr(r.ch.chanSig[c])
		}
		if r.ch.hasNoise {
			ci.NoiseDBFS = sdr.DBFSPtr(r.ch.noisePow[c])
		}
		ri.Channels[name] = ci
		ri.MsgsRejected += ci.Rejected
	}
	return ri
}

func dbfs(pow float64) float64 { return sdr.DBFS(pow) }

func dbToPow(db float64) float64 { return math.Pow(10, db/10) }

func round1(v float64) float64 { return sdr.Round1(v) }

// HistPoint is one bucket of /api/ais/stats/history.
type HistPoint struct {
	T          int64    `json:"t"` // unix ms, bucket start
	Rate       float64  `json:"rate"`
	Vessels    int      `json:"vessels"`
	WithPos    int      `json:"with_pos"`
	SignalDBFS *float64 `json:"signal_dbfs"`
	NoiseDBFS  *float64 `json:"noise_dbfs"`
	MaxRangeNM *float64 `json:"max_range_nm"`
}

func histJSON(ps []sdr.HistPoint) []HistPoint {
	out := make([]HistPoint, len(ps))
	for i, p := range ps {
		out[i] = HistPoint{T: p.T, Rate: p.Rate, Vessels: p.Count, WithPos: p.WithPos,
			SignalDBFS: p.SignalDBFS, NoiseDBFS: p.NoiseDBFS, MaxRangeNM: p.MaxRangeNM}
	}
	return out
}
