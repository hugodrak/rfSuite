package atc

import (
	"fmt"
	"math"
)

// Airband channel grid.
//
// Europe uses 25 kHz and 8.33 kHz channel spacing side by side. An 8.33
// kHz channel is identified by a "channel name" that looks like a
// frequency but is not one: every 25 kHz block B (B = n × 25 kHz) holds
//
//	name B+0     -> 25 kHz channel,   carrier B
//	name B+5     -> 8.33 kHz channel, carrier B
//	name B+10    -> 8.33 kHz channel, carrier B + 8.333 kHz
//	name B+15    -> 8.33 kHz channel, carrier B + 16.667 kHz
//	name B+20    -> invalid
//
// e.g. 118.505 -> 118.500000 MHz, 118.510 -> 118.508333 MHz,
// 118.515 -> 118.516667 MHz, 118.525 -> 118.525 MHz (25 kHz).
// The 8.33 naming only applies in the VHF COM band (117.975–137 MHz).

const (
	vhfLo      = 108_000_000
	vhfHi      = 137_000_000
	comLo      = 117_975_000
	uhfLo      = 225_000_000
	uhfHi      = 400_000_000
	block      = 25_000
	sub833     = 25_000.0 / 3
	Spacing833 = 8.33
	Spacing25  = 25.0
)

// Chan is a resolved channel: the true carrier and its spacing.
type Chan struct {
	FreqHz     int64
	SpacingKHz float64
}

// Label is the channel designator: the 8.33 channel name or, for 25 kHz
// channels, the frequency (MHz, 3 decimals).
func (c Chan) Label() string {
	if c.SpacingKHz == Spacing833 {
		if n, ok := Name833(c.FreqHz); ok {
			return fmt.Sprintf("%.3f", float64(n)/1e6)
		}
	}
	return fmt.Sprintf("%.3f", float64(c.FreqHz)/1e6)
}

// HalfBW is the channel filter half bandwidth (Hz).
func (c Chan) HalfBW() float64 {
	if c.SpacingKHz == Spacing833 {
		return 3500
	}
	return 7500
}

func inCOM(hz int64) bool { return hz >= comLo && hz <= vhfHi }

// Name833 returns the 8.33 channel name (in Hz, e.g. 118505000) of a carrier
// on the 8.33 grid.
func Name833(carrier int64) (int64, bool) {
	if !inCOM(carrier) {
		return 0, false
	}
	b := carrier / block * block
	k := int(math.Round(float64(carrier-b) / sub833))
	if k == 3 {
		b, k = b+block, 0
	}
	if math.Abs(float64(carrier-b)-float64(k)*sub833) > 1 {
		return 0, false
	}
	return b + int64(5000*(k+1)), true
}

// Carrier833 maps an 8.33 channel name (Hz) to its carrier, ok=false if
// name is not a valid 8.33 name (B+5, B+10, B+15 kHz).
func Carrier833(name int64) (int64, bool) {
	if !inCOM(name) || name%5000 != 0 {
		return 0, false
	}
	b := name / block * block
	k := (name - b) / 5000
	if k < 1 || k > 3 {
		return 0, false
	}
	return b + int64(math.Round(float64(k-1)*sub833)), true
}

// Resolve interprets a user-entered frequency (Hz): an 8.33 channel name,
// a 25 kHz grid frequency or a true 8.33 carrier (snapped to the grid).
// prefer is the spacing to use for 25 kHz grid points (0 = 25 kHz).
// ok=false outside 108–137 and 225–400 MHz.
func Resolve(hz float64, prefer float64) (Chan, bool) {
	f := int64(math.Round(hz))
	switch {
	case f >= vhfLo && f <= vhfHi:
	case f >= uhfLo && f <= uhfHi:
		return Chan{FreqHz: int64(math.Round(hz/block)) * block, SpacingKHz: Spacing25}, true
	default:
		return Chan{}, false
	}
	if !inCOM(f) {
		return Chan{FreqHz: int64(math.Round(hz/block)) * block, SpacingKHz: Spacing25}, true
	}
	if c, ok := Carrier833(f); ok {
		return Chan{FreqHz: c, SpacingKHz: Spacing833}, true
	}
	// snap to the nearest 8.33 grid carrier (multiples of 25/3 kHz)
	k := math.Round(hz / sub833)
	c := int64(math.Round(k * sub833))
	if int64(k)%3 == 0 {
		sp := Spacing25
		if prefer == Spacing833 {
			sp = Spacing833
		}
		return Chan{FreqHz: c, SpacingKHz: sp}, true
	}
	return Chan{FreqHz: c, SpacingKHz: Spacing833}, true
}

// Clamp limits a frequency to the airband (108–137 MHz or 225–400 MHz).
func Clamp(hz float64) float64 {
	switch {
	case hz < vhfLo:
		return vhfLo
	case hz > vhfHi && hz < (vhfHi+uhfLo)/2:
		return vhfHi
	case hz >= (vhfHi+uhfLo)/2 && hz < uhfLo:
		return uhfLo
	case hz > uhfHi:
		return uhfHi
	}
	return hz
}
