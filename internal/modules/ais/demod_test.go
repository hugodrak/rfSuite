package ais

import (
	"bytes"
	"math"
	"os"
	"testing"
)

func testPayloads() [][]byte {
	p1 := EncodeType1(1, Position{MMSI: 265547250, Nav: 0, ROT: 2, SOG: 12.3, COG: 92.4, Hdg: 91, Lat: 59.3255, Lon: 18.1702, Second: 12})
	p5 := EncodeType5(Static{MMSI: 265547250, IMO: 9212345, Callsign: "SKZQ", Name: "BALTIC QUEEN", ShipType: 60,
		Bow: 150, Stern: 62, Port: 16, Stbd: 16, ETAMonth: 6, ETADay: 14, ETAHour: 16, ETAMin: 30, Draught: 6.4, Dest: "STOCKHOLM"})
	p18 := EncodeType18(Position{MMSI: 265012345, SOG: 5.1, COG: 200, Hdg: -1, Lat: 59.36, Lon: 18.22, ROT: math.NaN()})
	p27 := EncodeType27(266123456, 0, 59.4, 18.5, 10, 45)
	return [][]byte{p1.B, p5.B, p18.B, p27.B}
}

type burst struct {
	payload []byte
	freq    float64
	amp     float64
}

// synth renders bursts in sequence (with gaps) into 8-bit IQ. With
// overlap, every second burst starts halfway through the previous one.
func synth(m *Modulator, bursts []burst, overlap bool, noiseStd float64) []byte {
	const gap = 2 * 12000 // floats (I,Q interleaved): ~42 ms
	iq := make([]float64, gap)
	prevStart, prevLen := 0, 0
	for i, b := range bursts {
		s := m.Burst(HDLCBits(b.payload), b.freq, b.amp)
		start := len(iq) + gap
		if overlap && i%2 == 1 {
			start = prevStart + prevLen/2&^1
		}
		if need := start + len(s); need > len(iq) {
			iq = append(iq, make([]float64, need-len(iq))...)
		}
		for k := range s {
			iq[start+k] += s[k]
		}
		prevStart, prevLen = start, len(s)
	}
	iq = append(iq, make([]float64, gap)...)
	return m.Quantize(iq, noiseStd)
}

func run(iq []byte, chunk int) (out []Frame, d *Demod) {
	d = NewDemod()
	for i := 0; i < len(iq); i += chunk {
		end := min(len(iq), i+chunk)
		d.Process(iq[i:end], func(f *Frame) {
			c := *f
			c.Data = append([]byte(nil), f.Data...)
			out = append(out, c)
		})
	}
	return out, d
}

func TestDemodSynthetic(t *testing.T) {
	pl := testPayloads()
	cases := []struct {
		name     string
		offset   float64 // carrier error (Hz)
		amp      float64
		noise    float64
		overlap  bool
		chunk    int
		wantRSSI float64 // dBFS (approx)
	}{
		{"clean", 0, 0.3, 0.002, false, 65536, 20 * math.Log10(0.3)},
		{"freq-error+500Hz", 500, 0.3, 0.002, false, 4096, 20 * math.Log10(0.3)},
		{"freq-error-800Hz", -800, 0.3, 0.002, false, 777 * 2, 20 * math.Log10(0.3)},
		{"noisy-20dB", 0, 0.05, snrSigma(0.05, 20), false, 65536, 0},
		{"both-channels-overlapping", 120, 0.2, 0.004, true, 10000, 20 * math.Log10(0.2)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := NewModulator(42)
			var bursts []burst
			for i, p := range pl {
				f := float64(-ChanOffset)
				if i%2 == 1 {
					f = ChanOffset
				}
				bursts = append(bursts, burst{p, f + tc.offset, tc.amp})
			}
			iq := synth(m, bursts, tc.overlap, tc.noise)
			frames, d := run(iq, tc.chunk)
			if len(frames) != len(pl) {
				t.Fatalf("decoded %d frames, want %d (rejected A=%d B=%d)", len(frames), len(pl), d.Stats(0).Rejected, d.Stats(1).Rejected)
			}
			for i, f := range frames {
				want := pl[i]
				if tc.overlap { // order may differ between channels
					for _, p := range pl {
						if bytes.Equal(p, f.Data) {
							want = p
						}
					}
				}
				if !bytes.Equal(f.Data, want) {
					t.Errorf("frame %d mismatch:\n got %x\nwant %x", i, f.Data, want)
				}
				wantCh := byte('A')
				for j, p := range pl {
					if bytes.Equal(p, f.Data) && j%2 == 1 {
						wantCh = 'B'
					}
				}
				if f.Channel != wantCh {
					t.Errorf("frame %d on channel %c, want %c", i, f.Channel, wantCh)
				}
				if tc.wantRSSI != 0 {
					if got := 10 * math.Log10(f.Signal); math.Abs(got-tc.wantRSSI) > 1.5 {
						t.Errorf("frame %d signal %.1f dBFS, want ~%.1f", i, got, tc.wantRSSI)
					}
				}
				if _, err := Decode(f.Data, f.Bits); err != nil {
					t.Errorf("frame %d: decode: %v", i, err)
				}
			}
		})
	}
}

// TestDemodNoiseOnly checks that pure noise produces no frames and few
// counted rejects.
func TestDemodNoiseOnly(t *testing.T) {
	m := NewModulator(7)
	iq := m.Quantize(make([]float64, 2*SampleRate*5), 0.05) // 5 s
	frames, d := run(iq, 65536)
	if len(frames) != 0 {
		t.Fatalf("noise decoded %d frames", len(frames))
	}
	if r := d.Stats(0).Rejected + d.Stats(1).Rejected; r > 2 {
		t.Errorf("noise counted %d CRC rejects", r)
	}
	if n := d.Stats(0).NoisePow; n <= 0 {
		t.Errorf("no noise estimate")
	}
}

// TestDemodCRCReject corrupts a strong burst so it fails the CRC once.
func TestDemodCRCReject(t *testing.T) {
	m := NewModulator(3)
	p := append([]byte(nil), testPayloads()[0]...)
	fcs := crc16(p)
	p[7] ^= 0x10 // corrupt the payload but keep the original FCS
	bits := hdlcBits(p, fcs)
	s := m.Burst(bits, -ChanOffset, 0.3)
	iq := append(make([]float64, 8000), s...)
	iq = append(iq, make([]float64, 30000)...)
	frames, d := run(m.Quantize(iq, 0.002), 65536)
	if len(frames) != 0 {
		t.Fatalf("corrupted frame decoded")
	}
	if r := d.Stats(0).Rejected; r != 1 {
		t.Errorf("rejected = %d, want 1", r)
	}
}

func TestCRC16(t *testing.T) {
	// CRC-16/X-25 check value
	if got := crc16([]byte("123456789")); got != 0x906E {
		t.Fatalf("crc16 = %04x, want 906e", got)
	}
}

func BenchmarkDemod(b *testing.B) {
	m := NewModulator(1)
	var bursts []burst
	for i := 0; i < 20; i++ {
		for j, p := range testPayloads() {
			f := float64(-ChanOffset)
			if j%2 == 1 {
				f = ChanOffset
			}
			bursts = append(bursts, burst{p, f, 0.2})
		}
	}
	iq := synth(m, bursts, false, 0.01)
	b.SetBytes(int64(len(iq)))
	b.ResetTimer()
	d := NewDemod()
	for i := 0; i < b.N; i++ {
		for k := 0; k < len(iq); k += 65536 {
			d.Process(iq[k:min(len(iq), k+65536)], func(*Frame) {})
		}
	}
	secs := float64(len(iq)/2) / SampleRate
	b.ReportMetric(secs*float64(b.N)/b.Elapsed().Seconds(), "x_realtime")
}

// snrSigma returns the per-component noise std for an SNR (dB) of a
// signal with amplitude amp, measured in a 19.2 kHz channel.
func snrSigma(amp, snrDB float64) float64 {
	return math.Sqrt(amp * amp / math.Pow(10, snrDB/10) * SampleRate / 19200 / 2)
}

// TestDemodSensitivity reports the frame decode rate versus SNR (19.2 kHz
// noise bandwidth) and requires >= 90% at 16 dB.
func TestDemodSensitivity(t *testing.T) {
	p := testPayloads()[0]
	for _, snr := range []float64{10, 12, 14, 16} {
		var bs []burst
		for i := 0; i < 40; i++ {
			bs = append(bs, burst{p, -ChanOffset, 0.1})
		}
		m := NewModulator(uint64(snr))
		fr, _ := run(synth(m, bs, false, snrSigma(0.1, snr)), 65536)
		t.Logf("SNR %2.0f dB: %2d/40 frames", snr, len(fr))
		if snr == 16 && len(fr) < 36 {
			t.Errorf("only %d/40 frames at 16 dB SNR", len(fr))
		}
	}
}

// TestIQFile decodes a raw rtl_sdr capture (162.000 MHz, 288 kS/s, u8 IQ):
//
//	rtl_sdr -f 162000000 -s 288000 -g 40.2 -n 34560000 /tmp/ais.iq
//	AIS_IQ=/tmp/ais.iq go test -run TestIQFile -v ./internal/modules/ais
func TestIQFile(t *testing.T) {
	path := os.Getenv("AIS_IQ")
	if path == "" {
		t.Skip("set AIS_IQ to a capture file")
	}
	iq, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	frames, d := run(iq, 65536)
	mmsis := map[uint32]int{}
	var ch [2]int
	var sig [2]float64
	for _, f := range frames {
		m, err := Decode(f.Data, f.Bits)
		if err != nil {
			continue
		}
		mmsis[m.MMSI]++
		c := chanIndex(f.Channel)
		ch[c]++
		sig[c] += f.Signal
		t.Logf("%c %5.1f dBFS type %2d mmsi %09d %s", f.Channel, dbfs(f.Signal), m.Type, m.MMSI, EncodeNMEA(f.Data, f.Bits, f.Channel, 0)[0])
	}
	secs := float64(len(iq)/2) / SampleRate
	for c := 0; c < 2; c++ {
		st := d.Stats(c)
		mean := -90.0
		if ch[c] > 0 {
			mean = dbfs(sig[c] / float64(ch[c]))
		}
		t.Logf("channel %c: %d frames, %d CRC rejects, signal %.1f dBFS, noise %.1f dBFS", 'A'+c, ch[c], st.Rejected, mean, dbfs(st.NoisePow))
	}
	t.Logf("%.0f s, %d frames, %d distinct MMSIs", secs, len(frames), len(mmsis))
}
