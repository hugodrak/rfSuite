package sdr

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
)

// ResolveGain maps a config gain to an rtl_sdr -g argument: "" = def,
// "max" = 49.6 dB (R820T maximum), "auto"/"agc" = "" (tuner AGC), else
// the value as given.
func ResolveGain(g, def string) string {
	switch strings.ToLower(strings.TrimSpace(g)) {
	case "":
		return def
	case "max":
		return "49.6"
	case "auto", "agc":
		return ""
	}
	return strings.TrimSpace(g)
}

// ParseGain parses a dB gain; nil for "" (automatic) or invalid values.
func ParseGain(g string) *float64 {
	if v, err := strconv.ParseFloat(g, 64); err == nil {
		return &v
	}
	return nil
}

// RTLTool supervises a librtlsdr command-line tool (rtl_sdr, rtl_adsb):
// bias-tee on/off, tuner/gain from stderr into Rx, and restart on exit.
// The command line is Pre + "-d dev [-g gain] [-p ppm]" + bias-tee flags
// (+ "-" when ToStdout).
type RTLTool struct {
	Name     string // module log prefix ("adsb")
	Tool     string // binary ("rtl_sdr")
	Pre      []string
	Device   int
	Gain     string // resolved -g argument ("" = tuner AGC)
	PPM      int
	BiasTee  bool
	ToStdout bool
	FreqHz   int64 // for Rx
	RateHz   int64
	Rx       *RxStats // may be nil
}

func (t RTLTool) args(extra []string) []string {
	args := append(append([]string{}, t.Pre...), "-d", strconv.Itoa(t.Device))
	if t.Gain != "" {
		args = append(args, "-g", t.Gain)
	}
	if t.PPM != 0 {
		args = append(args, "-p", strconv.Itoa(t.PPM))
	}
	args = append(args, extra...)
	if t.ToStdout {
		args = append(args, "-")
	}
	return args
}

// Run spawns the tool until ctx ends; consume reads its stdout until EOF.
func (t RTLTool) Run(ctx context.Context, status func(string), consume func(stdout io.Reader)) error {
	bin, err := exec.LookPath(t.Tool)
	if err != nil {
		return fmt.Errorf("%s not found in PATH (brew install librtlsdr / apt install rtl-sdr)", t.Tool)
	}
	// fail fast when neither the tool's -T flag nor rtl_biast is available
	if t.BiasTee && !ToolSupportsBiasTee(bin) && !HasBiasT() {
		return fmt.Errorf("bias-tee requested but %s has no -T and rtl_biast is not installed", t.Tool)
	}
	if t.BiasTee {
		defer BiasTeeOff(t.Name, t.Device)
	}
	desc := t.Gain + " dB"
	if t.Gain == "" {
		desc = "auto gain"
	}
	if t.BiasTee {
		desc += ", bias-tee on"
	}
	for ctx.Err() == nil {
		// re-applied before every spawn so a restart can't lose it
		extra, err := PrepareBiasTee(ctx, bin, t.Device, t.BiasTee)
		if err != nil {
			status("error: " + err.Error())
			SleepCtx(ctx, 3*time.Second)
			continue
		}
		if t.Rx != nil {
			t.Rx.SetRadio(t.Device, t.FreqHz, t.RateHz, ParseGain(t.Gain), t.PPM)
		}
		cmd := exec.CommandContext(ctx, bin, t.args(extra)...)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		if err := cmd.Start(); err != nil {
			status("error: " + err.Error())
			SleepCtx(ctx, 3*time.Second)
			continue
		}
		status(t.Tool + " running (" + desc + ")")
		errs := make(chan string, 4)
		go t.parseStderr(stderr, errs)
		consume(stdout)
		werr := cmd.Wait()
		if ctx.Err() == nil {
			msg := fmt.Sprintf("%s exited (%v), restarting", t.Tool, werr)
			select {
			case e := <-errs:
				msg = t.Tool + ": " + e + " - restarting"
			default:
			}
			status(msg)
		}
		SleepCtx(ctx, 2*time.Second)
	}
	return nil
}

// parseStderr logs librtlsdr tool output and extracts tuner/gain info.
func (t RTLTool) parseStderr(r io.Reader, errs chan<- string) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" {
			continue
		}
		log.Printf("%s: %s: %s", t.Name, t.Tool, l)
		switch {
		case strings.HasPrefix(l, "Found ") && strings.HasSuffix(l, " tuner"):
			f := strings.Fields(strings.TrimSuffix(l, " tuner"))
			if len(f) > 1 && t.Rx != nil {
				t.Rx.SetTuner(f[len(f)-1])
			}
		case strings.HasPrefix(l, "Tuner gain set to"):
			if t.Rx != nil {
				if strings.Contains(l, "automatic") {
					t.Rx.SetGain(nil)
				} else if f := strings.Fields(l); len(f) >= 5 {
					t.Rx.SetGain(ParseGain(f[4]))
				}
			}
		case strings.Contains(l, "No supported devices found"),
			strings.Contains(l, "Failed to open"),
			strings.Contains(l, "usb_claim_interface error"):
			select {
			case errs <- l:
			default:
			}
		}
	}
}

// RTLSDR streams raw u8 IQ from rtl_sdr at FreqHz/RateHz in blocks of
// BufBytes, estimating lost samples from the throughput.
type RTLSDR struct {
	RTLTool
	BufBytes int
}

// Run calls newSink at every (re)spawn; the returned function processes
// each even-length IQ block.
func (s RTLSDR) Run(ctx context.Context, status func(string), newSink func() func(iq []byte)) error {
	s.Tool, s.ToStdout = "rtl_sdr", true
	s.Pre = []string{"-f", strconv.FormatInt(s.FreqHz, 10), "-s", strconv.FormatInt(s.RateHz, 10)}
	return s.RTLTool.Run(ctx, status, func(stdout io.Reader) {
		sink := newSink()
		buf := make([]byte, s.BufBytes)
		var got uint64
		var t0 time.Time
		checked := false
		rate := float64(s.RateHz)
		for ctx.Err() == nil {
			n, err := io.ReadFull(stdout, buf)
			n &^= 1
			if n > 0 {
				if t0.IsZero() {
					t0 = time.Now()
				} else {
					got += uint64(n / 2)
				}
				if !checked && n >= 4*StuckPeriod {
					checked = true
					if IsStuckPattern(buf[:n]) {
						status("warning: dongle returns a repeating byte pattern (tuner PLL not locked?) - replug it")
					}
				}
				sink(buf[:n])
				// estimate lost samples: expected vs received throughput
				// (with 0.2% + 0.5 s slack for clock skew and pipe buffering)
				if el := time.Since(t0).Seconds(); el > 3 && s.Rx != nil {
					exp := el * rate
					deficit := exp - float64(got) - 0.002*exp - 0.5*rate
					s.Rx.SetDropped(uint64(max(deficit, 0)))
				}
			}
			if err != nil {
				return
			}
		}
	})
}
