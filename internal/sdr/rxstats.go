package sdr

import (
	"math"
	"sync"
	"time"
)

// RxStats collects the receiver quality metrics shared by the decoder
// modules (ADS-B, AIS): tuning, tuner/gain reported by the tool, dropped
// samples and per-second signal levels of decoded messages. Modules embed
// it next to their own counters.
//
// All levels are dBFS: power relative to ADC full scale (0 dBFS = full
// scale sine). RTL-SDR dongles are not calibrated, so absolute dBm cannot
// be derived; values are only comparable on the same hardware and gain.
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
	dropped    uint64
	hasDropped bool
	sig        [60]sigBucket // per-second buckets of decoded messages
}

type sigBucket struct {
	sec       int64
	sum       float64
	n, strong uint32
	peak      float64
}

// strongPow is -3 dBFS: messages above it suggest the gain is too high.
var strongPow = math.Pow(10, -0.3)

// Reset starts a new session for source.
func (r *RxStats) Reset(source string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.source, r.started = source, time.Now()
	r.device, r.tuner, r.centerHz, r.sampleRate, r.gainDB, r.ppm = nil, "", 0, 0, nil, nil
	r.dropped, r.hasDropped = 0, false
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

// SetDropped sets the (estimated) number of samples lost so far.
func (r *RxStats) SetDropped(n uint64) {
	r.mu.Lock()
	r.dropped, r.hasDropped = n, true
	r.mu.Unlock()
}

// AddSignal records the signal power (linear, 0..1) of one valid message.
func (r *RxStats) AddSignal(pow float64) {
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

// SignalOver returns mean/peak power and strong fraction over the last
// secs seconds.
func (r *RxStats) SignalOver(secs int64) (mean, peak, strongFrac float64, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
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

// RxInfo is the shared part of a module's "receiver" JSON object; modules
// embed it in their ReceiverInfo. Nil = not applicable.
type RxInfo struct {
	Source         string   `json:"source"`
	DeviceIndex    *int     `json:"device_index,omitempty"`
	Tuner          string   `json:"tuner,omitempty"`
	CenterHz       int64    `json:"center_hz,omitempty"`
	SampleRate     int64    `json:"sample_rate,omitempty"`
	GainDB         *float64 `json:"gain_db"` // null = automatic / unknown
	PPM            *int     `json:"ppm,omitempty"`
	UptimeS        float64  `json:"uptime_s"`
	SignalDBFS     *float64 `json:"signal_dbfs"` // mean of decoded msgs, last 60 s
	PeakDBFS       *float64 `json:"peak_dbfs"`   // strongest msg, last 60 s
	StrongPct      *float64 `json:"strong_pct"`  // % msgs > -3 dBFS, last 60 s
	SamplesDropped *uint64  `json:"samples_dropped,omitempty"`
}

// Info snapshots the shared receiver fields.
func (r *RxStats) Info(running bool) RxInfo {
	mean, peak, sf, ok := r.SignalOver(60)
	r.mu.Lock()
	defer r.mu.Unlock()
	ri := RxInfo{Source: r.source, DeviceIndex: r.device, Tuner: r.tuner,
		CenterHz: r.centerHz, SampleRate: r.sampleRate, GainDB: r.gainDB, PPM: r.ppm}
	if running && !r.started.IsZero() {
		ri.UptimeS = Round1(time.Since(r.started).Seconds())
	}
	if ok {
		ri.SignalDBFS, ri.PeakDBFS = DBFSPtr(mean), DBFSPtr(peak)
		v := Round1(sf * 100)
		ri.StrongPct = &v
	}
	if r.hasDropped {
		d := r.dropped
		ri.SamplesDropped = &d
	}
	return ri
}

// DBFS converts a linear power (relative to full scale) to dBFS, rounded
// to 0.1 dB with a -90 dBFS floor.
func DBFS(pow float64) float64 {
	if pow <= 1e-9 {
		return -90
	}
	return Round1(10 * math.Log10(pow))
}

func DBFSPtr(pow float64) *float64 {
	v := DBFS(pow)
	return &v
}

// Round1 rounds to one decimal.
func Round1(v float64) float64 { return math.Round(v*10) / 10 }

// RateCounter tracks events/second over a sliding window of 1 s buckets.
type RateCounter struct {
	mu      sync.Mutex
	buckets [10]int
	sec     int64
}

func (r *RateCounter) roll(now int64) {
	if r.sec == 0 {
		r.sec = now
	}
	for r.sec < now {
		r.sec++
		r.buckets[r.sec%10] = 0
	}
}

func (r *RateCounter) Add() {
	now := time.Now().Unix()
	r.mu.Lock()
	r.roll(now)
	r.buckets[now%10]++
	r.mu.Unlock()
}

// Rate is the mean rate over the last 5 complete seconds.
func (r *RateCounter) Rate() float64 {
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

// HistPoint is one stats history bucket. Count is the module's object
// count (aircraft, vessels); modules map it to their JSON shape.
type HistPoint struct {
	T          int64 // unix ms, bucket start
	Rate       float64
	Count      int
	WithPos    int
	SignalDBFS *float64
	NoiseDBFS  *float64
	MaxRangeNM *float64
}

// History keeps 10 s buckets for 5 minutes and 1 min buckets for an hour.
type History struct {
	mu     sync.Mutex
	fine   [30]HistPoint
	nFine  int
	min    [60]HistPoint
	nMin   int
	acc    []HistPoint // fine points of the current minute
	accMin int64
}

// Add appends a 10 s point.
func (h *History) Add(p HistPoint) {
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
		out.Count = max(out.Count, p.Count)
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
	out.Rate = Round1(out.Rate / float64(len(ps)))
	if ns > 0 {
		v := Round1(sig / float64(ns))
		out.SignalDBFS = &v
	}
	if nn > 0 {
		v := Round1(noise / float64(nn))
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

// Minutes returns completed 1-minute buckets plus the partial current one.
func (h *History) Minutes() []HistPoint {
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

// TenSec returns the 10 s buckets of the last 5 minutes.
func (h *History) TenSec() []HistPoint {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ring(h.fine[:], h.nFine)
}
