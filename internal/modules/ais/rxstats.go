package ais

import (
	"math"
	"sync"
	"time"
)

// RxStats collects receiver quality metrics, mirroring the ADS-B module.
// Levels are dBFS (power relative to ADC full scale, uncalibrated).
type RxStats struct {
	mu sync.Mutex
	rxData
}

type rxData struct {
	source     string
	device     *int
	tuner      string
	centerHz   int64
	sampleRate int64
	gainDB     *float64
	ppm        *int
	started    time.Time

	dropped    uint64
	hasDropped bool
	noisePow   [2]float64
	hasNoise   bool

	chanMsgs     [2]uint64
	chanRejected [2]uint64  // feed errors / undecodable frames
	chanCRC      [2]uint64  // demodulator CRC failures (cumulative)
	chanSig      [2]float64 // smoothed signal power of valid msgs
	chanHasSig   [2]bool

	sig [60]sigBucket
}

type sigBucket struct {
	sec       int64
	sum       float64
	n, strong uint32
	peak      float64
}

var strongPow = math.Pow(10, -0.3) // -3 dBFS

func (r *RxStats) reset(source string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rxData = rxData{source: source, started: time.Now()}
}

// SetRadio records the tuning parameters. gainDB nil means automatic gain.
func (r *RxStats) SetRadio(device int, centerHz, sampleRate int64, gainDB *float64, ppm int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, p := device, ppm
	r.device, r.centerHz, r.sampleRate, r.gainDB, r.ppm = &d, centerHz, sampleRate, gainDB, &p
}

func (r *RxStats) SetTuner(name string) {
	r.mu.Lock()
	r.tuner = name
	r.mu.Unlock()
}

func (r *RxStats) SetGain(g *float64) {
	r.mu.Lock()
	r.gainDB = g
	r.mu.Unlock()
}

func (r *RxStats) SetDropped(n uint64) {
	r.mu.Lock()
	r.dropped, r.hasDropped = n, true
	r.mu.Unlock()
}

// SetNoise sets the per-channel noise floor (power relative to full scale).
func (r *RxStats) SetNoise(a, b float64) {
	r.mu.Lock()
	r.noisePow, r.hasNoise = [2]float64{a, b}, true
	r.mu.Unlock()
}

// SetRejected sets the cumulative per-channel CRC failure counts.
func (r *RxStats) SetRejected(a, b uint64) {
	r.mu.Lock()
	r.chanCRC = [2]uint64{a, b}
	r.mu.Unlock()
}

// AddRejected adds rejected messages on a channel (index 0/1, -1 unknown).
func (r *RxStats) AddRejected(c int) {
	if c < 0 {
		c = 0
	}
	r.mu.Lock()
	r.chanRejected[c]++
	r.mu.Unlock()
}

// addValid records one valid message on channel c (0/1) with signal power
// pow (0..1, or < 0 if unknown).
func (r *RxStats) addValid(c int, pow float64) {
	now := time.Now().Unix()
	r.mu.Lock()
	defer r.mu.Unlock()
	if c >= 0 {
		r.chanMsgs[c]++
	}
	if pow < 0 {
		return
	}
	if c >= 0 {
		if r.chanHasSig[c] {
			r.chanSig[c] = r.chanSig[c]*0.9 + pow*0.1
		} else {
			r.chanSig[c], r.chanHasSig[c] = pow, true
		}
	}
	b := &r.sig[now%60]
	if b.sec != now {
		*b = sigBucket{sec: now}
	}
	b.sum += pow
	b.n++
	if pow > strongPow {
		b.strong++
	}
	b.peak = math.Max(b.peak, pow)
}

func (r *RxStats) signalOver(secs int64) (mean, peak, strongFrac float64, ok bool) {
	now := time.Now().Unix()
	var sum float64
	var n, strong uint32
	for i := range r.sig {
		b := &r.sig[i]
		if b.n == 0 || now-b.sec >= secs || b.sec > now {
			continue
		}
		sum += b.sum
		n += b.n
		strong += b.strong
		peak = math.Max(peak, b.peak)
	}
	if n == 0 {
		return 0, 0, 0, false
	}
	return sum / float64(n), peak, float64(strong) / float64(n), true
}

func (r *RxStats) noiseDBFS() *float64 {
	if !r.hasNoise {
		return nil
	}
	return dbfsPtr((r.noisePow[0] + r.noisePow[1]) / 2)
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
	Source         string                 `json:"source"`
	DeviceIndex    *int                   `json:"device_index,omitempty"`
	Tuner          string                 `json:"tuner,omitempty"`
	CenterHz       int64                  `json:"center_hz,omitempty"`
	SampleRate     int64                  `json:"sample_rate,omitempty"`
	GainDB         *float64               `json:"gain_db"`
	PPM            *int                   `json:"ppm,omitempty"`
	UptimeS        float64                `json:"uptime_s"`
	SignalDBFS     *float64               `json:"signal_dbfs"`
	NoiseDBFS      *float64               `json:"noise_dbfs"`
	PeakDBFS       *float64               `json:"peak_dbfs"`
	StrongPct      *float64               `json:"strong_pct"`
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
	SamplesDropped *uint64                `json:"samples_dropped,omitempty"`
	Channels       map[string]ChannelInfo `json:"channels"`
}

func (r *RxStats) info(running bool) ReceiverInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	ri := ReceiverInfo{
		Source: r.source, DeviceIndex: r.device, Tuner: r.tuner,
		CenterHz: r.centerHz, SampleRate: r.sampleRate, GainDB: r.gainDB, PPM: r.ppm,
		NoiseDBFS: r.noiseDBFS(),
	}
	if running && !r.started.IsZero() {
		ri.UptimeS = round1(time.Since(r.started).Seconds())
	}
	if mean, peak, sf, ok := r.signalOver(60); ok {
		ri.SignalDBFS, ri.PeakDBFS = dbfsPtr(mean), dbfsPtr(peak)
		v := round1(sf * 100)
		ri.StrongPct = &v
		if ri.NoiseDBFS != nil {
			s := round1(*ri.SignalDBFS - *ri.NoiseDBFS)
			ri.SNRDB = &s
		}
	}
	if r.hasDropped {
		d := r.dropped
		ri.SamplesDropped = &d
	}
	ri.Channels = make(map[string]ChannelInfo, 2)
	for c, name := range []string{"A", "B"} {
		ci := ChannelInfo{FreqHz: FreqA, Msgs: r.chanMsgs[c], Rejected: r.chanRejected[c] + r.chanCRC[c]}
		if c == 1 {
			ci.FreqHz = FreqB
		}
		if r.chanHasSig[c] {
			ci.SignalDBFS = dbfsPtr(r.chanSig[c])
		}
		if r.hasNoise {
			ci.NoiseDBFS = dbfsPtr(r.noisePow[c])
		}
		ri.Channels[name] = ci
		ri.MsgsRejected += ci.Rejected
	}
	return ri
}

func dbfs(pow float64) float64 {
	if pow <= 1e-9 {
		return -90
	}
	return round1(10 * math.Log10(pow))
}

func dbfsPtr(pow float64) *float64 {
	v := dbfs(pow)
	return &v
}

func dbToPow(db float64) float64 { return math.Pow(10, db/10) }

func round1(v float64) float64 { return math.Round(v*10) / 10 }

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

// history keeps 10 s buckets for 5 minutes and 1 min buckets for an hour.
type history struct {
	mu     sync.Mutex
	fine   [30]HistPoint
	nFine  int
	min    [60]HistPoint
	nMin   int
	acc    []HistPoint
	accMin int64
}

func (h *history) add(p HistPoint) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fine[h.nFine%len(h.fine)] = p
	h.nFine++
	minute := p.T / 60000
	if len(h.acc) > 0 && minute != h.accMin {
		h.min[h.nMin%len(h.min)] = aggregate(h.acc, h.accMin*60000)
		h.nMin++
		h.acc = h.acc[:0]
	}
	h.accMin = minute
	h.acc = append(h.acc, p)
}

func aggregate(ps []HistPoint, t int64) HistPoint {
	out := HistPoint{T: t}
	var sig, noise float64
	var ns, nn int
	for _, p := range ps {
		out.Rate += p.Rate
		out.Vessels = max(out.Vessels, p.Vessels)
		out.WithPos = max(out.WithPos, p.WithPos)
		if p.SignalDBFS != nil {
			sig += *p.SignalDBFS
			ns++
		}
		if p.NoiseDBFS != nil {
			noise += *p.NoiseDBFS
			nn++
		}
		if p.MaxRangeNM != nil && (out.MaxRangeNM == nil || *p.MaxRangeNM > *out.MaxRangeNM) {
			v := *p.MaxRangeNM
			out.MaxRangeNM = &v
		}
	}
	out.Rate = round1(out.Rate / float64(len(ps)))
	if ns > 0 {
		v := round1(sig / float64(ns))
		out.SignalDBFS = &v
	}
	if nn > 0 {
		v := round1(noise / float64(nn))
		out.NoiseDBFS = &v
	}
	return out
}

func ring(buf []HistPoint, n int) []HistPoint {
	k := min(n, len(buf))
	out := make([]HistPoint, 0, k+1)
	for i := n - k; i < n; i++ {
		out = append(out, buf[i%len(buf)])
	}
	return out
}

func (h *history) minutes() []HistPoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := ring(h.min[:], h.nMin)
	if len(h.acc) > 0 {
		out = append(out, aggregate(h.acc, h.accMin*60000))
		if len(out) > len(h.min) {
			out = out[1:]
		}
	}
	return out
}

func (h *history) tenSec() []HistPoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ring(h.fine[:], h.nFine)
}

// rateCounter tracks messages/second over a sliding window of 1 s buckets.
type rateCounter struct {
	mu      sync.Mutex
	buckets [10]int
	sec     int64
}

func (r *rateCounter) roll(now int64) {
	if r.sec == 0 {
		r.sec = now
	}
	for r.sec < now {
		r.sec++
		r.buckets[r.sec%10] = 0
	}
}

func (r *rateCounter) add() {
	now := time.Now().Unix()
	r.mu.Lock()
	r.roll(now)
	r.buckets[now%10]++
	r.mu.Unlock()
}

func (r *rateCounter) rate() float64 {
	now := time.Now().Unix()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.roll(now)
	sum := 0
	for i := int64(1); i <= 5; i++ {
		sum += r.buckets[(now-i)%10]
	}
	return float64(sum) / 5
}
