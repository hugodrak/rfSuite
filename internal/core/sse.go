package core

import (
	"encoding/json"
	"net/http"
	"time"
)

// ServeSSE streams the result of produce() every interval until the client
// disconnects. It is the shared live-update mechanism for all modules.
func ServeSSE(w http.ResponseWriter, r *http.Request, interval time.Duration, produce func() any) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	send := func() bool {
		b, err := json.Marshal(produce())
		if err != nil {
			return false
		}
		if _, err := w.Write([]byte("data: ")); err != nil {
			return false
		}
		w.Write(b)
		w.Write([]byte("\n\n"))
		fl.Flush()
		return true
	}
	if !send() {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			if !send() {
				return
			}
		}
	}
}

func WriteJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
