package atc

import "math"

// Squelch: per-channel carrier level (dBFS, channel power) compared with
// an automatically tracked noise floor, or a manual threshold.
//
//   - auto:   open at noise + autoOpenDB, stay open above noise + autoCloseDB
//   - manual: open at the threshold, stay open above threshold - hystDB
//
// The squelch opens after openBlocks consecutive blocks above the open
// threshold and closes hang after the level last dropped below the close
// threshold. The noise floor falls quickly, rises slowly while the level
// sits near it and very slowly while a signal is present; it is capped at
// the wideband (spectrum) noise floor + capDB so a continuous carrier
// (ATIS) can't be learned as noise.
const (
	autoOpenDB  = 9.0
	autoCloseDB = 6.0
	hystDB      = 3.0
	hangMS      = 1500
	openBlocks  = 2
	capDB       = 8.0
	minTxMS     = 150 // shorter openings are not logged
)

type squelch struct {
	noise    float64 // dB
	init     bool
	open     bool
	above    int   // consecutive blocks above the open threshold
	since    int64 // ms, open time
	last     int64 // ms, last block above the close threshold
	peak     float64
	manual   *float64 // absolute open threshold (dBFS) or nil = auto
	level    float64
	hasLevel bool
	// holdUntil (ms): after a gain change, only the level is tracked until
	// the new gain reaches the data (no noise update, no opening)
	holdUntil int64
	reseed    bool    // re-learn the noise floor when the hold ends
	shift     float64 // gain change (dB) applied to an open channel's floor
}

// thresholds returns the open and close thresholds (dBFS).
func (s *squelch) thresholds() (open, close float64) {
	if s.manual != nil {
		return *s.manual, *s.manual - hystDB
	}
	return s.noise + autoOpenDB, s.noise + autoCloseDB
}

// step feeds one block level (dBFS) of dt seconds at time t (ms). cap is
// the wideband noise floor for this channel's bandwidth (NaN = unknown).
// It returns whether the squelch opened or closed in this block.
func (s *squelch) step(level, cap, dt float64, t int64) (opened, closed bool) {
	s.level, s.hasLevel = level, true
	if t < s.holdUntil {
		if s.open && level >= s.noise+autoCloseDB {
			s.last = t
		}
		return false, false
	}
	if s.reseed {
		// noise doesn't scale 1:1 with gain (the ADC quantisation floor
		// dominates at low gain): re-learn it, unless a signal is present
		if s.open {
			s.noise += s.shift
		} else {
			s.noise = level
		}
		s.reseed, s.shift = false, 0
	}
	switch {
	case !s.init:
		s.noise, s.init = level, true
	case level < s.noise:
		s.noise += (level - s.noise) * (1 - math.Exp(-dt/0.4))
	case level < s.noise+4:
		s.noise += (level - s.noise) * (1 - math.Exp(-dt/4))
	default:
		s.noise += (level - s.noise) * (1 - math.Exp(-dt/120))
	}
	if !math.IsNaN(cap) && s.noise > cap+capDB {
		s.noise = cap + capDB
	}
	op, cl := s.thresholds()
	if !s.open {
		if level >= op {
			s.above++
		} else {
			s.above = 0
		}
		if s.above >= openBlocks {
			s.open, s.since, s.last, s.peak = true, t-int64(dt*1000*float64(openBlocks-1)), t, level
			return true, false
		}
		return false, false
	}
	if level > s.peak {
		s.peak = level
	}
	if level >= cl {
		s.last = t
	} else if t-s.last > hangMS {
		s.open, s.above = false, 0
		return false, true
	}
	return false, false
}

// forceClose closes an open squelch (channel leaves the window, stop).
func (s *squelch) forceClose() bool {
	if !s.open {
		return false
	}
	s.open, s.above = false, 0
	return true
}
