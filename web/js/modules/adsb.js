// ADS-B module: live aircraft layer (canvas), trails, sortable/filterable
// table and detail card. Updates are applied in place; nothing is rebuilt
// per tick except canvas frames.
/* global L */
import { api } from '../api.js';
import { prefs } from '../prefs.js';
import { pal, altColor } from '../theme.js';
import { AIRPLANE_PATH } from '../icons.js';
import { CanvasOverlay } from '../map.js';
import * as U from '../units.js';
import { Link, LiveTable, DetailCard, strokeTrail, selBrackets, label2, nearest, country, FONT } from './common.js';

const PLANE = new Path2D(AIRPLANE_PATH);
const RAD = Math.PI / 180;
const STALE_S = 30;
const EMERG_SQK = { 7500: 'HIJACK', 7600: 'RADIO FAIL', 7700: 'EMERGENCY' };

export function emergency(a) {
  if (a.emerg && a.emerg !== 'none') return String(a.emerg).toUpperCase();
  return EMERG_SQK[a.sqk] || null;
}
// rssi is dBFS (negative); tolerate legacy 0..1 linear values
export function rssiDb(a) {
  const r = a.rssi;
  if (r == null) return null;
  if (r > 0 && r <= 1) return 10 * Math.log10(r);
  return r;
}

export class ADSB {
  constructor({ rfmap, onSnapshot, onLink }) {
    this.id = 'adsb';
    this.noun = 'aircraft';
    this.icon = 'airplane';
    this.rfmap = rfmap;
    this.map = rfmap.map;
    this.onSnapshot = onSnapshot || (() => {});
    this.ac = new Map();
    this.sel = null;
    this.selTrail = null;
    this.trails = null;
    this.hits = [];
    this.autoFit = !rfmap.hadView;
    this.q = '';
    this.dirty = true;
    this.lastFrame = 0;
    this.visible = true;
    this.dim = false;
    this.link = new Link('api/adsb/stream', (s) => this.ingest(s), onLink, 'adsb');

    this.trailLayer = new CanvasOverlay((ctx, pr) => this.drawTrails(ctx, pr), { pane: 'trails' }).addTo(this.map);
    this.acLayer = new CanvasOverlay((ctx, pr, w, h, o) => this.drawAircraft(ctx, pr, w, h, o), { pane: 'ac', padding: 0.1 }).addTo(this.map);

    this.initTable();
    prefs.on('theme', () => { this.trailLayer.redraw(); this.dirty = true; this.renderDetail(); });
    prefs.on('labels', () => { this.dirty = true; });
    prefs.on('units', () => { this.renderDetail(); this.dirty = true; });
    prefs.on('trails', (on) => { if (on) this.fetchTrails(); else { this.trails = null; this.trailLayer.redraw(); } });
    setInterval(() => { if (prefs.get('trails') && this.visible) this.fetchTrails(); }, 5000);
    setInterval(() => { if (this.sel) this.fetchSelTrail(); }, 10000);
    if (prefs.get('trails')) this.fetchTrails();
    requestAnimationFrame((t) => this.frame(t));
  }

  // ---------- module interface (used by the shell) ----------
  connect() { this.link.connect(); }
  counts() { return { n: this.snap?.stats?.aircraft ?? this.ac.size, pos: this.snap?.stats?.with_pos ?? 0 }; }
  setVisible(on, dim) {
    this.dim = !!dim;
    if (on !== this.visible) {
      this.visible = on;
      for (const l of [this.trailLayer, this.acLayer]) { if (on) l.addTo(this.map); else l.remove(); }
      if (on && prefs.get('trails')) this.fetchTrails();
    }
    this.dirty = true;
    this.trailLayer.redraw();
  }
  focusSearch() { document.getElementById('q').focus(); }
  hitTest(lp) { return this.visible ? nearest(this.hits, lp) : null; }

  // ---------- data ----------
  ingest(s) {
    const now = performance.now();
    const seen = new Set();
    for (const a of s.aircraft || []) {
      a._t = now;
      const prev = this.ac.get(a.hex);
      // blend from the previously displayed position to avoid visible jumps
      if (prev && prev._dlat != null && a.lat != null) {
        const p = this.posRaw(a, now);
        const dlat = prev._dlat - p[0], dlon = prev._dlon - p[1];
        if (Math.abs(dlat) < 0.05 && Math.abs(dlon) < 0.05) { a._olat = dlat; a._olon = dlon; }
      }
      this.ac.set(a.hex, a);
      seen.add(a.hex);
    }
    for (const h of this.ac.keys()) if (!seen.has(h)) this.ac.delete(h);
    this.snap = s;

    const sel = this.sel && this.ac.get(this.sel);
    if (sel && sel.lat != null && this.selTrail) {
      const last = this.selTrail[this.selTrail.length - 1];
      if (!last || last[0] !== sel.lat || last[1] !== sel.lon) {
        this.selTrail.push([sel.lat, sel.lon, sel.alt ?? null]);
        this.trailLayer.redraw();
      }
    }
    if (this.autoFit && this.visible && !this.dim && (s.stats?.with_pos || 0) > 0) { this.autoFit = false; this.fitAll(); }
    this.dirty = true;
    this.table.render(this.ac);
    this.renderDetail();
    this.onSnapshot(s);
  }

  async fetchTrails() {
    try { this.trails = await api.get('api/adsb/trails'); this.trailLayer.redraw(); } catch { /* backend down */ }
  }

  async fetchSelTrail() {
    const hex = this.sel;
    if (!hex) return;
    try {
      const t = await api.get('api/adsb/trail/' + encodeURIComponent(hex));
      if (this.sel === hex) { this.selTrail = Array.isArray(t) ? t : []; this.trailLayer.redraw(); }
    } catch { /* ignore */ }
  }

  // ---------- positions ----------
  posRaw(a, t) {
    if (a.lat == null || a.lon == null) return null;
    if (!prefs.get('dr') || a.gs == null || a.trk == null || a.seen_pos > STALE_S || a.gs < 1) return [a.lat, a.lon];
    const dt = Math.min(a.seen_pos + (t - a._t) / 1000, STALE_S);
    const nm = a.gs * dt / 3600;
    const lat = a.lat + (nm * Math.cos(a.trk * RAD)) / 60;
    const lon = a.lon + (nm * Math.sin(a.trk * RAD)) / (60 * Math.cos(a.lat * RAD));
    return [lat, lon];
  }

  pos(a, t) {
    const p = this.posRaw(a, t);
    if (!p) return null;
    if (a._olat != null) {
      const k = 1 - (t - a._t) / 900;
      if (k > 0) { p[0] += a._olat * k; p[1] += a._olon * k; } else { a._olat = a._olon = null; }
    }
    a._dlat = p[0]; a._dlon = p[1];
    return p;
  }

  // ---------- rendering ----------
  frame(t) {
    requestAnimationFrame((x) => this.frame(x));
    if (!this.visible) return;
    const animate = prefs.get('dr') || this.hasEmerg;
    if (this.dirty || (animate && t - this.lastFrame > 100)) {
      this.dirty = false;
      this.lastFrame = t;
      this.acLayer.redraw();
    }
  }

  drawAircraft(ctx, project, w, h, o) {
    const t = performance.now();
    const p = pal();
    const labels = prefs.get('labels') && !this.dim;
    const blink = Math.floor(t / 400) % 2 === 0;
    const hits = [];
    const late = [];
    let hasEmerg = false;
    const occ = new Set();
    const baseAlpha = this.dim ? 0.55 : 1;
    ctx.font = FONT;
    ctx.textBaseline = 'middle';
    ctx.lineJoin = 'round';

    const one = (a, pt, em) => {
      const stale = a.seen_pos > STALE_S;
      const selected = a.hex === this.sel;
      const col = em ? p.emerg : altColor(a.alt, a.gnd);
      ctx.globalAlpha = (stale && !selected ? 0.35 : 1) * (selected || em ? 1 : baseAlpha);
      ctx.save();
      ctx.translate(pt.x, pt.y);
      if (a.trk != null) {
        const s = a.gnd ? 0.75 : 1.1;
        ctx.rotate((a.trk - 45) * RAD);
        ctx.scale(s, s);
        ctx.translate(-8, -8);
        ctx.lineWidth = 2.2;
        ctx.strokeStyle = p.halo;
        ctx.stroke(PLANE);
        ctx.fillStyle = col;
        ctx.fill(PLANE);
      } else {
        ctx.beginPath();
        ctx.rect(-3.5, -3.5, 7, 7);
        ctx.lineWidth = 2; ctx.strokeStyle = p.halo; ctx.stroke();
        ctx.fillStyle = col; ctx.fill();
      }
      ctx.restore();
      if (a.mil) {
        ctx.beginPath();
        ctx.moveTo(pt.x - 12, pt.y - 15); ctx.lineTo(pt.x - 9, pt.y - 12); ctx.lineTo(pt.x - 12, pt.y - 9); ctx.lineTo(pt.x - 15, pt.y - 12); ctx.closePath();
        ctx.fillStyle = p.mil; ctx.fill();
      }
      if (em && blink) {
        ctx.beginPath(); ctx.arc(pt.x, pt.y, 15, 0, 2 * Math.PI);
        ctx.lineWidth = 2; ctx.strokeStyle = p.emerg; ctx.stroke();
      }
      if (selected) selBrackets(ctx, pt.x, pt.y, 14, p.sel);
      let showLbl = selected || em;
      if (!showLbl && labels) {
        // simple declutter: one label per screen cell
        const key = ((pt.x / 64) | 0) * 4096 + ((pt.y / 26) | 0);
        if (!occ.has(key)) { occ.add(key); showLbl = true; }
      }
      if (showLbl) {
        const l1 = (a.flight || a.hex.toUpperCase()) + (em ? ' ' + (a.sqk || '') + ' ' + em : '');
        const l2 = [U.fl(a.alt, a.gnd), a.gs != null ? U.spd(a.gs) : ''].filter(Boolean).join(' ');
        label2(ctx, pt.x + 13, pt.y, l1, em ? p.emerg : (selected ? p.sel : p.label), l2, col, p.halo);
      }
    };

    for (const a of this.ac.values()) {
      const ll = this.pos(a, t);
      if (!ll) continue;
      const pt = project(ll[0], ll[1]);
      if (pt.x < -40 || pt.y < -40 || pt.x > w + 40 || pt.y > h + 40) continue;
      hits.push([a.hex, pt.x + o.x, pt.y + o.y]);
      const em = emergency(a);
      if (em) hasEmerg = true;
      if (em || a.hex === this.sel) late.push([a, pt, em]); else one(a, pt, null);
    }
    for (const [a, pt, em] of late) one(a, pt, em);
    ctx.globalAlpha = 1;
    this.hits = hits;
    this.hasEmerg = hasEmerg;
  }

  drawTrails(ctx, project) {
    ctx.lineJoin = 'round';
    ctx.lineCap = 'round';
    const col = (q) => altColor(q[2]);
    if (prefs.get('trails') && this.trails) {
      ctx.globalAlpha = this.dim ? 0.3 : 0.5;
      for (const hex in this.trails) if (hex !== this.sel) strokeTrail(ctx, project, this.trails[hex], 1, col);
    }
    if (this.sel && this.selTrail) {
      ctx.globalAlpha = 1;
      strokeTrail(ctx, project, this.selTrail, 2, col);
    }
    ctx.globalAlpha = 1;
  }

  // ---------- selection ----------
  select(hex, { pan = false, scroll = false } = {}) {
    if (hex === this.sel) { if (pan) this.panTo(hex); return; }
    this.sel = hex || null;
    this.table.setSel(this.sel);
    this.selTrail = null;
    this.trailLayer.redraw();
    this.dirty = true;
    if (this.sel) {
      if (scroll) this.table.scrollTo(this.sel);
      this.fetchSelTrail();
      if (pan) this.panTo(hex);
    }
    this.renderDetail();
  }

  panTo(hex) {
    const a = this.ac.get(hex);
    if (a?.lat == null) return;
    const ll = L.latLng(a.lat, a.lon);
    if (!this.map.getBounds().pad(-0.1).contains(ll)) this.map.panTo(ll);
  }

  fitAll() {
    const pts = [];
    for (const a of this.ac.values()) if (a.lat != null && a.seen_pos < 120) pts.push([a.lat, a.lon]);
    if (pts.length === 1) this.map.setView(pts[0], 9);
    else if (pts.length) this.map.fitBounds(pts, { padding: [40, 40], maxZoom: 10 });
  }

  // ---------- table ----------
  initTable() {
    const table = document.getElementById('actable');
    this.table = new LiveTable({
      table,
      empty: document.getElementById('empty'),
      count: document.getElementById('ac-count'),
      noun: 'aircraft',
      key: (a) => a.hex,
      sortPref: 'sort',
      descKeys: ['alt', 'gs', 'rssi', 'msgs'],
      cols: [
        { k: 'flight', label: 'CALL', w: '16%', get: (a) => a.flight || '' },
        { k: 'hex', label: 'HEX', w: '12%', cls: 'up dim', get: (a) => a.hex },
        { k: 'type', label: 'TYPE', w: '10%', cls: 'ty', get: (a) => a.type || '' },
        { k: 'alt', label: 'ALT', unit: 'alt', w: '13%', cls: 'r', get: (a) => U.alt(a.alt, a.gnd) },
        { k: 'gs', label: 'GS', unit: 'spd', w: '10%', cls: 'r', get: (a) => U.spd(a.gs) },
        { k: 'dist', label: 'DIST', unit: 'dist', w: '11%', cls: 'r', get: (a) => U.dist(a.dist) },
        { k: 'sqk', label: 'SQK', w: '10%', get: (a) => a.sqk || '' },
        { k: 'rssi', label: 'RSSI', w: '10%', cls: 'r col-rssi', get: (a) => { const r = rssiDb(a); return r == null ? '' : r.toFixed(1); } },
        { k: 'seen', label: 'SEEN', w: '8%', cls: 'r', get: (a) => U.seen(a.seen) },
      ],
      sortVal: (a, k) => (k === 'flight' ? a.flight || null : k === 'alt' ? (a.gnd ? 0 : a.alt) : k === 'rssi' ? rssiDb(a) : a[k]),
      match: (a) => this.match(a),
      rowClass: (a) => [a.lat == null ? 'nopos' : '', a.seen_pos > STALE_S ? 'stale' : '', emergency(a) ? 'emerg' : '', a.mil ? 'mil' : ''].filter(Boolean).join(' '),
      onPick: (hex) => this.select(hex, { pan: true }),
    });
    const q = document.getElementById('q');
    q.addEventListener('input', () => { this.q = q.value.trim().toLowerCase(); this.table.render(this.ac, true); });
    q.addEventListener('keydown', (e) => { if (e.key === 'Escape') { q.value = ''; this.q = ''; this.table.render(this.ac, true); q.blur(); e.stopPropagation(); } });
    this.card = new DetailCard(document.getElementById('detail'), (act) => {
      if (act === 'close') this.select(null);
      if (act === 'center') { const a = this.ac.get(this.sel); if (a?.lat != null) this.map.setView([a.lat, a.lon], Math.max(this.map.getZoom(), 9)); }
    });
    const syncRssi = () => table.classList.toggle('rssi', !!prefs.get('rssiCol'));
    prefs.on('rssiCol', syncRssi);
    syncRssi();
    prefs.on('posOnly', () => this.table.render(this.ac, true));
  }

  match(a) {
    if (prefs.get('posOnly') && a.lat == null) return false;
    const q = this.q;
    if (!q) return true;
    if (q === 'mil') return !!a.mil;
    if (q === 'emerg') return !!emergency(a);
    return [a.flight, a.hex, a.sqk, a.reg, a.type, a.desc, a.op, a.airline, a.cc].some((v) => v && String(v).toLowerCase().includes(q));
  }

  // ---------- detail card ----------
  renderDetail() {
    if (!this.sel) { this.card.render(null); return; }
    const a = this.ac.get(this.sel);
    const close = ['close', 'cross', 'Deselect (Esc)'];
    if (!a) {
      this.card.render({ id: this.sel + ':lost', title: this.sel.toUpperCase(), sub: 'signal lost', actions: [close] });
      return;
    }
    const em = emergency(a), rs = rssiDb(a);
    const ua = U.unitLabel;
    const tags = [];
    if (em) tags.push([em, 'e']);
    if (a.mil) tags.push(['MIL', 'm']);
    const groups = [{ fields: [
      ['ALT ' + ua.alt(), U.alt(a.alt, a.gnd)], ['V/S ' + ua.vr(), U.vr(a.vr)], ['GS ' + ua.spd(), U.spd(a.gs)], ['TRK', a.trk != null ? Math.round(a.trk) + '°' : ''],
      ['SQUAWK', a.sqk], ['CAT', a.cat], ['DIST ' + ua.dist(), U.dist(a.dist)], ['RSSI dBFS', rs == null ? '' : rs.toFixed(1)],
      ['POSITION', a.lat != null ? `${a.lat.toFixed(4)} ${a.lon.toFixed(4)}` : '', 'w2'], ['COUNTRY', country(a.cc), 'w2'],
      ['MSGS', a.msgs], ['SEEN', U.seen(a.seen)], ['SEEN POS', a.lat != null ? U.seen(a.seen_pos) : ''], ['GROUND', a.gnd ? 'YES' : 'NO'],
    ] }];
    if (a.reg || a.type || a.op || a.airline || a.desc) {
      const f = [
        ['AIRLINE', a.airline ? a.airline + (a.airline_cs ? ' · "' + a.airline_cs + '"' : '') : '', 'w2'], ['REG', a.reg], ['TYPE', a.type],
        ['MODEL', a.desc, 'w4'],
      ];
      if (a.op) f.push(['OWNER / OPERATOR', a.op, 'w4']);
      groups.push({ cls: 'dt-enr', fields: f });
    }
    this.card.render({
      id: a.hex,
      title: a.flight || a.hex.toUpperCase(),
      sub: a.hex + (a.type ? ' · ' + a.type : ''),
      tags,
      actions: [['center', 'locate', 'Center map'], close],
      groups,
    });
  }
}
