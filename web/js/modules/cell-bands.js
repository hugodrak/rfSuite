// Static band chart for the cellular module: the last PSD sweep of each
// downlink band (GET /api/cell/bandscan) side by side, with the detected
// carriers drawn as labelled blocks (operator, bandwidth, EARFCN/NR-ARFCN).
// Redrawn only when data, selection, hover, size or theme change.
import { prefs } from '../prefs.js';
import { FONT } from './common.js';
import { BANDS, BAND_ORDER, bandNum, opKey, opColor, opLabel, isRed } from './cell-ops.js';

const C = {
  dark: { bg: '#06080a', grid: '#1a2328', axis: '#55646b', txt: '#8a9ca4', line: '#ffb020', fill: 'rgba(255,176,32,0.10)', sel: '#ffffff', halo: '#000000', hover: '#cfdbe0' },
  red: { bg: '#000000', grid: '#200000', axis: '#600000', txt: '#a00000', line: '#ff0000', fill: 'rgba(255,0,0,0.10)', sel: '#ff0000', halo: '#000000', hover: '#c00000' },
};

export const carrierBw = (c) => (c.bw_hz > 0 ? c.bw_hz : 1.4e6);
export const arfcn = (c) => (c.nrarfcn != null ? `NR-ARFCN ${c.nrarfcn}` : c.earfcn != null ? `EARFCN ${c.earfcn}` : '');

export class BandChart {
  // opts: { canvas, onPick(id), selected() -> id, monitored() -> id }
  constructor(opts) {
    this.o = opts;
    this.cv = opts.canvas;
    this.ctx = this.cv.getContext('2d');
    this.scan = [];
    this.carriers = [];
    this.hover = null;
    this.active = false;
    this.dirty = true;
    this.blocks = []; // [{id, x0, x1, y0, y1}] css px
    this.panels = [];
    new ResizeObserver(() => { this.dirty = true; this.kick(); }).observe(this.cv);
    prefs.on('theme', () => { this.dirty = true; this.kick(); });
    this.cv.addEventListener('mousemove', (e) => { this.hover = [e.offsetX, e.offsetY]; this.dirty = true; this.kick(); });
    this.cv.addEventListener('mouseleave', () => { this.hover = null; this.dirty = true; this.kick(); });
    this.cv.addEventListener('click', (e) => {
      const b = this.blockAt(e.offsetX, e.offsetY);
      if (b) opts.onPick(b.id);
    });
  }

  setActive(on) { this.active = on; if (on) { this.dirty = true; this.kick(); } }
  setScan(list) { this.scan = Array.isArray(list) ? list : []; this.dirty = true; this.kick(); }
  setCarriers(list) {
    const sig = list.map((c) => `${c.id}|${c.center_hz}|${c.bw_hz}|${c.operator}|${c.earfcn}|${c.nrarfcn}|${c.rat}`).join(',');
    if (sig === this.cSig) return;
    this.cSig = sig;
    this.carriers = list;
    this.dirty = true; this.kick();
  }
  refresh() { this.dirty = true; this.kick(); }
  kick() {
    if (!this.active || this.raf) return;
    this.raf = requestAnimationFrame(() => { this.raf = 0; if (this.dirty) { this.dirty = false; this.draw(); } });
  }

  blockAt(x, y) {
    let best = null;
    for (const b of this.blocks) if (x >= b.x0 - 2 && x <= b.x1 + 2 && y >= b.y0 && y <= b.y1) { if (!best || b.x1 - b.x0 < best.x1 - best.x0) best = b; }
    return best;
  }

  // bands to draw: those in the scan, else the three visible bands
  layout(W) {
    const by = new Map();
    for (const s of this.scan) { const n = bandNum(s.band); if (n && s.db?.length) by.set(n, s); }
    const list = BAND_ORDER.map((n) => {
      const s = by.get(n), B = BANDS[n];
      const lo = s ? s.start_hz : B.lo;
      const hi = s ? s.start_hz + s.step_hz * s.db.length : B.hi;
      return { n, B, s, lo, hi };
    });
    const gap = 10, padL = 26;
    const tot = list.reduce((a, b) => a + (b.hi - b.lo), 0);
    let x = padL;
    const avail = W - padL - gap * (list.length - 1) - 4;
    for (const b of list) { b.w = Math.max(30, avail * (b.hi - b.lo) / tot); b.x = x; x += b.w + gap; }
    return list;
  }

  draw() {
    const cv = this.cv, ctx = this.ctx;
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    const W = Math.max(1, cv.clientWidth), H = Math.max(1, cv.clientHeight);
    if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const red = isRed();
    const p = red ? C.red : C.dark;
    ctx.fillStyle = p.bg; ctx.fillRect(0, 0, W, H);
    ctx.font = FONT.replace('11px', '10px');
    ctx.textBaseline = 'middle';
    const top = 16, bot = H - 16, ph = bot - top;
    const panels = this.layout(W);
    this.panels = panels;
    // dB range over all bands
    let mn = Infinity, mx = -Infinity;
    for (const b of panels) if (b.s) for (const v of b.s.db) { if (v < mn) mn = v; if (v > mx) mx = v; }
    if (!isFinite(mn)) { mn = -60; mx = -10; }
    mn = Math.floor(mn / 10) * 10; mx = Math.ceil(mx / 10) * 10; if (mx - mn < 20) mx = mn + 20;
    const Y = (d) => bot - ((d - mn) / (mx - mn)) * ph;
    // dB axis
    ctx.fillStyle = p.axis; ctx.textAlign = 'right';
    ctx.strokeStyle = p.grid; ctx.lineWidth = 1;
    const dstep = mx - mn > 50 ? 20 : 10;
    ctx.beginPath();
    for (let d = mn; d <= mx; d += dstep) { const y = Math.round(Y(d)) + 0.5; ctx.moveTo(panels[0].x, y); ctx.lineTo(W - 2, y); }
    ctx.stroke();
    for (let d = mn; d <= mx; d += dstep) ctx.fillText(String(d), panels[0].x - 3, Y(d));
    this.blocks = [];
    const sel = this.o.selected(), mon = this.o.monitored();
    for (const b of panels) {
      const X = (hz) => b.x + ((hz - b.lo) / (b.hi - b.lo)) * b.w;
      // frame + band title + freq ticks
      ctx.strokeStyle = p.axis; ctx.strokeRect(b.x + 0.5, top + 0.5, b.w - 1, ph);
      ctx.textAlign = 'left'; ctx.fillStyle = p.txt;
      ctx.fillText(`${b.B.id}${b.B.nr ? '/' + b.B.nr : ''} · ${b.B.mhz}`, b.x + 2, 7);
      ctx.fillStyle = p.axis; ctx.textAlign = 'center';
      const step = 10e6;
      for (let hz = Math.ceil(b.lo / step) * step; hz <= b.hi; hz += step) {
        const x = X(hz);
        if (x < b.x + 12 || x > b.x + b.w - 12) continue;
        ctx.fillText(String(Math.round(hz / 1e6)), x, bot + 8);
      }
      ctx.textAlign = 'left'; ctx.fillText(String(Math.round(b.lo / 1e6)), b.x, bot + 8);
      ctx.textAlign = 'right'; ctx.fillText(String(Math.round(b.hi / 1e6)), b.x + b.w, bot + 8);
      // carriers (blocks behind the trace)
      for (const c of this.carriers) {
        if (bandNum(c.band) !== b.n && !(c.center_hz >= b.lo && c.center_hz <= b.hi)) continue;
        const bw = carrierBw(c);
        const x0 = Math.max(b.x + 1, X(c.center_hz - bw / 2)), x1 = Math.min(b.x + b.w - 1, X(c.center_hz + bw / 2));
        if (x1 <= x0) continue;
        const k = opKey(c.mnc, c.operator);
        const col = opColor(k, red);
        const isSel = c.id === sel, isMon = c.id === mon;
        ctx.globalAlpha = isMon ? 0.38 : isSel ? 0.3 : 0.17;
        ctx.fillStyle = col; ctx.fillRect(x0, top + 1, x1 - x0, ph - 1);
        ctx.globalAlpha = 1;
        if (c.rat === 'NR') { // hatch 5G NR so it reads in the red theme too
          ctx.save(); ctx.beginPath(); ctx.rect(x0, top + 1, x1 - x0, ph - 1); ctx.clip();
          ctx.strokeStyle = col; ctx.globalAlpha = 0.35; ctx.lineWidth = 1; ctx.beginPath();
          for (let x = x0 - ph; x < x1; x += 6) { ctx.moveTo(x, bot); ctx.lineTo(x + ph, top); }
          ctx.stroke(); ctx.restore(); ctx.globalAlpha = 1;
        }
        ctx.strokeStyle = isSel || isMon ? p.sel : col; ctx.lineWidth = isSel || isMon ? 1.5 : 1;
        ctx.strokeRect(x0 + 0.5, top + 1.5, x1 - x0 - 1, ph - 2);
        this.blocks.push({ id: c.id, c, x0, x1, y0: top, y1: bot });
        // label lines that fit the block
        const lines = [(isMon ? 'MON ' : '') + (c.operator ? opLabel(k) === 'Other' ? c.operator : opLabel(k) : '?'), `${c.rat === 'NR' ? '5G' : c.rat || '?'} ${c.bw_hz ? (c.bw_hz / 1e6).toFixed(c.bw_hz % 1e6 ? 1 : 0) + 'M' : ''}`.trim(), c.nrarfcn != null ? String(c.nrarfcn) : c.earfcn != null ? String(c.earfcn) : ''];
        ctx.textAlign = 'center';
        let y = top + 9;
        for (const l of lines) {
          if (!l) continue;
          let t = l;
          while (t.length > 1 && ctx.measureText(t).width > x1 - x0 - 2) t = t.slice(0, -1);
          if (ctx.measureText(t).width <= x1 - x0 - 2) {
            ctx.lineWidth = 3; ctx.strokeStyle = p.halo; ctx.strokeText(t, (x0 + x1) / 2, y);
            ctx.fillStyle = isSel || isMon ? p.sel : col; ctx.fillText(t, (x0 + x1) / 2, y);
          }
          y += 11;
        }
      }
      // PSD trace
      const s = b.s;
      if (s) {
        const n = s.db.length;
        ctx.beginPath();
        for (let i = 0; i < n; i++) { const x = X(s.start_hz + (i + 0.5) * s.step_hz), y = Y(s.db[i]); if (i) ctx.lineTo(x, y); else ctx.moveTo(x, y); }
        ctx.strokeStyle = p.line; ctx.lineWidth = 1; ctx.stroke();
        ctx.lineTo(X(s.start_hz + n * s.step_hz), bot); ctx.lineTo(X(s.start_hz), bot); ctx.closePath();
        ctx.fillStyle = p.fill; ctx.fill();
        if (s.floor_db != null && isFinite(s.floor_db)) { // detection noise floor
          const y = Math.round(Y(s.floor_db)) + 0.5;
          ctx.strokeStyle = p.txt; ctx.setLineDash([2, 3]); ctx.beginPath(); ctx.moveTo(b.x + 1, y); ctx.lineTo(b.x + b.w - 1, y); ctx.stroke(); ctx.setLineDash([]);
        }
      } else {
        ctx.fillStyle = p.axis; ctx.textAlign = 'center';
        ctx.fillText('NOT SCANNED', b.x + b.w / 2, (top + bot) / 2);
      }
    }
    // hover readout
    if (this.hover) {
      const [hx, hy] = this.hover;
      const b = panels.find((q) => hx >= q.x && hx <= q.x + q.w);
      if (b && hy >= top && hy <= bot) {
        const hz = b.lo + ((hx - b.x) / b.w) * (b.hi - b.lo);
        let txt = `${(hz / 1e6).toFixed(2)} MHz`;
        if (b.s) { const i = Math.floor((hz - b.s.start_hz) / b.s.step_hz); if (i >= 0 && i < b.s.db.length) txt += ` · ${b.s.db[i].toFixed(1)} dB`; }
        const blk = this.blockAt(hx, hy);
        if (blk) { const c = blk.c; txt = `${c.operator || 'unknown operator'} · ${c.rat === 'NR' ? '5G NR' : c.rat || '?'} ${(c.center_hz / 1e6).toFixed(2)} MHz${c.bw_hz ? ' · ' + (c.bw_hz / 1e6) + ' MHz' : ''}${arfcn(c) ? ' · ' + arfcn(c) : ''}`; }
        ctx.strokeStyle = p.hover; ctx.setLineDash([3, 3]); ctx.beginPath(); ctx.moveTo(Math.round(hx) + 0.5, top); ctx.lineTo(Math.round(hx) + 0.5, bot); ctx.stroke(); ctx.setLineDash([]);
        const w = ctx.measureText(txt).width + 8;
        const bx = Math.max(0, Math.min(W - w, hx + 6));
        ctx.fillStyle = p.halo; ctx.fillRect(bx, bot - 16, w, 14);
        ctx.fillStyle = p.hover; ctx.textAlign = 'left'; ctx.fillText(txt, bx + 4, bot - 9);
        this.cv.style.cursor = blk ? 'pointer' : 'crosshair';
      }
    }
  }
}
