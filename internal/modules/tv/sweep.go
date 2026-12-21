package tv

import (
	"math"
	"slices"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// Band sweep: the tuner steps through 470-694 MHz in 1.9 MHz windows
// (the flat part of a 2.29 MS/s capture), each window's averaged 512-bin
// PSD is placed on a 50 kHz grid, and every 8 MHz channel is rated by its
// power, its flatness (DVB-T/T2 spectra are flat over 7.61 MHz) and how
// much of it sits above the band's noise floor.

const (
	gridHz      = 50_000
	bandLo      = 470_000_000
	bandHi      = 694_000_000
	sweepStep   = 1_900_000
	sweepHalf   = 950_000
	sweepN      = 1 << 15
	psdN        = 512
	occupiedDB  = 6.0 // channel median above the floor
	occupiedPct = 0.7 // fraction of the channel above floor+3 dB
)

var gridN = (bandHi - bandLo) / gridHz

func sweepCenters() []int64 {
	var c []int64
	for f := int64(bandLo + sweepHalf); f-sweepHalf < bandHi; f += sweepStep {
		c = append(c, f)
	}
	return c
}

// psd returns the averaged power spectrum of x (DC centred, linear,
// fraction of full scale per bin) with the DC spike patched.
func psd(x []complex64) []float64 {
	f := dsp.NewCFFT(psdN)
	win := dsp.Hann(psdN)
	var w2 float64
	for _, w := range win {
		w2 += float64(w) * float64(w)
	}
	acc := make([]float64, psdN)
	buf := make([]complex64, psdN)
	frames := 0
	for s := 0; s+psdN <= len(x); s += psdN / 2 {
		for i, w := range win {
			buf[i] = x[s+i] * complex(w, 0)
		}
		f.Forward(buf)
		for i, v := range buf {
			acc[i] += float64(dsp.Abs2(v))
		}
		frames++
	}
	out := make([]float64, psdN)
	if frames == 0 {
		return out
	}
	norm := 1 / (float64(frames) * w2 * psdN)
	h := psdN / 2
	for i, v := range acc {
		out[(i+h)%psdN] = v * norm
	}
	ref := (out[h-5] + out[h-4] + out[h+4] + out[h+5]) / 4
	for d := -3; d <= 3; d++ {
		out[h+d] = ref
	}
	return out
}

// accumulate places a window PSD (tuned to center) onto the grid
// (linear power per grid cell; scale corrects for gain changes).
func accumulate(grid, cnt []float64, center int64, p []float64, scale float64) {
	binHz := fs / psdN
	for i, v := range p {
		off := (float64(i) - psdN/2) * binHz
		if math.Abs(off) > sweepHalf {
			continue
		}
		g := int((float64(center) + off - bandLo) / gridHz)
		if g < 0 || g >= len(grid) {
			continue
		}
		grid[g] += v * scale * gridHz / binHz
		cnt[g]++
	}
}

// ChanScan is one channel's rating from the sweep.
type ChanScan struct {
	Channel   int     `json:"channel"`
	CenterHz  int64   `json:"center_hz"`
	PowerDBFS float64 `json:"power_dbfs"` // integrated over 7.61 MHz
	CNDB      float64 `json:"cn_db"`      // median PSD above the floor
	FlatDB    float64 `json:"flat_db"`    // std dev of the in-channel PSD
	BWHz      int64   `json:"bw_hz"`      // width above half the C/N (dB)
	Occupied  bool    `json:"occupied"`
}

// rateChannels rates channels FirstCh..LastCh from the grid (dB per cell).
func rateChannels(db []float64) ([]ChanScan, float64) {
	v := slices.Clone(db)
	slices.Sort(v)
	floor := v[len(v)/10]
	var out []ChanScan
	for ch := FirstCh; ch <= LastCh; ch++ {
		c := ChannelHz(ch)
		lo := int((c - occBW/2 - bandLo) / gridHz)
		hi := int((c + occBW/2 - bandLo) / gridHz)
		lo, hi = max(lo+1, 0), min(hi-1, len(db)-1)
		var in []float64
		var lin float64
		above := 0
		for g := lo; g <= hi; g++ {
			in = append(in, db[g])
			lin += math.Pow(10, db[g]/10)
			if db[g] > floor+3 {
				above++
			}
		}
		if len(in) == 0 {
			continue
		}
		s := slices.Clone(in)
		slices.Sort(s)
		med := s[len(s)/2]
		var mean, sd float64
		for _, x := range in {
			mean += x
		}
		mean /= float64(len(in))
		for _, x := range in {
			sd += (x - mean) * (x - mean)
		}
		sd = math.Sqrt(sd / float64(len(in)))
		// occupied width: contiguous run around the centre above floor + C/N/2
		thr := floor + (med-floor)/2
		mid := int((c - bandLo) / gridHz)
		a, b := mid, mid
		for a > 0 && db[a-1] > thr && mid-a < 90 {
			a--
		}
		for b < len(db)-1 && db[b+1] > thr && b-mid < 90 {
			b++
		}
		cs := ChanScan{Channel: ch, CenterHz: c, PowerDBFS: r1v(dsp.DB10(lin)), CNDB: r1v(med - floor), FlatDB: r1v(sd),
			BWHz: int64(b-a+1) * gridHz}
		cs.Occupied = med-floor >= occupiedDB && float64(above) >= occupiedPct*float64(len(in))
		out = append(out, cs)
	}
	return out, floor
}

func r1v(v float64) float64 { return math.Round(v*10) / 10 }
