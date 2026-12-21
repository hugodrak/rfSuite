// Offline airports/runways layer (OurAirports, public domain), drawn on its
// own canvas. Data is loaded lazily the first time the layer is shown.
// Zoom gating keeps it light: large airports from z4, medium z6, small and
// seaplane bases z7.5, heliports z9; runways from z9 (large/medium) / z10.5;
// ICAO labels from z7 (large) / z8.5, names from z11, runway idents z12.5.
/* global L */
import { prefs } from './prefs.js';
import { pal } from './theme.js';
import { icon } from './icons.js';
import { CanvasOverlay } from './map.js';
import { esc, nearest } from './modules/common.js';

const MINZ = { L: 4, M: 6, S: 7.5, W: 7.5, H: 9 };
const LBLZ = { L: 7, M: 8.5, S: 9.5, W: 9.5, H: 11 };
const TYPE_TXT = { L: 'LARGE AIRPORT', M: 'MEDIUM AIRPORT', S: 'SMALL AIRPORT', W: 'SEAPLANE BASE', H: 'HELIPORT' };
const RAD = Math.PI / 180;
const FONT = '10px ui-monospace, "SF Mono", Menlo, Consolas, monospace';
const HARD = new Set(['ASPH', 'CONC', 'COMP']);

export class Airports {
  constructor(rfmap) {
    this.map = rfmap.map;
    this.apts = null;      // [{id, iata, name, t, lat, lon, elev, rw: []}]
    this.byId = new Map();
    this.hits = [];
    this.loading = null;
    this.card = document.getElementById('aptcard');
    this.cardApt = null;
    this.layer = new CanvasOverlay((ctx, pr, w, h, o) => this.draw(ctx, pr, w, h, o), { pane: 'apt', padding: 0.15 });
    prefs.on('airports', () => this.sync());
    prefs.on('theme', () => this.layer.redraw());
    prefs.on('units', () => this.renderCard());
    this.card.addEventListener('click', (e) => { if (e.target.closest('[data-act="close"]')) this.closeCard(); });
    this.map.on('move zoom', () => this.placeCard());
    this.sync();
  }

  get on() { return !!prefs.get('airports'); }

  sync() {
    if (this.on) {
      this.layer.addTo(this.map);
      this.load();
    } else {
      this.layer.remove();
      this.hits = [];
      this.closeCard();
    }
  }

  load() {
    if (this.loading) return this.loading;
    const get = (u) => fetch(u).then((r) => (r.ok ? r.json() : null)).catch(() => null);
    this.loading = Promise.all([get('data/airports.json'), get('data/runways.json')]).then(([a, r]) => {
      if (!a?.rows) { console.warn('airports: data/airports.json missing'); return; }
      const ci = (d, k) => d.cols.indexOf(k);
      const I = ['ident', 'iata', 'name', 'type', 'lat', 'lon', 'elev_ft'].map((k) => ci(a, k));
      const list = [];
      for (const x of a.rows) {
        const o = { id: x[I[0]], iata: x[I[1]], name: x[I[2]], t: x[I[3]], lat: x[I[4]], lon: x[I[5]], elev: x[I[6]], rw: [] };
        if (typeof o.lat !== 'number' || typeof o.lon !== 'number' || !MINZ[o.t]) continue;
        list.push(o);
        this.byId.set(o.id, o);
      }
      if (r?.rows) {
        const J = ['apt', 'le', 'he', 'lat1', 'lon1', 'lat2', 'lon2', 'len_ft', 'width_ft', 'surface', 'flags'].map((k) => ci(r, k));
        for (const x of r.rows) {
          const ap = this.byId.get(x[J[0]]);
          if (!ap) continue;
          ap.rw.push({ le: x[J[1]], he: x[J[2]], a: [x[J[3]], x[J[4]]], b: [x[J[5]], x[J[6]]], len: x[J[7]], wid: x[J[8]], sfc: x[J[9]] || '', fl: x[J[10]] | 0 });
        }
      }
      // draw order: small first so large airports end on top
      const rank = { H: 0, W: 1, S: 2, M: 3, L: 4 };
      list.sort((p, q) => rank[p.t] - rank[q.t]);
      this.apts = list;
      this.layer.redraw();
    });
    return this.loading;
  }

  draw(ctx, project, w, h, o) {
    const hits = [];
    this.hits = hits;
    if (!this.apts) return;
    const z = this.map.getZoom();
    const p = pal();
    const b = this.map.getBounds().pad(0.2);
    const s = b.getSouth(), n = b.getNorth(), we = b.getWest(), e = b.getEast();
    const mpp = 40075016.686 * Math.cos(this.map.getCenter().lat * RAD) / (256 * Math.pow(2, z)); // metres per px
    ctx.lineCap = 'butt';
    ctx.font = FONT;
    ctx.textBaseline = 'middle';
    const vis = [];
    for (const a of this.apts) {
      if (z < MINZ[a.t] || a.lat < s || a.lat > n) continue;
      if (we <= e ? (a.lon < we || a.lon > e) : (a.lon < we && a.lon > e)) continue;
      const pt = project(a.lat, a.lon);
      if (pt.x < -60 || pt.y < -60 || pt.x > w + 60 || pt.y > h + 60) continue;
      vis.push([a, pt]);
    }
    // runways
    const rwz = (t) => (t === 'L' || t === 'M' ? 9 : 10.5);
    for (const [a] of vis) {
      if (!a.rw.length || z < rwz(a.t)) continue;
      for (const r of a.rw) {
        const p1 = project(r.a[0], r.a[1]), p2 = project(r.b[0], r.b[1]);
        const px = Math.max(2, Math.min(14, ((r.wid || 100) * 0.3048) / mpp));
        ctx.lineWidth = px + 2;
        ctx.strokeStyle = p.halo;
        ctx.setLineDash([]);
        ctx.beginPath(); ctx.moveTo(p1.x, p1.y); ctx.lineTo(p2.x, p2.y); ctx.stroke();
        ctx.lineWidth = px;
        ctx.strokeStyle = HARD.has(r.sfc) ? p.rwy : p.rwySoft;
        if (r.sfc === 'WATER') ctx.setLineDash([4, 4]);
        ctx.beginPath(); ctx.moveTo(p1.x, p1.y); ctx.lineTo(p2.x, p2.y); ctx.stroke();
        ctx.setLineDash([]);
      }
    }
    // glyphs
    for (const [a, pt] of vis) {
      const showRw = a.rw.length && z >= rwz(a.t);
      this.glyph(ctx, a, pt, p, showRw);
      hits.push([a.id, pt.x + o.x, pt.y + o.y]);
    }
    // runway end idents
    if (z >= 12.5) {
      ctx.textAlign = 'center';
      for (const [a] of vis) {
        for (const r of a.rw) {
          const p1 = project(r.a[0], r.a[1]), p2 = project(r.b[0], r.b[1]);
          const dx = p2.x - p1.x, dy = p2.y - p1.y, L2 = Math.hypot(dx, dy) || 1;
          const ux = dx / L2, uy = dy / L2;
          this.text(ctx, r.le, p1.x - ux * 12, p1.y - uy * 12, p.aptLabel, p.halo);
          if (r.he) this.text(ctx, r.he, p2.x + ux * 12, p2.y + uy * 12, p.aptLabel, p.halo);
        }
      }
      ctx.textAlign = 'left';
    }
    // labels (big airports win the declutter cells)
    const occ = new Set();
    for (let i = vis.length - 1; i >= 0; i--) {
      const [a, pt] = vis[i];
      if (z < LBLZ[a.t]) continue;
      const key = ((pt.x / 70) | 0) * 4096 + ((pt.y / 22) | 0);
      if (occ.has(key)) continue;
      occ.add(key);
      // non-ICAO idents (e.g. "SE-0071") say little; use a short name instead
      const icao = /^[A-Z]{4}$/.test(a.id);
      const id = icao ? a.id + (a.iata && z >= 9 ? ' ' + a.iata : '') : (z >= 11 ? a.id : a.name.length > 18 ? a.name.slice(0, 17) + '…' : a.name);
      const x = pt.x + (a.t === 'L' ? 9 : 7);
      this.text(ctx, id, x, pt.y - (z >= 11 ? 5 : 0), a.t === 'L' || a.t === 'M' ? p.aptLabel : p.aptDim, p.halo);
      if (z >= 11) this.text(ctx, a.name, x, pt.y + 6, p.aptDim, p.halo);
    }
  }

  text(ctx, t, x, y, col, halo) {
    ctx.lineWidth = 3; ctx.strokeStyle = halo; ctx.strokeText(t, x, y);
    ctx.fillStyle = col; ctx.fillText(t, x, y);
  }

  glyph(ctx, a, pt, p, small) {
    const { x, y } = pt;
    const col = a.t === 'L' || a.t === 'M' ? p.apt : p.aptDim;
    ctx.lineWidth = 1.5;
    ctx.strokeStyle = col;
    ctx.fillStyle = p.halo;
    ctx.beginPath();
    if (a.t === 'H') {
      ctx.arc(x, y, 4.5, 0, 2 * Math.PI); ctx.fill(); ctx.stroke();
      ctx.beginPath();
      ctx.moveTo(x - 2, y - 2.5); ctx.lineTo(x - 2, y + 2.5); ctx.moveTo(x + 2, y - 2.5); ctx.lineTo(x + 2, y + 2.5);
      ctx.moveTo(x - 2, y); ctx.lineTo(x + 2, y);
      ctx.lineWidth = 1; ctx.stroke();
      return;
    }
    const r = small ? 2.5 : a.t === 'L' ? 5 : a.t === 'M' ? 4 : 3;
    ctx.arc(x, y, r, 0, 2 * Math.PI);
    ctx.fill(); ctx.stroke();
    if (a.t === 'L' && !small) { // classic tick marks
      ctx.beginPath();
      for (const [dx, dy] of [[0, -1], [1, 0], [0, 1], [-1, 0]]) { ctx.moveTo(x + dx * r, y + dy * r); ctx.lineTo(x + dx * (r + 3), y + dy * (r + 3)); }
      ctx.stroke();
    } else if (a.t === 'M' && !small) {
      ctx.beginPath(); ctx.arc(x, y, 1.2, 0, 2 * Math.PI); ctx.fillStyle = col; ctx.fill();
    } else if (a.t === 'W') {
      ctx.beginPath(); ctx.moveTo(x - r - 2, y + r + 2.5); ctx.lineTo(x + r + 2, y + r + 2.5); ctx.lineWidth = 1; ctx.stroke();
    }
  }

  hitTest(lp) { return this.on ? nearest(this.hits, lp, 9) : null; }

  // ---------- card ----------
  openCard(id) {
    const a = this.byId.get(id);
    if (!a) return;
    this.cardApt = a;
    this.renderCard();
  }

  closeCard() { this.cardApt = null; this.card.hidden = true; }

  renderCard() {
    const a = this.cardApt;
    if (!a) return;
    const met = prefs.get('units') === 'met';
    const elev = a.elev == null ? '—' : met ? Math.round(a.elev * 0.3048) + ' m' : a.elev + ' ft';
    const len = (ft) => (ft == null ? '—' : met ? Math.round(ft * 0.3048) + ' m' : ft + ' ft');
    const rws = a.rw.map((r) => `<tr><td>${esc(r.le)}${r.he ? '/' + esc(r.he) : ''}</td><td class="r">${len(r.len)}</td><td class="r">${r.wid == null ? '—' : met ? Math.round(r.wid * 0.3048) + ' m' : r.wid + ' ft'}</td><td>${esc(r.sfc || '—')}</td><td>${r.fl & 1 ? 'LIT' : ''}${r.fl & 2 ? ' ~' : ''}</td></tr>`).join('');
    this.card.innerHTML = `
      <div class="dt-h">${icon(a.t === 'H' ? 'cross' : 'airplane')}<span class="cs">${esc(a.id)}</span>${a.iata ? `<span class="hx">${esc(a.iata)}</span>` : ''}<span class="sp"></span><button class="ib sm" data-act="close" data-tip="Close (Esc)">${icon('cross')}</button></div>
      <div class="ac-name">${esc(a.name)}</div>
      <div class="dt-g"><div class="w2"><span class="k">TYPE</span><span class="v">${TYPE_TXT[a.t]}</span></div><div class="w2"><span class="k">ELEV</span><span class="v">${elev}</span></div><div class="w4"><span class="k">POSITION</span><span class="v">${a.lat.toFixed(4)} ${a.lon.toFixed(4)}</span></div></div>
      ${rws ? `<table class="ac-rw"><thead><tr><th>RWY</th><th class="r">LEN</th><th class="r">WID</th><th>SFC</th><th></th></tr></thead><tbody>${rws}</tbody></table>` : '<div class="mut ac-none">No runway data</div>'}
      ${a.rw.some((r) => r.fl & 2) ? '<div class="mut ac-none">~ approximate runway position</div>' : ''}`;
    this.card.hidden = false;
    this.placeCard();
  }

  placeCard() {
    const a = this.cardApt;
    if (!a || this.card.hidden) return;
    const pt = this.map.latLngToContainerPoint([a.lat, a.lon]);
    const sz = this.map.getSize();
    const cw = this.card.offsetWidth, ch = this.card.offsetHeight;
    let x = pt.x + 14, y = pt.y - ch / 2;
    if (x + cw > sz.x - 6) x = pt.x - cw - 14;
    x = Math.max(6, x);
    y = Math.max(6, Math.min(y, sz.y - ch - 6));
    this.card.style.transform = `translate(${Math.round(x)}px, ${Math.round(y)}px)`;
  }
}
