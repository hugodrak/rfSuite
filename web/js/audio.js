// Receiver audio player (FM, ATC): fetch(url) streams raw s16le PCM (default
// stereo 48 kHz, overridable by X-Sample-Rate / X-Channels headers) into the
// pcm-ring AudioWorklet. Must be started from a user gesture (play button).
// The stream survives retunes; if it ends or fails it reconnects while the
// user still wants audio.

const TARGET_MS = 200;

export class AudioPlayer {
  // url: raw PCM endpoint, e.g. 'api/fm/audio'
  constructor(url, onStat) {
    this.url = url;
    this.onStat = onStat || (() => {});
    this.want = false;
    this.ctx = null;
    this.node = null;
    this.gain = null;
    this.ac = null;
    this.vol = 0.8;
    this.muted = false;
    this.stat = { state: 'off', fillMs: 0, underruns: 0, overflows: 0, kbps: 0, rate: 48000, channels: 2, err: '' };
    this.bytes = 0;
    this.bytesAt = 0;
  }

  get playing() { return this.want; }

  // call synchronously from the click handler so the context may start
  async start() {
    if (this.want) return;
    this.want = true;
    try {
      if (!this.ctx) {
        this.ctx = new AudioContext({ latencyHint: 'interactive', sampleRate: 48000 });
        await this.ctx.audioWorklet.addModule('js/audio-worklet.js');
        this.gain = this.ctx.createGain();
        this.gain.connect(this.ctx.destination);
        this.applyGain();
      }
      await this.ctx.resume();
    } catch (e) {
      this.want = false;
      this.set({ state: 'error', err: 'Audio unavailable: ' + e.message });
      return;
    }
    this.loop();
  }

  stop() {
    this.want = false;
    this.ac?.abort();
    this.ac = null;
    if (this.node) { this.node.port.onmessage = null; this.node.disconnect(); this.node = null; }
    this.ctx?.suspend();
    this.set({ state: 'off', fillMs: 0, kbps: 0, err: '' });
  }

  setVolume(v) { this.vol = Math.max(0, Math.min(1, v)); this.applyGain(); }
  setMuted(m) { this.muted = !!m; this.applyGain(); }
  applyGain() {
    if (!this.gain) return;
    const g = this.muted ? 0 : this.vol * this.vol; // perceptual-ish curve
    this.gain.gain.setTargetAtTime(g, this.ctx.currentTime, 0.02);
  }

  set(p) { Object.assign(this.stat, p); this.onStat(this.stat); }

  makeNode(rate, channels) {
    if (this.node) { this.node.port.onmessage = null; this.node.disconnect(); }
    this.node = new AudioWorkletNode(this.ctx, 'pcm-ring', {
      numberOfInputs: 0, numberOfOutputs: 1, outputChannelCount: [2],
      processorOptions: { srcRate: rate, channels, targetMs: TARGET_MS, maxMs: 600 },
    });
    this.node.connect(this.gain);
    this.node.port.onmessage = (e) => {
      const d = e.data, now = performance.now();
      let kbps = this.stat.kbps;
      if (now - this.bytesAt >= 1000) { kbps = (this.bytes * 8) / (now - this.bytesAt); this.bytes = 0; this.bytesAt = now; }
      this.set({ state: d.playing ? 'playing' : 'buffering', fillMs: d.fillMs, underruns: d.underruns, overflows: d.overflows, targetMs: d.targetMs, kbps });
    };
  }

  async loop() {
    let backoff = 500;
    while (this.want) {
      const ac = new AbortController();
      this.ac = ac;
      this.set({ state: 'connecting', err: '' });
      try {
        const r = await fetch(this.url, { signal: ac.signal, cache: 'no-store' });
        if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`);
        if (!r.body) throw new Error('streaming not supported');
        const rate = parseInt(r.headers.get('X-Sample-Rate'), 10) || 48000;
        const channels = parseInt(r.headers.get('X-Channels'), 10) === 1 ? 1 : 2;
        if (!this.want) break;
        this.makeNode(rate, channels);
        this.set({ state: 'buffering', rate, channels });
        backoff = 500;
        const frameBytes = 2 * channels;
        const reader = r.body.getReader();
        let carry = null; // partial frame from the previous chunk
        this.bytes = 0; this.bytesAt = performance.now();
        for (;;) {
          const { value, done } = await reader.read();
          if (done || !this.want) break;
          this.bytes += value.byteLength;
          let buf = value;
          if (carry) { buf = new Uint8Array(carry.length + value.length); buf.set(carry); buf.set(value, carry.length); carry = null; }
          const use = buf.length - (buf.length % frameBytes);
          if (use < buf.length) carry = buf.slice(use);
          if (!use) continue;
          // copy into an aligned, transferable buffer
          const pcm = buf.buffer.slice(buf.byteOffset, buf.byteOffset + use);
          this.node?.port.postMessage({ pcm }, [pcm]);
        }
        if (this.want) throw new Error('stream ended');
      } catch (e) {
        if (!this.want || e.name === 'AbortError') break;
        this.set({ state: 'retry', err: e.message, fillMs: 0, kbps: 0 });
        await new Promise((res) => setTimeout(res, backoff));
        backoff = Math.min(5000, backoff * 2);
      }
    }
  }
}
