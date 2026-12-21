package adsb

import (
	"math"
	"sync"
	"time"
)

// RxStats collects receiver/dongle quality metrics reported by sources.
//
// All levels are dBFS: power relative to ADC full scale (0 dBFS = full
// scale sine). RTL-SDR dongles are not calibrated, so absolute dBm cannot be
// derived; values are only comparable on the same hardware and gain.
type RxStats struct {
	mu         sync.Mutex
	source     string
	device     *int
	tuner      string
	centerHz   int64
	sampleRate int64
	gainDB     *float64
	ppm        *int
	started    time.Time

	candidates    uint64
	frames        uint64 // frames fully demodulated and handed to the decoder
	hasCandidates bool
	dropped       uint64
	hasDropped    bool
	noisePow      float64
	hasNoise      bool

	sig [60]sigBucket // per-second signal buckets of decoded messages
}

type sigBucket struct {
	sec       int64
	sum       float64
	n, strong uint32
	peak      float64
}

// strongPow is -3 dBFS: messages above it suggest the gain is too high.
var strongPow = math.Pow(10, -0.3)

func (r *RxStats) reset(source string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.source, r.started = source, time.Now()
	r.device, r.tuner, r.centerHz, r.sampleRate, r.gainDB, r.ppm = nil, "", 0, 0, nil, nil
	r.candidates, r.frames, r.hasCandidates, r.dropped, r.hasDropped = 0, 0, false, 0, false
	r.noisePow, r.hasNoise = 0, false
	r.sig = [60]sigBucket{}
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

// SetGain reports the gain actually applied (nil = automatic).
func (r *RxStats) SetGain(g *float64) {
	r.mu.Lock()
	r.gainDB = g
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

// SetDropped sets the (estimated) number of samples lost so far.
func (r *RxStats) SetDropped(n uint64) {
	r.mu.Lock()
	r.dropped, r.hasDropped = n, true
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

// addSignal records the signal power of one valid message.
func (r *RxStats) addSignal(pow float64) {
	now := time.Now().Unix()
	r.mu.Lock()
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
	r.mu.Unlock()
}

// signalOver returns mean/peak power and strong fraction over the last secs.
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
	return dbfsPtr(r.noisePow)
}

// ReceiverInfo is the "receiver" object of the ADS-B snapshot. Levels are
// dBFS (uncalibrated, relative to ADC full scale). Nil = not applicable.
type ReceiverInfo struct {
	Source         string    `json:"source"`
	DeviceIndex    *int      `json:"device_index,omitempty"`
	Tuner          string    `json:"tuner,omitempty"`
	CenterHz       int64     `json:"center_hz,omitempty"`
	SampleRate     int64     `json:"sample_rate,omitempty"`
	GainDB         *float64  `json:"gain_db"` // null = automatic / unknown
	PPM            *int      `json:"ppm,omitempty"`
	UptimeS        float64   `json:"uptime_s"`
	SignalDBFS     *float64  `json:"signal_dbfs"`         // mean of decoded msgs, last 60 s
	NoiseDBFS      *float64  `json:"noise_dbfs"`          // demod noise floor estimate
	PeakDBFS       *float64  `json:"peak_dbfs"`           // strongest msg, last 60 s
	StrongPct      *float64  `json:"strong_pct"`          // % msgs > -3 dBFS, last 60 s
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
	SamplesDropped *uint64   `json:"samples_dropped,omitempty"`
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
	}
	if r.hasCandidates {
		c := r.candidates
		ri.Preambles = &c
		ri.MsgsTotal = r.frames
	}
	if r.hasDropped {
		d := r.dropped
		ri.SamplesDropped = &d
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

// history keeps 10 s buckets for 5 minutes and 1 min buckets for an hour.
type history struct {
	mu     sync.Mutex
	fine   [30]HistPoint
	nFine  int
	min    [60]HistPoint
	nMin   int
	acc    []HistPoint // fine points of the current minute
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
		out.Aircraft = max(out.Aircraft, p.Aircraft)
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

// minutes returns completed 1-minute buckets plus the partial current one.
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
