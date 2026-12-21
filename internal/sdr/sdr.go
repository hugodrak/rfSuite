// Package sdr is the shared RTL-SDR device layer: it enumerates dongles,
// resolves configured device specs ("0", "serial:00001090") to indices and
// controls the bias-tee. Every module that drives a dongle uses it, so the
// registry can arbitrate per physical device.
//
// Enumeration runs `rtl_test -d <no-such-serial>`: librtlsdr prints the
// device list and exits without opening (claiming) any dongle, so listing is
// safe while other modules are streaming.
package sdr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Device is one attached dongle as reported by librtlsdr.
type Device struct {
	Index  int    `json:"index"`
	Name   string `json:"name"`
	Serial string `json:"serial"`
}

// Spec is a configured device selector: "" or "N" (device index, "" = 0)
// or "serial:XXXX". It unmarshals from a JSON number too, so old configs
// with `"device": 0` keep working.
type Spec string

func (s *Spec) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = Spec(strings.TrimSpace(v))
		return nil
	}
	if string(b) == "null" {
		*s = ""
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("device: want index or \"serial:XXXX\", got %s", b)
	}
	*s = Spec(strconv.Itoa(n))
	return nil
}

// Parsed is a validated Spec. Exactly one of Index (>= 0) or Serial is set.
type Parsed struct {
	Index  int    // -1 when selecting by serial
	Serial string // "" when selecting by index
}

// Parse validates a spec. "" means device 0.
func Parse(spec string) (Parsed, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return Parsed{Index: 0}, nil
	}
	if len(spec) > 7 && strings.EqualFold(spec[:7], "serial:") {
		ser := strings.TrimSpace(spec[7:])
		if ser == "" {
			return Parsed{}, fmt.Errorf("device %q: empty serial", spec)
		}
		return Parsed{Index: -1, Serial: ser}, nil
	}
	n, err := strconv.Atoi(spec)
	if err != nil || n < 0 {
		return Parsed{}, fmt.Errorf("device %q: want an index (0, 1, ...) or serial:XXXX", spec)
	}
	return Parsed{Index: n}, nil
}

// Normalize returns the canonical form of a spec ("" -> "0", trimmed).
func Normalize(spec string) string {
	p, err := Parse(spec)
	if err != nil {
		return strings.TrimSpace(spec)
	}
	if p.Serial != "" {
		return "serial:" + p.Serial
	}
	return strconv.Itoa(p.Index)
}

// ErrNoDevice is returned when a spec matches no attached dongle.
var ErrNoDevice = errors.New("no matching RTL-SDR device")

// ResolveIn resolves spec against a device list. An index spec is returned
// as-is when devs is nil (enumeration unavailable).
func ResolveIn(spec string, devs []Device) (int, error) {
	p, err := Parse(spec)
	if err != nil {
		return -1, err
	}
	if p.Serial == "" {
		if devs != nil && p.Index >= len(devs) {
			return -1, fmt.Errorf("device %d: %w (%d attached)", p.Index, ErrNoDevice, len(devs))
		}
		return p.Index, nil
	}
	idx, n := -1, 0
	for _, d := range devs {
		if d.Serial == p.Serial {
			if idx < 0 {
				idx = d.Index
			}
			n++
		}
	}
	switch {
	case n == 0:
		return -1, fmt.Errorf("serial %q: %w", p.Serial, ErrNoDevice)
	case n > 1:
		return -1, fmt.Errorf("serial %q is shared by %d dongles; give them unique serials with rtl_eeprom -d N -s <serial>", p.Serial, n)
	}
	return idx, nil
}

// Resolve maps a spec to a device index at start time. Index specs work
// without enumeration (if rtl_test is missing); serial specs need it.
func Resolve(spec string) (int, error) {
	devs, err := List()
	if err != nil {
		p, perr := Parse(spec)
		if perr != nil {
			return -1, perr
		}
		if p.Serial == "" {
			return p.Index, nil
		}
		return -1, fmt.Errorf("resolve %q: %v", spec, err)
	}
	return ResolveIn(spec, devs)
}

// Key is the arbitration key for a spec: "idx:N" when it resolves to an
// attached device, otherwise the normalized spec. Two modules conflict when
// their keys are equal.
func Key(spec string) string {
	if idx, err := Resolve(spec); err == nil {
		return "idx:" + strconv.Itoa(idx)
	}
	return Normalize(spec)
}

// ParseList parses the device list librtlsdr tools print on stderr:
//
//	Found 2 device(s):
//	  0:  Realtek, RTL2838UHIDIR, SN: 00000001
//	  1:  Generic RTL2832U OEM
func ParseList(out string) []Device {
	devs := []Device{}
	sc := bufio.NewScanner(strings.NewReader(out))
	in := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "Found ") && strings.Contains(line, "device(s)") {
			in = true
			continue
		}
		if !in {
			continue
		}
		i := strings.Index(line, ":")
		if i <= 0 {
			if line == "" {
				break
			}
			continue
		}
		idx, err := strconv.Atoi(line[:i])
		if err != nil {
			break
		}
		rest := strings.TrimSpace(line[i+1:])
		d := Device{Index: idx}
		if j := strings.LastIndex(rest, "SN:"); j >= 0 {
			d.Serial = strings.TrimSpace(rest[j+3:])
			rest = strings.TrimSpace(rest[:j])
		}
		rest = strings.TrimSuffix(rest, ",")
		var parts []string
		for _, p := range strings.Split(rest, ",") {
			if p = strings.TrimSpace(p); p != "" {
				parts = append(parts, p)
			}
		}
		d.Name = strings.Join(parts, " ")
		if d.Name == "" {
			d.Name = "RTL-SDR #" + strconv.Itoa(idx)
		}
		devs = append(devs, d)
	}
	return devs
}

// listSerial never matches a real dongle, so rtl_test only prints the list.
const listSerial = "rfsuite-list-only"

var (
	listMu    sync.Mutex
	listCache []Device
	listErr   error
	listAt    time.Time
	listTTL   = 3 * time.Second
)

// List enumerates attached dongles (cached for a few seconds).
func List() ([]Device, error) {
	listMu.Lock()
	defer listMu.Unlock()
	if !listAt.IsZero() && time.Since(listAt) < listTTL {
		return listCache, listErr
	}
	listCache, listErr = enumerate()
	listAt = time.Now()
	return listCache, listErr
}

// FlushCache forces the next List call to re-enumerate.
func FlushCache() {
	listMu.Lock()
	listAt = time.Time{}
	listMu.Unlock()
}

func enumerate() ([]Device, error) {
	bin, err := exec.LookPath("rtl_test")
	if err != nil {
		return nil, fmt.Errorf("rtl_test not found in PATH (brew install librtlsdr / apt install rtl-sdr)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "-d", listSerial).CombinedOutput() // exits 1 by design
	if ctx.Err() != nil {
		return nil, fmt.Errorf("rtl_test timed out")
	}
	return ParseList(string(out)), nil
}
