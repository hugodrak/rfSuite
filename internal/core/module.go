// Package core defines the module contract and registry. Every receiver
// feature (ADS-B, AIS, FM, ...) is a Module. Modules that need an RTL-SDR
// declare UsesSDR and the device spec they use; the registry guarantees
// only one module runs per physical dongle, since a dongle can only tune
// one frequency. Modules on different dongles run side by side.
package core

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
)

type State string

const (
	StateStopped State = "stopped"
	StateRunning State = "running"
	StateError   State = "error"
	StatePlanned State = "planned"
)

type Info struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Order   int    `json:"order"`
	State   State  `json:"state"`
	Detail  string `json:"detail,omitempty"`
	UsesSDR bool   `json:"uses_sdr"`
	// Device is the configured device spec ("0", "1", "serial:XXXX") of an
	// SDR module; "" means device 0. Empty for non-SDR modules.
	Device string `json:"device,omitempty"`
}

type Module interface {
	Info() Info
	// Start begins receiving. ctx is cancelled on Stop or shutdown.
	Start(ctx context.Context) error
	Stop() error
	// Mount registers HTTP handlers under /api/<id>/.
	Mount(mux *http.ServeMux, prefix string)
}

type Registry struct {
	mu      sync.Mutex
	modules map[string]Module
	ctx     context.Context
	// DeviceKey maps a device spec to an arbitration key; two SDR modules
	// conflict when their keys are equal. Defaults to DefaultDeviceKey;
	// main wires sdr.Key so "0" and "serial:XXXX" of the same dongle match.
	DeviceKey func(spec string) string
}

// DefaultDeviceKey treats "" as "0" and compares specs literally.
func DefaultDeviceKey(spec string) string {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "0"
	}
	return spec
}

func NewRegistry(ctx context.Context) *Registry {
	return &Registry{modules: map[string]Module{}, ctx: ctx}
}

func (r *Registry) Add(m Module) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modules[m.Info().ID] = m
}

func (r *Registry) Get(id string) (Module, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.modules[id]
	return m, ok
}

func (r *Registry) List() []Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Info, 0, len(r.modules))
	for _, m := range r.modules {
		out = append(out, m.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Order < out[j].Order })
	return out
}

// Start starts a module, first stopping any running SDR module that uses
// the same device.
func (r *Registry) Start(id string) error {
	r.mu.Lock()
	m, ok := r.modules[id]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("unknown module %q", id)
	}
	info := m.Info()
	if info.State == StatePlanned {
		r.mu.Unlock()
		return fmt.Errorf("module %q is not implemented yet", id)
	}
	var toStop []Module
	if info.UsesSDR {
		key := r.DeviceKey
		if key == nil {
			key = DefaultDeviceKey
		}
		mine := key(info.Device)
		for oid, om := range r.modules {
			if oid == id {
				continue
			}
			oi := om.Info()
			if oi.UsesSDR && oi.State == StateRunning && key(oi.Device) == mine {
				toStop = append(toStop, om)
			}
		}
	}
	r.mu.Unlock()
	for _, om := range toStop {
		log.Printf("core: stopping %s to free SDR device %s for %s", om.Info().ID, DefaultDeviceKey(info.Device), id)
		_ = om.Stop()
	}
	return m.Start(r.ctx)
}

func (r *Registry) Stop(id string) error {
	m, ok := r.Get(id)
	if !ok {
		return fmt.Errorf("unknown module %q", id)
	}
	return m.Stop()
}

func (r *Registry) StopAll() {
	r.mu.Lock()
	mods := make([]Module, 0, len(r.modules))
	for _, m := range r.modules {
		mods = append(mods, m)
	}
	r.mu.Unlock()
	for _, m := range mods {
		_ = m.Stop()
	}
}

func (r *Registry) Mount(mux *http.ServeMux) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, m := range r.modules {
		m.Mount(mux, "/api/"+id+"/")
	}
}
