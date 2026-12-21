package iot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Event is one decoded rtl_433 JSON line.
type Event struct {
	T        time.Time
	Model    string
	ID       string
	Channel  string
	Protocol int
	FreqHz   int64
	RSSI     *float64
	SNR      *float64
	Noise    *float64
	// Fields is the payload without the metadata keys (time, level, protocol).
	Fields map[string]any
}

var errNoModel = errors.New("not a device event")

// metaKeys are rtl_433 metadata (-M time/level/protocol) kept out of Fields.
var metaKeys = map[string]bool{"time": true, "protocol": true, "mod": true, "freq": true, "freq1": true, "freq2": true,
	"rssi": true, "snr": true, "noise": true}

// ParseEvent decodes one rtl_433 -F json line. Numbers are kept as float64
// except identifier fields, which keep their exact text. If useNow is set
// (replay) the event time is now.
func ParseEvent(line []byte, now time.Time, useNow bool) (*Event, error) {
	line = bytes.TrimSpace(line)
	if i := bytes.IndexByte(line, '{'); i > 0 { // syslog framing
		line = line[i:]
	}
	if len(line) == 0 || line[0] != '{' {
		return nil, errNoModel
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	model, _ := raw["model"].(string)
	if model == "" {
		return nil, errNoModel
	}
	e := &Event{T: now, Model: model, Fields: make(map[string]any, len(raw))}
	if !useNow {
		if t, ok := parseTime(raw["time"]); ok {
			e.T = t
		}
	}
	for _, k := range []string{"id", "sid", "house_id", "address", "device", "code"} {
		if v, ok := raw[k]; ok {
			e.ID = text(v)
			break
		}
	}
	if v, ok := raw["channel"]; ok {
		e.Channel = text(v)
	}
	if n, ok := num(raw["protocol"]); ok {
		e.Protocol = int(n)
	}
	if f, ok := num(raw["freq"]); ok {
		e.FreqHz = mhzToHz(f)
	} else if f, ok := num(raw["freq1"]); ok {
		e.FreqHz = mhzToHz(f)
	}
	e.RSSI, e.SNR, e.Noise = numPtr(raw["rssi"]), numPtr(raw["snr"]), numPtr(raw["noise"])
	for k, v := range raw {
		if metaKeys[k] {
			continue
		}
		if n, ok := v.(json.Number); ok {
			if f, err := n.Float64(); err == nil && k != "id" {
				e.Fields[k] = f
				continue
			}
			e.Fields[k] = n.String()
			continue
		}
		e.Fields[k] = v
	}
	if id, ok := raw["id"].(json.Number); ok {
		e.Fields["id"] = id.String()
	}
	return e, nil
}

// mhzToHz: rtl_433 reports freq in MHz; values above 10000 are taken as Hz.
func mhzToHz(f float64) int64 {
	if f > 10000 {
		return int64(math.Round(f))
	}
	return int64(math.Round(f * 1e6))
}

func parseTime(v any) (time.Time, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case json.Number:
		s = x.String()
	default:
		return time.Time{}, false
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 1e9 {
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(frac*1e9)), true
	}
	for _, l := range []string{"2006-01-02 15:04:05.999999", "2006-01-02T15:04:05.999999", "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func text(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case float64:
		return x, true
	}
	return 0, false
}

func numPtr(v any) *float64 {
	if f, ok := num(v); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		f = math.Round(f*10) / 10
		return &f
	}
	return nil
}

// Categories, in UI order.
var Categories = []string{"weather", "temperature", "tpms", "remote", "security", "meter", "other"}

func hasAny(f map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := f[k]; ok {
			return true
		}
	}
	return false
}

func containsAny(s string, subs ...string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// Categorize groups a device by its rtl_433 model name and fields.
func Categorize(model string, f map[string]any) string {
	m := strings.ToLower(model)
	typ, _ := f["type"].(string)
	switch {
	case strings.Contains(m, "tpms") || typ == "TPMS":
		return "tpms"
	case strings.Contains(m, "mbus") || containsAny(m, "ert-", "efergy", "currentcost", "emontx", "meter", "elv-em", "ampy", "neptune", "itron") ||
		hasAny(f, "energy_kWh", "power_W", "consumption", "Consumption", "current_A", "cumulative_kWh", "impulses", "pulsecount", "total_m3", "volume_m3"):
		return "meter"
	case containsAny(m, "wh1080", "wh24", "wh65", "wh31", "ws-", "ws2", "ws3", "ws6", "ws7", "wmr", "5n1", "atlas", "bresser-6in1", "bresser-5in1", "bresser-7in1") ||
		hasAny(f, "wind_avg_km_h", "wind_avg_m_s", "wind_max_m_s", "wind_speed_kph", "wind_avg_mi_h", "wind_dir_deg", "rain_mm", "rain_in", "rain_rate_mm_h", "uv", "uvi", "light_lux", "pressure_hPa"):
		return "weather"
	case containsAny(m, "door", "window", "pir", "smoke", "security", "alarm", "motion", "contact", "leak", "water-sensor") ||
		hasAny(f, "contact_open", "opened", "alarm", "tamper", "motion", "reed_open", "smoke", "water", "secret_knock"):
		return "security"
	case hasAny(f, "temperature_C", "temperature_F", "humidity", "temperature_1_C", "temperature1_C", "moisture"):
		return "temperature"
	case containsAny(m, "remote", "doorbell", "switch", "button", "keyfob", "chime", "bell", "smartbell", "dimmer", "activlink") ||
		hasAny(f, "button", "cmd", "command", "code", "rbutton", "button_id", "event"):
		return "remote"
	}
	return "other"
}

// numericField reports whether a payload key is a measurement worth a
// history sparkline (not an identifier or counter-like field).
var numericRe = regexp.MustCompile(`(?i)(_C|_F|_K|humidity(_\d)?|_hPa|_kPa|_PSI|_bar|_km_h|_m_s|_mi_h|_mm|_in|_mm_h|_in_h|^uvi?|_lux|^lux|_W|_kW|_kWh|_mV|_V|_A|moisture|_cm|_ug_m3|_ppm|_deg)$`)

func numericField(k string) bool {
	switch k {
	case "id", "channel", "subtype", "sequence", "seq", "button", "battery_ok", "mic", "protocol", "rid", "counter":
		return false
	}
	return numericRe.MatchString(k)
}
