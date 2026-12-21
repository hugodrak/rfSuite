package iot

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// Preset is a named frequency plan.
type Preset struct {
	Name       string  `json:"name"`
	Label      string  `json:"label"`
	FreqHz     []int64 `json:"freq_hz"`
	SampleRate int     `json:"sample_rate"`
}

// Presets: wM-Bus T1/C1 (100 kbps) needs 1.2 MS/s per rtl_433's decoder
// list ("Wireless M-Bus, Mode C&T, 100kbps (-f 868.95M -s 1200k)"); mode
// S at 868.3 MHz wants 1 MS/s. 433/915/345 MHz OOK sensors work at the
// rtl_433 default 250 kS/s. Hopping uses the higher rate for both bands.
var Presets = []Preset{
	{"433", "433.92 MHz (EU sensors)", []int64{433_920_000}, 250_000},
	{"868", "868.95 MHz (wM-Bus T1/C1)", []int64{868_950_000}, 1_200_000},
	{"868s", "868.3 MHz (EU sensors, wM-Bus S)", []int64{868_300_000}, 1_000_000},
	{"hop", "Hop 433.92 / 868.95 MHz", []int64{433_920_000, 868_950_000}, 1_200_000},
	{"915", "915 MHz (US ISM)", []int64{915_000_000}, 250_000},
	{"345", "345 MHz (US security)", []int64{345_000_000}, 250_000},
}

func presetByName(n string) (Preset, bool) {
	for _, p := range Presets {
		if p.Name == n {
			return p, true
		}
	}
	return Preset{}, false
}

// Plan is the resolved frequency plan of a run.
type Plan struct {
	FreqHz     []int64
	HopS       int
	SampleRate int
}

// RTL433 spawns rtl_433 and reads its JSON output, restarting it when it
// exits.
type RTL433 struct {
	Device    int
	Gain      string
	PPM       int
	BiasTee   bool
	Plan      Plan
	Protocols []string
	Bin       string // default "rtl_433"
	Info      *RxInfo
}

// Args builds the rtl_433 command line. Flags verified against rtl_433
// 25.12 -h: -d index, -f Hz (repeatable), -H hop seconds, -s rate, -g
// gain dB (omitted = auto), -p ppm, -t biastee=1 (RTL-SDR setting), -M
// time:unix:usec / level / protocol metadata, -F json, -R protocol.
func (s RTL433) Args() []string {
	a := []string{"-d", strconv.Itoa(s.Device)}
	for _, f := range s.Plan.FreqHz {
		a = append(a, "-f", strconv.FormatInt(f, 10))
	}
	if len(s.Plan.FreqHz) > 1 && s.Plan.HopS > 0 {
		a = append(a, "-H", strconv.Itoa(s.Plan.HopS))
	}
	if s.Plan.SampleRate > 0 {
		a = append(a, "-s", strconv.Itoa(s.Plan.SampleRate))
	}
	if g := gainArg(s.Gain); g != "" {
		a = append(a, "-g", g)
	}
	if s.PPM != 0 {
		a = append(a, "-p", strconv.Itoa(s.PPM))
	}
	if s.BiasTee {
		a = append(a, "-t", "biastee=1")
	}
	a = append(a, "-M", "time:unix:usec", "-M", "level", "-M", "protocol", "-F", "json")
	for _, r := range s.Protocols {
		if r = strings.TrimSpace(r); r != "" {
			a = append(a, "-R", r)
		}
	}
	return a
}

// gainArg maps the config gain to rtl_433 -g ("" = auto).
func gainArg(g string) string {
	g = strings.ToLower(strings.TrimSpace(g))
	switch g {
	case "", "auto", "agc":
		return ""
	case "max":
		return "49.6"
	}
	if _, err := strconv.ParseFloat(g, 64); err == nil {
		return g
	}
	return ""
}

var (
	reTuner = regexp.MustCompile(`Found (.+?) tuner`)
	reRate  = regexp.MustCompile(`(?i)sample rate (?:is|set to)[: ]+([0-9.]+)`)
	reTuned = regexp.MustCompile(`Tuned to ([0-9.]+)\s*MHz`)
	reDev   = regexp.MustCompile(`Using device (\d+): (.+)`)
)

func (s RTL433) Run(ctx context.Context, sink Sink, status func(string)) error {
	bin := s.Bin
	if bin == "" {
		bin = "rtl_433"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return errors.New("rtl_433 not found in PATH (brew install rtl_433 / apt install rtl-433)")
	}
	if s.BiasTee {
		defer func() {
			if err := sdr.DisableBiasTee(context.Background(), s.Device); err != nil {
				status("bias-tee off: " + err.Error())
			}
		}()
	}
	backoff := 3 * time.Second
	for ctx.Err() == nil {
		t0 := time.Now()
		err := s.runOnce(ctx, path, sink, status)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(t0) > 30*time.Second {
			backoff = 3 * time.Second
		} else if backoff < 30*time.Second {
			backoff *= 2
		}
		msg := "rtl_433 exited"
		if err != nil {
			msg += ": " + err.Error()
		}
		if last := s.Info.lastErr(); last != "" {
			msg += " (" + last + ")"
		}
		status(fmt.Sprintf("%s; restarting in %v", msg, backoff))
		if !sdr.SleepCtx(ctx, backoff) {
			return nil
		}
	}
	return nil
}

func (s RTL433) runOnce(ctx context.Context, path string, sink Sink, status func(string)) error {
	cmd := exec.CommandContext(ctx, path, s.Args()...)
	// SIGINT lets rtl_433 close the dongle cleanly; SIGKILL after 3 s.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 3 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	status(fmt.Sprintf("rtl_433 listening on %s", freqList(s.Plan.FreqHz)))
	s.Info.started(time.Now())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if msg := s.Info.stderrLine(sc.Text()); msg != "" {
				status(msg)
			}
		}
	}()
	_ = scanLines(ctx, stdout, func(b []byte) { sink(b, false) })
	wg.Wait()
	return cmd.Wait()
}

// RxInfo collects receiver details from rtl_433's stderr.
type RxInfo struct {
	mu       sync.Mutex
	Tuner    string
	DevName  string
	Rate     float64
	TunedHz  int64
	Since    time.Time
	errLine  string
	lastLine string
}

func (r *RxInfo) started(t time.Time) {
	r.mu.Lock()
	r.Since, r.errLine = t, ""
	r.mu.Unlock()
}

func (r *RxInfo) reset() {
	r.mu.Lock()
	r.Tuner, r.DevName, r.Rate, r.TunedHz, r.Since, r.errLine, r.lastLine = "", "", 0, 0, time.Time{}, "", ""
	r.mu.Unlock()
}

func (r *RxInfo) lastErr() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.errLine
}

// stderrLine records tuner info and returns a status message for notable
// lines ("" otherwise).
func (r *RxInfo) stderrLine(l string) string {
	l = strings.TrimSpace(l)
	if l == "" || r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastLine = l
	if m := reTuner.FindStringSubmatch(l); m != nil {
		r.Tuner = m[1]
	}
	if m := reDev.FindStringSubmatch(l); m != nil {
		r.DevName = strings.TrimSpace(m[2])
	}
	if m := reRate.FindStringSubmatch(l); m != nil {
		r.Rate, _ = strconv.ParseFloat(m[1], 64)
	}
	if m := reTuned.FindStringSubmatch(l); m != nil {
		f, _ := strconv.ParseFloat(m[1], 64)
		r.TunedHz = int64(f*1e6 + 0.5)
		return "tuned to " + m[1] + " MHz"
	}
	if strings.Contains(l, `Use "-F log"`) { // rtl_433 notice with -F json, not an error
		return ""
	}
	low := strings.ToLower(l)
	if strings.Contains(low, "error") || strings.Contains(low, "failed") || strings.Contains(low, "no supported devices") ||
		strings.Contains(low, "unable") || strings.Contains(low, "busy") {
		r.errLine = l
		return l
	}
	return ""
}

func freqList(fs []int64) string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = strconv.FormatFloat(float64(f)/1e6, 'f', 3, 64)
	}
	return strings.Join(out, " / ") + " MHz"
}
