package dsp

import "math"

// Complex64 helpers shared by the OFDM receivers (cell, tv).

func Conj(v complex64) complex64 { return complex(real(v), -imag(v)) }

func Abs2(v complex64) float32 { return real(v)*real(v) + imag(v)*imag(v) }

// Cis returns e^{j·ph}.
func Cis(ph float64) complex64 { return complex(float32(math.Cos(ph)), float32(math.Sin(ph))) }

func Phase(v complex128) float64 { return math.Atan2(imag(v), real(v)) }

func C128(v complex64) complex128 { return complex(float64(real(v)), float64(imag(v))) }

// IQToComplex converts u8 IQ to complex64 (full scale ±1) with the mean
// (DC) removed and returns the clipped fraction and the mean power.
func IQToComplex(b []byte, out []complex64) (clip, pow float64) {
	n := len(b) / 2
	out = out[:n]
	var sr, si float64
	nclip := 0
	for i := range n {
		bi, bq := b[2*i], b[2*i+1]
		if bi == 0 || bi == 255 || bq == 0 || bq == 255 {
			nclip++
		}
		v := complex(U8LUT[bi], U8LUT[bq])
		out[i] = v
		sr += float64(real(v))
		si += float64(imag(v))
	}
	if n == 0 {
		return 0, 0
	}
	dc := complex(float32(sr/float64(n)), float32(si/float64(n)))
	var p float64
	for i := range out {
		out[i] -= dc
		p += float64(Abs2(out[i]))
	}
	return float64(nclip) / float64(n), p / float64(n)
}

// Mix multiplies x by e^{j2π·hz·n/fs} in place.
func Mix(x []complex64, hz, fs float64) {
	if hz == 0 {
		return
	}
	w := 2 * math.Pi * hz / fs
	step := complex(math.Cos(w), math.Sin(w))
	var rot complex128
	for i := range x {
		if i&1023 == 0 { // restart the recurrence (no drift)
			ph := w * float64(i)
			rot = complex(math.Cos(ph), math.Sin(ph))
		}
		x[i] = complex64(C128(x[i]) * rot)
		rot *= step
	}
}
