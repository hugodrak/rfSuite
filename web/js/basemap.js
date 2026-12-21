// Offline vector basemap: zoom-tiered tile packs (.rfm, built by
// tools/mapbuild) drawn into Leaflet GridLayer canvas tiles, plus sparse
// place labels. Data: OpenStreetMap (ODbL) and Natural Earth (public domain).
//
// Levels: L4 world, L7 Europe, L10 Sweden/Finland/Estonia, L13 Stockholm
// region. A display tile uses the level for its zoom; data tiles not covered
// at that level fall back to the next coarser level, per sub-square.
/* global L */
import { prefs } from './prefs.js';

const BASE = 'data/map/';
const LEVELS = [4, 7, 10, 13];
const levelFor = (z) => (z <= 4 ? 4 : z <= 7 ? 7 : z <= 10 ? 10 : 13);

// classes (tools/mapbuild/pack.go)
const LAND = 0, URBAN = 1, WATER = 2, RIVER = 3, RAIL = 4, MINOR = 5, MAJOR = 6, MWAY = 7, BORDER = 8;
const POLY = [true, true, true, false, false, false, false, false, false];

// Red theme: pure rgb(r,0,0) only.
const STYLE = {
  dark: {
    land: '#10171b', coast: '#26363d', urban: '#161f24', water: '#070b0e', waterEdge: '#1f2f36',
    river: '#1b2a31', rail: '#2b353a', minor: '#1d272c', major: '#2d3b42', mway: '#46565e',
    border: '#4a5c64', label: '#7d9099', labelBig: '#a7b8bf', halo: '#05080a',
  },
  red: {
    land: '#120000', coast: '#3a0000', urban: '#190000', water: '#000000', waterEdge: '#2c0000',
    river: '#2a0000', rail: '#2c0000', minor: '#240000', major: '#380000', mway: '#560000',
    border: '#5a0000', label: '#800000', labelBig: '#a00000', halo: '#000000',
  },
};
const style = () => STYLE[prefs.get('theme')] || STYLE.dark;

// line widths (css px) per display zoom
const widths = (z) => ({
  coast: z >= 11 ? 1 : 0.8,
  waterEdge: z >= 11 ? 1 : 0.7,
  river: z >= 13 ? 2 : z >= 10 ? 1.2 : 0.8,
  rail: z >= 13 ? 1.4 : z >= 8 ? 1 : 0.7,
  minor: z >= 15 ? 2.6 : z >= 14 ? 1.8 : z >= 13 ? 1 : 0.6,
  major: z >= 14 ? 3 : z >= 12 ? 2 : z >= 9 ? 1.3 : 0.8,
  mway: z >= 14 ? 4 : z >= 12 ? 2.8 : z >= 9 ? 1.8 : z >= 6 ? 1.2 : 0.9,
  border: z >= 8 ? 1.2 : 1,
});

class Pack {
  constructor(level) { this.level = level; this.ready = null; this.cache = new Map(); }
  load() {
    if (!this.ready) {
      // packs are gzip files (not Content-Encoding), inflated in the browser
      this.ready = fetch(BASE + `l${this.level}.rfm.gz`)
        .then((r) => (r.ok ? new Response(r.body.pipeThrough(new DecompressionStream('gzip'))).arrayBuffer() : null))
        .then((b) => this._parse(b))
        .catch(() => false);
    }
    return this.ready;
  }
  _parse(b) {
    if (!b || b.byteLength < 12) return false;
    const dv = new DataView(b);
    if (dv.getUint32(0, true) !== 0x314d4652) return false; // "RFM1"
    this.extent = 1 << dv.getUint8(5);
    const n = dv.getUint32(8, true);
    this.buf = new Uint8Array(b);
    this.index = new Map();
    for (let i = 0, o = 12; i < n; i++, o += 16) {
      this.index.set(dv.getUint32(o, true) * 65536 + dv.getUint32(o + 4, true), o);
    }
    this.dv = dv;
    return true;
  }
  covered(x, y) { return !!this.index && this.index.has(x * 65536 + y); }
  // decoded tile: array of [cls, nPts[], coords Int32Array, hidden Uint8Array|null]
  tile(x, y) {
    const key = x * 65536 + y;
    let t = this.cache.get(key);
    if (t) { this.cache.delete(key); this.cache.set(key, t); return t; }
    const o = this.index.get(key);
    const off = this.dv.getUint32(o + 8, true), len = this.dv.getUint32(o + 12, true);
    t = decode(this.buf, off, off + len);
    this.cache.set(key, t);
    if (this.cache.size > 400) this.cache.delete(this.cache.keys().next().value);
    return t;
  }
}

function decode(buf, i, end) {
  const out = [];
  let cx = 0, cy = 0;
  const uv = () => {
    let v = 0, s = 1, b;
    do { b = buf[i++]; v += (b & 0x7f) * s; s *= 128; } while (b & 0x80);
    return v;
  };
  const unzz = (v) => (v % 2 ? -(v + 1) / 2 : v / 2);
  while (i < end) {
    const cls = buf[i++], poly = POLY[cls];
    const ng = uv(), counts = new Array(ng);
    const pts = [], hid = poly ? [] : null;
    for (let g = 0; g < ng; g++) {
      const n = uv();
      counts[g] = n;
      for (let k = 0; k < n; k++) {
        let dx = uv();
        if (poly) { hid.push(dx & 1); dx = Math.floor(dx / 2); }
        cx += unzz(dx); cy += unzz(uv());
        pts.push(cx, cy);
      }
    }
    out.push([cls, counts, Int32Array.from(pts), hid && Uint8Array.from(hid)]);
  }
  return out;
}

const packs = new Map(LEVELS.map((l) => [l, new Pack(l)]));

export const VectorBasemap = L.GridLayer.extend({
  options: { pane: 'basemap', tileSize: 256, updateWhenZooming: false, keepBuffer: 3, className: 'rf-basemap' },

  createTile(c, done) {
    const tile = L.DomUtil.create('canvas', 'leaflet-tile');
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    tile.width = tile.height = 256 * dpr;
    const want = LEVELS.filter((l) => l <= levelFor(c.z));
    Promise.all(want.map((l) => packs.get(l).load())).then(() => {
      if (tile.isConnected !== false) this._draw(tile, c, dpr);
      done(null, tile);
    });
    return tile;
  },

  _draw(canvas, c, dpr) {
    const ctx = canvas.getContext('2d');
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const z = c.z, L0 = levelFor(z);
    const st = style(), w = widths(z);
    if (L0 <= z) {
      const k = z - L0;
      this._region(ctx, L0, c.x >> k, c.y >> k, z, c, [0, 0, 256, 256], st, w);
    } else {
      const k = L0 - z, n = 1 << k, s = 256 / n;
      for (let j = 0; j < n; j++) {
        for (let i = 0; i < n; i++) {
          this._region(ctx, L0, (c.x << k) + i, (c.y << k) + j, z, c, [i * s, j * s, s, s], st, w);
        }
      }
    }
  },

  // draw data tile (lv, x, y) clipped to rect; fall back to coarser levels
  _region(ctx, lv, x, y, z, c, rect, st, w) {
    const p = packs.get(lv);
    if (!p.covered(x, y)) {
      const li = LEVELS.indexOf(lv);
      if (li > 0) {
        const d = lv - LEVELS[li - 1];
        this._region(ctx, LEVELS[li - 1], x >> d, y >> d, z, c, rect, st, w);
      }
      return;
    }
    const data = p.tile(x, y);
    if (!data.length) return;
    const size = 256 * Math.pow(2, z - lv); // data tile size in display px
    const ox = x * size - c.x * 256, oy = y * size - c.y * 256;
    const sc = size / p.extent;
    ctx.save();
    ctx.beginPath();
    ctx.rect(rect[0], rect[1], rect[2], rect[3]);
    ctx.clip();
    ctx.lineJoin = 'round';
    ctx.lineCap = 'round';
    for (const [cls, counts, pts, hid] of data) {
      if (cls === MINOR && z < 12) continue;
      if (POLY[cls]) {
        fillPath(ctx, counts, pts, sc, ox, oy);
        ctx.fillStyle = cls === LAND ? st.land : cls === URBAN ? st.urban : st.water;
        ctx.fill('nonzero');
        if (cls !== URBAN) {
          strokeEdges(ctx, counts, pts, hid, sc, ox, oy);
          ctx.strokeStyle = cls === LAND ? st.coast : st.waterEdge;
          ctx.lineWidth = cls === LAND ? w.coast : w.waterEdge;
          ctx.stroke();
        }
        continue;
      }
      linePath(ctx, counts, pts, sc, ox, oy);
      ctx.setLineDash(cls === BORDER ? [5, 3] : []);
      ctx.strokeStyle = cls === RIVER ? st.river : cls === RAIL ? st.rail : cls === MINOR ? st.minor
        : cls === MAJOR ? st.major : cls === MWAY ? st.mway : st.border;
      ctx.lineWidth = cls === RIVER ? w.river : cls === RAIL ? w.rail : cls === MINOR ? w.minor
        : cls === MAJOR ? w.major : cls === MWAY ? w.mway : w.border;
      ctx.stroke();
    }
    ctx.setLineDash([]);
    ctx.restore();
  },
});

function fillPath(ctx, counts, pts, sc, ox, oy) {
  ctx.beginPath();
  let k = 0;
  for (const n of counts) {
    ctx.moveTo(pts[k] * sc + ox, pts[k + 1] * sc + oy);
    for (let i = 1; i < n; i++) ctx.lineTo(pts[k + 2 * i] * sc + ox, pts[k + 2 * i + 1] * sc + oy);
    ctx.closePath();
    k += 2 * n;
  }
}

// stroke only real edges: the hidden flag marks tile cuts and dataset seams
function strokeEdges(ctx, counts, pts, hid, sc, ox, oy) {
  ctx.beginPath();
  let k = 0;
  for (const n of counts) {
    const b = k / 2;
    ctx.moveTo(pts[k] * sc + ox, pts[k + 1] * sc + oy);
    for (let i = 1; i <= n; i++) {
      const j = i % n, X = pts[k + 2 * j] * sc + ox, Y = pts[k + 2 * j + 1] * sc + oy;
      if (hid[b + j]) ctx.moveTo(X, Y); else ctx.lineTo(X, Y);
    }
    k += 2 * n;
  }
}

function linePath(ctx, counts, pts, sc, ox, oy) {
  ctx.beginPath();
  let k = 0;
  for (const n of counts) {
    ctx.moveTo(pts[k] * sc + ox, pts[k + 1] * sc + oy);
    for (let i = 1; i < n; i++) ctx.lineTo(pts[k + 2 * i] * sc + ox, pts[k + 2 * i + 1] * sc + oy);
    k += 2 * n;
  }
}

// Place labels: [[lon, lat, minZoom, name], ...] sorted by priority; drawn
// greedily on a CanvasOverlay with collision rejection, only on moveend.
export async function loadPlaces() {
  try {
    const r = await fetch(BASE + 'places.json');
    return r.ok ? await r.json() : [];
  } catch { return []; }
}

export function drawPlaces(places, ctx, project, w, h, zoom) {
  if (!places || !places.length) return;
  const st = style();
  const font = getComputedStyle(document.body).fontFamily || 'sans-serif';
  const placed = [];
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.lineJoin = 'round';
  let count = 0;
  for (const p of places) {
    if (p[2] > zoom) break; // sorted by minZoom
    const q = project(p[1], p[0]);
    if (q.x < -50 || q.y < -20 || q.x > w + 50 || q.y > h + 20) continue;
    const big = p[2] <= zoom - 3;
    const fs = big ? 12 : 11;
    ctx.font = `${big ? 600 : 400} ${fs}px ${font}`;
    const tw = ctx.measureText(p[3]).width;
    const r = [q.x - tw / 2 - 3, q.y - fs / 2 - 2, q.x + tw / 2 + 3, q.y + fs / 2 + 2];
    let hit = false;
    for (const o of placed) {
      if (r[0] < o[2] && r[2] > o[0] && r[1] < o[3] && r[3] > o[1]) { hit = true; break; }
    }
    if (hit) continue;
    placed.push(r);
    ctx.lineWidth = 3;
    ctx.strokeStyle = st.halo;
    ctx.strokeText(p[3], q.x, q.y);
    ctx.fillStyle = big ? st.labelBig : st.label;
    ctx.fillText(p[3], q.x, q.y);
    if (++count > 250) break;
  }
}

export const BASEMAP_ATTRIBUTION = '&copy; <a href="https://www.openstreetmap.org/copyright" target="_blank" rel="noopener">OpenStreetMap</a> contributors, <a href="https://www.naturalearthdata.com" target="_blank" rel="noopener">Natural Earth</a>';
