// iotsim synthesizes an rtl_433-style JSON-lines replay file of ISM/IoT
// traffic around a Stockholm flat: neighbours' weather stations and
// thermometers, cars passing with tyre-pressure sensors, a doorbell and
// door sensors, and Wireless M-Bus water/heat meters (mode 5 encrypted).
// One meter, ID 76543210, is "your own": its test key is in
// testdata/iot-sim-config.json, so decryption can be tried without
// hardware. All IDs and keys are made up.
//
// Usage: go run ./tools/iotsim -o testdata/iot-sample.jsonl -dur 600
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"math/rand/v2"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/hugodrak/rfSuite/internal/wmbus"
)

// OwnMeterID / OwnMeterKey: the simulated meter the fixture config owns.
const (
	OwnMeterID  = "76543210"
	OwnMeterKey = "5A1E7E57C0FFEE00112233445566778F" // test key, simulator only
)

type ev struct {
	t time.Time
	m map[string]any
}

type gen struct {
	rng  *rand.Rand
	t0   time.Time
	dur  float64
	out  []ev
	keys map[string][]byte
}

func (g *gen) emit(at float64, freqMHz float64, rssi float64, mod string, proto int, f map[string]any) {
	if at < 0 || at >= g.dur {
		return
	}
	t := g.t0.Add(time.Duration(at * float64(time.Second)))
	noise := -32.0 + g.rng.NormFloat64()*0.6
	m := map[string]any{"time": fmt.Sprintf("%d.%06d", t.Unix(), t.Nanosecond()/1000), "protocol": proto,
		"mod": mod, "freq": round(freqMHz+g.rng.NormFloat64()*0.01, 3), "rssi": round(math.Min(-0.1, rssi/2+g.rng.NormFloat64()*1.2), 1),
		"noise": round(noise, 1)}
	m["snr"] = round(m["rssi"].(float64)-noise, 1)
	for k, v := range f {
		m[k] = v
	}
	g.out = append(g.out, ev{t, m})
}

func round(v float64, d int) float64 { p := math.Pow10(d); return math.Round(v*p) / p }

// periodic schedules a sensor every period s (with jitter) for the whole run.
func (g *gen) periodic(period, jitter float64, fn func(at float64, i int)) {
	at := g.rng.Float64() * period
	for i := 0; at < g.dur; i++ {
		fn(at, i)
		at += period + (g.rng.Float64()*2-1)*jitter
	}
}

func main() {
	out := flag.String("o", "testdata/iot-sample.jsonl", "output file")
	dur := flag.Float64("dur", 600, "duration in seconds")
	seed := flag.Uint64("seed", 433, "random seed")
	flag.Parse()
	g := &gen{rng: rand.New(rand.NewPCG(*seed, 868)), t0: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC), dur: *dur}
	g.weather()
	g.thermometers()
	g.tpms()
	g.remotes()
	g.meters()
	sort.SliceStable(g.out, func(i, j int) bool { return g.out[i].t.Before(g.out[j].t) })
	f, err := os.Create(*out)
	if err != nil {
		log.Fatal(err)
	}
	w := bufio.NewWriter(f)
	fmt.Fprintf(w, "# rfSuite iotsim: synthetic rtl_433 -F json -M time:unix:usec -M level -M protocol output (%d events, %.0f s). All devices are made up.\n", len(g.out), *dur)
	for _, e := range g.out {
		b, _ := json.Marshal(e.m)
		w.Write(b)
		w.WriteByte('\n')
	}
	if err := w.Flush(); err != nil {
		log.Fatal(err)
	}
	f.Close()
	log.Printf("wrote %d events (%.1f/min) to %s", len(g.out), float64(len(g.out))/(*dur/60), *out)
}

func (g *gen) weather() {
	// Fine Offset WH24 (every 16 s), Bresser 6-in-1 (12 s), Oregon WGR800 wind
	temp := 1.5
	g.periodic(48, 2, func(at float64, i int) {
		temp += g.rng.NormFloat64() * 0.05
		g.emit(at, 433.92, -18, "FSK", 78, map[string]any{"model": "Fineoffset-WH24", "id": 140, "battery_ok": 1,
			"temperature_C": round(temp, 1), "humidity": 87, "wind_dir_deg": 225 + g.rng.IntN(30), "wind_avg_m_s": round(3.1+g.rng.Float64(), 1),
			"wind_max_m_s": round(5.2+g.rng.Float64()*2, 1), "rain_mm": round(12.4+float64(i)*0.1, 1), "uv": 1, "uvi": 0.2, "light_lux": round(3200+g.rng.Float64()*400, 0), "mic": "CRC"})
	})
	t2 := 0.8
	g.periodic(36, 3, func(at float64, i int) {
		t2 += g.rng.NormFloat64() * 0.05
		g.emit(at, 433.92, -24, "FSK", 172, map[string]any{"model": "Bresser-6in1", "id": 302875466, "channel": 0, "battery_ok": 1,
			"temperature_C": round(t2, 1), "humidity": 91, "sensor_type": 1, "wind_max_m_s": round(4+g.rng.Float64()*2, 1), "wind_avg_m_s": round(2.2+g.rng.Float64(), 1),
			"wind_dir_deg": 200 + g.rng.IntN(40), "rain_mm": 220.4, "startup": 0, "mic": "CRC"})
	})
	g.periodic(42, 2, func(at float64, i int) {
		g.emit(at, 433.92, -29, "OOK", 12, map[string]any{"model": "Oregon-WGR800", "id": 121, "channel": 0, "battery_ok": 1,
			"wind_max_m_s": round(6+g.rng.Float64()*3, 1), "wind_avg_m_s": round(3+g.rng.Float64()*2, 1), "wind_dir_deg": float64(180 + g.rng.IntN(90))})
	})
}

func (g *gen) thermometers() {
	type th struct {
		model     string
		id, ch    int
		t, h      float64
		rssi      float64
		period    float64
		proto     int
		hasHum    bool
		batteryOK int
	}
	list := []th{
		{"Nexus-TH", 147, 1, 21.4, 38, -12, 56, 19, true, 1},
		{"Nexus-TH", 33, 2, 4.2, 81, -31, 57, 19, true, 1},
		{"LaCrosse-TX141THBv2", 221, 0, 22.8, 35, -21, 50, 73, true, 1},
		{"Prologue-TH", 9, 3, 19.6, 44, -27, 53, 3, true, 0},
		{"Inkbird-ITH20R", 49821, 0, 3.9, 0, -35, 60, 162, false, 1},
		{"Ambientweather-F007TH", 88, 5, 23.3, 33, -33, 58, 20, true, 1},
	}
	for _, s := range list {
		s := s
		g.periodic(s.period, 2, func(at float64, i int) {
			s.t += g.rng.NormFloat64() * 0.04
			f := map[string]any{"model": s.model, "id": s.id, "battery_ok": s.batteryOK, "temperature_C": round(s.t, 1), "mic": "CHECKSUM"}
			if s.ch > 0 {
				f["channel"] = s.ch
			}
			if s.hasHum {
				f["humidity"] = math.Round(s.h + g.rng.NormFloat64()*0.5)
			}
			g.emit(at, 433.92, s.rssi, "OOK", s.proto, f)
		})
	}
}

func (g *gen) tpms() {
	// cars passing on the street: 2-4 of their sensors heard during ~20 s
	type car struct {
		model string
		proto int
		kpa   float64
	}
	cars := []car{{"Schrader-EG53MA4", 95, 230}, {"Toyota", 88, 240}, {"Renault", 90, 220}, {"Citroen", 82, 250}, {"Ford", 89, 235}, {"PMV-107J", 110, 245}}
	for k := 0; k < 5; k++ {
		c := cars[g.rng.IntN(len(cars))]
		start := g.rng.Float64() * (g.dur - 30)
		wheels := 2 + g.rng.IntN(3)
		for w := 0; w < wheels; w++ {
			id := fmt.Sprintf("%08x", g.rng.Uint32())
			for n := 0; n < 1+g.rng.IntN(3); n++ {
				f := map[string]any{"model": c.model, "type": "TPMS", "id": id, "pressure_kPa": round(c.kpa+g.rng.NormFloat64()*6, 1),
					"temperature_C": float64(6 + g.rng.IntN(6)), "mic": "CRC"}
				if c.model == "Renault" || c.model == "Toyota" {
					f["status"] = 0
				}
				g.emit(start+g.rng.Float64()*20, 433.92, -38+g.rng.Float64()*14, "FSK", c.proto, f)
			}
		}
	}
}

func (g *gen) remotes() {
	// a doorbell pressed a few times, a door sensor, a neighbour's remote
	for _, at := range []float64{75, 310, 312, 540} {
		g.emit(at, 433.92, -25, "OOK", 30, map[string]any{"model": "Honeywell-ActivLink", "subtype": "Doorbell", "id": 50227, "class": "Doorbell",
			"alert": "High", "secret_knock": 0, "relay": 0, "battery_ok": 1, "mic": "PARITY"})
	}
	for _, at := range []float64{120, 125, 400, 404} {
		opened := 1
		if int(at)%2 == 1 {
			opened = 0
		}
		g.emit(at, 433.92, -30, "OOK", 67, map[string]any{"model": "Kerui-Security", "id": 588821, "cmd": 14 - 4*opened, "opened": opened,
			"state": map[int]string{0: "close", 1: "open"}[opened]})
	}
	for _, at := range []float64{200, 201, 470} {
		g.emit(at, 433.92, -41, "OOK", 30, map[string]any{"model": "Generic-Remote", "id": 21845, "cmd": 192, "tristate": "Z0Z0Z0Z0Z00F"})
	}
	g.periodic(90, 5, func(at float64, i int) { // a door/window sensor heartbeat
		g.emit(at, 433.92, -36, "OOK", 120, map[string]any{"model": "Interlogix-Security", "subtype": "contact", "id": "9a1e33",
			"battery_ok": 1, "loop1": "closed", "loop2": "open", "loop3": "open", "tamper": "closed", "mic": "PARITY"})
	})
}

// ---------- Wireless M-Bus ----------

func mfield(code string) uint16 {
	return uint16(code[0]-64)<<10 | uint16(code[1]-64)<<5 | uint16(code[2]-64)
}

func bcdID(id string) []byte {
	b, _ := hex.DecodeString(id)
	return []byte{b[3], b[2], b[1], b[0]}
}

func le32(v uint32) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, v); return b }
func le16(v uint16) []byte { b := make([]byte, 2); binary.LittleEndian.PutUint16(b, v); return b }

// typeF encodes a type F date/time.
func typeF(t time.Time) []byte {
	y := t.Year() - 2000
	return []byte{byte(t.Minute()), byte(t.Hour()), byte(t.Day()) | byte(y&7)<<5, byte(t.Month()) | byte(y>>3)<<4}
}

type meter struct {
	man, id string
	ver     byte
	typ     byte
	key     []byte
	heat    bool
	period  float64
	rssi    float64
	vol     float64 // m³
	energy  float64 // kWh
}

func (g *gen) meters() {
	ms := []*meter{
		{man: "KAM", id: OwnMeterID, ver: 0x1B, typ: 0x16, period: 16, rssi: -22, vol: 412.337},              // own cold-water meter
		{man: "KAM", id: "76543221", ver: 0x1B, typ: 0x06, period: 16, rssi: -27, vol: 133.02},               // neighbour warm water
		{man: "APA", id: "03581267", ver: 0x05, typ: 0x07, period: 32, rssi: -40, vol: 1207.5},               // neighbour water
		{man: "LSE", id: "68124400", ver: 0x07, typ: 0x04, heat: true, period: 60, rssi: -34, energy: 18233}, // building heat meter
		{man: "TCH", id: "14100277", ver: 0x94, typ: 0x08, period: 120, rssi: -45},                           // heat cost allocator
	}
	own, _ := hex.DecodeString(OwnMeterKey)
	for _, m := range ms {
		m.key = make([]byte, 16)
		for i := range m.key {
			m.key[i] = byte(g.rng.IntN(256)) // unknown to us: the neighbours' keys
		}
		if m.id == OwnMeterID {
			m.key = own
		}
		m := m
		acc := byte(g.rng.IntN(256))
		g.periodic(m.period, 1, func(at float64, i int) {
			acc++
			t := g.t0.Add(time.Duration(at * float64(time.Second)))
			m.vol += g.rng.Float64() * 0.004
			m.energy += g.rng.Float64() * 0.3
			var rec []byte
			rec = append(rec, 0x2F, 0x2F)
			switch {
			case m.heat:
				rec = append(rec, 0x04, 0x06)
				rec = append(rec, le32(uint32(m.energy))...)
				rec = append(rec, 0x04, 0x14)
				rec = append(rec, le32(uint32(m.energy*0.09*100))...)
				rec = append(rec, 0x02, 0x5A)
				rec = append(rec, le16(uint16(552+g.rng.IntN(10)))...)
				rec = append(rec, 0x02, 0x5E)
				rec = append(rec, le16(uint16(301+g.rng.IntN(10)))...)
				rec = append(rec, 0x02, 0x2B)
				rec = append(rec, le16(uint16(2400+g.rng.IntN(300)))...)
			case m.typ == 0x08:
				rec = append(rec, 0x02, 0x6E)
				rec = append(rec, le16(uint16(120+i/10))...)
				rec = append(rec, 0x42, 0x6C, 0x9F, 0x2C) // set date 2025-12-31 (storage 1)
				rec = append(rec, 0x42, 0x6E)
				rec = append(rec, le16(812)...)
			default:
				rec = append(rec, 0x04, 0x13)
				rec = append(rec, le32(uint32(m.vol*1000))...)
				rec = append(rec, 0x02, 0x3B)
				rec = append(rec, le16(uint16(g.rng.IntN(3)*120))...)
				rec = append(rec, 0x44, 0x13)
				rec = append(rec, le32(uint32((m.vol-21.4)*1000))...)
			}
			rec = append(rec, 0x04, 0x6D)
			rec = append(rec, typeF(t)...)
			rec = append(rec, 0x02, 0xFD, 0x17, 0x00, 0x00)
			addr := append(le16(mfield(m.man)), bcdID(m.id)...)
			addr = append(addr, m.ver, m.typ)
			enc, nb, err := wmbus.Encrypt5(m.key, addr, acc, rec)
			if err != nil {
				log.Fatal(err)
			}
			cw := le16(uint16(5)<<8 | uint16(nb)<<4)
			frame := append([]byte{0, 0x44}, addr...)
			frame = append(frame, 0x7A, acc, 0x00)
			frame = append(frame, cw...)
			frame = append(frame, enc...)
			frame[0] = byte(len(frame) - 1)
			idn, _ := strconv.Atoi(m.id)
			g.emit(at, 868.95, m.rssi, "FSK", 104, map[string]any{"model": "Wireless-MBus", "mode": "T1", "M": m.man, "id": idn,
				"version": int(m.ver), "type": fmt.Sprintf("0x%02X", m.typ), "type_string": wmbus.DeviceType(m.typ), "C": "0x44",
				"data_length": len(frame), "data": hex.EncodeToString(frame), "mic": "CRC"})
		})
	}
}
