package core

import (
	"context"
	"net/http"
	"sync"
	"testing"
)

type fakeMod struct {
	mu      sync.Mutex
	id, dev string
	sdr     bool
	running bool
}

func (f *fakeMod) Info() Info {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := StateStopped
	if f.running {
		st = StateRunning
	}
	return Info{ID: f.id, State: st, UsesSDR: f.sdr, Device: f.dev}
}
func (f *fakeMod) Start(context.Context) error {
	f.mu.Lock()
	f.running = true
	f.mu.Unlock()
	return nil
}
func (f *fakeMod) Stop() error                  { f.mu.Lock(); f.running = false; f.mu.Unlock(); return nil }
func (f *fakeMod) Mount(*http.ServeMux, string) {}

func TestPerDeviceArbitration(t *testing.T) {
	r := NewRegistry(context.Background())
	adsb := &fakeMod{id: "adsb", dev: "0", sdr: true}
	ais := &fakeMod{id: "ais", dev: "1", sdr: true}
	fm := &fakeMod{id: "fm", dev: "", sdr: true} // "" == device 0
	net := &fakeMod{id: "net"}                   // no SDR
	for _, m := range []*fakeMod{adsb, ais, fm, net} {
		r.Add(m)
	}
	run := func(m *fakeMod) bool { return m.Info().State == StateRunning }
	for _, id := range []string{"adsb", "ais", "net"} {
		if err := r.Start(id); err != nil {
			t.Fatal(err)
		}
	}
	if !run(adsb) || !run(ais) || !run(net) {
		t.Fatal("modules on different devices must run side by side")
	}
	if err := r.Start("fm"); err != nil {
		t.Fatal(err)
	}
	if run(adsb) || !run(fm) || !run(ais) || !run(net) {
		t.Fatalf("fm on device 0 must stop only adsb: adsb=%v fm=%v ais=%v", run(adsb), run(fm), run(ais))
	}

	// custom key: serial and index of the same dongle conflict
	r.DeviceKey = func(s string) string {
		if s == "serial:00001090" {
			return "1"
		}
		return DefaultDeviceKey(s)
	}
	adsb.dev = "serial:00001090"
	if err := r.Start("adsb"); err != nil {
		t.Fatal(err)
	}
	if !run(adsb) || run(ais) || !run(fm) {
		t.Fatalf("serial spec must stop the module on the same index: adsb=%v ais=%v fm=%v", run(adsb), run(ais), run(fm))
	}
}
