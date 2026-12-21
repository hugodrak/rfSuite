package core

import (
	"context"
	"log"
	"sync"
	"time"
)

// Lifecycle is the run state every module shares: state/detail/warning,
// the device held while running, and the cancel/done pair of the run
// goroutine. It has its own lock, so modules may call it while holding
// theirs (it never calls back into the module).
type Lifecycle struct {
	mu     sync.Mutex
	state  State
	detail string
	warn   string // overrides detail in Info while running
	runDev string // device spec held while running ("" = no SDR)
	cancel context.CancelFunc
	done   chan struct{}
}

// Running reports whether a run is active (started and not yet ended).
func (l *Lifecycle) Running() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cancel != nil
}

// State returns the current state ("stopped" before the first start).
func (l *Lifecycle) State() State {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state == "" {
		return StateStopped
	}
	return l.state
}

// Info fills State/Detail and the device fields of base. base.UsesSDR
// says whether the configured source needs a dongle and cfgDevice is the
// configured (normalised) device spec; while running, the device actually
// held wins.
func (l *Lifecycle) Info(base Info, cfgDevice string) Info {
	l.mu.Lock()
	defer l.mu.Unlock()
	base.State, base.Detail = l.state, l.detail
	if base.State == "" {
		base.State = StateStopped
	}
	if l.warn != "" && l.state == StateRunning {
		base.Detail = l.warn
	}
	if l.cancel != nil && l.runDev != "" {
		base.UsesSDR, base.Device = true, l.runDev
	} else if base.UsesSDR {
		base.Device = cfgDevice
	}
	return base
}

// Fail records a start error.
func (l *Lifecycle) Fail(err error) {
	l.mu.Lock()
	l.state, l.detail = StateError, err.Error()
	l.mu.Unlock()
}

// Begin marks the module running ("starting") on device dev ("" = none)
// and returns the run context and the channel the run goroutine closes
// when it ends (see End).
func (l *Lifecycle) Begin(parent context.Context, dev string) (context.Context, chan struct{}) {
	ctx, cancel := context.WithCancel(parent)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cancel, l.done = cancel, make(chan struct{})
	l.state, l.detail, l.warn, l.runDev = StateRunning, "starting", "", dev
	return ctx, l.done
}

// End marks the run finished: stopped, or error when err != nil.
func (l *Lifecycle) End(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		l.state, l.detail = StateError, err.Error()
	} else {
		l.state, l.detail = StateStopped, ""
	}
	l.warn, l.cancel = "", nil
}

// Stop cancels the run and waits up to timeout for it to end.
func (l *Lifecycle) Stop(timeout time.Duration) {
	l.mu.Lock()
	cancel, done := l.cancel, l.done
	l.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (l *Lifecycle) SetDetail(s string) {
	l.mu.Lock()
	l.detail = s
	l.mu.Unlock()
}

// SetWarn sets a warning shown instead of the detail while running.
func (l *Lifecycle) SetWarn(s string) {
	l.mu.Lock()
	l.warn = s
	l.mu.Unlock()
}

// Supervise runs session until ctx ends, restarting it after retry when
// it returns; the detail shows the error meanwhile.
func (l *Lifecycle) Supervise(ctx context.Context, name string, retry time.Duration, session func(context.Context) error) {
	for ctx.Err() == nil {
		err := session(ctx)
		if ctx.Err() != nil {
			return
		}
		msg := "source stopped"
		if err != nil {
			msg = err.Error()
		}
		log.Printf("%s: %s - restarting", name, msg)
		l.SetDetail("error: " + msg + " - restarting")
		select {
		case <-ctx.Done():
		case <-time.After(retry):
		}
	}
}
