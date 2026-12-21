package sdr

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Bias-tee control for the RTL-SDR Blog v3 (GPIO 0).
//
// Facts for librtlsdr 2.0.x (verified on the Homebrew 2.0.3 build):
//   - rtlsdr_open/close never touch GPIO 0, so a state set with rtl_biast
//     persists across a later open by rtl_sdr (which has no -T and never
//     calls rtlsdr_set_bias_tee) until power-cycle or `rtl_biast -b 0`.
//   - Tools that have -T (rtl_adsb, rtl_fm, rtl_tcp, rtl_power) call
//     rtlsdr_set_bias_tee(dev, flag) unconditionally, so running them
//     WITHOUT -T switches the bias-tee off. Always pass -T to such tools
//     when the bias-tee should stay on.
//   - Closing a tool started with -T leaves the bias-tee on; turning it off
//     needs `rtl_biast -b 0`.

var (
	helpMu    sync.Mutex
	helpCache = map[string]bool{}
)

// ToolSupportsBiasTee reports whether a librtlsdr tool (by name or path)
// advertises -T in its help text. Running "<tool> -h" only prints usage;
// it never opens a device. Results are cached per resolved path.
func ToolSupportsBiasTee(tool string) bool {
	bin, err := exec.LookPath(tool)
	if err != nil {
		return false
	}
	helpMu.Lock()
	defer helpMu.Unlock()
	if v, ok := helpCache[bin]; ok {
		return v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "-h").CombinedOutput()
	v := helpHasBiasFlag(string(out))
	helpCache[bin] = v
	return v
}

func helpHasBiasFlag(help string) bool {
	for _, line := range strings.Split(help, "\n") {
		l := strings.TrimLeft(strings.TrimSpace(line), "[")
		if strings.HasPrefix(l, "-T") && (len(l) == 2 || l[2] == ' ' || l[2] == ']') {
			return true
		}
	}
	return false
}

// HasBiasT reports whether rtl_biast is installed.
func HasBiasT() bool {
	_, err := exec.LookPath("rtl_biast")
	return err == nil
}

// BiasTeeArgs returns the extra arguments to put on tool's command line to
// keep the bias-tee in the wanted state:
//   - on, tool has -T     -> ["-T"]
//   - on, tool lacks -T   -> nil (caller must run EnableBiasTee first)
//   - off                 -> nil
func BiasTeeArgs(tool string, on bool) []string {
	if on && ToolSupportsBiasTee(tool) {
		return []string{"-T"}
	}
	return nil
}

// PrepareBiasTee is what a module calls right before spawning tool on
// device idx. With on=false it does nothing (the GPIO is never touched).
// With on=true it returns ["-T"] if tool supports it, else it runs
// `rtl_biast -d idx -b 1` and returns nil. Call it before every (re)spawn.
func PrepareBiasTee(ctx context.Context, tool string, idx int, on bool) ([]string, error) {
	if !on {
		return nil, nil
	}
	if args := BiasTeeArgs(tool, true); args != nil {
		return args, nil
	}
	if err := runBiasT(ctx, idx, true); err != nil {
		return nil, err
	}
	return nil, nil
}

// EnableBiasTee runs `rtl_biast -d idx -b 1`. The dongle must not be open
// by another process.
func EnableBiasTee(ctx context.Context, idx int) error { return runBiasT(ctx, idx, true) }

// DisableBiasTee runs `rtl_biast -d idx -b 0`. Call it after the tool has
// exited (module stop) whenever the bias-tee was enabled.
func DisableBiasTee(ctx context.Context, idx int) error { return runBiasT(ctx, idx, false) }

func runBiasT(ctx context.Context, idx int, on bool) error {
	bin, err := exec.LookPath("rtl_biast")
	if err != nil {
		return fmt.Errorf("bias-tee: rtl_biast not found in PATH and the tool has no -T")
	}
	b := "0"
	if on {
		b = "1"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-d", strconv.Itoa(idx), "-b", b).CombinedOutput()
	if err != nil {
		return fmt.Errorf("rtl_biast -d %d -b %s: %v: %s", idx, b, err, strings.TrimSpace(string(out)))
	}
	return nil
}
