package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func readFile(t *testing.T, p string) Config {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestOverridesNotPersisted(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rfs.json")
	s, err := Load(p)
	if err != nil || s.Exists() {
		t.Fatalf("load: %v exists=%v", err, s.Exists())
	}
	if err := s.Save(); err != nil { // first-run defaults
		t.Fatal(err)
	}
	s.Override("listen", func(c *Config) *string { return &c.Listen }, "0.0.0.0:9999")
	s.Override("adsb.source", func(c *Config) *string { return &c.ADSB.Source }, "replay")
	s.Override("adsb.file", func(c *Config) *string { return &c.ADSB.File }, "/tmp/x.avr")

	if g := s.Get(); g.Listen != "0.0.0.0:9999" || g.ADSB.Source != "replay" || g.ADSB.File != "/tmp/x.avr" {
		t.Fatalf("effective: %+v", g)
	}
	if d := readFile(t, p); d.Listen != "127.0.0.1:8090" || d.ADSB.Source != "rtlsdr" {
		t.Fatalf("defaults on disk: %+v", d)
	}

	// a UI save round-trips the effective config with one real change
	next := s.Get()
	next.ADSB.Gain = "40.2"
	if err := s.Update(func(c *Config) { *c = next }); err != nil {
		t.Fatal(err)
	}
	d := readFile(t, p)
	if d.Listen != "127.0.0.1:8090" || d.ADSB.Source != "rtlsdr" || d.ADSB.File != "" || d.ADSB.Gain != "40.2" {
		t.Fatalf("overrides baked into file: %+v", d)
	}
	if g := s.Get(); g.ADSB.Source != "replay" || g.ADSB.Gain != "40.2" {
		t.Fatalf("effective after update: %+v", g)
	}

	// explicitly changing an overridden field persists it and drops the override
	if err := s.Update(func(c *Config) { c.ADSB.Source = "beast" }); err != nil {
		t.Fatal(err)
	}
	if d := readFile(t, p); d.ADSB.Source != "beast" {
		t.Fatalf("explicit change not saved: %q", d.ADSB.Source)
	}
	if g := s.Get(); g.ADSB.Source != "beast" {
		t.Fatalf("explicit change not effective: %q", g.ADSB.Source)
	}
	if o := s.Overrides(); len(o) != 2 {
		t.Fatalf("overrides: %v", o)
	}
}

func TestLegacyDeviceInt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rfs.json")
	os.WriteFile(p, []byte(`{"adsb":{"source":"rtlsdr","device":1}}`), 0o644)
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Exists() || s.Get().ADSB.Device != "1" || s.Get().ADSB.BiasTee {
		t.Fatalf("legacy: %+v", s.Get().ADSB)
	}
	if Default().ADSB.BiasTee {
		t.Fatal("bias-tee must default off")
	}
}

func TestSecretsRedaction(t *testing.T) {
	stored := Default()
	stored.Cell.OpenCellIDToken = "pk.secret"
	r := Redacted(stored)
	if r.Cell.OpenCellIDToken != RedactedToken || stored.Cell.OpenCellIDToken != "pk.secret" {
		t.Fatalf("redact: %q / %q", r.Cell.OpenCellIDToken, stored.Cell.OpenCellIDToken)
	}
	next := r
	RestoreSecrets(stored, &next)
	if next.Cell.OpenCellIDToken != "pk.secret" {
		t.Fatalf("restore: %q", next.Cell.OpenCellIDToken)
	}
	next.Cell.OpenCellIDToken = ""
	RestoreSecrets(stored, &next)
	if next.Cell.OpenCellIDToken != "" {
		t.Fatal("clearing a secret must work")
	}
	if Redacted(Default()).Cell.OpenCellIDToken != "" {
		t.Fatal("empty secret must stay empty")
	}
}
