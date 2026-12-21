// AudioWorklet ring buffer for receiver audio streams (FM, ATC). The main thread posts
// interleaved Int16 PCM chunks; this processor buffers them (jitter buffer),
// resamples linearly to the context rate and nudges the rate by up to
// +-0.2 % to keep the fill near the target (SDR vs sound card clock drift).
// Underrun: output silence and rebuffer to the target before playing again.
/* global sampleRate, registerProcessor, AudioWorkletProcessor */

class PCMRing extends AudioWorkletProcessor {
  constructor(opts) {
    super();
    const o = opts.processorOptions || {};
    this.srcRate = o.srcRate || sampleRate;
    this.ch = o.channels === 1 ? 1 : 2;
    this.targetMs = o.targetMs || 200;
    this.maxMs = o.maxMs || 600;
    this.cap = Math.ceil(this.srcRate * 2); // 2 s per channel
    this.L = new Float32Array(this.cap);
    this.R = new Float32Array(this.cap);
    this.w = 0; // write index (frames)
    this.r = 0; // read position (fractional frames)
    this.fill = 0; // frames buffered
    this.playing = false;
    this.underruns = 0;
    this.overflows = 0;
    this.frames = 0; // frames received
    this.lastStat = 0;
    this.port.onmessage = (e) => this.onMsg(e.data);
  }

  onMsg(m) {
    if (m.pcm) this.push(new Int16Array(m.pcm));
    else if (m.cfg) {
      if (m.cfg.srcRate && m.cfg.srcRate !== this.srcRate) { this.srcRate = m.cfg.srcRate; this.reset(); }
      if (m.cfg.channels) this.ch = m.cfg.channels === 1 ? 1 : 2;
      if (m.cfg.targetMs) this.targetMs = m.cfg.targetMs;
    } else if (m.flush) this.reset();
  }

  reset() { this.w = 0; this.r = 0; this.fill = 0; this.playing = false; }

  push(s) {
    const ch = this.ch, n = (s.length / ch) | 0, cap = this.cap;
    const maxF = (this.maxMs / 1000) * this.srcRate;
    let w = this.w;
    for (let i = 0; i < n; i++) {
      const l = s[i * ch] / 32768;
      this.L[w] = l;
      this.R[w] = ch === 2 ? s[i * ch + 1] / 32768 : l;
      if (++w === cap) w = 0;
    }
    this.w = w;
    this.fill += n;
    this.frames += n;
    if (this.fill > maxF || this.fill >= cap) {
      // too much latency piled up (e.g. a tab was in the background): skip to target
      const keep = (this.targetMs / 1000) * this.srcRate;
      const drop = this.fill - keep;
      this.r = (this.r + drop) % cap;
      this.fill = keep;
      this.overflows++;
    }
  }

  process(_in, outputs) {
    const out = outputs[0];
    const oL = out[0], oR = out[1] || out[0];
    const n = oL.length, cap = this.cap;
    const target = (this.targetMs / 1000) * this.srcRate;
    if (!this.playing && this.fill >= target) this.playing = true;
    if (!this.playing) { oL.fill(0); if (oR !== oL) oR.fill(0); this.stat(); return true; }
    // drift control: proportional nudge of the read rate
    let adj = (this.fill - target) / target * 0.002;
    if (adj > 0.002) adj = 0.002; else if (adj < -0.002) adj = -0.002;
    const step = (this.srcRate / sampleRate) * (1 + adj);
    let r = this.r, fill = this.fill;
    let i = 0;
    for (; i < n; i++) {
      if (fill < 2) break;
      const i0 = r | 0, f = r - i0;
      const i1 = i0 + 1 === cap ? 0 : i0 + 1;
      oL[i] = this.L[i0] + (this.L[i1] - this.L[i0]) * f;
      if (oR !== oL) oR[i] = this.R[i0] + (this.R[i1] - this.R[i0]) * f;
      const nr = r + step;
      const adv = (nr | 0) - i0;
      fill -= adv;
      r = nr >= cap ? nr - cap : nr;
    }
    if (i < n) {
      // underrun: silence, then rebuffer
      for (; i < n; i++) { oL[i] = 0; if (oR !== oL) oR[i] = 0; }
      this.playing = false;
      this.underruns++;
    }
    this.r = r;
    this.fill = fill;
    this.stat();
    return true;
  }

  stat() {
    // currentTime is a global in the worklet scope
    // eslint-disable-next-line no-undef
    const t = currentTime;
    if (t - this.lastStat < 0.25) return;
    this.lastStat = t;
    this.port.postMessage({
      fillMs: (this.fill / this.srcRate) * 1000, playing: this.playing,
      underruns: this.underruns, overflows: this.overflows, frames: this.frames, targetMs: this.targetMs,
    });
  }
}

registerProcessor('pcm-ring', PCMRing);
