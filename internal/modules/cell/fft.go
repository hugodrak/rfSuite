package cell

import "math"

// cfft is an in-place radix-2 complex64 FFT of fixed size. The forward
// transform is unscaled (X[k] = Σ x[n]·e^{-j2πkn/N}); inverse is the
// unscaled conjugate transform.
type cfft struct {
	n   int
	rev []int32
	tw  []complex64 // e^{-j2πk/N}, k < N/2
}

func newCFFT(n int) *cfft {
	if n < 2 || n&(n-1) != 0 {
		panic("cfft: size must be a power of two")
	}
	f := &cfft{n: n, rev: make([]int32, n), tw: make([]complex64, n/2)}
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

func (f *cfft) forward(x []complex64) {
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

// inverse computes the unscaled inverse transform in place.
func (f *cfft) inverse(x []complex64) {
	x = x[:f.n]
	for i, v := range x {
		x[i] = complex(real(v), -imag(v))
	}
	f.forward(x)
	for i, v := range x {
		x[i] = complex(real(v), -imag(v))
	}
}

func conj(v complex64) complex64 { return complex(real(v), -imag(v)) }

func abs2(v complex64) float32 { return real(v)*real(v) + imag(v)*imag(v) }

func cis(ph float64) complex64 { return complex(float32(math.Cos(ph)), float32(math.Sin(ph))) }

func phase(v complex128) float64 { return math.Atan2(imag(v), real(v)) }

func c128(v complex64) complex128 { return complex(float64(real(v)), float64(imag(v))) }
