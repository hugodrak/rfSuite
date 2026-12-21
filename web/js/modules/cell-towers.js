// OpenCelliD tower layer (offline DB served by the backend) on its own
// canvas: sites at low/mid zoom, single cells at high zoom, re-queried on
// moveend (debounced, stale requests aborted). Site glyph size follows the
// cell count; operator = colour (dark) or shape (red). A floating toolbar
// holds the radio/operator filters and the DB status; a floating card shows
// the selected site with its cell list and range circle. Candidates for the
// selected heard cell are drawn as lines from the receiver.
import { prefs } from '../prefs.js';
import { pal } from '../theme.js';
import { icon } from '../icons.js';
import { CanvasOverlay } from '../map.js';
import { esc, nearest, selBrackets, FONT } from './common.js';
import { OPS, OP_KEYS, RADIOS, RADIO_TXT, opKey, opLabel, drawSite, drawSwatch, fmtDist, fmtDate, isRed } from './cell-ops.js';

const RAD = Math.PI / 180;
const MIN_Z = 7;        // no tower queries below this zoom (whole country)
const CELL_Z = 14;      // group=cell from this zoom
const LIMIT = { site: 3000, cell: 2000 };
const SITE_CELLS_M = 150; // cells listed for a site: within this distance
const ATTR = 'Tower data © OpenCelliD, CC BY-SA 4.0';

const siteKey = (s) => `s:${Number(s.lat).toFixed(5)},${Number(s.lon).toFixed(5)}`;
const cellKey = (c) => `c:${c.radio}:${c.mnc}:${c.area}:${c.cell}`;
function haversine(a, b, c, d) {
  const p1 = a * RAD, p2 = c * RAD, dp = (c - a) * RAD, dl = (d - b) * RAD;
  const h = Math.sin(dp / 2) ** 2 + Math.cos(p1) * Math.cos(p2) * Math.sin(dl / 2) ** 2;
  return 2 * 6371008.8 * Math.asin(Math.min(1, Math.sqrt(h)));
}
const siteR = (n) => Math.max(3, Math.min(11, 2.4 + 1.5 * Math.sqrt(n || 1)));

export class TowerLayer {
  // opts: { rfmap, mount: element for the toolbar + card }
  constructor({ rfmap, mount }) {
    this.rfmap = rfmap;
    this.map = rfmap.map;
    this.visible = false;
    this.items = [];       // sites or cells (normalised)
    this.group = 'site';
    this.limited = false;
    this.hits = [];
    this.sel = null;       // selected item key
    this.selItem = null;
    this.cands = null;     // { heard, list: [site + dist_m] } for the selected heard cell
    this.db = null;        // GET /api/cell/ocid
    this.layer = new CanvasOverlay((ctx, pr, w, h, o) => this.draw(ctx, pr, w, h, o), { pane: 'cell', padding: 0.15 });
    const pane = this.map.createPane('cell');
    pane.style.zIndex = 400;
    pane.classList.add('leaflet-nohit-pane');
    this.buildTools(mount);
    this.card = document.createElement('div');
    this.card.className = 'mapcard cellcard';
    this.card.hidden = true;
    mount.appendChild(this.card);
    this.card.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (!b) return;
      if (b.dataset.act === 'close') this.select(null);
      if (b.dataset.act === 'zoom' && this.selItem) this.map.setView([this.selItem.lat, this.selItem.lon], Math.max(this.map.getZoom(), 13));
    });
    let t = 0;
    this.map.on('moveend', () => { clearTimeout(t); t = setTimeout(() => this.fetch(), 250); });
    this.map.on('move zoom', () => this.placeCard());
    prefs.on('theme', () => { this.layer.redraw(); this.syncTools(); this.renderCard(); });
    prefs.on('units', () => { this.layer.redraw(); this.renderCard(); });
    prefs.on('labels', () => this.layer.redraw());
    prefs.on('cellRadio', () => { this.syncTools(); this.layer.redraw(); });
    prefs.on('cellOpsOff', () => { this.syncTools(); this.layer.redraw(); });
  }

  // ---------- toolbar ----------
  buildTools(mount) {
    const el = document.createElement('div');
    el.id = 'celltools';
    el.hidden = true;
    el.innerHTML = `
      <div class="ct-row">
        <span class="ct-k">${icon('cell-tower')}TOWERS</span>
        ${RADIOS.map((r, i) => `<button class="ct-b" data-radio="${r}" data-tip="${RADIO_TXT[r]} sites (${i + 1})">${r}</button>`).join('')}
        <span class="ct-n mut" data-t="n"></span>
      </div>
      <div class="ct-row ct-ops">
        ${OP_KEYS.map((k) => `<button class="ct-op" data-op="${k}" data-tip="${esc(OPS[k].lbl + (OPS[k].tip ? ': ' + OPS[k].tip : '') + '. Click to show/hide.')}"><canvas></canvas>${esc(OPS[k].lbl.toUpperCase())}</button>`).join('')}
      </div>
      <div class="ct-row ct-db"><span data-t="db" class="mut">Tower DB: …</span><span class="bdg ct-syn" data-t="syn" hidden data-tip="The tower database is synthetic test data, not real towers">SYNTHETIC</span></div>`;
    mount.appendChild(el);
    this.tools = el;
    this.tt = {};
    for (const n of el.querySelectorAll('[data-t]')) this.tt[n.dataset.t] = n;
    el.addEventListener('click', (e) => {
      const r = e.target.closest('[data-radio]');
      if (r) { this.toggleRadio(r.dataset.radio); return; }
      const o = e.target.closest('[data-op]');
      if (o) {
        const off = new Set(prefs.get('cellOpsOff') || []);
        if (off.has(o.dataset.op)) off.delete(o.dataset.op); else off.add(o.dataset.op);
        prefs.set('cellOpsOff', [...off]);
      }
    });
    this.syncTools();
  }

  toggleRadio(r) {
    const cur = { ...(prefs.get('cellRadio') || {}) };
    cur[r] = !this.radioOn(r);
    prefs.set('cellRadio', cur);
  }
  radioOn(r) { const v = (prefs.get('cellRadio') || {})[r]; return v == null ? true : !!v; }
  opOn(k) { return !(prefs.get('cellOpsOff') || []).includes(k); }

  syncTools() {
    for (const b of this.tools.querySelectorAll('[data-radio]')) b.classList.toggle('on', this.radioOn(b.dataset.radio));
    for (const b of this.tools.querySelectorAll('[data-op]')) {
      b.classList.toggle('off', !this.opOn(b.dataset.op));
      drawSwatch(b.querySelector('canvas'), b.dataset.op, pal().halo);
    }
  }

  setDB(st) {
    this.db = st;
    const txt = !st ? 'Tower DB: unknown'
      : st.updating ? 'Tower DB: downloading…'
        : st.present ? `Tower DB: ${Number(st.records || 0).toLocaleString('en-US')} cells${st.updated ? ' · ' + fmtDate(st.updated) : ''}`
          : 'Tower DB: not installed (Settings → Cellular)';
    const t = txt + (st?.error ? ' · error: ' + st.error : '');
    if (this.tt.db.textContent !== t) this.tt.db.textContent = t;
    this.tt.syn.hidden = !st?.synthetic;
    if (st?.present && !this.items.length) this.fetch(true);
  }

  // ---------- visibility ----------
  setVisible(on) {
    if (on === this.visible) return;
    this.visible = on;
    this.tools.hidden = !on;
    const ac = this.map.attributionControl;
    if (on) { this.layer.addTo(this.map); ac?.addAttribution(ATTR); this.fetch(true); } else { this.layer.remove(); ac?.removeAttribution(ATTR); this.card.hidden = true; this.abort?.abort(); }
    if (on && this.selItem) this.renderCard();
  }

  // ---------- data ----------
  async fetch(force) {
    if (!this.visible) return;
    const z = this.map.getZoom();
    const group = z >= CELL_Z ? 'cell' : 'site';
    const view = this.map.getBounds();
    if (z < MIN_Z) {
      this.abort?.abort();
      this.items = []; this.last = null; this.limited = false;
      this.setCount();
      this.layer.redraw();
      return;
    }
    // skip when the view is still inside the last (padded) query at a similar zoom
    const l = this.last;
    if (!force && l && l.group === group && !l.limited && Math.abs(l.z - z) < 1 && l.b.contains(view)) return;
    const b = view.pad(0.3);
    const bbox = [b.getSouth(), b.getWest(), b.getNorth(), b.getEast()].map((x) => x.toFixed(4)).join(',');
    this.abort?.abort();
    const ac = new AbortController();
    this.abort = ac;
    try {
      const r = await fetch(`api/cell/towers?bbox=${bbox}&group=${group}&limit=${LIMIT[group]}`, { signal: ac.signal, cache: 'no-store' });
      if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
      const d = await r.json();
      if (ac.signal.aborted) return;
      const arr = Array.isArray(d) ? d : Array.isArray(d?.sites) ? d.sites : Array.isArray(d?.cells) ? d.cells : [];
      const total = parseInt(r.headers.get('X-Total-Count'), 10);
      this.group = group;
      this.items = arr.filter((x) => isFinite(x.lat) && isFinite(x.lon)).map((x) => this.norm(x, group));
      this.items.sort((a, b2) => a.n - b2.n); // big sites drawn last (on top)
      this.total = isFinite(total) ? total : null;
      this.limited = this.total != null ? this.total > arr.length : arr.length >= LIMIT[group];
      this.last = { group, z, b, limited: this.limited };
      this.err = null;
    } catch (e) {
      if (e.name === 'AbortError') return;
      this.err = e.message;
      this.items = [];
    }
    this.setCount();
    this.layer.redraw();
  }

  // common shape for drawing/filtering: {key, lat, lon, n, ops: [[k, n]], radios: {LTE: n}, range_m, raw}
  norm(x, group) {
    if (group === 'cell') {
      const k = opKey(x.mnc, x.operator);
      return { key: cellKey(x), lat: x.lat, lon: x.lon, n: 1, ops: [[k, 1]], radios: { [x.radio]: 1 }, range_m: x.range_m, raw: x, cell: true };
    }
    const agg = {};
    for (const o of x.operators || []) { const k = opKey(o.mnc, o.name); agg[k] = (agg[k] || 0) + (o.n || 1); }
    const ops = Object.entries(agg).sort((a, b) => b[1] - a[1]);
    return { key: siteKey(x), lat: x.lat, lon: x.lon, n: x.cells || 1, ops, radios: x.radios || {}, range_m: x.range_m, raw: x };
  }

  setCount() {
    const z = this.map.getZoom();
    let t;
    if (z < MIN_Z) t = 'zoom in to load towers';
    else if (this.err) t = 'error: ' + this.err;
    else {
      const n = this.shown ?? this.items.length;
      t = `${n.toLocaleString('en-US')} ${this.group === 'cell' ? 'cells' : 'sites'}${this.limited ? ` of ${this.total != null ? this.total.toLocaleString('en-US') : 'more'} (zoom in)` : ''}`;
    }
    if (this.tt.n.textContent !== t) this.tt.n.textContent = t;
  }

  // filter: an item passes if one of its radios and one of its operators is enabled
  pass(it) {
    let r = false;
    for (const k in it.radios) if (it.radios[k] > 0 && (RADIOS.includes(k) ? this.radioOn(k) : true)) { r = true; break; }
    if (!r && Object.keys(it.radios).length) return null;
    const ops = it.ops.filter(([k]) => this.opOn(k));
    return ops.length ? ops : null;
  }

  // ---------- drawing ----------
  draw(ctx, project, w, h, o) {
    const hits = [];
    this.hits = hits;
    const p = pal();
    const red = isRed();
    const z = this.map.getZoom();
    const mpp = 40075016.686 * Math.cos(this.map.getCenter().lat * RAD) / (256 * Math.pow(2, z));
    ctx.font = FONT;
    ctx.textBaseline = 'middle';
    // range circle of the selection
    const sel = this.selItem;
    if (sel && sel.range_m > 0) {
      const pt = project(sel.lat, sel.lon);
      const r = sel.range_m / mpp;
      if (r > 3 && r < 20000) {
        ctx.beginPath(); ctx.arc(pt.x, pt.y, r, 0, 2 * Math.PI);
        ctx.fillStyle = red ? 'rgba(255,0,0,0.06)' : 'rgba(255,176,32,0.06)'; ctx.fill();
        ctx.setLineDash([5, 4]); ctx.lineWidth = 1.2; ctx.strokeStyle = p.sel; ctx.stroke(); ctx.setLineDash([]);
        const lp = { x: pt.x, y: pt.y - r - 7 };
        this.text(ctx, 'RANGE ' + fmtDist(sel.range_m), lp.x - 30, lp.y, p.label, p.halo);
      }
    }
    // candidate lines (under the glyphs)
    const rc = this.rfmap.receiver;
    const cands = this.cands?.list || [];
    if (rc && cands.length) {
      const r0 = project(rc.lat, rc.lon);
      ctx.lineWidth = 1.2; ctx.setLineDash([4, 4]);
      cands.forEach((c, i) => {
        const q = project(c.lat, c.lon);
        ctx.globalAlpha = i === 0 ? 0.95 : Math.max(0.35, 0.8 - i * 0.05);
        ctx.strokeStyle = p.sel;
        ctx.beginPath(); ctx.moveTo(r0.x, r0.y); ctx.lineTo(q.x, q.y); ctx.stroke();
      });
      ctx.setLineDash([]); ctx.globalAlpha = 1;
    }
    let shown = 0;
    const labels = prefs.get('labels') && z >= 12;
    const occ = new Set();
    for (const it of this.items) {
      const ops = this.pass(it);
      if (!ops) continue;
      const pt = project(it.lat, it.lon);
      if (pt.x < -20 || pt.y < -20 || pt.x > w + 20 || pt.y > h + 20) continue;
      shown++;
      const r = it.cell ? 3.2 : siteR(it.n);
      drawSite(ctx, pt.x, pt.y, r, ops, red, p.halo);
      hits.push([it.key, pt.x + o.x, pt.y + o.y]);
      if (labels) {
        const key = ((pt.x / 60) | 0) * 4096 + ((pt.y / 16) | 0);
        if (!occ.has(key)) {
          occ.add(key);
          const t = it.cell ? `${it.raw.radio} ${it.raw.cell}` : `${it.n}`;
          this.text(ctx, t, pt.x + r + 4, pt.y, p.aptDim, p.halo);
        }
      }
    }
    this.shown = shown;
    // candidates: rank + distance, drawn even if outside the loaded set
    cands.forEach((c, i) => {
      const pt = project(c.lat, c.lon);
      if (pt.x < -40 || pt.y < -40 || pt.x > w + 40 || pt.y > h + 40) return;
      ctx.beginPath(); ctx.arc(pt.x, pt.y, i === 0 ? 11 : 9, 0, 2 * Math.PI);
      ctx.lineWidth = i === 0 ? 2 : 1.2; ctx.strokeStyle = p.sel; ctx.stroke();
      if (!c._inData) {
        const ops = (c.operators || []).map((x) => [opKey(x.mnc, x.name), x.n || 1]).sort((a, b) => b[1] - a[1]);
        drawSite(ctx, pt.x, pt.y, siteR(c.cells), ops, red, p.halo);
        hits.push([c._key, pt.x + o.x, pt.y + o.y]);
      }
      this.text(ctx, `#${i + 1} ${fmtDist(c.dist_m)}`, pt.x + 13, pt.y - 9, p.sel, p.halo);
    });
    if (sel) { const pt = project(sel.lat, sel.lon); selBrackets(ctx, pt.x, pt.y, (sel.cell ? 3.2 : siteR(sel.n)) + 7, p.sel); }
    this.setCount();
  }

  text(ctx, t, x, y, col, halo) {
    ctx.lineWidth = 3; ctx.strokeStyle = halo; ctx.strokeText(t, x, y);
    ctx.fillStyle = col; ctx.fillText(t, x, y);
  }

  hitTest(lp) { return this.visible ? nearest(this.hits, lp, 12) : null; }

  // ---------- candidates for a heard cell ----------
  setCandidates(c) {
    if (c) {
      const keys = new Set(this.items.map((x) => x.key));
      c.list.forEach((s) => { s._key = siteKey(s); s._inData = keys.has(s._key); });
    }
    this.cands = c;
    this.layer.redraw();
    if (this.selItem) this.renderCard();
  }

  fitCandidates() {
    const rc = this.rfmap.receiver;
    const pts = (this.cands?.list || []).map((c) => [c.lat, c.lon]);
    if (!pts.length) return false;
    if (rc) pts.push([rc.lat, rc.lon]);
    this.map.fitBounds(pts, { padding: [50, 50], maxZoom: 14 });
    return true;
  }

  // ---------- selection + card ----------
  find(key) {
    return this.items.find((x) => x.key === key)
      || (this.cands?.list || []).map((c) => (c._key === key ? this.norm(c, 'site') : null)).find(Boolean)
      || null;
  }

  select(key) {
    if (key == null) {
      if (!this.sel) return false;
      this.sel = null; this.selItem = null; this.siteCells = null;
      this.card.hidden = true;
      this.layer.redraw();
      return true;
    }
    const it = this.find(key);
    if (!it) return false;
    this.sel = key;
    this.selItem = it;
    this.siteCells = it.cell ? this.cellsNear(it) : null;
    this.cardSig = null;
    this.renderCard();
    this.layer.redraw();
    if (!it.cell) this.loadSiteCells(it);
    return true;
  }

  // high zoom: cells sharing (almost) the clicked position
  cellsNear(it) {
    return this.items.filter((x) => x.cell && haversine(x.lat, x.lon, it.lat, it.lon) < 30).map((x) => x.raw);
  }

  async loadSiteCells(it) {
    const dLat = SITE_CELLS_M / 111320 * 1.5, dLon = dLat / Math.max(0.2, Math.cos(it.lat * RAD));
    const bbox = [it.lat - dLat, it.lon - dLon, it.lat + dLat, it.lon + dLon].map((x) => x.toFixed(5)).join(',');
    try {
      const r = await fetch(`api/cell/towers?bbox=${bbox}&group=cell&limit=500`, { cache: 'no-store' });
      if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
      const d = await r.json();
      const arr = Array.isArray(d) ? d : d?.cells || [];
      if (this.selItem !== it) return;
      let list = arr.filter((c) => haversine(c.lat, c.lon, it.lat, it.lon) <= SITE_CELLS_M);
      if (!list.length) list = arr;
      this.siteCells = list;
    } catch (e) {
      if (this.selItem !== it) return;
      this.siteCells = { err: e.message };
    }
    this.cardSig = null;
    this.renderCard();
  }

  renderCard() {
    const it = this.selItem;
    if (!it || !this.visible) { this.card.hidden = true; return; }
    const rc = this.rfmap.receiver;
    const ci = (this.cands?.list || []).findIndex((c) => c._key === it.key || (Math.abs(c.lat - it.lat) < 1e-5 && Math.abs(c.lon - it.lon) < 1e-5));
    const cells = this.siteCells;
    const sig = [it.key, prefs.get('units'), prefs.get('theme'), ci, Array.isArray(cells) ? cells.length : cells?.err || 'load', this.cands?.heard?.id].join('|');
    if (sig === this.cardSig) { this.placeCard(); return; }
    this.cardSig = sig;
    const raw = it.raw;
    const radios = Object.entries(it.radios).filter(([, n]) => n > 0).sort((a, b) => b[1] - a[1]);
    const ops = it.cell ? [[it.ops[0][0], 1, raw.mnc]] : (raw.operators || []).map((o) => [opKey(o.mnc, o.name), o.n, o.mnc, o.name]);
    const dist = rc ? fmtDist(haversine(rc.lat, rc.lon, it.lat, it.lon)) : '—';
    const head = it.cell ? `${esc(raw.radio || '')} ${esc(raw.cell ?? '')}` : 'SITE';
    const sub = it.cell ? esc(raw.operator || opLabel(it.ops[0][0])) : `${it.n} cell${it.n === 1 ? '' : 's'}`;
    let candHtml = '';
    if (ci >= 0) {
      const h = this.cands.heard;
      candHtml = `<div class="cc-cand">${icon('target')}<span>CANDIDATE #${ci + 1} for heard ${esc(h.rat === 'NR' ? '5G' : h.rat)} PCI ${esc(h.pci)} · ${fmtDist(this.cands.list[ci].dist_m)} from receiver. Matched by operator, technology and distance only.</span></div>`;
    }
    let tbl;
    if (!cells) tbl = '<div class="mut ac-none">Loading cells…</div>';
    else if (cells.err) tbl = `<div class="mut ac-none">Cell list unavailable: ${esc(cells.err)}</div>`;
    else if (!cells.length) tbl = '<div class="mut ac-none">No cell records</div>';
    else {
      const rows = cells.slice().sort((a, b) => (a.mnc - b.mnc) || String(a.radio).localeCompare(String(b.radio)) || (a.cell - b.cell)).slice(0, 300).map((c) =>
        `<tr><td>${esc(c.radio)}</td><td class="r">${esc(c.mnc)}</td><td class="r">${esc(c.area)}</td><td class="r">${esc(c.cell)}</td><td class="r">${c.range_m != null ? fmtDist(c.range_m) : '—'}</td><td class="r">${esc(c.samples ?? '—')}</td><td>${esc(fmtDate(c.updated))}</td></tr>`).join('');
      tbl = `<div class="cc-tw"><table class="ac-rw cc-t"><thead><tr><th>RADIO</th><th class="r">MNC</th><th class="r" data-tip="LAC (GSM/UMTS) or TAC (LTE/NR)">AREA</th><th class="r">CELL ID</th><th class="r">RANGE</th><th class="r" data-tip="OpenCelliD measurement samples">SMP</th><th>UPDATED</th></tr></thead><tbody>${rows}</tbody></table></div>${cells.length > 300 ? `<div class="mut ac-none">first 300 of ${cells.length}</div>` : ''}`;
    }
    this.card.innerHTML = `
      <div class="dt-h">${icon('cell-tower')}<span class="cs">${head}</span><span class="hx">${sub}</span><span class="sp"></span>
        <button class="ib sm" data-act="zoom" data-tip="Zoom to site">${icon('zoom-to-fit')}</button><button class="ib sm" data-act="close" data-tip="Close (Esc)">${icon('cross')}</button></div>
      <div class="cc-ops">${ops.map(([k, n, mnc, name]) => `<span class="cc-op" data-op="${k}"><canvas></canvas>${esc(name || opLabel(k))}<span class="mut">${mnc != null ? ' 240-' + String(mnc).padStart(2, '0') : ''}${!it.cell && n != null ? ' · ' + n : ''}</span></span>`).join('')}</div>
      <div class="cc-rad">${radios.map(([r, n]) => `<span class="tg">${esc(r)}${it.cell ? '' : ' ' + n}</span>`).join('')}</div>
      <div class="dt-g">
        <div class="w2"><span class="k">POSITION</span><span class="v">${it.lat.toFixed(5)} ${it.lon.toFixed(5)}</span></div>
        <div><span class="k">RANGE</span><span class="v">${fmtDist(it.range_m)}</span></div>
        <div><span class="k">FROM RX</span><span class="v">${dist}</span></div>
        <div><span class="k">SAMPLES</span><span class="v">${esc(raw.samples ?? '—')}</span></div>
        <div><span class="k">UPDATED</span><span class="v">${esc(fmtDate(raw.updated))}</span></div>
        ${it.cell ? `<div><span class="k">AREA</span><span class="v">${esc(raw.area ?? '—')}</span></div><div><span class="k">MNC</span><span class="v">${esc(raw.mnc ?? '—')}</span></div>` : ''}
      </div>
      ${candHtml}
      ${tbl}
      <div class="cc-attr mut">Positions are OpenCelliD estimates from crowd-sourced measurements, not surveyed mast locations.</div>`;
    for (const s of this.card.querySelectorAll('.cc-op')) drawSwatch(s.querySelector('canvas'), s.dataset.op, pal().halo);
    this.card.hidden = false;
    this.placeCard();
  }

  placeCard() {
    const it = this.selItem;
    if (!it || this.card.hidden) return;
    const pt = this.map.latLngToContainerPoint([it.lat, it.lon]);
    const sz = this.map.getSize();
    const cw = this.card.offsetWidth, ch = this.card.offsetHeight;
    let x = pt.x + 18, y = pt.y - ch / 2;
    if (x + cw > sz.x - 6) x = pt.x - cw - 18;
    x = Math.max(6, x);
    y = Math.max(6, Math.min(y, sz.y - ch - 6));
    const tr = `translate(${Math.round(x)}px, ${Math.round(y)}px)`;
    if (this.card.style.transform !== tr) this.card.style.transform = tr;
  }
}

