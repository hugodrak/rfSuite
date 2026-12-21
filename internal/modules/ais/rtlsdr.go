package ais

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// DefaultGain is the default tuner gain. AIS sits next to strong VHF
// broadcast/FM signals; mid gain avoids overload with indoor antennas.
const DefaultGain = "40.2"

// RTLSDR spawns rtl_sdr (162.000 MHz, 288 kS/s) and demodulates both AIS
// channels natively.
type RTLSDR struct {
	Device  int
	Gain    string // "" = DefaultGain, "max" = 49.6, "auto" = tuner AGC, else dB
	PPM     int
	BiasTee bool
	Rx      *RxStats
}

func resolveGain(g string) string {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case "":
		return DefaultGain
	case "max":
		return "49.6"
	case "auto", "agc":
		return ""
	}
	return strings.TrimSpace(g)
}

func parseGainPtr(g string) *float64 {
	if v, err := strconv.ParseFloat(g, 64); err == nil {
		return &v
	}
	return nil
}

func (s RTLSDR) Run(ctx context.Context, sink Sink, _ func(int), status func(string)) error {
	bin, err := exec.LookPath("rtl_sdr")
	if err != nil {
		return fmt.Errorf("rtl_sdr not found in PATH (brew install librtlsdr / apt install rtl-sdr)")
	}
	rx := s.Rx
	if rx == nil {
		rx = &RxStats{}
	}
	if s.BiasTee && !sdr.ToolSupportsBiasTee(bin) && !sdr.HasBiasT() {
		return fmt.Errorf("bias-tee requested but rtl_sdr has no -T and rtl_biast is not installed")
	}
	if s.BiasTee {
		defer biasTeeOff(s.Device)
	}
	gain := resolveGain(s.Gain)
	buf := make([]byte, 64<<10) // 32K samples ≈ 114 ms
	emit := func(f *Frame) { sink(f) }
	for ctx.Err() == nil {
		// re-applied before every spawn so a restart can't lose it
		extra, err := sdr.PrepareBiasTee(ctx, bin, s.Device, s.BiasTee)
		if err != nil {
			status("error: " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		d := NewDemod()
		args := []string{"-f", strconv.Itoa(CenterHz), "-s", strconv.Itoa(SampleRate), "-d", strconv.Itoa(s.Device)}
		if gain != "" {
			args = append(args, "-g", gain)
		}
		if s.PPM != 0 {
			args = append(args, "-p", strconv.Itoa(s.PPM))
		}
		args = append(args, extra...)
		args = append(args, "-")
		rx.SetRadio(s.Device, CenterHz, SampleRate, parseGainPtr(gain), s.PPM)
		cmd := exec.CommandContext(ctx, bin, args...)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			status("error: " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		gainDesc := gain + " dB"
		if gain == "" {
			gainDesc = "auto gain"
		}
		if s.BiasTee {
			gainDesc += ", bias-tee on"
		}
		status("rtl_sdr running (" + gainDesc + ")")
		errs := make(chan string, 4)
		go parseRTLStderr("rtl_sdr", stderr, rx, errs)

		var got uint64
		var t0 time.Time
		checked := false
		for ctx.Err() == nil {
			n, err := io.ReadFull(stdout, buf)
			n &^= 1
			if n > 0 {
				if t0.IsZero() {
					t0 = time.Now()
				} else {
					got += uint64(n / 2)
				}
				if !checked && n >= 4*stuckPeriod {
					checked = true
					if isStuckPattern(buf[:n]) {
						status("warning: dongle returns a repeating byte pattern (tuner PLL not locked?) - replug it")
					}
				}
				d.Process(buf[:n], emit)
				a, b := d.Stats(0), d.Stats(1)
				rx.SetNoise(a.NoisePow, b.NoisePow)
				rx.SetRejected(a.Rejected, b.Rejected)
				if el := time.Since(t0).Seconds(); el > 3 {
					exp := el * SampleRate
					deficit := exp - float64(got) - 0.002*exp - 0.5*SampleRate
					rx.SetDropped(uint64(max(deficit, 0)))
				}
			}
			if err != nil {
				break
			}
		}
		werr := cmd.Wait()
		if ctx.Err() == nil {
			msg := fmt.Sprintf("rtl_sdr exited (%v), restarting", werr)
			select {
			case e := <-errs:
				msg = "rtl_sdr: " + e + " - restarting"
			default:
			}
			status(msg)
		}
		sleepCtx(ctx, 2*time.Second)
	}
	return nil
}

// stuckPeriod is the repeat length of the garbage stream a wedged
// RTL2832U/R820T delivers ("PLL not locked", observed on this hardware).
const stuckPeriod = 3760

// isStuckPattern reports whether b repeats with period stuckPeriod, which
// real (noisy) IQ never does.
func isStuckPattern(b []byte) bool {
	if len(b) < 4*stuckPeriod {
		return false
	}
	o := len(b) / 2
	return bytes.Equal(b[o:o+stuckPeriod], b[o+stuckPeriod:o+2*stuckPeriod])
}

// biasTeeOff switches the bias-tee off after rtl_sdr has exited.
func biasTeeOff(device int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sdr.DisableBiasTee(ctx, device); err != nil {
		log.Printf("ais: bias-tee off failed (may stay on until replug): %v", err)
		return
	}
	log.Printf("ais: bias-tee off (device %d)", device)
}

// parseRTLStderr logs librtlsdr output and extracts tuner/gain info.
func parseRTLStderr(prefix string, r io.Reader, rx *RxStats, errs chan<- string) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if t == "" {
			continue
		}
		log.Printf("ais: %s: %s", prefix, t)
		switch {
		case strings.HasPrefix(t, "Found ") && strings.HasSuffix(t, " tuner"):
			f := strings.Fields(strings.TrimSuffix(t, " tuner"))
			if len(f) > 1 && rx != nil {
				rx.SetTuner(f[len(f)-1])
			}
		case strings.HasPrefix(t, "Tuner gain set to"):
			if rx != nil {
				if strings.Contains(t, "automatic") {
					rx.SetGain(nil)
				} else if f := strings.Fields(t); len(f) >= 5 {
					rx.SetGain(parseGainPtr(f[4]))
				}
			}
		case strings.Contains(t, "No supported devices found"),
			strings.Contains(t, "Failed to open"),
			strings.Contains(t, "usb_claim_interface error"):
			select {
			case errs <- t:
			default:
			}
		}
	}
}
