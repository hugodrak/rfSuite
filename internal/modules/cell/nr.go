package cell

// 5G NR SS/PBCH block sequences (38.211 7.4.2). The PSS and SSS occupy
// SSB subcarriers 56..182; SS_REF is SSB subcarrier 120, so sequence index
// n maps to the offset n-64 (-64..+62) from SS_REF. With 15 kHz SCS this
// fits a 128-point FFT at 1.92 MS/s exactly.

const (
	nrSeqLen   = 127
	nrSSSDelay = 2 * (nFFT + cpNormal) // PSS (symbol l) to SSS (symbol l+2): 274 samples
	nrPeriod   = 2 * frameLen          // assumed SSB burst periodicity: 20 ms
)

func nrOffset(n int) int { return n - 64 }

func nrMseq(taps []int, init [7]uint8) [127]uint8 {
	var x [127 + 7]uint8
	copy(x[:7], init[:])
	for i := 0; i+7 < len(x); i++ {
		var v uint8
		for _, t := range taps {
			v ^= x[i+t]
		}
		x[i+7] = v
	}
	var out [127]uint8
	copy(out[:], x[:127])
	return out
}

var (
	// x(i+7) = x(i+4) + x(i); [x6..x0] = 1110110
	nrPSSx = nrMseq([]int{4, 0}, [7]uint8{0, 1, 1, 0, 1, 1, 1})
	// x0(i+7) = x0(i+4) + x0(i); x1(i+7) = x1(i+1) + x1(i); [x6..x0] = 0000001
	nrSSSx0 = nrMseq([]int{4, 0}, [7]uint8{1, 0, 0, 0, 0, 0, 0})
	nrSSSx1 = nrMseq([]int{1, 0}, [7]uint8{1, 0, 0, 0, 0, 0, 0})
)

func nrPSS(nid2 int) [127]float32 {
	var d [127]float32
	for n := range 127 {
		d[n] = 1 - 2*float32(nrPSSx[(n+43*nid2)%127])
	}
	return d
}

func nrSSS(nid1, nid2 int) [127]float32 {
	m0 := 15*(nid1/112) + 5*nid2
	m1 := nid1 % 112
	var d [127]float32
	for n := range 127 {
		d[n] = (1 - 2*float32(nrSSSx0[(n+m0)%127])) * (1 - 2*float32(nrSSSx1[(n+m1)%127]))
	}
	return d
}
