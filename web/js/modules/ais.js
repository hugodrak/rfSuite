// AIS module: vessel layer on the shared map (canvas), trails, sortable
// vessel table, detail card and an RX panel. Mirrors the ADS-B module and
// reuses the shared table/card/trail helpers. All vessel fields are
// optional; missing values render as "—".
/* global L */
import { api } from '../api.js';
import { prefs } from '../prefs.js';
import { pal } from '../theme.js';
import { icon, AIRPLANE_PATH } from '../icons.js';
import { CanvasOverlay, destPoint } from '../map.js';
import * as U from '../units.js';
import { Link, LiveTable, DetailCard, strokeTrail, selBrackets, label2, nearest, country, FONT } from './common.js';
import { RXView } from './rx.js';

const RAD = Math.PI / 180;
const STALE_S = 360;     // class A anchored reports every 3 min, B every 3 min when slow
const VEC_H = 0.1;       // speed vector: distance covered in 6 minutes
const NAV_STATIC = new Set([1, 5, 6]); // at anchor, moored, aground
const PLANE = new Path2D(AIRPLANE_PATH);
const EMERG_KIND = { sart: 'SART', mob: 'MOB', epirb: 'EPIRB' }; // distress beacons
const emergency = (v) => EMERG_KIND[v.kind] || null;

// Category styling. Dark: hue per category. Red: shade + shape style, since
// every colour must be pure red there.
export const CATS = {
  cargo: { lbl: 'CARGO', dark: '#4cc16a', red: [205, 'fill'] },
  tanker: { lbl: 'TANKER', dark: '#e2554f', red: [255, 'bar'] },
  passenger: { lbl: 'PASSENGER', dark: '#4a9ff5', red: [255, 'outline'] },
  hsc: { lbl: 'HSC', dark: '#f2d43a', red: [230, 'dot'] },
  fishing: { lbl: 'FISHING', dark: '#f08c3a', red: [150, 'dot'] },
  tug: { lbl: 'TUG/SPECIAL', dark: '#3cc8c8', red: [170, 'bar'] },
  pleasure: { lbl: 'PLEASURE', dark: '#c77dff', red: [140, 'outline'] },
  other: { lbl: 'OTHER', dark: '#9aa7ad', red: [110, 'fill'] },
  base: { lbl: 'BASE STN', dark: '#d6e2e7', red: [200, 'fill'] },
  aton: { lbl: 'AtoN', dark: '#ff7ad9', red: [200, 'fill'] },
  sar: { lbl: 'SAR AIRCRAFT', dark: '#ffffff', red: [255, 'fill'] },
};
const SHORT = { cargo: 'CARGO', tanker: 'TANKER', passenger: 'PASS', hsc: 'HSC', fishing: 'FISH', tug: 'TUG', pleasure: 'PLEAS', other: '', base: 'BASE', aton: 'ATON', sar: 'SAR' };

export function category(v) {
  if (v.class === 'base') return 'base';
  if (v.class === 'aton' || v.kind === 'aton') return 'aton';
  if (v.class === 'sar' || v.kind === 'sar') return 'sar';
  if (v.kind === 'coast') return 'base';
  const t = v.shiptype | 0;
  if (t === 30) return 'fishing';
  if (t === 31 || t === 32 || t === 52 || t === 33 || t === 34 || t === 35 || (t >= 50 && t <= 59)) return 'tug';
  if (t === 36 || t === 37) return 'pleasure';
  if (t >= 40 && t <= 49) return 'hsc';
  if (t >= 60 && t <= 69) return 'passenger';
  if (t >= 70 && t <= 79) return 'cargo';
  if (t >= 80 && t <= 89) return 'tanker';
  return 'other';
}
const catColor = (cat, theme) => (theme === 'red' ? `rgb(${CATS[cat].red[0]},0,0)` : CATS[cat].dark);
const valid = (a) => a != null && isFinite(a) && a >= 0 && a < 360;
const isStatic = (v) => NAV_STATIC.has(v.nav_status) || (v.sog != null && v.sog < 0.3);
const vName = (v) => (v.name || '').trim();

// hull outline, bow toward -y, ~16 px long
function hull(ctx, s) {
  ctx.beginPath();
  ctx.moveTo(0, -9 * s); ctx.lineTo(4 * s, -3 * s); ctx.lineTo(4 * s, 7 * s); ctx.lineTo(-4 * s, 7 * s); ctx.lineTo(-4 * s, -3 * s); ctx.closePath();
}

// draw one glyph at the origin (already translated). Returns nothing.
function glyph(ctx, v, cat, p, theme) {
  const col = catColor(cat, theme);
  const style = theme === 'red' ? CATS[cat].red[1] : 'fill';
  ctx.lineJoin = 'round';
  if (cat === 'base') {
    ctx.beginPath(); ctx.rect(-4.5, -4.5, 9, 9);
    ctx.lineWidth = 3; ctx.strokeStyle = p.halo; ctx.stroke();
    ctx.lineWidth = 1.5; ctx.strokeStyle = col; ctx.stroke();
    ctx.beginPath(); ctx.moveTo(-4.5, -4.5); ctx.lineTo(4.5, 4.5); ctx.moveTo(4.5, -4.5); ctx.lineTo(-4.5, 4.5); ctx.stroke();
    return;
  }
  if (cat === 'sar') {
    const rot = valid(v.cog) ? v.cog : 0;
    ctx.rotate((rot - 45) * RAD);
    ctx.scale(0.9, 0.9);
    ctx.translate(-8, -8);
    ctx.lineWidth = 2.2; ctx.strokeStyle = p.halo; ctx.stroke(PLANE);
    ctx.fillStyle = col; ctx.fill(PLANE);
    return;
  }
  if (cat === 'aton') {
    ctx.beginPath(); ctx.moveTo(0, -6); ctx.lineTo(6, 0); ctx.lineTo(0, 6); ctx.lineTo(-6, 0); ctx.closePath();
    ctx.lineWidth = 3; ctx.strokeStyle = p.halo; ctx.stroke();
    ctx.lineWidth = 1.5; ctx.strokeStyle = col;
    if (v.virtual) ctx.setLineDash([2, 2]);
    ctx.stroke();
    ctx.setLineDash([]);
    ctx.beginPath(); ctx.moveTo(0, -2.5); ctx.lineTo(0, 2.5); ctx.moveTo(-2.5, 0); ctx.lineTo(2.5, 0); ctx.stroke();
    return;
  }
  const rot = valid(v.hdg) ? v.hdg : (!isStatic(v) && valid(v.cog) ? v.cog : null);
  const s = v.class === 'B' ? 0.75 : 1;
  if (rot == null) {
    ctx.beginPath(); ctx.arc(0, 0, 4 * s, 0, 2 * Math.PI);
  } else {
    ctx.rotate(rot * RAD);
    hull(ctx, s);
  }
  ctx.lineWidth = 2.2; ctx.strokeStyle = p.halo; ctx.stroke();
  if (style === 'outline') {
    ctx.fillStyle = p.halo; ctx.fill();
    ctx.lineWidth = 1.6; ctx.strokeStyle = col; ctx.stroke();
  } else {
    ctx.fillStyle = col; ctx.fill();
    if (style === 'bar') {
      ctx.beginPath(); ctx.moveTo(-4 * s, 1.5 * s); ctx.lineTo(4 * s, 1.5 * s);
      ctx.lineWidth = 1.6; ctx.strokeStyle = p.halo; ctx.stroke();
    } else if (style === 'dot') {
      ctx.beginPath(); ctx.arc(0, 1.5 * s, 1.4 * s, 0, 2 * Math.PI); ctx.fillStyle = p.halo; ctx.fill();
    }
  }
}

function fmtSog(kn) {
  if (kn == null) return '';
  return prefs.get('units') === 'met' ? (kn * 1.852).toFixed(1) : kn.toFixed(1);
}
const sogUnit = () => U.unitLabel.sog();
function fmtEta(e) {
  if (!e) return '';
  if (typeof e === 'string') return e.replace('T', ' ').replace(/:00Z?$/, '').replace(/Z$/, '');
  if (typeof e === 'object' && e.month) {
    const z = (n) => String(n ?? 0).padStart(2, '0');
    return `${z(e.month)}-${z(e.day)} ${z(e.hour)}:${z(e.minute)}`;
  }
  return String(e);
}

export class AIS {
  constructor({ rfmap, root, onSnapshot, onLink, getModules }) {
    this.id = 'ais';
    this.noun = 'vessels';
    this.icon = 'ship';
    this.rfmap = rfmap;
    this.map = rfmap.map;
    this.root = root;
    this.onSnapshot = onSnapshot || (() => {});
    this.vs = new Map();
    this.sel = null;
    this.selTrail = null;
    this.trails = null;
    this.hits = [];
    this.q = '';
    this.dirty = true;
    this.visible = false;
    this.dim = false;
    this.started = false;
    this.link = new Link('api/ais/stream', (s) => this.ingest(s), onLink, 'ais');

    this.trailLayer = new CanvasOverlay((ctx, pr) => this.drawTrails(ctx, pr), { pane: 'trails' });
    this.layer = new CanvasOverlay((ctx, pr, w, h, o) => this.draw(ctx, pr, w, h, o), { pane: 'vsl', padding: 0.1 });

    this.buildPanel(getModules);
    prefs.on('theme', () => { this.trailLayer.redraw(); this.dirty = true; this.renderDetail(); this.drawLegend(); });
    prefs.on('labels', () => { this.dirty = true; });
    prefs.on('units', () => { this.renderDetail(); this.dirty = true; });
    prefs.on('trails', (on) => { if (on) this.fetchTrails(); else { this.trails = null; this.trailLayer.redraw(); } });
    setInterval(() => { if (prefs.get('trails') && this.visible && this.started) this.fetchTrails(); }, 10000);
    setInterval(() => { if (this.sel) this.fetchSelTrail(); }, 15000);
    requestAnimationFrame((t) => this.frame(t));
  }

  // ---------- module interface ----------
  connect() { this.started = true; this.link.connect(); this.rx.enable(true); if (prefs.get('trails')) this.fetchTrails(); }
  disconnect() { this.started = false; this.link.close(); this.rx.enable(false); }
  counts() { let pos = 0; for (const v of this.vs.values()) if (v.lat != null) pos++; return { n: this.vs.size, pos }; }
  setVisible(on, dim) {
    this.dim = !!dim;
    if (on !== this.visible) {
      this.visible = on;
      for (const l of [this.trailLayer, this.layer]) { if (on) l.addTo(this.map); else l.remove(); }
      if (on && prefs.get('trails') && this.started) this.fetchTrails();
    }
    this.dirty = true;
    if (on) this.trailLayer.redraw();
  }
  focusSearch() { this.qEl.focus(); }
  hitTest(lp) { return this.visible ? nearest(this.hits, lp) : null; }
  showPanel() { this.drawLegend(); }

  // ---------- panel ----------
  buildPanel(getModules) {
    const r = this.root;
    r.innerHTML = `
      <div class="ptabs">
        <button class="ptab on" data-view="list">${icon('ship')}VESSELS <span class="mut" data-r="count">0</span></button>
        <button class="ptab" data-view="rx">${icon('pulse')}RX</button>
      </div>
      <div class="pview" data-view="list">
        <div class="ph">
          <label class="search">${icon('search')}<input data-r="q" type="search" placeholder="name mmsi call dest type  ( / )" autocomplete="off" spellcheck="false"></label>
          <button class="ib" data-r="moving" data-tip="Only moving vessels (hide anchored/moored, base stations, AtoN)">${icon('filter')}</button>
          <button class="ib" data-r="legend" data-tip="Symbol legend">${icon('info-sign')}</button>
        </div>
        <section class="detail" data-r="detail" hidden></section>
        <div class="tw"><table class="vtable"><tbody></tbody></table><div class="empty" data-r="empty">No vessels</div></div>
        <div class="legend" data-r="legendbox" hidden></div>
      </div>
      <div class="pview" data-view="rx" hidden></div>`;
    const $ = (k) => r.querySelector(`[data-r="${k}"]`);
    this.qEl = $('q');
    this.legendEl = $('legendbox');
    this.table = new LiveTable({
      table: r.querySelector('table'),
      empty: $('empty'),
      count: $('count'),
      noun: 'vessels',
      key: (v) => String(v.mmsi),
      sortPref: 'aisSort',
      descKeys: ['sog', 'msgs', 'length'],
      cols: [
        { k: 'name', label: 'NAME', w: '24%', get: (v) => vName(v) },
        { k: 'mmsi', label: 'MMSI', w: '18%', cls: 'dim', get: (v) => String(v.mmsi ?? '') },
        { k: 'cat', label: 'TYPE', w: '13%', cls: 'ty', get: (v) => SHORT[v._cat] || '' },
        { k: 'sog', label: 'SOG', unit: 'sog', w: '11%', cls: 'r', get: (v) => fmtSog(v.sog) },
        { k: 'cog', label: 'COG', w: '8%', cls: 'r', get: (v) => (valid(v.cog) ? String(Math.round(v.cog)) : '') },
        { k: 'dist', label: 'DIST', unit: 'dist', w: '11%', cls: 'r', get: (v) => U.dist(v.dist) },
        { k: 'cc', label: 'CC', w: '6%', get: (v) => v.cc || '' },
        { k: 'seen', label: 'SEEN', w: '9%', cls: 'r', get: (v) => U.seen(v.seen) },
      ],
      sortVal: (v, k) => (k === 'name' ? vName(v) || null : k === 'cat' ? v._cat : v[k]),
      match: (v) => this.match(v),
      rowClass: (v) => [v.lat == null ? 'nopos' : '', v.seen_pos > STALE_S ? 'stale' : '', emergency(v) ? 'emerg' : ''].filter(Boolean).join(' '),
      onPick: (id) => this.select(id, { pan: true }),
    });
    this.qEl.addEventListener('input', () => { this.q = this.qEl.value.trim().toLowerCase(); this.table.render(this.vs, true); });
    this.qEl.addEventListener('keydown', (e) => { if (e.key === 'Escape') { this.qEl.value = ''; this.q = ''; this.table.render(this.vs, true); this.qEl.blur(); e.stopPropagation(); } });
    const mv = $('moving');
    const syncMv = () => mv.classList.toggle('on', !!prefs.get('aisMoving'));
    mv.addEventListener('click', () => prefs.toggle('aisMoving'));
    prefs.on('aisMoving', () => { syncMv(); this.table.render(this.vs, true); });
    syncMv();
    const lg = $('legend');
    const syncLg = () => { lg.classList.toggle('on', !!prefs.get('aisLegend')); this.legendEl.hidden = !prefs.get('aisLegend'); this.drawLegend(); };
    lg.addEventListener('click', () => prefs.toggle('aisLegend'));
    prefs.on('aisLegend', syncLg);
    syncLg();
    this.card = new DetailCard($('detail'), (act) => {
      if (act === 'close') this.select(null);
      if (act === 'center') { const v = this.vs.get(this.sel); if (v?.lat != null) this.map.setView([v.lat, v.lon], Math.max(this.map.getZoom(), 11)); }
    });
    this.rx = new RXView(r.querySelector('.pview[data-view="rx"]'), {
      mod: 'ais', name: 'AIS', lazy: true, nmeaUrl: 'api/ais/nmea?n=50', histUrl: 'api/ais/stats/history', objIcon: 'ship', objLabel: 'VESSELS', objKey: 'vessels', getModules,
    });
  }

  drawLegend() {
    const el = this.legendEl;
    if (!el || el.hidden) return;
    const theme = prefs.get('theme') === 'red' ? 'red' : 'dark';
    if (!el.firstChild) {
      el.innerHTML = Object.keys(CATS).map((c) => `<span><canvas data-cat="${c}" width="18" height="18"></canvas>${CATS[c].lbl}</span>`).join('')
        + '<span class="mut">small = class B · circle = no heading · line = 6 min vector</span>';
    }
    const p = pal(), dpr = window.devicePixelRatio || 1;
    for (const cv of el.querySelectorAll('canvas')) {
      cv.width = 18 * dpr; cv.height = 18 * dpr;
      const ctx = cv.getContext('2d');
      ctx.setTransform(dpr, 0, 0, dpr, 9 * dpr, 9 * dpr);
      glyph(ctx, { hdg: 45, class: 'A' }, cv.dataset.cat, p, theme);
    }
  }

  // ---------- data ----------
  ingest(s) {
    const seen = new Set();
    for (const v of s.vessels || []) {
      if (v.mmsi == null) continue;
      const id = String(v.mmsi);
      v._cat = category(v);
      this.vs.set(id, v);
      seen.add(id);
    }
    for (const id of this.vs.keys()) if (!seen.has(id)) this.vs.delete(id);
    this.snap = s;
    const sel = this.sel && this.vs.get(this.sel);
    if (sel && sel.lat != null && this.selTrail) {
      const last = this.selTrail[this.selTrail.length - 1];
      if (!last || last[0] !== sel.lat || last[1] !== sel.lon) { this.selTrail.push([sel.lat, sel.lon]); this.trailLayer.redraw(); }
    }
    this.dirty = true;
    this.table.render(this.vs);
    this.renderDetail();
    this.rx.update(s, this.vs.size);
    this.onSnapshot(s);
  }

  async fetchTrails() {
    try { this.trails = await api.get('api/ais/trails'); this.trailLayer.redraw(); } catch { /* not available */ }
  }

  async fetchSelTrail() {
    const id = this.sel;
    if (!id) return;
    try {
      const t = await api.get('api/ais/trail/' + encodeURIComponent(id));
      if (this.sel === id) { this.selTrail = Array.isArray(t) ? t : []; this.trailLayer.redraw(); }
    } catch { /* ignore */ }
  }

  // ---------- rendering ----------
  frame(t) {
    requestAnimationFrame((x) => this.frame(x));
    if (!this.visible) return;
    if (this.dirty || (this.hasEmerg && t - (this.lastFrame || 0) > 200)) { this.dirty = false; this.lastFrame = t; this.layer.redraw(); }
  }

  draw(ctx, project, w, h, o) {
    const p = pal();
    const theme = prefs.get('theme') === 'red' ? 'red' : 'dark';
    const labels = prefs.get('labels') && !this.dim;
    const z = this.map.getZoom();
    const hits = [];
    const occ = new Set();
    let selItem = null;
    let hasEmerg = false;
    const blink = Math.floor(performance.now() / 400) % 2 === 0;
    ctx.font = FONT;
    ctx.textBaseline = 'middle';
    const base = this.dim ? 0.55 : 1;
    const items = [];
    for (const v of this.vs.values()) {
      if (v.lat == null || v.lon == null) continue;
      const pt = project(v.lat, v.lon);
      if (pt.x < -60 || pt.y < -60 || pt.x > w + 60 || pt.y > h + 60) continue;
      hits.push([String(v.mmsi), pt.x + o.x, pt.y + o.y]);
      if (String(v.mmsi) === this.sel) selItem = [v, pt]; else items.push([v, pt]);
    }
    // distress beacons last (on top), always labelled
    items.sort((a, b) => (emergency(a[0]) ? 1 : 0) - (emergency(b[0]) ? 1 : 0));
    // vectors first so glyphs sit on top
    ctx.lineWidth = 1.2;
    for (const [v, pt] of selItem ? [...items, selItem] : items) {
      if (v._cat === 'base' || v._cat === 'aton' || v._cat === 'sar' || isStatic(v) || !(v.sog >= 0.5) || !valid(v.cog)) continue;
      const e = destPoint(v.lat, v.lon, v.cog, v.sog * VEC_H);
      const q = project(e[0], e[1]);
      ctx.globalAlpha = (v.seen_pos > STALE_S ? 0.3 : 0.8) * base;
      ctx.strokeStyle = catColor(v._cat, theme);
      ctx.beginPath(); ctx.moveTo(pt.x, pt.y); ctx.lineTo(q.x, q.y); ctx.stroke();
    }
    const one = (v, pt, selected) => {
      const em = emergency(v);
      ctx.globalAlpha = selected || em ? 1 : (v.seen_pos > STALE_S ? 0.35 : 1) * base;
      ctx.save();
      ctx.translate(pt.x, pt.y);
      glyph(ctx, v, v._cat, p, theme);
      ctx.restore();
      if (em) {
        hasEmerg = true;
        if (blink) { ctx.beginPath(); ctx.arc(pt.x, pt.y, 14, 0, 2 * Math.PI); ctx.lineWidth = 2; ctx.strokeStyle = p.emerg; ctx.stroke(); }
      }
      if (selected) selBrackets(ctx, pt.x, pt.y, 13, p.sel);
      let show = selected || !!em;
      if (!show && labels && (z >= 8 || v._cat !== 'aton')) {
        const key = ((pt.x / 70) | 0) * 4096 + ((pt.y / 26) | 0);
        if (!occ.has(key)) { occ.add(key); show = true; }
      }
      if (show) {
        const l1 = (em ? em + ' ' : '') + (vName(v) || String(v.mmsi));
        const l2 = v._cat === 'base' || v._cat === 'aton' ? '' : v._cat === 'sar' && v.alt != null ? U.alt(Math.round(v.alt / 0.3048)) + U.unitLabel.alt() : isStatic(v) ? (v.nav_status === 1 ? 'ANCHORED' : v.nav_status === 5 ? 'MOORED' : '') : v.sog != null ? fmtSog(v.sog) + sogUnit() : '';
        label2(ctx, pt.x + 12, pt.y, l1, em ? p.emerg : selected ? p.sel : p.label, l2, catColor(v._cat, theme), p.halo);
      }
    };
    for (const [v, pt] of items) one(v, pt, false);
    if (selItem) one(selItem[0], selItem[1], true);
    ctx.globalAlpha = 1;
    this.hits = hits;
    this.hasEmerg = hasEmerg;
  }

  drawTrails(ctx, project) {
    ctx.lineJoin = 'round';
    ctx.lineCap = 'round';
    const theme = prefs.get('theme') === 'red' ? 'red' : 'dark';
    if (prefs.get('trails') && this.trails) {
      ctx.globalAlpha = this.dim ? 0.3 : 0.5;
      for (const id in this.trails) {
        if (id === this.sel) continue;
        const v = this.vs.get(id);
        strokeTrail(ctx, project, this.trails[id], 1, catColor(v ? v._cat : 'other', theme), 0.5);
      }
    }
    if (this.sel && this.selTrail) {
      const v = this.vs.get(this.sel);
      ctx.globalAlpha = 1;
      strokeTrail(ctx, project, this.selTrail, 2, catColor(v ? v._cat : 'other', theme), 0.5);
    }
    ctx.globalAlpha = 1;
  }

  // ---------- selection ----------
  select(id, { pan = false, scroll = false } = {}) {
    id = id == null ? null : String(id);
    if (id === this.sel) { if (pan) this.panTo(id); return; }
    this.sel = id;
    this.table.setSel(id);
    this.selTrail = null;
    this.trailLayer.redraw();
    this.dirty = true;
    if (id) {
      if (scroll) this.table.scrollTo(id);
      this.fetchSelTrail();
      if (pan) this.panTo(id);
    }
    this.renderDetail();
  }

  panTo(id) {
    const v = this.vs.get(id);
    if (v?.lat == null) return;
    const ll = L.latLng(v.lat, v.lon);
    if (!this.map.getBounds().pad(-0.1).contains(ll)) this.map.panTo(ll);
  }

  fitAll() {
    const pts = [];
    for (const v of this.vs.values()) if (v.lat != null && v.seen_pos < 1800) pts.push([v.lat, v.lon]);
    if (pts.length === 1) this.map.setView(pts[0], 11);
    else if (pts.length) this.map.fitBounds(pts, { padding: [40, 40], maxZoom: 12 });
  }

  match(v) {
    if (prefs.get('aisMoving') && !emergency(v) && (v._cat === 'base' || v._cat === 'aton' || isStatic(v))) return false;
    const q = this.q;
    if (!q) return true;
    if (q === 'emerg' || q === 'sart') return !!emergency(v);
    if (CATS[q] || Object.values(SHORT).some((s) => s && s.toLowerCase() === q)) {
      return v._cat === q || (SHORT[v._cat] || '').toLowerCase() === q;
    }
    return [v.name, v.mmsi, v.callsign, v.imo, v.dest, v.shiptype_text, v.aid_type_text, v.cc, v.nav_status_text].some((x) => x != null && String(x).toLowerCase().includes(q));
  }

  // ---------- detail card ----------
  renderDetail() {
    if (!this.sel) { this.card.render(null); return; }
    const v = this.vs.get(this.sel);
    const close = ['close', 'cross', 'Deselect (Esc)'];
    if (!v) { this.card.render({ id: this.sel + ':lost', title: this.sel, sub: 'no longer received', actions: [close] }); return; }
    const ua = U.unitLabel;
    const cat = v._cat;
    const size = v.length || v.beam ? `${v.length ?? '?'} × ${v.beam ?? '?'} m` : '';
    const rot = v.rot == null ? '' : `${v.rot > 0 ? '+' : ''}${Math.round(v.rot)}°/min`;
    const nav = cat === 'base' || cat === 'aton' || cat === 'sar';
    const em = emergency(v);
    const tags = [];
    if (em) tags.push([em, 'e']);
    tags.push([cat === 'base' ? 'BASE STATION' : cat === 'aton' ? 'AID TO NAVIGATION' : CATS[cat].lbl, 'c']);
    if (v.class === 'A' || v.class === 'B') tags.push(['CLASS ' + v.class, '']);
    if (v.virtual) tags.push(['VIRTUAL', '']);
    if (v.off_position) tags.push(['OFF POSITION', 'm']);
    const groups = [{ fields: nav
      ? [['MMSI', v.mmsi], ['COUNTRY', country(v.cc), 'w2'],
        cat === 'sar' ? ['ALT ' + ua.alt(), v.alt != null ? U.alt(Math.round(v.alt / 0.3048)) : ''] : ['TYPE', v.aid_type_text || v.shiptype_text || (cat === 'base' ? 'Base station' : 'AtoN')],
        ...(cat === 'sar' ? [['SOG ' + sogUnit(), fmtSog(v.sog)], ['COG', valid(v.cog) ? Math.round(v.cog) + '°' : '']] : [])]
      : [
        ['MMSI', v.mmsi], ['CALLSIGN', v.callsign], ['IMO', v.imo || ''], ['COUNTRY', country(v.cc)],
        ['TYPE', v.shiptype_text || (v.shiptype != null ? '#' + v.shiptype : ''), 'w2'], ['STATUS', v.nav_status_text, 'w2'],
      ] }];
    if (!nav) {
      groups.push({ fields: [
        ['DESTINATION', v.dest, 'w2'], ['ETA', fmtEta(v.eta)], ['DRAUGHT', v.draught != null ? v.draught.toFixed(1) + ' m' : ''],
        ['SIZE L × B', size, 'w2'],
        ['SOG ' + sogUnit(), fmtSog(v.sog)], ['COG', valid(v.cog) ? Math.round(v.cog) + '°' : ''],
        ['HDG', valid(v.hdg) ? Math.round(v.hdg) + '°' : ''], ['ROT', rot],
      ] });
    }
    groups.push({ cls: 'dt-enr', fields: [
      ['POSITION', v.lat != null ? `${v.lat.toFixed(4)} ${v.lon.toFixed(4)}` : '', 'w2'], ['DIST ' + ua.dist(), U.dist(v.dist)], ['RSSI dBFS', v.rssi != null ? Number(v.rssi).toFixed(1) : ''],
      ['MSGS', v.msgs], ['SEEN', U.seen(v.seen)], ['SEEN POS', v.lat != null ? U.seen(v.seen_pos) : ''], ['CHANNEL', v.channel],
    ] });
    this.card.render({
      id: String(v.mmsi),
      title: vName(v) || String(v.mmsi),
      sub: v.callsign || '',
      tags,
      actions: [['center', 'locate', 'Center map'], close],
      groups,
    });
  }
}

