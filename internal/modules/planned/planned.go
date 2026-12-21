// Package planned provides placeholder modules for features on the roadmap
// so the UI can show them and the module contract stays visible.
package planned

import (
	"context"
	"errors"
	"net/http"

	"github.com/hugodrak/rfSuite/internal/core"
)

type Module struct {
	ID, Name string
	Order    int
	Detail   string
}

func (m Module) Info() core.Info {
	return core.Info{ID: m.ID, Name: m.Name, Order: m.Order, State: core.StatePlanned, Detail: m.Detail, UsesSDR: true}
}
func (m Module) Start(context.Context) error  { return errors.New("not implemented") }
func (m Module) Stop() error                  { return nil }
func (m Module) Mount(*http.ServeMux, string) {}

func Roadmap() []core.Module {
	return []core.Module{
		Module{"tv", "DVB-T", 5, "Swedish DVB-T/T2 multiplex scan"},
	}
}
