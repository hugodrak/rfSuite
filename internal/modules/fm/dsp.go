package fm

import "math"

// deemph is a single-pole de-emphasis filter (tau seconds) at rate fs.
type deemph struct {
	a, y float32
}

func newDeemph(tauSec, fs float64) deemph {
	if tauSec <= 0 {
		return deemph{a: 0}
	}
	return deemph{a: float32(math.Exp(-1 / (fs * tauSec)))}
}

func (d *deemph) step(x float32) float32 {
	d.y = x + d.a*(d.y-x) // y = (1-a)x + a*y
	return d.y
}
