package fm

import (
	"context"
	"encoding/json"
	"fmt"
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
	store.Update(func(c *config.Config) { c.DataDir = dir; c.FM.Source = "sim" })
	m := New(store)
	mux := http.NewServeMux()
	m.Mount(mux, "/api/fm/")
	srv := httptest.NewServer(mux)
	defer srv.Close()
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Stop()

	post := func(path, body string) State {
		resp, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var s State
		if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return s
	}
	if s := post("/api/fm/tune", `{"freq_hz":106.31e6}`); s.FreqHz != 106_300_000 {
		t.Fatalf("tune: %d", s.FreqHz)
	}
	// audio: read ~0.5 s of PCM
	resp, err := http.Get(srv.URL + "/api/fm/audio")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("X-Sample-Rate") != "48000" || resp.Header.Get("X-Channels") != "2" {
		t.Fatalf("audio headers %v", resp.Header)
	}
	buf := make([]byte, 48000*4/2)
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// the abandoned listener is reaped promptly
	for i := 0; m.hub.Listeners() != 0; i++ {
		if i > 50 {
			t.Fatal("audio listener not reaped after disconnect")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// rapid latest-wins tuning: the last request wins
	for f := 100_000_000; f <= 106_300_000; f += 300_000 {
		post("/api/fm/tune", fmt.Sprintf(`{"freq_hz":%d}`, f))
	}
	post("/api/fm/tune", `{"freq_hz":106300000}`)
	if s := post("/api/fm/gain", `{"gain":"14.4"}`); s.Gain != "14.4" || store.Get().FM.Gain != "14.4" {
		t.Fatalf("gain string not applied/persisted: %q %q", s.Gain, store.Get().FM.Gain)
	}
	post("/api/fm/gain", `{"gain":"auto"}`)

	deadline := time.Now().Add(10 * time.Second)
	var s State
	for time.Now().Before(deadline) {
		s = m.snapshot()
		if s.RDS.PS != "" && s.Stereo {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if strings.TrimSpace(s.RDS.PS) != "NEWS 24" || !s.Stereo || s.RSSIDBFS == nil || s.SNRDB == nil || s.GainDB == nil {
		t.Fatalf("state: %+v rds %+v", s, s.RDS)
	}
	if s := post("/api/fm/stereo", `{"enabled":false}`); s.StereoEnabled {
		t.Fatal("stereo still enabled")
	}
	if s := post("/api/fm/gain", `{"gain":"max"}`); s.Gain != "max" || s.GainDB == nil || *s.GainDB != 49.6 {
		t.Fatalf("gain: %v %v", s.Gain, s.GainDB)
	}
	post("/api/fm/seek", `{"dir":-1}`)
	for time.Now().Before(deadline.Add(10 * time.Second)) {
		if s = m.snapshot(); !s.Scan.Running {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if s.FreqHz != 104_700_000 {
		t.Fatalf("seek down from 106.3: %d", s.FreqHz)
	}
}
