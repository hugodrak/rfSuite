package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/hugodrak/rfSuite/internal/acdb"
	"github.com/hugodrak/rfSuite/internal/config"
	"github.com/hugodrak/rfSuite/internal/core"
	"github.com/hugodrak/rfSuite/internal/sdr"
)

type stubMod struct{ dev string }

func (s stubMod) Info() core.Info {
	return core.Info{ID: "stub", State: core.StateRunning, UsesSDR: true, Device: s.dev}
}
func (stubMod) Start(context.Context) error  { return nil }
func (stubMod) Stop() error                  { return nil }
func (stubMod) Mount(*http.ServeMux, string) {}

func TestDevicesAndConfigOverrides(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "rtl_test"), []byte("#!/bin/sh\nprintf 'Found 2 device(s):\\n  0:  Realtek, RTL2838UHIDIR, SN: 00000001\\n  1:  Realtek, RTL2838UHIDIR, SN: 00001090\\n\\n' >&2\nexit 1\n"), 0o755)
	t.Setenv("PATH", dir)
	sdr.FlushCache()
	defer sdr.FlushCache()

	cfgPath := filepath.Join(dir, "rfs.json")
	store, _ := config.Load(cfgPath)
	store.Save()
	store.Override("listen", func(c *config.Config) *string { return &c.Listen }, "0.0.0.0:1")
	store.Override("adsb.source", func(c *config.Config) *string { return &c.ADSB.Source }, "replay")

	reg := core.NewRegistry(context.Background())
	reg.Add(stubMod{dev: "serial:00001090"})
	srv := &Server{Reg: reg, Config: store, Static: fstest.MapFS{}, Meta: acdb.New(dir)}
	h := srv.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/devices", nil))
	var devs []DeviceStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &devs); err != nil || len(devs) != 2 {
		t.Fatalf("devices: %s %v", rec.Body, err)
	}
	if devs[0].InUseBy != "" || devs[1].InUseBy != "stub" || devs[1].Serial != "00001090" {
		t.Fatalf("in_use_by: %+v", devs)
	}

	// UI save of the effective config must not bake in CLI overrides
	cur := store.Get()
	cur.ADSB.Gain = "33.8"
	body, _ := json.Marshal(cur)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("PUT", "/api/config", bytes.NewReader(body)))
	if rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	b, _ := os.ReadFile(cfgPath)
	var disk config.Config
	json.Unmarshal(b, &disk)
	if disk.Listen != "127.0.0.1:8090" || disk.ADSB.Source != "rtlsdr" || disk.ADSB.Gain != "33.8" {
		t.Fatalf("disk: listen=%q source=%q gain=%q", disk.Listen, disk.ADSB.Source, disk.ADSB.Gain)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/system", nil))
	var sys struct {
		Devices   []DeviceStatus `json:"devices"`
		BiasTee   map[string]any `json:"bias_tee"`
		Overrides []string       `json:"overrides"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sys); err != nil || len(sys.Devices) != 2 || sys.BiasTee["available"] != false || len(sys.Overrides) != 2 {
		t.Fatalf("system: %s", rec.Body)
	}
}
