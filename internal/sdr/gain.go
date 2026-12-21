package sdr

import (
	"math"
	"strconv"
	"strings"
)

// Gain settings of the rtl_tcp modules are "auto" (module auto-range),
// "max" or a dB value, resolved against the tuner's gain steps (tenths of
// dB).

// NormGain normalises a config gain to "auto", "max" or a dB value clamped
// to 0..60; ok is false (and "auto" returned) for unparsable input.
func NormGain(g string) (string, bool) {
	g = strings.ToLower(strings.TrimSpace(g))
	switch g {
	case "", "auto", "agc":
		return "auto", true
	case "max":
		return "max", true
	}
	if v, err := strconv.ParseFloat(strings.TrimSuffix(g, "db"), 64); err == nil && !math.IsNaN(v) {
		return strconv.FormatFloat(math.Max(0, math.Min(60, v)), 'f', -1, 64), true
	}
	return "auto", false
}

// NearestGain returns the index of the gain step closest to tenths.
func NearestGain(gains []int, tenths int) int {
	best := 0
	for i, g := range gains {
		if absInt(g-tenths) < absInt(gains[best]-tenths) {
			best = i
		}
	}
	return best
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// GainTenths resolves a normalised gain setting to a tuner step; autoIdx
// is the auto-range position used for "auto".
func GainTenths(set string, gains []int, autoIdx int) (int, bool) {
	if len(gains) == 0 {
		return 0, false
	}
	switch set {
	case "auto":
		return gains[min(autoIdx, len(gains)-1)], true
	case "max":
		return gains[len(gains)-1], true
	}
	v, err := strconv.ParseFloat(set, 64)
	if err != nil {
		return 0, false
	}
	return gains[NearestGain(gains, int(math.Round(v*10)))], true
}
