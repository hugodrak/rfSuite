package config

import (
	"slices"
	"strings"

	"github.com/hugodrak/rfSuite/internal/sdr"
)

// IoTMeterKey is the user's AES key for one of their own Wireless M-Bus
// meters. Keys are secrets: masked in GET /api/config, never logged.
type IoTMeterKey struct {
	ID    string `json:"id"`  // 8-digit meter ID as printed on the meter
	Key   string `json:"key"` // 32 hex chars (AES-128)
	Label string `json:"label"`
}

// IoT is the ISM / IoT sensor module (rtl_433 + Wireless M-Bus).
type IoT struct {
	// rtl433 (spawn rtl_433, default) | replay (rtl_433 JSON lines file) |
	// net (rtl_433 -F json over TCP host:port, or "udp:host:port" to listen)
	Source  string   `json:"source"`
	Addr    string   `json:"addr"`
	File    string   `json:"file"`
	Device  sdr.Spec `json:"device"`
	BiasTee bool     `json:"bias_tee"`
	Gain    string   `json:"gain"` // "" / "auto" = tuner AGC, or dB e.g. "40.2"
	PPM     int      `json:"ppm"`
	// Preset: 433 | 868 (868.95 MHz, wM-Bus T1/C1) | 868s (868.3 MHz
	// sensors) | 915 | 345 | hop (433.92 <-> 868.95). FreqHz, when set,
	// overrides the preset; HopS is the hop interval with several freqs.
	Preset     string   `json:"preset"`
	FreqHz     []int64  `json:"freq_hz"`
	HopS       int      `json:"hop_s"`
	SampleRate int      `json:"sample_rate"` // 0 = per preset
	Protocols  []string `json:"protocols"`   // rtl_433 -R list; empty = rtl_433 defaults
	ExpireMin  int      `json:"expire_min"`  // forget devices not heard for this long (own devices are kept)
	// MeterKeys: decryption keys for the user's own meters only.
	MeterKeys []IoTMeterKey `json:"meter_keys"`
	Autostart bool          `json:"autostart"`
	RateMS    int           `json:"rate_ms"` // UI stream interval
}

// DefaultIoT is the default IoT section.
func DefaultIoT() IoT {
	return IoT{
		Source:    "rtl433",
		Device:    "0",
		Gain:      "auto",
		Preset:    "433",
		HopS:      30,
		ExpireMin: 360,
		MeterKeys: []IoTMeterKey{},
		RateMS:    1000,
	}
}

func init() {
	RegisterSecret(SecretField{
		Name: "iot.meter_keys",
		Fields: func(c *Config) []*string {
			out := make([]*string, len(c.IoT.MeterKeys))
			for i := range c.IoT.MeterKeys {
				out[i] = &c.IoT.MeterKeys[i].Key
			}
			return out
		},
		Clone: func(c *Config) {
			c.IoT.MeterKeys = append([]IoTMeterKey(nil), c.IoT.MeterKeys...)
		},
		Restore: restoreIoTKeys,
	})
}

// restoreIoTKeys pairs masked meter keys with the stored ones by meter ID
// (not by position, so removing or reordering rows can never move a key
// to another meter); used by RestoreSecrets. A masked key whose ID has no
// stored key becomes "".
func restoreIoTKeys(stored Config, next *Config) {
	byID := map[string]string{}
	for _, k := range stored.IoT.MeterKeys {
		byID[NormMeterID(k.ID)] = k.Key
	}
	for i := range next.IoT.MeterKeys {
		k := &next.IoT.MeterKeys[i]
		if k.Key == RedactedToken {
			k.Key = byID[NormMeterID(k.ID)]
		}
	}
}

// NormMeterID normalises a meter ID for matching: trimmed, upper case,
// left-padded with zeros to 8 digits.
func NormMeterID(id string) string {
	id = strings.ToUpper(strings.TrimSpace(id))
	for len(id) < 8 {
		id = "0" + id
	}
	return id
}

// IoTNeedsRestart reports whether a running IoT module must restart to
// apply the change from a to b (meter keys, labels and expiry apply live).
func IoTNeedsRestart(a, b IoT) bool {
	return a.Source != b.Source || a.Addr != b.Addr || a.File != b.File ||
		sdr.Normalize(string(a.Device)) != sdr.Normalize(string(b.Device)) || a.BiasTee != b.BiasTee ||
		a.Gain != b.Gain || a.PPM != b.PPM || a.Preset != b.Preset || a.HopS != b.HopS || a.SampleRate != b.SampleRate ||
		!slices.Equal(a.FreqHz, b.FreqHz) || !slices.Equal(a.Protocols, b.Protocols)
}
