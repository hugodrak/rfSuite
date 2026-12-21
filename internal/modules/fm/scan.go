package fm

import (
	"github.com/hugodrak/rfSuite/internal/dsp"
	"math"
	"slices"
)

// Band scan helpers: measure channel power on the 100 kHz grid from
// wideband FFTs, estimate the noise floor and pick carriers.

const (
	BandMinHz = 87_500_000
	BandMaxHz = 108_000_000
	gridHz    = 100_000
	// ScanRate is the sample rate used while sweeping.
	ScanRate = 2_400_000
	// usable part of a sweep window, as offsets from the tuner centre
	scanOffMin  = 150_000
	scanOffMax  = 950_000
	scanStep    = scanOffMax - scanOffMin
	scanFFTN    = 2048
	scanChanBW  = 160_000 // integrate ±80 kHz around a grid point
	scanFrames  = 24
	scanThreshD = 12.0 // dB above the noise floor (per 160 kHz)
)

// scanPoint is the measured channel power at one grid frequency.
type scanPoint struct {
	FreqHz int64
	Pow    float64 // linear, normalised (full scale tone = 1)
}

func (p scanPoint) DB() float64 { return dsp.DB10(p.Pow) }

// sweepCenters returns the tuner centres covering the band.
func sweepCenters() []int64 {
	var out []int64
	for c := int64(BandMinHz - scanOffMin - 50_000); c+scanOffMin <= BandMaxHz; c += scanStep {
		out = append(out, c)
	}
	return out
}

// measureWindow computes the averaged spectrum of a capture (u8 IQ at
// rate) and returns the grid points inside the usable window plus the
// per-bin powers (for the noise estimate).
func measureWindow(iq []byte, center int64, rate int, f *dsp.FFT, win, re, im []float32) (pts []scanPoint, bins []float64) {
	n := scanFFTN
	acc := make([]float64, n)
	frames := 0
	total := len(iq) / 2
	hop := max(n, (total-n)/scanFrames)
	for pos := 0; pos+n <= total && frames < scanFrames; pos += hop {
		dsp.PowerSpectrum(f, win, iq[2*pos:2*(pos+n)], re, im)
		for i := range acc {
			acc[i] += float64(re[i])
		}
		frames++
	}
	if frames == 0 {
		return nil, nil
	}
	var ws float64
	for _, w := range win {
		ws += float64(w)
	}
	norm := 1 / (float64(frames) * ws * ws)
	binHz := float64(rate) / float64(n)
	at := func(off float64) int { // bin index for a frequency offset
		k := int(math.Round(off / binHz))
		return ((k % n) + n) % n
	}
	half := int(scanChanBW / 2 / binHz)
	for f := (center + scanOffMin + gridHz - 1) / gridHz * gridHz; f < center+scanOffMax; f += gridHz {
		if f < BandMinHz || f > BandMaxHz {
			continue
		}
		off := float64(f - center)
		var p float64
		for k := -half; k <= half; k++ {
			p += acc[at(off+float64(k)*binHz)]
		}
		pts = append(pts, scanPoint{FreqHz: f, Pow: p * norm / 1.5}) // Hann ENBW 1.5 bins
	}
	for off := float64(scanOffMin); off < scanOffMax; off += binHz {
		bins = append(bins, acc[at(off)]*norm)
	}
	return pts, bins
}

// noiseFloorChan converts per-bin powers to a noise power in the scan
// channel bandwidth (20th percentile, robust to many stations).
func noiseFloorChan(bins []float64, rate int) float64 {
	if len(bins) == 0 {
		return 1e-12
	}
	v := slices.Clone(bins)
	slices.Sort(v)
	perBin := v[len(v)/5]
	binHz := float64(rate) / scanFFTN
	return perBin / 1.5 * (scanChanBW / binHz)
}

// findPeaks returns grid points that are local maxima (vs. their ±100 kHz
// neighbours) and at least threshDB above noise (linear channel power).
func findPeaks(pts []scanPoint, noise, threshDB float64) []scanPoint {
	slices.SortFunc(pts, func(a, b scanPoint) int { return int(a.FreqHz - b.FreqHz) })
	byF := make(map[int64]float64, len(pts))
	for _, p := range pts {
		byF[p.FreqHz] = math.Max(byF[p.FreqHz], p.Pow)
	}
	thr := noise * math.Pow(10, threshDB/10)
	var out []scanPoint
	for _, p := range pts {
		if p.Pow < thr || (len(out) > 0 && out[len(out)-1].FreqHz == p.FreqHz) {
			continue
		}
		lo, okl := byF[p.FreqHz-gridHz]
		hi, okh := byF[p.FreqHz+gridHz]
		if okl && lo > p.Pow || okh && hi >= p.Pow {
			continue
		}
		out = append(out, p)
	}
	return out
}

// clampFreq clamps to the band and snaps to the 50 kHz raster.
func clampFreq(f int64) int64 {
	f = (f + 25_000) / 50_000 * 50_000
	return max(BandMinHz, min(BandMaxHz, f))
}
