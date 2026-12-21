package dsp

import (
	"encoding/binary"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
)

// AudioHub fans s16le stereo PCM out to HTTP listeners. Each listener has
// a small bounded queue; chunks are dropped for listeners that can't keep
// up so one slow client never stalls the demodulator.
type AudioHub struct {
	rate    int
	mu      sync.Mutex
	subs    map[*listener]struct{}
	n       atomic.Int32
	dropped atomic.Uint64
}

type listener struct {
	ch chan []byte
}

const listenerQueue = 12 // chunks (~20–110 ms each)

// NewAudioHub creates a hub for PCM at rate Hz (advertised in X-Sample-Rate).
func NewAudioHub(rate int) *AudioHub { return &AudioHub{rate: rate, subs: map[*listener]struct{}{}} }

// Active reports whether any listener is connected.
func (h *AudioHub) Active() bool { return h.n.Load() > 0 }

// Listeners is the number of connected listeners.
func (h *AudioHub) Listeners() int { return int(h.n.Load()) }

// Dropped is the number of chunks dropped for slow listeners.
func (h *AudioHub) Dropped() uint64 { return h.dropped.Load() }

func (h *AudioHub) subscribe() *listener {
	l := &listener{ch: make(chan []byte, listenerQueue)}
	h.mu.Lock()
	h.subs[l] = struct{}{}
	h.n.Store(int32(len(h.subs)))
	h.mu.Unlock()
	return l
}

func (h *AudioHub) unsubscribe(l *listener) {
	h.mu.Lock()
	delete(h.subs, l)
	h.n.Store(int32(len(h.subs)))
	h.mu.Unlock()
}

// Publish sends one chunk of interleaved stereo samples to all listeners.
func (h *AudioHub) Publish(pcm []int16) {
	if len(pcm) == 0 || !h.Active() {
		return
	}
	b := make([]byte, 2*len(pcm)) // shared, read-only for listeners
	for i, v := range pcm {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(v))
	}
	h.mu.Lock()
	for l := range h.subs {
		select {
		case l.ch <- b:
		default:
			h.dropped.Add(1)
		}
	}
	h.mu.Unlock()
}

// Serve streams PCM to one HTTP client until it disconnects or done closes.
func (h *AudioHub) Serve(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("Cache-Control", "no-cache, no-store")
	hd.Set("X-Sample-Rate", strconv.Itoa(h.rate))
	hd.Set("X-Channels", "2")
	hd.Set("X-Sample-Format", "s16le")
	hd.Set("X-Accel-Buffering", "no")
	hd.Set("Access-Control-Expose-Headers", "X-Sample-Rate, X-Channels, X-Sample-Format")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	l := h.subscribe()
	defer h.unsubscribe(l)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-done:
			return
		case b := <-l.ch:
			if _, err := w.Write(b); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
