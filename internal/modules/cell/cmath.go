package cell

import "math"

// small complex64 helpers for the LTE/NR PHY

func conj(v complex64) complex64 { return complex(real(v), -imag(v)) }

func abs2(v complex64) float32 { return real(v)*real(v) + imag(v)*imag(v) }

func cis(ph float64) complex64 { return complex(float32(math.Cos(ph)), float32(math.Sin(ph))) }

func phase(v complex128) float64 { return math.Atan2(imag(v), real(v)) }

func c128(v complex64) complex128 { return complex(float64(real(v)), float64(imag(v))) }
