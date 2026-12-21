package dsp

import "math"

// CFFT is an in-place radix-2 complex64 FFT of fixed size. The forward
// transform is unscaled (X[k] = Σ x[n]·e^{-j2πkn/N}); the inverse is the
// unscaled conjugate transform. Used by the LTE/NR cell search and sim;
// FFT (split re/im float32) serves the spectrum displays.
type CFFT struct {
	n   int
	rev []int32
	tw  []complex64 // e^{-j2πk/N}, k < N/2
}

// NewCFFT returns a CFFT of size n (a power of two).
func NewCFFT(n int) *CFFT {
	if n < 2 || n&(n-1) != 0 {
		panic("dsp.CFFT: size must be a power of two")
	}
	f := &CFFT{n: n, rev: make([]int32, n), tw: make([]complex64, n/2)}
	bits := 0
	for 1<<bits < n {
		bits++
	}
	for i := range n {
		r := 0
		for b := range bits {
			if i&(1<<b) != 0 {
				r |= 1 << (bits - 1 - b)
			}
		}
		f.rev[i] = int32(r)
	}
	for k := range n / 2 {
		a := -2 * math.Pi * float64(k) / float64(n)
		f.tw[k] = complex(float32(math.Cos(a)), float32(math.Sin(a)))
	}
	return f
}

// N returns the transform size.
func (f *CFFT) N() int { return f.n }

// Forward computes the unscaled forward transform in place.
func (f *CFFT) Forward(x []complex64) {
	n := f.n
	x = x[:n]
	for i, r := range f.rev {
		if int32(i) < r {
			x[i], x[r] = x[r], x[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		half, step := size/2, n/size
		for start := 0; start < n; start += size {
			for k := range half {
				w := f.tw[k*step]
				i, j := start+k, start+k+half
				t := x[j] * w
				x[j] = x[i] - t
				x[i] += t
			}
		}
	}
}

// Inverse computes the unscaled inverse transform in place.
func (f *CFFT) Inverse(x []complex64) {
	x = x[:f.n]
	for i, v := range x {
		x[i] = complex(real(v), -imag(v))
	}
	f.Forward(x)
	for i, v := range x {
		x[i] = complex(real(v), -imag(v))
	}
}
