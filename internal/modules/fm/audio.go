package fm

import (
	"net/http"

	"github.com/hugodrak/rfSuite/internal/dsp"
)

// audioHub fans 48 kHz s16le stereo PCM out to HTTP listeners (see
// dsp.AudioHub: bounded per-listener queues, slow clients drop chunks).
type audioHub struct{ *dsp.AudioHub }

func newAudioHub() *audioHub { return &audioHub{dsp.NewAudioHub(AudioRate)} }

func (h *audioHub) active() bool        { return h.Active() }
func (h *audioHub) publish(pcm []int16) { h.Publish(pcm) }
func (h *audioHub) serve(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
	h.Serve(w, r, done)
}
