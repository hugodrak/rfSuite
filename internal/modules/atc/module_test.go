package atc

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hugodrak/rfSuite/internal/config"
)

func TestModuleSimAPI(t *testing.T) {
	store, _ := config.Load("")
	dir := t.TempDir()
	store.Update(func(c *config.Config) { c.DataDir = dir; c.ATC.Source = "sim"; c.ATC.Record = true })
	m := New(store)
	mux := http.NewServeMux()
	m.Mount(mux, "/api/atc/")
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()

	do := func(method, path, body string, want int) []byte {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, b)
		}
		return b
	}
	state := func(b []byte) State {
		t.Helper()
		var s State
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatalf("state: %v: %s", err, b)
		}
		return s
	}

	// sim demo channels replace the default list (runtime only)
	var chs []config.ATCChannel
	var withID []ChannelConfig
	json.Unmarshal(do("GET", "/api/atc/channels", "", 200), &withID)
	if len(withID) == 0 || withID[0].ID != chanID(withID[0].FreqHz) || withID[0].Label == "" {
		t.Fatalf("channels without id/label: %+v", withID)
	}
	json.Unmarshal(do("GET", "/api/atc/channels", "", 200), &chs)
	if len(chs) != len(DefaultSimChannels) || len(store.Get().ATC.Channels) != 1 {
		t.Fatalf("sim channels %d, config %d", len(chs), len(store.Get().ATC.Channels))
	}

	// PUT: 8.33 names map to carriers, duplicates dropped, persisted
	do("PUT", "/api/atc/channels", `[{"freq_hz":118255000,"name":"ESSA ATIS"},{"freq_hz":118505000,"name":"TWR","priority":true},
		{"freq_hz":118500000,"name":"dup"},{"freq_hz":118725000,"name":"CTL","squelch_db":-60}]`, 200)
	chs = store.Get().ATC.Channels
	if len(chs) != 3 || chs[1].FreqHz != 118_500_000 || chs[1].SpacingKHz != Spacing833 || chs[2].SpacingKHz != Spacing25 ||
		chs[2].SquelchDB == nil || *chs[2].SquelchDB != -60 {
		t.Fatalf("persisted channels %+v", chs)
	}
	do("PUT", "/api/atc/channels", `[{"freq_hz":150000000,"name":"x"}]`, 400)
	do("PUT", "/api/atc/channels", `{"bad":1}`, 400)

	s := state(do("POST", "/api/atc/mode", `{"mode":"monitor"}`, 200))
	if s.Mode != "monitor" || store.Get().ATC.Mode != "monitor" {
		t.Fatalf("mode %q", s.Mode)
	}
	do("POST", "/api/atc/mode", `{"mode":"bogus"}`, 400)

	// the continuous ATIS opens
	deadline := time.Now().Add(8 * time.Second)
	for {
		s = state(do("GET", "/api/atc/state", "", 200))
		if contains(s.Active, "118250000") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ATIS never opened: %+v", s.Channels)
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, c := range s.Channels {
		if !c.InWindow || !c.Decoded || c.LevelDBFS == nil || c.NoiseDBFS == nil || c.SquelchEffDB == nil {
			t.Fatalf("channel state %+v", c)
		}
	}
	if s.SquelchAutoDB == nil || s.SquelchAutoOffsetDB != autoOpenDB {
		t.Fatalf("squelch_auto_db missing")
	}
	if s.Window.HiHz-s.Window.LoHz < 2_000_000 || s.Receiver.SampleRate != IQRate || s.GainDB == nil {
		t.Fatalf("window/receiver %+v %+v", s.Window, s.Receiver)
	}

	// PATCH
	b := do("PATCH", "/api/atc/channels/118725000", `{"name":"CTL W","muted":true,"squelch_db":null}`, 200)
	var cs ChannelState
	json.Unmarshal(b, &cs)
	if cs.Name != "CTL W" || !cs.Muted || cs.SquelchDB != nil || store.Get().ATC.Channels[2].Name != "CTL W" {
		t.Fatalf("patch: %+v", cs)
	}
	do("PATCH", "/api/atc/channels/1", `{"muted":true}`, 404)
	do("PATCH", "/api/atc/channels/118725000", `{"muted":"yes"}`, 400)

	// tuning away closes the ATIS transmission -> log entry + recording
	time.Sleep(800 * time.Millisecond)
	s = state(do("POST", "/api/atc/tune", `{"freq_hz":121.5}`, 200))
	if s.Mode != "single" || s.FreqHz != 121_500_000 || s.Label != "121.500" {
		t.Fatalf("tune: %s %d %s", s.Mode, s.FreqHz, s.Label)
	}
	s = state(do("POST", "/api/atc/tune", `{"freq_hz":118505000}`, 200))
	if s.FreqHz != 118_500_000 || s.SpacingKHz != Spacing833 || s.Label != "118.505" {
		t.Fatalf("tune 8.33 name: %d %v %s", s.FreqHz, s.SpacingKHz, s.Label)
	}
	do("POST", "/api/atc/tune", `{}`, 400)
	var entries []Entry
	deadline = time.Now().Add(3 * time.Second)
	for {
		json.Unmarshal(do("GET", "/api/atc/log?n=10", "", 200), &entries)
		for _, e := range entries {
			if e.FreqHz == 118_250_000 {
				goto found
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no ATIS log entry: %+v", entries)
		}
		time.Sleep(100 * time.Millisecond)
	}
found:
	var atis Entry
	for _, e := range entries {
		if e.FreqHz == 118_250_000 {
			atis = e
		}
	}
	if atis.Recording == nil || atis.DurS <= 0 || atis.Name != "ESSA ATIS" || atis.TEnd < atis.TStart {
		t.Fatalf("entry %+v", atis)
	}
	resp, err := http.Get(srv.URL + "/api/atc/recordings/" + *atis.Recording)
	if err != nil {
		t.Fatal(err)
	}
	wav, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(wav) < 44+3200 || string(wav[:4]) != "RIFF" {
		t.Fatalf("recording %d, %d bytes", resp.StatusCode, len(wav))
	}
	do("GET", "/api/atc/recordings/..%2Fatc-log.jsonl", "", 400)

	// gain, squelch, record
	if s = state(do("POST", "/api/atc/gain", `{"gain":"14.4"}`, 200)); s.Gain != "14.4" || store.Get().ATC.Gain != "14.4" {
		t.Fatalf("gain %q", s.Gain)
	}
	do("POST", "/api/atc/gain", `{"gain":40}`, 200)
	do("POST", "/api/atc/gain", `{"gain":"loud"}`, 400)
	do("POST", "/api/atc/gain", `{"gain":"auto"}`, 200)
	if s = state(do("POST", "/api/atc/squelch", `{"db":-55}`, 200)); s.SquelchDB == nil || *store.Get().ATC.SquelchDB != -55 {
		t.Fatal("squelch not persisted")
	}
	if s = state(do("POST", "/api/atc/squelch", `{"db":null}`, 200)); s.SquelchDB != nil || store.Get().ATC.SquelchDB != nil {
		t.Fatal("squelch null")
	}
	if s = state(do("POST", "/api/atc/record", `{"enabled":false}`, 200)); s.Record || store.Get().ATC.Record {
		t.Fatal("record")
	}

	// audio
	resp, err = http.Get(srv.URL + "/api/atc/audio")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Sample-Rate") != "48000" || resp.Header.Get("X-Channels") != "2" {
		t.Fatalf("audio headers %v", resp.Header)
	}
	pcm := make([]byte, 48000*4/4)
	if _, err := io.ReadFull(resp.Body, pcm); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	for i := 0; i < len(pcm); i += 4 {
		if pcm[i] != pcm[i+2] || pcm[i+1] != pcm[i+3] {
			t.Fatal("audio channels differ (want duplicated mono)")
		}
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
