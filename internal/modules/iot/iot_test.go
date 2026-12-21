package iot

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
)

const (
	ownID  = "76543210" // see tools/iotsim
	ownKey = "5A1E7E57C0FFEE00112233445566778F"
)

func TestParseEvent(t *testing.T) {
	line := `{"time":"1797768005.589786","protocol":20,"mod":"OOK","freq":433.922,"rssi":-12.3,"snr":19.9,"noise":-32.2,"model":"Ambientweather-F007TH","id":88,"channel":5,"battery_ok":1,"temperature_C":23.3,"humidity":32}`
	e, err := ParseEvent([]byte(line), time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	if e.Model != "Ambientweather-F007TH" || e.ID != "88" || e.Channel != "5" || e.Protocol != 20 || e.FreqHz != 433_922_000 {
		t.Fatalf("%+v", e)
	}
	if e.T.Unix() != 1797768005 || *e.RSSI != -12.3 || *e.SNR != 19.9 {
		t.Fatalf("meta: %+v", e)
	}
	if _, ok := e.Fields["rssi"]; ok {
		t.Fatal("metadata left in fields")
	}
	if e.Fields["temperature_C"].(float64) != 23.3 || e.Fields["id"] != "88" {
		t.Fatalf("fields: %+v", e.Fields)
	}
	if got := Categorize(e.Model, e.Fields); got != "temperature" {
		t.Fatalf("category %s", got)
	}
	if _, err := ParseEvent([]byte(`{"time":"x","noise":-30}`), time.Now(), false); err == nil {
		t.Fatal("event without model accepted")
	}
	// syslog framing (rtl_433 -F syslog)
	if e, err := ParseEvent([]byte(`<13>1 2026-12-21T10:00:00Z host rtl_433 - - - {"model":"Nexus-TH","id":1}`), time.Now(), true); err != nil || e.Model != "Nexus-TH" {
		t.Fatalf("syslog: %v %+v", err, e)
	}
}

func TestCategorize(t *testing.T) {
	for _, c := range []struct {
		model string
		f     map[string]any
		want  string
	}{
		{"Schrader-EG53MA4", map[string]any{"type": "TPMS", "pressure_kPa": 230.0}, "tpms"},
		{"Toyota", map[string]any{"type": "TPMS"}, "tpms"},
		{"Fineoffset-WH24", map[string]any{"temperature_C": 1.0, "wind_avg_m_s": 3.0}, "weather"},
		{"Bresser-6in1", map[string]any{"temperature_C": 1.0}, "weather"},
		{"Kerui-Security", map[string]any{"opened": 1.0}, "security"},
		{"Honeywell-ActivLink", map[string]any{"class": "Doorbell", "alert": "High"}, "remote"},
		{"Generic-Remote", map[string]any{"cmd": 192.0}, "remote"},
		{"Wireless-MBus", map[string]any{}, "meter"},
		{"Efergy-e2CT", map[string]any{"current": 1.0}, "meter"},
		{"Nexus-TH", map[string]any{"temperature_C": 21.0, "humidity": 40.0}, "temperature"},
		{"Something", map[string]any{"foo": 1.0}, "other"},
	} {
		if got := Categorize(c.model, c.f); got != c.want {
			t.Errorf("%s: %s, want %s", c.model, got, c.want)
		}
	}
}

func TestArgs(t *testing.T) {
	s := RTL433{Device: 1, Gain: "40.2", PPM: -3, BiasTee: true, Plan: Plan{FreqHz: []int64{433_920_000, 868_950_000}, HopS: 30, SampleRate: 1_200_000}, Protocols: []string{"104", " "}}
	got := strings.Join(s.Args(), " ")
	want := "-d 1 -f 433920000 -f 868950000 -H 30 -s 1200000 -g 40.2 -p -3 -t biastee=1 -M time:unix:usec -M level -M protocol -F json -R 104"
	if got != want {
		t.Fatalf("args\n got %s\nwant %s", got, want)
	}
	s = RTL433{Gain: "auto", Plan: Plan{FreqHz: []int64{433_920_000}, HopS: 30, SampleRate: 250_000}}
	if got := strings.Join(s.Args(), " "); strings.Contains(got, "-g") || strings.Contains(got, "-H") || strings.Contains(got, "biastee") {
		t.Fatalf("auto gain / single freq: %s", got)
	}
	if p := ResolvePlan(config.IoT{Preset: "868"}); p.SampleRate != 1_200_000 || p.FreqHz[0] != 868_950_000 {
		t.Fatalf("868 plan %+v", p)
	}
	if p := ResolvePlan(config.IoT{Preset: "nope", FreqHz: []int64{915_000_000}}); p.SampleRate != 1_200_000 || len(p.FreqHz) != 1 {
		t.Fatalf("custom plan %+v", p)
	}
}

func TestRxInfoStderr(t *testing.T) {
	var r RxInfo
	for _, l := range []string{"Found Rafael Micro R820T tuner", "Using device 0: Generic RTL2832U OEM", "Exact sample rate is: 1200000.026491 Hz", "Tuned to 868.950MHz.", "usb_claim_interface error -3"} {
		r.stderrLine(l)
	}
	if r.Tuner != "Rafael Micro R820T" || r.DevName != "Generic RTL2832U OEM" || int(r.Rate) != 1200000 || r.TunedHz != 868_950_000 || r.errLine == "" {
		t.Fatalf("%q %q %v %d %q", r.Tuner, r.DevName, r.Rate, r.TunedHz, r.errLine)
	}
}

func loadSample(t *testing.T) [][]byte {
	t.Helper()
	f, err := os.Open("../../../testdata/iot-sample.jsonl")
	if err != nil {
		t.Skip("sample missing:", err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if b := sc.Bytes(); len(b) > 0 && b[0] == '{' {
			out = append(out, append([]byte{}, b...))
		}
	}
	return out
}

func keyFunc(id string) []byte {
	if config.NormMeterID(id) == ownID {
		k, _ := hex.DecodeString(ownKey)
		return k
	}
	return nil
}

func TestTrackerSample(t *testing.T) {
	tr := NewTracker(keyFunc)
	for _, l := range loadSample(t) {
		e, err := ParseEvent(l, time.Now(), false)
		if err != nil {
			t.Fatal(err)
		}
		tr.Ingest(e)
	}
	devs, st := tr.Snapshot(time.Now())
	if st.Devices < 20 || st.ByCategory["meter"] != 5 || st.ByCategory["tpms"] == 0 || st.ByCategory["weather"] != 3 {
		t.Fatalf("stats %+v", st)
	}
	var own, other *Device
	for i := range devs {
		d := &devs[i]
		if d.Category == "meter" && d.ID == ownID {
			own = d
		}
		if d.Category == "meter" && d.ID == "76543221" {
			other = d
		}
	}
	if own == nil || other == nil {
		t.Fatal("meters missing")
	}
	if own.Meter == nil || !own.Meter.Decrypted || len(own.Meter.Values) == 0 || own.Meter.Manufacturer != "KAM" {
		t.Fatalf("own meter: %+v", own.Meter)
	}
	if !slices.Contains(own.HistFields, "meter.volume") {
		t.Fatalf("own meter history: %v", own.HistFields)
	}
	if other.Meter == nil || other.Meter.Decrypted || len(other.Meter.Values) != 0 || !other.Meter.Encrypted || other.Meter.TypeText != "warm water" {
		t.Fatalf("other meter: %+v", other.Meter)
	}
	if _, ok := other.Fields["data"]; ok {
		t.Fatal("other meter payload kept")
	}
	for _, e := range tr.Events(500, other.Key) {
		if _, ok := e.Fields["data"]; ok {
			t.Fatal("other meter payload in event log")
		}
	}
	// marking a neighbour's meter as "mine" without a key never decrypts
	mine := true
	tr.SetMeta(other.Key, nil, &mine)
	for _, l := range loadSample(t) {
		if strings.Contains(string(l), `"id":76543221`) {
			e, _ := ParseEvent(l, time.Now(), false)
			tr.Ingest(e)
			break
		}
	}
	d, _ := tr.Get(other.Key)
	if d.Meter.Decrypted || len(d.Meter.Values) != 0 {
		t.Fatalf("decrypted without key: %+v", d.Meter)
	}
	// unmarking drops the payload again
	no := false
	d, _ = tr.SetMeta(other.Key, nil, &no)
	if _, ok := d.Fields["data"]; ok {
		t.Fatal("payload kept after unmarking")
	}
}

func TestPersistExpire(t *testing.T) {
	tr := NewTracker(nil)
	now := time.Now()
	for i, m := range []string{"Nexus-TH", "Prologue-TH"} {
		e, _ := ParseEvent([]byte(`{"model":"`+m+`","id":1,"temperature_C":20.5}`), now.Add(-time.Duration(i)*2*time.Hour), true)
		tr.Ingest(e)
	}
	lbl, yes := "Kitchen", true
	if _, ok := tr.SetMeta("Prologue-TH-1", &lbl, &yes); !ok {
		t.Fatal("SetMeta")
	}
	path := filepath.Join(t.TempDir(), "iot-devices.json")
	if err := tr.Save(path, true); err != nil {
		t.Fatal(err)
	}
	tr2 := NewTracker(nil)
	if err := tr2.Load(path); err != nil {
		t.Fatal(err)
	}
	d, ok := tr2.Get("Prologue-TH-1")
	if !ok || !d.Mine || d.Label != "Kitchen" || d.Count != 1 {
		t.Fatalf("loaded %+v", d)
	}
	if n := tr2.Expire(now, time.Hour); n != 0 { // the old one is mine, the other is fresh
		t.Fatalf("expired %d", n)
	}
	if n := tr2.Expire(now.Add(3*time.Hour), time.Hour); n != 1 {
		t.Fatalf("expired %d, want 1", n)
	}
	if _, ok := tr2.Get("Prologue-TH-1"); !ok {
		t.Fatal("own device expired")
	}
}

func TestReplaySource(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "r.jsonl")
	os.WriteFile(p, []byte("# c\n{\"time\":\"100.0\",\"model\":\"A\",\"id\":1}\n{\"time\":\"100.05\",\"model\":\"B\",\"id\":2}\n"), 0o644)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	got := make(chan string, 10)
	go Replay{File: p}.Run(ctx, func(b []byte, useNow bool) {
		e, err := ParseEvent(b, time.Now(), useNow)
		if err == nil && useNow {
			got <- e.Model
		}
	}, func(string) {})
	for _, want := range []string{"A", "B"} {
		select {
		case m := <-got:
			if m != want {
				t.Fatalf("got %s want %s", m, want)
			}
		case <-ctx.Done():
			t.Fatal("timeout")
		}
	}
}

func newTestModule(t *testing.T) (*Module, *http.ServeMux) {
	t.Helper()
	dir := t.TempDir()
	st, _ := config.Load(filepath.Join(dir, "cfg.json"))
	st.Update(func(c *config.Config) {
		c.DataDir = dir
		c.IoT.Source = "replay"
		c.IoT.File = "../../../testdata/iot-sample.jsonl"
		c.IoT.MeterKeys = []config.IoTMeterKey{{ID: ownID, Key: ownKey}, {ID: "1", Key: "zz"}}
	})
	m := New(st)
	mux := http.NewServeMux()
	m.Mount(mux, "/api/iot/")
	return m, mux
}

func TestHTTP(t *testing.T) {
	m, mux := newTestModule(t)
	if m.badKeys.Load() != 1 || len(*m.keys.Load()) != 1 {
		t.Fatalf("keys: bad %d", m.badKeys.Load())
	}
	for _, l := range loadSample(t)[:80] {
		e, _ := ParseEvent(l, time.Now(), true)
		m.Tracker.Ingest(e)
	}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	w := do("GET", "/api/iot/state", "")
	var s snapshot
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || len(s.Devices) == 0 || s.Keys != 1 || s.Receiver.Source != "replay" {
		t.Fatalf("state %d %v %+v", w.Code, err, s.Stats)
	}
	if strings.Contains(w.Body.String(), ownKey) || strings.Contains(strings.ToLower(w.Body.String()), strings.ToLower(ownKey)) {
		t.Fatal("key leaked in state")
	}
	key := s.Devices[0].Key
	if w := do("PATCH", "/api/iot/devices/"+key, `{"label":"Balcony","mine":true}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"Balcony"`) {
		t.Fatalf("patch %d %s", w.Code, w.Body)
	}
	if w := do("GET", "/api/iot/devices/"+key+"/history?field=rssi", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"points"`) {
		t.Fatalf("history %d", w.Code)
	}
	if w := do("GET", "/api/iot/events?n=5", ""); w.Code != 200 {
		t.Fatalf("events %d", w.Code)
	} else {
		var ev []LogEntry
		json.Unmarshal(w.Body.Bytes(), &ev)
		if len(ev) != 5 {
			t.Fatalf("events %d", len(ev))
		}
	}
	if w := do("POST", "/api/iot/freq", `{"preset":"868"}`); w.Code != 200 || m.cfg.Get().IoT.Preset != "868" {
		t.Fatalf("freq %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/iot/freq", `{"freq_hz":[5]}`); w.Code != 400 {
		t.Fatalf("bad freq %d", w.Code)
	}
	if w := do("DELETE", "/api/iot/devices/"+key, ""); w.Code != 204 {
		t.Fatalf("delete %d", w.Code)
	}
	if w := do("GET", "/api/iot/devices/"+key, ""); w.Code != 404 {
		t.Fatalf("deleted still there %d", w.Code)
	}
	if _, err := os.Stat(m.devicesPath()); err != nil {
		t.Fatalf("not persisted: %v", err)
	}
}

func TestModuleReplayRun(t *testing.T) {
	m, _ := newTestModule(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if m.Info().State != core.StateRunning || m.Info().UsesSDR {
		t.Fatalf("info %+v", m.Info())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, st := m.Tracker.Snapshot(time.Now()); st.Events > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, st := m.Tracker.Snapshot(time.Now()); st.Events == 0 {
		t.Fatal("no events replayed")
	}
	m.Stop()
	if m.Info().State != core.StateStopped {
		t.Fatalf("state after stop %v", m.Info().State)
	}
}
