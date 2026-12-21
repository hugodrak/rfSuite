package adsb

import (
	"bytes"
	"math"
	"math/rand/v2"
	"testing"
)

// iqSynth renders Mode S frames into 8-bit unsigned IQ at 2.4 MS/s.
type iqSynth struct {
	rng   *rand.Rand
	noise float64 // noise std-dev in IQ units (of 128)
	buf   []byte
}

// gap appends n samples of noise.
func (s *iqSynth) gap(n int) {
	for i := 0; i < n; i++ {
		s.push(0, 0)
	}
}

func (s *iqSynth) push(ampI, ampQ float64) {
	i := 127.4 + ampI*128 + s.rng.NormFloat64()*s.noise
	q := 127.4 + ampQ*128 + s.rng.NormFloat64()*s.noise
	s.buf = append(s.buf, byte(min(max(math.Round(i), 0), 255)), byte(min(max(math.Round(q), 0), 255)))
}

// frame appends one frame with amplitude amp (0..1 of full scale) shifted by
// frac (0..1) of a sample.
func (s *iqSynth) frame(msg []byte, amp, frac float64) {
	const os = 10 // 24 MHz oversampling: 0.5 us = 12 hi-res samples
	nbits := len(msg) * 8
	hi := make([]float64, (8+nbits+2)*24+os*2)
	pulse := func(startHalf int) {
		for k := 0; k < 12; k++ {
			hi[int(frac*os)+startHalf*12+k] = 1
		}
	}
	for _, h := range []int{0, 2, 7, 9} {
		pulse(h)
	}
	for i := 0; i < nbits; i++ {
		bit := msg[i/8] >> (7 - i%8) & 1
		h := 16 + 2*i
		if bit == 0 {
			h++
		}
		pulse(h)
	}
	ph := s.rng.Float64() * 2 * math.Pi
	for k := 0; k+os <= len(hi); k += os {
		var a float64
		for _, v := range hi[k : k+os] {
			a += v
		}
		a = a / os * amp
		s.push(a*math.Cos(ph), a*math.Sin(ph))
	}
}

func testFrames() [][]byte {
	return [][]byte{
		EncodeIdent(0x4AB123, "A3", "SAS1234"),
		EncodeAirbornePos(0x4AB123, 59.65, 17.92, 35000, false),
		EncodeAirbornePos(0x4AB123, 59.66, 17.93, 35000, true),
		EncodeVelocity(0x4AB123, 450, 123, -640),
		EncodeDF11(0x4AB123, 0, true),
		EncodeDF5(0x4AB123, "7700"), // known address after DF17s
		EncodeDF4(0x4AB123, 35000),
	}
}

func TestDemodSynthetic(t *testing.T) {
	for _, tc := range []struct {
		name       string
		noise, amp float64
		minPct     float64
	}{
		// noise is per I/Q component (of 128); amp is of full scale.
		{"strong", 2, 0.5, 1.0},  // ~28 dB SNR
		{"medium", 4, 0.3, 0.97}, // ~17 dB
		{"weak", 4, 0.15, 0.35},  // ~11 dB

	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &iqSynth{rng: rand.New(rand.NewPCG(1, 2)), noise: tc.noise}
			frames := testFrames()
			var want [][]byte
			s.gap(500)
			for r := 0; r < 40; r++ {
				for _, f := range frames {
					s.frame(f, tc.amp, float64(r%10)/10+0.05)
					want = append(want, f)
					s.gap(150 + s.rng.IntN(100))
				}
			}
			s.gap(500)
			d := NewDemod()
			got := 0
			var sig float64
			// feed in odd-sized chunks to exercise the carry-over logic
			buf := s.buf
			for len(buf) > 0 {
				n := min(len(buf), 2*7777)
				d.Process(buf[:n], func(fr []byte, p float64) {
					f2 := append([]byte(nil), fr...)
					if _, ok := Decode(f2); ok {
						for _, w := range want {
							if bytes.Equal(w, f2) {
								got++
								sig += p
								break
							}
						}
					}
				})
				buf = buf[n:]
			}
			pct := float64(got) / float64(len(want))
			t.Logf("decoded %d/%d (%.1f%%), preambles %d, emitted %d, mean sig %.1f dBFS, noise %.1f dBFS",
				got, len(want), pct*100, d.Preambles, d.Emitted, 10*math.Log10(sig/float64(max(got, 1))), 10*math.Log10(d.NoisePow))
			if pct < tc.minPct {
				t.Fatalf("decode rate %.2f < %.2f", pct, tc.minPct)
			}
		})
	}
}

func TestDemodNoiseOnly(t *testing.T) {
	s := &iqSynth{rng: rand.New(rand.NewPCG(3, 4)), noise: 6}
	s.gap(DemodSampleRate) // 1 s
	d := NewDemod()
	n := 0
	d.Process(s.buf, func(fr []byte, p float64) {
		if fr[0]>>3 == 17 || fr[0]>>3 == 18 {
			n++
		}
	})
	t.Logf("noise only: preambles %d emitted %d", d.Preambles, d.Emitted)
	if n > 0 {
		t.Fatalf("decoded %d DF17 frames from pure noise", n)
	}
}

func BenchmarkDemod(b *testing.B) {
	s := &iqSynth{rng: rand.New(rand.NewPCG(5, 6)), noise: 5}
	frames := testFrames()
	for len(s.buf) < 2*262144 {
		for _, f := range frames {
			s.frame(f, 0.3, s.rng.Float64())
			s.gap(400)
		}
	}
	buf := s.buf[:2*262144]
	d := NewDemod()
	b.SetBytes(int64(len(buf)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.Process(buf, func([]byte, float64) {})
	}
	b.ReportMetric(float64(b.Elapsed().Seconds())/float64(b.N)/(262144.0/DemodSampleRate)*100, "%cpu-realtime")
}
