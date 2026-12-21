// Spectrum + waterfall for frames {center_hz, span_hz, db_min, db_max,
// bins: base64 Uint8 (0..255 between db_min..db_max), n}. Drawing reuses
// preallocated buffers: base64 is decoded into a fixed Uint8Array, the
// waterfall keeps an index buffer + an ImageData that scroll down one row
// per frame (copyWithin + putImageData), coloured through a 256-entry LUT.
// Overlays (tuned channel, station/channel markers, usable window, cursor)
// are drawn on the spectrum canvas; markers come from a callback. Modules
// set their own channel grid (snap), tuned bandwidth and label precision.
import { prefs } from '../prefs.js';
import { FONT } from './common.js';

const B64 = new Uint8Array(128);
{
  const a = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
  for (let i = 0; i < a.length; i++) B64[a.charCodeAt(i)] = i;
  B64[45] = 62; B64[95] = 63; // url-safe variants
}

// decode base64 into dst (no allocation); returns the byte count
function b64into(s, dst) {
  let len = s.length;
  while (len && s.charCodeAt(len - 1) === 61) len--; // '='
  let o = 0, i = 0;
  const max = dst.length;
  for (; i + 4 <= len && o + 3 <= max; i += 4) {
    const v = (B64[s.charCodeAt(i)] << 18) | (B64[s.charCodeAt(i + 1)] << 12) | (B64[s.charCodeAt(i + 2)] << 6) | B64[s.charCodeAt(i + 3)];
    dst[o++] = v >> 16; dst[o++] = (v >> 8) & 255; dst[o++] = v & 255;
  }
  const rem = len - i;
  if (rem >= 2 && o < max) {
    const v = (B64[s.charCodeAt(i)] << 18) | (B64[s.charCodeAt(i + 1)] << 12) | (rem > 2 ? B64[s.charCodeAt(i + 2)] << 6 : 0);
    dst[o++] = v >> 16;
    if (rem > 2 && o < max) dst[o++] = (v >> 8) & 255;
  }
  return o;
}

// waterfall colour stops [pos 0..1, r, g, b]
const WF = {
  dark: [[0, 0, 0, 0], [0.18, 4, 18, 40], [0.38, 10, 70, 110], [0.55, 30, 150, 140], [0.7, 230, 200, 40], [0.85, 255, 130, 20], [1, 255, 240, 220]],
  red: [[0, 0, 0, 0], [0.25, 40, 0, 0], [0.55, 120, 0, 0], [0.8, 200, 0, 0], [1, 255, 0, 0]],
};
const SPEC = {
  dark: { bg: '#06080a', grid: '#1a2328', axis: '#55646b', line: '#ffb020', fill: 'rgba(255,176,32,0.10)', tune: 'rgba(255,176,32,0.14)', tuneLine: '#ffb020', mark: '#8a9ca4', markHot: '#cfdbe0', markOpen: '#ffb020', openBg: 'rgba(255,176,32,0.22)', outside: 'rgba(0,0,0,0.55)', cursor: '#cfdbe0', halo: '#000000' },
  red: { bg: '#000000', grid: '#200000', axis: '#600000', line: '#ff0000', fill: 'rgba(255,0,0,0.10)', tune: 'rgba(255,0,0,0.14)', tuneLine: '#ff0000', mark: '#900000', markHot: '#e00000', markOpen: '#ff0000', openBg: 'rgba(255,0,0,0.25)', outside: 'rgba(0,0,0,0.6)', cursor: '#c00000', halo: '#000000' },
};

function buildLut(theme) {
  const stops = WF[theme] || WF.dark;
  const lut = new Uint32Array(256);
  const bytes = new Uint8Array(lut.buffer);
  for (let v = 0; v < 256; v++) {
    const p = v / 255;
    let k = 1;
    while (k < stops.length - 1 && stops[k][0] < p) k++;
    const a = stops[k - 1], b = stops[k];
    const f = (p - a[0]) / (b[0] - a[0] || 1);
    bytes[v * 4] = Math.round(a[1] + (b[1] - a[1]) * f);
    bytes[v * 4 + 1] = theme === 'red' ? 0 : Math.round(a[2] + (b[2] - a[2]) * f);
    bytes[v * 4 + 2] = theme === 'red' ? 0 : Math.round(a[3] + (b[3] - a[3]) * f);
    bytes[v * 4 + 3] = 255;
  }
  return lut;
}

export class Spectrum {
  // opts: { spec: canvas, wf: canvas, onTune(hz), onWheel?(e), tuned() -> hz|null,
  //   markers() -> [{hz, label, hot?, open?, dim?}], window?() -> {lo_hz, hi_hz}|null,
  //   snap?(hz) -> hz (default 100 kHz grid), bw?: tuned half-width Hz (default 100 kHz),
  //   digits?: MHz decimals of the cursor label (default 1), label?(hz) -> cursor text,
  //   fstep?/fbase?: frequency grid step and origin (Hz) }
  constructor(opts) {
    this.o = opts;
    this.snap = opts.snap || ((hz) => Math.round(hz / 1e5) * 1e5);
    this.bw = opts.bw || 1e5;
    this.digits = opts.digits ?? 1;
    this.sc = opts.spec; this.wc = opts.wf;
    this.sx = this.sc.getContext('2d');
    this.wx = this.wc.getContext('2d', { alpha: false });
    this.raw = new Uint8Array(8192);
    this.n = 0;
    this.avg = new Float32Array(0);
    this.col = new Uint8Array(0); // current frame resampled to columns
    this.frame = null;
    this.dirty = false;
    this.wfDirty = false;
    this.hoverX = null;
    this.theme = null;
    this.setTheme();
    prefs.on('theme', () => { this.setTheme(); this.repaintWf(); this.dirty = true; });
    this.ro = new ResizeObserver(() => this.resize());
    this.ro.observe(this.sc);
    this.ro.observe(this.wc);
    const hzAt = (x) => {
      const f = this.frame; if (!f) return null;
      const w = this.sc.clientWidth || 1;
      return f.center_hz - f.span_hz / 2 + (x / w) * f.span_hz;
    };
    this.hzAt = hzAt;
    for (const c of [this.sc, this.wc]) {
      c.addEventListener('click', (e) => {
        const hz = hzAt(e.offsetX);
        if (hz != null) opts.onTune(this.snap(hz));
      });
      c.addEventListener('mousemove', (e) => { this.hoverX = e.offsetX; this.dirty = true; });
      c.addEventListener('mouseleave', () => { this.hoverX = null; this.dirty = true; });
      c.addEventListener('wheel', (e) => opts.onWheel?.(e), { passive: false });
    }
    this.active = false;
    this.tick = () => {
      if (!this.active) { this.raf = 0; return; }
      if (this.wfDirty) { this.wfDirty = false; this.wx.putImageData(this.img, 0, 0); }
      if (this.dirty) { this.dirty = false; this.drawSpec(); }
      this.raf = requestAnimationFrame(this.tick);
    };
  }

  setActive(on) {
    this.active = on;
    if (on) { this.resize(); if (!this.raf) this.raf = requestAnimationFrame(this.tick); }
  }

  setTheme() {
    this.theme = prefs.get('theme') === 'red' ? 'red' : 'dark';
    this.lut = buildLut(this.theme);
    this.p = SPEC[this.theme];
  }

  resize() {
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    const sw = Math.max(1, Math.round(this.sc.clientWidth * dpr)), sh = Math.max(1, Math.round(this.sc.clientHeight * dpr));
    if (this.sc.width !== sw || this.sc.height !== sh) { this.sc.width = sw; this.sc.height = sh; this.dirty = true; }
    if (this.dpr !== dpr || !this.font) {
      this.dpr = dpr;
      this.font = FONT.replace('11px', `${Math.round(10 * dpr)}px`);
      this.dash = [3 * dpr, 3 * dpr];
      this.noDash = [];
    }
    // waterfall at CSS pixel resolution (cheap), scaled by CSS
    const ww = Math.max(1, Math.round(this.wc.clientWidth)), wh = Math.max(1, Math.round(this.wc.clientHeight));
    if (this.wc.width !== ww || this.wc.height !== wh || !this.img) {
      const old = this.idx, ow = this.wc.width, oh = this.wc.height;
      this.wc.width = ww; this.wc.height = wh;
      this.img = this.wx.createImageData(ww, wh);
      this.px = new Uint32Array(this.img.data.buffer);
      this.idx = new Uint8Array(ww * wh);
      if (old && ow && oh) {
        // keep history: nearest-neighbour rescale of the index buffer
        for (let y = 0; y < Math.min(wh, oh); y++) {
          for (let x = 0; x < ww; x++) this.idx[y * ww + x] = old[y * ow + ((x * ow / ww) | 0)];
        }
      }
      this.col = new Uint8Array(ww);
      this.repaintWf();
    }
  }

  repaintWf() {
    if (!this.px) return;
    const lut = this.lut, px = this.px, idx = this.idx;
    for (let i = 0; i < idx.length; i++) px[i] = lut[idx[i]];
    this.wfDirty = true;
  }

  // frame from SSE (object parsed from JSON)
  push(f) {
    if (!f || !f.bins) return;
    if (f.bins.length * 0.75 > this.raw.length) this.raw = new Uint8Array(Math.ceil(f.bins.length * 0.75) + 4);
    const got = b64into(f.bins, this.raw);
    const n = Math.min(f.n || got, got);
    if (!n) return;
    this.n = n;
    if (this.avg.length !== n) { this.avg = new Float32Array(n); for (let i = 0; i < n; i++) this.avg[i] = this.raw[i]; }
    const a = this.avg, r = this.raw;
    for (let i = 0; i < n; i++) a[i] += (r[i] - a[i]) * 0.5;
    this.frame = f;
    if (!this.active || !this.img) return;
    this.addRow();
    this.dirty = true;
  }

  addRow() {
    const W = this.wc.width, H = this.wc.height, n = this.n, r = this.raw, col = this.col;
    // resample bins -> columns (max-hold when several bins share a column)
    for (let x = 0; x < W; x++) {
      const b0 = (x * n / W) | 0;
      let b1 = (((x + 1) * n / W) | 0); if (b1 <= b0) b1 = b0 + 1;
      let m = 0;
      for (let b = b0; b < b1 && b < n; b++) if (r[b] > m) m = r[b];
      col[x] = m;
    }
    // scroll down one row
    this.idx.copyWithin(W, 0, W * (H - 1));
    this.px.copyWithin(W, 0, W * (H - 1));
    const lut = this.lut, px = this.px, idx = this.idx;
    for (let x = 0; x < W; x++) { idx[x] = col[x]; px[x] = lut[col[x]]; }
    this.wfDirty = true;
  }

  clear() {
    if (this.idx) { this.idx.fill(0); this.repaintWf(); }
    this.frame = null; this.dirty = true;
  }

  drawSpec() {
    const c = this.sc, x = this.sx, p = this.p, dpr = this.dpr || 1;
    const W = c.width, H = c.height;
    x.setTransform(1, 0, 0, 1, 0, 0);
    x.fillStyle = p.bg;
    x.fillRect(0, 0, W, H);
    const f = this.frame;
    x.font = this.font;
    x.textBaseline = 'top';
    const top = Math.round(16 * dpr), bot = H - Math.round(14 * dpr), ph = bot - top;
    if (!f) {
      x.fillStyle = p.axis; x.textAlign = 'center';
      x.fillText('NO SPECTRUM', W / 2, H / 2 - 5 * dpr);
      return;
    }
    const lo = f.center_hz - f.span_hz / 2, span = f.span_hz;
    const X = (hz) => ((hz - lo) / span) * W;
    // dB grid
    x.strokeStyle = p.grid; x.lineWidth = 1; x.fillStyle = p.axis; x.textAlign = 'left';
    const dbr = f.db_max - f.db_min;
    const dstep = dbr > 60 ? 20 : 10;
    x.beginPath();
    for (let d = Math.ceil(f.db_min / dstep) * dstep; d <= f.db_max; d += dstep) {
      const y = Math.round(bot - ((d - f.db_min) / dbr) * ph) + 0.5;
      x.moveTo(0, y); x.lineTo(W, y);
    }
    // frequency grid: 0.5 MHz (or 0.2/1 MHz by span)
    const fstep = this.o.fstep || (span > 4e6 ? 1e6 : span > 1.5e6 ? 5e5 : 2e5);
    const fbase = this.o.fbase || 0; // grid origin (e.g. a channel edge)
    const g0 = fbase + Math.ceil((lo - fbase) / fstep) * fstep;
    for (let hz = g0; hz <= lo + span; hz += fstep) {
      const xx = Math.round(X(hz)) + 0.5;
      x.moveTo(xx, top); x.lineTo(xx, bot);
    }
    x.stroke();
    for (let d = Math.ceil(f.db_min / dstep) * dstep; d <= f.db_max; d += dstep) {
      const y = Math.round(bot - ((d - f.db_min) / dbr) * ph);
      x.fillText(String(d), 3 * dpr, y + 2 * dpr);
    }
    x.textAlign = 'center';
    for (let hz = g0; hz <= lo + span; hz += fstep) {
      x.fillText((hz / 1e6).toFixed(fstep < 1e6 ? 1 : 0), X(hz), bot + 2 * dpr);
    }
    // usable window (outside darkened: filter roll-off, DC area of the edges)
    const win = this.o.window?.();
    if (win && win.hi_hz > win.lo_hz) {
      x.fillStyle = p.outside;
      const a = Math.max(0, X(win.lo_hz)), b = Math.min(W, X(win.hi_hz));
      if (a > 0) x.fillRect(0, top, a, ph);
      if (b < W) x.fillRect(b, top, W - b, ph);
    }
    // tuned channel (occupied bandwidth)
    const t = this.o.tuned();
    if (t) {
      const bw = Math.max(this.bw, span / W * 1.5);
      const x0 = X(t - bw), x1 = X(t + bw);
      x.fillStyle = p.tune; x.fillRect(x0, top, x1 - x0, ph);
      x.strokeStyle = p.tuneLine; x.lineWidth = Math.max(1, dpr);
      x.beginPath(); x.moveTo(Math.round(X(t)) + 0.5, top); x.lineTo(Math.round(X(t)) + 0.5, bot); x.stroke();
    }
    // trace
    const n = this.n, a = this.avg;
    if (n > 1) {
      x.beginPath();
      x.moveTo(0, bot);
      for (let i = 0; i < n; i++) x.lineTo((i + 0.5) / n * W, bot - (a[i] / 255) * ph);
      x.lineTo(W, bot);
      x.closePath();
      x.fillStyle = p.fill; x.fill();
      x.beginPath();
      for (let i = 0; i < n; i++) {
        const xx = (i + 0.5) / n * W, yy = bot - (a[i] / 255) * ph;
        if (i) x.lineTo(xx, yy); else x.moveTo(xx, yy);
      }
      x.strokeStyle = p.line; x.lineWidth = Math.max(1, dpr); x.stroke();
    }
    // station/channel markers with labels (skip overlapping labels; open
    // channels get a full-height band and always win their label slot)
    const marks = this.o.markers();
    let lastR = -1e9;
    x.textBaseline = 'top';
    const opened = [];
    for (const m of marks) {
      if (m.hz < lo || m.hz > lo + span) continue;
      const xx = Math.round(X(m.hz)) + 0.5;
      if (m.open) {
        const hw = Math.max(2 * dpr, (this.bw / span) * W);
        x.fillStyle = p.openBg; x.fillRect(xx - hw, top, hw * 2, ph);
        opened.push([m, xx]);
      }
      x.strokeStyle = m.open ? p.markOpen : m.hot ? p.markHot : p.mark; x.lineWidth = m.open ? 2 * dpr : 1;
      x.globalAlpha = m.dim && !m.open ? 0.5 : 1;
      x.beginPath(); x.moveTo(xx, top - 3 * dpr); x.lineTo(xx, m.open ? bot : top + 5 * dpr); x.stroke();
      x.globalAlpha = 1;
    }
    const lbl = (m, xx, force) => {
      const w = x.measureText(m.label).width;
      if (!force && xx - w / 2 <= lastR + 4 * dpr) return;
      const cx = Math.max(w / 2, Math.min(W - w / 2, xx));
      if (m.open) { x.fillStyle = p.halo; x.fillRect(cx - w / 2 - 2 * dpr, 1 * dpr, w + 4 * dpr, 12 * dpr); }
      x.fillStyle = m.open ? p.markOpen : m.hot ? p.markHot : p.mark;
      x.globalAlpha = m.dim && !m.open ? 0.5 : 1;
      x.fillText(m.label, cx, 2 * dpr);
      x.globalAlpha = 1;
      lastR = Math.max(lastR, cx + w / 2);
    };
    for (const m of marks) {
      if (m.hz < lo || m.hz > lo + span || m.open) continue;
      // leave room for open labels
      const xx = Math.round(X(m.hz)) + 0.5;
      if (opened.some(([o, ox]) => Math.abs(ox - xx) < (x.measureText(o.label).width + x.measureText(m.label).width) / 2 + 4 * dpr)) continue;
      lbl(m, xx, false);
    }
    for (const [m, xx] of opened) lbl(m, xx, true);
    // hover cursor
    if (this.hoverX != null) {
      const hx = this.hoverX * dpr;
      const hz = this.snap(lo + (this.hoverX / (c.clientWidth || 1)) * span);
      const sx = Math.round(X(hz)) + 0.5;
      x.strokeStyle = p.cursor; x.setLineDash(this.dash);
      x.beginPath(); x.moveTo(sx, top); x.lineTo(sx, bot); x.stroke();
      x.setLineDash(this.noDash);
      const s = this.o.label ? this.o.label(hz) : (hz / 1e6).toFixed(this.digits);
      const w = x.measureText(s).width + 8 * dpr;
      const bx = Math.max(0, Math.min(W - w, hx + 6 * dpr));
      x.fillStyle = p.halo; x.fillRect(bx, top + 2 * dpr, w, 14 * dpr);
      x.fillStyle = p.cursor; x.textAlign = 'left';
      x.fillText(s, bx + 4 * dpr, top + 4 * dpr);
    }
  }
}
