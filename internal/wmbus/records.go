package wmbus

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
)

// Value is one decoded data record (EN 13757-3 DIF/VIF).
type Value struct {
	Name     string `json:"name"`
	Value    any    `json:"value"` // float64, string (dates, text, hex)
	Unit     string `json:"unit,omitempty"`
	Storage  int    `json:"storage,omitempty"`
	Tariff   int    `json:"tariff,omitempty"`
	Subunit  int    `json:"subunit,omitempty"`
	Function string `json:"function,omitempty"` // "" (instantaneous) | max | min | error
}

// Label is the display name: name plus function/storage/tariff qualifiers.
func (v Value) Label() string {
	s := v.Name
	if v.Function != "" {
		s += " (" + v.Function + ")"
	}
	if v.Storage > 0 {
		s += fmt.Sprintf(" [storage %d]", v.Storage)
	}
	if v.Tariff > 0 {
		s += fmt.Sprintf(" [tariff %d]", v.Tariff)
	}
	return s
}

type vifInfo struct {
	name string
	unit string
	exp  int    // value * 10^exp
	kind string // "" number | date | datetime | hex | text
}

// primaryVIF decodes the primary VIF table (EN 13757-3 table 10).
func primaryVIF(v byte) (vifInfo, bool) {
	v &= 0x7F
	n := int(v & 7)
	switch {
	case v <= 0x07:
		return vifInfo{"energy", "kWh", n - 6, ""}, true // Wh * 10^(n-3)
	case v <= 0x0F:
		return vifInfo{"energy", "MJ", n - 6, ""}, true // J * 10^n
	case v <= 0x17:
		return vifInfo{"volume", "m³", n - 6, ""}, true
	case v <= 0x1F:
		return vifInfo{"mass", "kg", n - 3, ""}, true
	case v <= 0x23:
		return vifInfo{"on_time", timeUnit(v), 0, ""}, true
	case v <= 0x27:
		return vifInfo{"operating_time", timeUnit(v), 0, ""}, true
	case v <= 0x2F:
		return vifInfo{"power", "W", n - 3, ""}, true
	case v <= 0x37:
		return vifInfo{"power", "J/h", n, ""}, true
	case v <= 0x3F:
		return vifInfo{"volume_flow", "m³/h", n - 6, ""}, true
	case v <= 0x47:
		return vifInfo{"volume_flow", "m³/min", n - 7, ""}, true
	case v <= 0x4F:
		return vifInfo{"volume_flow", "m³/s", n - 9, ""}, true
	case v <= 0x57:
		return vifInfo{"mass_flow", "kg/h", n - 3, ""}, true
	case v <= 0x5B:
		return vifInfo{"flow_temperature", "°C", int(v&3) - 3, ""}, true
	case v <= 0x5F:
		return vifInfo{"return_temperature", "°C", int(v&3) - 3, ""}, true
	case v <= 0x63:
		return vifInfo{"temperature_difference", "K", int(v&3) - 3, ""}, true
	case v <= 0x67:
		return vifInfo{"external_temperature", "°C", int(v&3) - 3, ""}, true
	case v <= 0x6B:
		return vifInfo{"pressure", "bar", int(v&3) - 3, ""}, true
	case v == 0x6C:
		return vifInfo{"date", "", 0, "date"}, true
	case v == 0x6D:
		return vifInfo{"datetime", "", 0, "datetime"}, true
	case v == 0x6E:
		return vifInfo{"hca_units", "", 0, ""}, true
	case v <= 0x73:
		return vifInfo{"averaging_duration", timeUnit(v), 0, ""}, true
	case v <= 0x77:
		return vifInfo{"actuality_duration", timeUnit(v), 0, ""}, true
	case v == 0x78:
		return vifInfo{"fabrication_no", "", 0, ""}, true
	case v == 0x79:
		return vifInfo{"enhanced_id", "", 0, ""}, true
	case v == 0x7A:
		return vifInfo{"bus_address", "", 0, ""}, true
	}
	return vifInfo{}, false
}

func timeUnit(v byte) string {
	return [4]string{"s", "min", "h", "d"}[v&3]
}

// fdVIF decodes the 0xFD extension table (EN 13757-3 table 14, common part).
func fdVIF(v byte) (vifInfo, bool) {
	v &= 0x7F
	switch {
	case v == 0x08:
		return vifInfo{"access_number", "", 0, ""}, true
	case v == 0x09:
		return vifInfo{"medium", "", 0, ""}, true
	case v == 0x0A:
		return vifInfo{"manufacturer", "", 0, ""}, true
	case v == 0x0B:
		return vifInfo{"parameter_set_id", "", 0, "hex"}, true
	case v == 0x0C:
		return vifInfo{"model_version", "", 0, ""}, true
	case v == 0x0D:
		return vifInfo{"hardware_version", "", 0, ""}, true
	case v == 0x0E:
		return vifInfo{"firmware_version", "", 0, ""}, true
	case v == 0x0F:
		return vifInfo{"software_version", "", 0, ""}, true
	case v == 0x10:
		return vifInfo{"customer_location", "", 0, ""}, true
	case v == 0x11:
		return vifInfo{"customer", "", 0, ""}, true
	case v == 0x16:
		return vifInfo{"password", "", 0, "hex"}, true
	case v == 0x17:
		return vifInfo{"error_flags", "", 0, "hex"}, true
	case v == 0x1A:
		return vifInfo{"digital_output", "", 0, "hex"}, true
	case v == 0x1B:
		return vifInfo{"digital_input", "", 0, "hex"}, true
	case v == 0x3A:
		return vifInfo{"dimensionless", "", 0, ""}, true
	case v >= 0x40 && v <= 0x4F:
		return vifInfo{"voltage", "V", int(v&0x0F) - 9, ""}, true
	case v >= 0x50 && v <= 0x5F:
		return vifInfo{"current", "A", int(v&0x0F) - 12, ""}, true
	case v == 0x60:
		return vifInfo{"reset_counter", "", 0, ""}, true
	case v == 0x61:
		return vifInfo{"cumulation_counter", "", 0, ""}, true
	case v >= 0x6C && v <= 0x6F:
		return vifInfo{"battery_operating_time", timeUnit(v), 0, ""}, true
	case v == 0x70:
		return vifInfo{"battery_change_date", "", 0, "datetime"}, true
	case v == 0x74:
		return vifInfo{"remaining_battery_life", "d", 0, ""}, true
	}
	return vifInfo{fmt.Sprintf("vif_fd%02x", v), "", 0, ""}, false
}

// fbVIF decodes the 0xFB extension table (EN 13757-3 table 12, common part).
func fbVIF(v byte) (vifInfo, bool) {
	v &= 0x7F
	n := int(v & 1)
	switch {
	case v <= 0x01:
		return vifInfo{"energy", "MWh", n - 1, ""}, true
	case v == 0x08 || v == 0x09:
		return vifInfo{"energy", "GJ", n - 1, ""}, true
	case v == 0x10 || v == 0x11:
		return vifInfo{"volume", "m³", n + 2, ""}, true
	case v == 0x18 || v == 0x19:
		return vifInfo{"mass", "t", n + 2, ""}, true
	case v == 0x1A || v == 0x1B:
		return vifInfo{"relative_humidity", "%", n - 1, ""}, true
	case v == 0x28 || v == 0x29:
		return vifInfo{"power", "MW", n - 1, ""}, true
	case v == 0x30 || v == 0x31:
		return vifInfo{"power", "GJ/h", n - 1, ""}, true
	case v >= 0x58 && v <= 0x5B:
		return vifInfo{"flow_temperature", "°F", int(v&3) - 3, ""}, true
	case v >= 0x5C && v <= 0x5F:
		return vifInfo{"return_temperature", "°F", int(v&3) - 3, ""}, true
	case v >= 0x64 && v <= 0x67:
		return vifInfo{"external_temperature", "°F", int(v&3) - 3, ""}, true
	}
	return vifInfo{fmt.Sprintf("vif_fb%02x", v), "", 0, ""}, false
}

// dataLen returns the byte length of a DIF data field coding (-1 =
// variable, -2 = special).
func dataLen(dif byte) int {
	return [16]int{0, 1, 2, 3, 4, 4, 6, 8, 0, 1, 2, 3, 4, -1, 6, -2}[dif&0x0F]
}

// DecodeRecords decodes application data records (after decryption). It
// stops at manufacturer-specific data (DIF 0x0F/0x1F) and returns what it
// decoded so far together with an error for malformed input.
func DecodeRecords(b []byte) ([]Value, error) {
	var out []Value
	i := 0
	for i < len(b) {
		dif := b[i]
		i++
		if dif == 0x2F { // idle filler
			continue
		}
		if dif == 0x0F || dif == 0x1F { // manufacturer specific data to the end
			if i < len(b) {
				out = append(out, Value{Name: "manufacturer_data", Value: fmt.Sprintf("%d bytes", len(b)-i)})
			}
			return out, nil
		}
		if dif&0x0F == 0x0F { // other specials (0x2F handled, 0x7F global readout)
			continue
		}
		v := Value{Storage: int(dif>>6) & 1}
		switch (dif >> 4) & 3 {
		case 1:
			v.Function = "max"
		case 2:
			v.Function = "min"
		case 3:
			v.Function = "error"
		}
		ext := dif&0x80 != 0
		for n := 0; ext; n++ {
			if i >= len(b) || n >= 10 {
				return out, fmt.Errorf("wmbus: truncated DIFE at %d", i)
			}
			e := b[i]
			i++
			v.Storage |= int(e&0x0F) << (1 + 4*n)
			v.Tariff |= int(e>>4&3) << (2 * n)
			v.Subunit |= int(e>>6&1) << n
			ext = e&0x80 != 0
		}
		if i >= len(b) {
			return out, fmt.Errorf("wmbus: truncated VIF at %d", i)
		}
		vif := b[i]
		i++
		var info vifInfo
		var ok bool
		var plain string
		switch vif & 0x7F {
		case 0x7D: // 0xFD extension table
			if i >= len(b) {
				return out, fmt.Errorf("wmbus: truncated VIFE at %d", i)
			}
			info, ok = fdVIF(b[i])
			vif = b[i]
			i++
		case 0x7B: // 0xFB extension table
			if i >= len(b) {
				return out, fmt.Errorf("wmbus: truncated VIFE at %d", i)
			}
			info, ok = fbVIF(b[i])
			vif = b[i]
			i++
		case 0x7C: // plain-text VIF: length + reversed ASCII
			if i >= len(b) || i+1+int(b[i]) > len(b) {
				return out, fmt.Errorf("wmbus: truncated plain-text VIF at %d", i)
			}
			n := int(b[i])
			r := make([]byte, n)
			for k := 0; k < n; k++ {
				r[k] = b[i+n-k]
			}
			plain = string(r)
			i += 1 + n
			info, ok = vifInfo{plain, "", 0, ""}, true
		case 0x7E:
			info, ok = vifInfo{"any", "", 0, ""}, true
		case 0x7F:
			info, ok = vifInfo{"manufacturer_specific", "", 0, "hex"}, true
		default:
			info, ok = primaryVIF(vif)
			if !ok {
				info = vifInfo{fmt.Sprintf("vif_%02x", vif&0x7F), "", 0, ""}
			}
		}
		_ = ok
		// skip VIFE chain (combinable extensions are not interpreted)
		for vif&0x80 != 0 {
			if i >= len(b) {
				return out, fmt.Errorf("wmbus: truncated VIFE at %d", i)
			}
			vif = b[i]
			i++
		}
		n := dataLen(dif)
		var data []byte
		switch n {
		case -2:
			continue
		case -1: // LVAR
			if i >= len(b) {
				return out, fmt.Errorf("wmbus: truncated LVAR at %d", i)
			}
			lv := int(b[i])
			i++
			switch {
			case lv <= 0xBF:
				n = lv
				if i+n > len(b) {
					return out, fmt.Errorf("wmbus: truncated text at %d", i)
				}
				r := make([]byte, n)
				for k := 0; k < n; k++ {
					r[k] = b[i+n-1-k]
				}
				i += n
				v.Name, v.Value = info.name, strings.TrimSpace(string(r))
				if !printable(r) {
					v.Value = fmt.Sprintf("%X", b[i-n:i])
				}
				out = append(out, v)
				continue
			case lv >= 0xC0 && lv <= 0xDF, lv >= 0xE0 && lv <= 0xEF:
				n = lv & 0x0F
				info.kind = "hex"
			default:
				return out, fmt.Errorf("wmbus: unsupported LVAR 0x%02x", lv)
			}
		}
		if i+n > len(b) {
			return out, fmt.Errorf("wmbus: truncated data at %d", i)
		}
		data = b[i : i+n]
		i += n
		v.Name, v.Unit = info.name, info.unit
		v.Value = decodeData(dif, data, info)
		if v.Value == nil {
			continue // DIF 0x08 selection for readout / no data
		}
		out = append(out, v)
	}
	return out, nil
}

func decodeData(dif byte, d []byte, info vifInfo) any {
	if len(d) == 0 {
		return nil
	}
	switch info.kind {
	case "hex":
		return fmt.Sprintf("%X", reverse(d))
	case "date":
		if len(d) >= 2 {
			return dateG(d)
		}
	case "datetime":
		switch len(d) {
		case 4:
			return dateF(d)
		case 6:
			return dateI(d)
		case 2:
			return dateG(d)
		}
	}
	var x float64
	switch c := dif & 0x0F; c {
	case 1, 2, 3, 4, 6, 7:
		x = float64(signed(d))
	case 5:
		x = float64(math.Float32frombits(binary.LittleEndian.Uint32(d)))
	case 9, 10, 11, 12, 14:
		var ok bool
		if x, ok = bcd(d); !ok {
			return fmt.Sprintf("%X", reverse(d))
		}
	default:
		return fmt.Sprintf("%X", reverse(d))
	}
	if info.exp != 0 {
		x *= math.Pow10(info.exp)
		// tidy float noise from the scaling (e.g. 0.30000000000000004)
		if info.exp < 0 {
			p := math.Pow10(-info.exp)
			x = math.Round(x*p) / p
		}
	}
	return x
}

func reverse(d []byte) []byte {
	r := make([]byte, len(d))
	for i := range d {
		r[i] = d[len(d)-1-i]
	}
	return r
}

func signed(d []byte) int64 {
	var u uint64
	for i := len(d) - 1; i >= 0; i-- {
		u = u<<8 | uint64(d[i])
	}
	bits := uint(len(d) * 8)
	if bits < 64 && u&(1<<(bits-1)) != 0 {
		u |= ^uint64(0) << bits
	}
	return int64(u)
}

// bcd decodes little-endian BCD; a top nibble 0xF marks a negative value.
func bcd(d []byte) (float64, bool) {
	var x float64
	neg := false
	for i := len(d) - 1; i >= 0; i-- {
		hi, lo := d[i]>>4, d[i]&0x0F
		if i == len(d)-1 && hi == 0x0F {
			neg, hi = true, 0
		}
		if hi > 9 || lo > 9 {
			return 0, false
		}
		x = x*100 + float64(hi)*10 + float64(lo)
	}
	if neg {
		x = -x
	}
	return x, true
}

// dateG: type G compound (16 bit) date.
func dateG(d []byte) string {
	day := d[0] & 0x1F
	mon := d[1] & 0x0F
	yr := int(d[0]&0xE0)>>5 | int(d[1]&0xF0)>>1
	return fmt.Sprintf("%04d-%02d-%02d", 2000+yr, mon, day)
}

// dateF: type F compound (32 bit) date and time.
func dateF(d []byte) string {
	mi := d[0] & 0x3F
	h := d[1] & 0x1F
	day := d[2] & 0x1F
	mon := d[3] & 0x0F
	yr := int(d[2]&0xE0)>>5 | int(d[3]&0xF0)>>1
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d", 2000+yr, mon, day, h, mi)
}

// dateI: type I (48 bit) date and time with seconds.
func dateI(d []byte) string {
	s := d[0] & 0x3F
	mi := d[1] & 0x3F
	h := d[2] & 0x1F
	day := d[3] & 0x1F
	mon := d[4] & 0x0F
	yr := int(d[3]&0xE0)>>5 | int(d[4]&0xF0)>>1
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", 2000+yr, mon, day, h, mi, s)
}

func printable(b []byte) bool {
	for _, c := range b {
		if c < 0x20 || c > 0x7E {
			return false
		}
	}
	return true
}
