package tv

import "fmt"

// Sampling: the RTL-SDR runs at 16/7 MS/s, a quarter of the 8 MHz DVB-T/T2
// sample rate (64/7 MS/s, elementary period T = 7/64 µs). One sample is 4T,
// so every FFT size N maps to an N/4-point FFT whose bins are exactly the
// OFDM subcarriers inside the captured 2.29 MHz slice of the channel: no
// resampling is needed. The R820T + RTL2832U pass about ±1.0 MHz flat.
const (
	SampleRate = 2_285_714            // Hz, set on the tuner
	fs         = 16e6 / 7             // exact nominal rate used in the maths
	elemT      = 7.0 / 64 * 1e-6      // DVB-T/T2 elementary period (8 MHz)
	fSH        = 1 / (1024 * elemT)   // P1 carrier spacing / frequency shift (8928.57 Hz)
	sliceHalf  = 1_000_000.0          // usable half-width of a slice (Hz)
	chanBW     = 8_000_000            // channel raster
	occBW      = 7_610_000            // occupied bandwidth of an 8 MHz DVB-T/T2 signal
	sliceOff   = 320 * (62_500.0 / 7) // ±2.857 MHz: multiple of every carrier spacing
	FirstCh    = 21
	LastCh     = 48 // 470-694 MHz since the 700 MHz band went to mobile (2017 in Sweden)
)

// ChannelHz is the centre of UHF channel ch (Europe, 8 MHz raster).
func ChannelHz(ch int) int64 { return int64(306_000_000 + 8_000_000*ch) }

// ChannelOf returns the UHF channel whose 8 MHz raster contains hz (0 if none).
func ChannelOf(hz int64) int {
	ch := int((hz - 302_000_000) / 8_000_000)
	if ch < 21 || ch > 69 {
		return 0
	}
	return ch
}

// ofdmMode is one FFT size / guard interval hypothesis.
type ofdmMode struct {
	K      int  // FFT size in K (1, 2, 4, 8, 16, 32)
	GN, GD int  // guard interval GN/GD
	T      bool // allowed in DVB-T (EN 300 744)
	T2     bool // allowed in DVB-T2 (EN 302 755 table 67)
}

func (m ofdmMode) N() int  { return m.K * 256 } // FFT length at fs
func (m ofdmMode) L() int  { return m.N() * m.GN / m.GD }
func (m ofdmMode) Ns() int { return m.N() + m.L() }
func (m ofdmMode) df() float64 {
	return fs / float64(m.N())
}
func (m ofdmMode) FFTName() string { return fmt.Sprintf("%dK", m.K) }
func (m ofdmMode) GIName() string  { return fmt.Sprintf("%d/%d", m.GN, m.GD) }

// carriers is the number of active carriers (normal carrier mode) and
// the centre carrier index.
func (m ofdmMode) carriers() (k, kc int) {
	k = map[int]int{1: 853, 2: 1705, 4: 3409, 8: 6817, 16: 13633, 32: 27265}[m.K]
	return k, (k - 1) / 2
}

var gis = [][2]int{{1, 128}, {1, 32}, {1, 16}, {19, 256}, {1, 8}, {19, 128}, {1, 4}}

// modes lists every hypothesis the CP detector tests.
var modes = func() []ofdmMode {
	var out []ofdmMode
	for _, k := range []int{1, 2, 4, 8, 16, 32} {
		for _, g := range gis {
			m := ofdmMode{K: k, GN: g[0], GD: g[1]}
			std := g[0] == 1 && g[1] >= 4 && g[1] <= 32
			m.T = std && (k == 2 || k == 8)
			switch k {
			case 1:
				m.T2 = std && g[1] <= 16
			case 2, 4:
				m.T2 = std
			case 8, 16:
				m.T2 = true
			case 32:
				m.T2 = !(g[0] == 1 && g[1] == 4)
			}
			if m.T || m.T2 {
				out = append(out, m)
			}
		}
	}
	return out
}()

// S1/S2 meaning (EN 302 755 tables 17 and 18).
var s1Names = [8]string{"T2 SISO", "T2 MISO", "non-T2", "T2-Lite SISO", "T2-Lite MISO", "reserved", "reserved", "reserved"}

var s2FFT = [8]struct{ FFT, GI string }{
	{"2K", "any"}, {"8K", "1/32, 1/16, 1/8, 1/4"}, {"4K", "any"}, {"1K", "any"},
	{"16K", "any"}, {"32K", "1/32, 1/16, 1/8"}, {"8K", "1/128, 19/256, 19/128"}, {"32K", "1/128, 19/256, 19/128"},
}

// TPS field tables (EN 300 744 §4.6.2).
var (
	tpsConst = [4]string{"QPSK", "16-QAM", "64-QAM", "reserved"}
	tpsHier  = [8]string{"none", "α=1", "α=2", "α=4", "reserved", "reserved", "reserved", "reserved"}
	tpsCR    = [8]string{"1/2", "2/3", "3/4", "5/6", "7/8", "reserved", "reserved", "reserved"}
	tpsGI    = [4]string{"1/32", "1/16", "1/8", "1/4"}
	tpsMode  = [4]string{"2K", "8K", "4K", "reserved"}
)
