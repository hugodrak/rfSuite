package adsb

import (
	"bufio"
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

const (
	adsbFreq    = 1090000000
	defaultGain = "49.6" // R820T maximum
)

// RTLSDR spawns rtl_sdr for raw IQ at 2.4 MS/s and demodulates in Go.
type RTLSDR struct {
	Device  int    // resolved device index
	Gain    string // "" or "max" = 49.6 dB, "auto" = tuner AGC, else dB
	PPM     int
	BiasTee bool // enable the bias-tee (via -T if supported, else rtl_biast)
	Rx      *RxStats
}

// rtlsdrArgs builds the rtl_sdr command line. gain "" = tuner AGC.
func rtlsdrArgs(device int, gain string, ppm int, extra []string) []string {
	args := []string{"-f", strconv.Itoa(adsbFreq), "-s", strconv.Itoa(DemodSampleRate), "-d", strconv.Itoa(device)}
	if gain != "" {
		args = append(args, "-g", gain)
	}
	if ppm != 0 {
		args = append(args, "-p", strconv.Itoa(ppm))
	}
	args = append(args, extra...)
	return append(args, "-")
}

// biasTeeOff switches the bias-tee off after the tool has exited. Tools
// leave GPIO 0 as-is on close, so this is needed even when -T was used.
func biasTeeOff(device int) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := sdr.DisableBiasTee(ctx, device); err != nil {
		log.Printf("adsb: bias-tee off failed (may stay on until replug): %v", err)
		return
	}
	log.Printf("adsb: bias-tee off (device %d)", device)
}

// checkBiasTee fails fast when the bias-tee is wanted but neither the
// tool's -T flag nor rtl_biast is available.
func checkBiasTee(tool string, on bool) error {
	if on && !sdr.ToolSupportsBiasTee(tool) && !sdr.HasBiasT() {
		return fmt.Errorf("bias-tee requested but %s has no -T and rtl_biast is not installed", tool)
	}
	return nil
}

// resolveGain maps the config gain to an rtl_sdr -g argument ("" = auto).
func resolveGain(g string) string {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case "", "max":
		return defaultGain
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

func (s RTLSDR) Run(ctx context.Context, sink Sink, status func(string)) error {
	bin, err := exec.LookPath("rtl_sdr")
	if err != nil {
		return fmt.Errorf("rtl_sdr not found in PATH (brew install librtlsdr / apt install rtl-sdr)")
	}
	rx := s.Rx
	if rx == nil {
		rx = &RxStats{}
	}
	gain := resolveGain(s.Gain)
	d := NewDemod()
	buf := make([]byte, 256<<10) // 128K samples ≈ 55 ms
	if err := checkBiasTee(bin, s.BiasTee); err != nil {
		return err
	}
	if s.BiasTee {
		defer biasTeeOff(s.Device)
	}
	for ctx.Err() == nil {
		// re-applied before every spawn so a restart can't lose it
		extra, err := sdr.PrepareBiasTee(ctx, bin, s.Device, s.BiasTee)
		if err != nil {
			status("error: " + err.Error())
			sleepCtx(ctx, 3*time.Second)
			continue
		}
		args := rtlsdrArgs(s.Device, gain, s.PPM, extra)
		rx.SetRadio(s.Device, adsbFreq, DemodSampleRate, parseGainPtr(gain), s.PPM)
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
		lastCand, lastEm := d.Preambles, d.Emitted
		for ctx.Err() == nil {
			n, err := io.ReadFull(stdout, buf)
			n &^= 1
			if n > 0 {
				if t0.IsZero() {
					t0 = time.Now()
				} else {
					got += uint64(n / 2)
				}
				d.Process(buf[:n], sink)
				rx.AddCandidates(d.Preambles - lastCand)
				lastCand = d.Preambles
				rx.AddFrames(d.Emitted - lastEm)
				lastEm = d.Emitted
				rx.SetNoise(d.NoisePow)
				// estimate lost samples: expected vs received throughput
				// (with 0.2% + 0.5 s slack for clock skew and pipe buffering)
				if el := time.Since(t0).Seconds(); el > 3 {
					exp := el * DemodSampleRate
					deficit := exp - float64(got) - 0.002*exp - 0.5*DemodSampleRate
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

// parseRTLStderr logs librtlsdr tool output and extracts tuner/gain info.
func parseRTLStderr(prefix string, r io.Reader, rx *RxStats, errs chan<- string) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if t == "" {
			continue
		}
		log.Printf("%s: %s", prefix, t)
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
