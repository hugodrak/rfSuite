package atc

import (
	"math"
	"sort"
)

// Tuner window planning: which centre frequency covers which channels.

const singleOffset = 200_000 // single mode: tuner centre sits this far below the channel

// usableHalf is the half-width of the usable window at a sample rate.
func usableHalf(rate int) float64 { return usableFrac * float64(rate) }

// fits reports whether channel c is decodable with the tuner at center.
func fits(c Chan, center int64, rate int, guard float64) bool {
	d := math.Abs(float64(c.FreqHz - center))
	return d+c.HalfBW() <= usableHalf(rate) && d >= guard
}

// window is one tuner position and the channels (indices) it decodes.
type window struct {
	Center int64
	Idx    []int
}

// bestWindow picks the centre covering as many of chs as possible. Among
// equally good windows the lowest is chosen; the centre is placed in the
// middle of the covered span, nudged off DC (preferring 50 kHz clearance,
// at least dcGuard).
func bestWindow(chs []Chan, rate int) window {
	if len(chs) == 0 {
		return window{}
	}
	order := make([]int, len(chs))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return chs[order[a]].FreqHz < chs[order[b]].FreqHz })
	span := 2 * usableHalf(rate)
	lo := func(i int) float64 { c := chs[order[i]]; return float64(c.FreqHz) - c.HalfBW() }
	hi := func(i int) float64 { c := chs[order[i]]; return float64(c.FreqHz) + c.HalfBW() }
	bi, bj := 0, 1
	j := 0
	for i := range order {
		if j < i {
			j = i
		}
		for j < len(order) && hi(j)-lo(i) <= span {
			j++
		}
		if j-i > bj-bi {
			bi, bj = i, j
		}
	}
	sub := make([]int, 0, bj-bi)
	maxHi := lo(bi)
	for k := bi; k < bj; k++ {
		sub = append(sub, order[k])
		maxHi = math.Max(maxHi, hi(k))
	}
	mid := (lo(bi) + maxHi) / 2
	return window{Center: placeCenter(chs, sub, mid, rate), Idx: sub}
}

// placeCenter nudges mid so all sub channels fit and none sits near DC.
func placeCenter(chs []Chan, sub []int, mid float64, rate int) int64 {
	ok := func(c int64, guard float64) bool {
		for _, i := range sub {
			if !fits(chs[i], c, rate, guard) {
				return false
			}
		}
		return true
	}
	base := int64(math.Round(mid/1000)) * 1000
	for _, guard := range []float64{50_000, dcGuard} {
		for d := int64(0); d <= int64(usableHalf(rate)); d += 1000 {
			if ok(base+d, guard) {
				return base + d
			}
			if d > 0 && ok(base-d, guard) {
				return base - d
			}
		}
	}
	return base
}

// scanWindows covers all channels with as few windows as possible
// (greedy from the lowest frequency).
func scanWindows(chs []Chan, rate int) []window {
	order := make([]int, len(chs))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return chs[order[a]].FreqHz < chs[order[b]].FreqHz })
	span := 2 * usableHalf(rate)
	var out []window
	for k := 0; k < len(order); {
		first := chs[order[k]]
		lo := float64(first.FreqHz) - first.HalfBW()
		var sub []int
		hi := lo
		for k < len(order) {
			c := chs[order[k]]
			if float64(c.FreqHz)+c.HalfBW()-lo > span {
				break
			}
			sub = append(sub, order[k])
			hi = math.Max(hi, float64(c.FreqHz)+c.HalfBW())
			k++
		}
		center := placeCenter(chs, sub, (lo+hi)/2, rate)
		// placement may fail to fit a dense set around DC: keep only fitting
		var fit []int
		for _, i := range sub {
			if fits(chs[i], center, rate, 0) {
				fit = append(fit, i)
			}
		}
		out = append(out, window{Center: center, Idx: fit})
	}
	return out
}
