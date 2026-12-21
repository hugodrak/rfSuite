// Shared building blocks for receiver modules (ADS-B, AIS, ...): SSE link,
// sortable/filterable live table, in-place detail card, trail drawing and
// small canvas helpers. Everything updates the DOM in place.
import { prefs } from '../prefs.js';
import { icon } from '../icons.js';
import * as U from '../units.js';

export const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
export const FONT = '11px ui-monospace, "SF Mono", Menlo, Consolas, monospace';

let regionNames = null;
try { regionNames = new Intl.DisplayNames(['en'], { type: 'region' }); } catch { /* old browser */ }
export const country = (cc) => { if (!cc) return ''; try { return regionNames?.of(cc.toUpperCase()) || cc; } catch { return cc; } };

// ---------- SSE ----------
// Keeps one EventSource open, reconnecting after hard failures.
// All links close on pagehide: on a reload the old document's streams would
// otherwise hold their sockets for several seconds and, with the ~6
// connections per host of HTTP/1.1, stall the new page's requests.
const LINKS = new Set();
addEventListener('pagehide', () => { for (const l of LINKS) l.close(); });
export class Link {
  constructor(url, onData, onLink, tag) {
    this.url = url; this.onData = onData; this.onLink = onLink || (() => {}); this.tag = tag || url;
    LINKS.add(this);
  }
  connect() {
    clearTimeout(this._retry);
    this.es?.close();
    const es = new EventSource(this.url);
    this.es = es;
    es.onopen = () => this.onLink(true);
    es.onmessage = (e) => {
      let d;
      try { d = JSON.parse(e.data); } catch (err) { console.warn(this.tag + ': bad frame', err); return; }
      this.onData(d);
    };
    es.onerror = () => {
      this.onLink(false);
      if (es.readyState === EventSource.CLOSED) this._retry = setTimeout(() => this.connect(), 3000);
    };
  }
  close() { clearTimeout(this._retry); this.es?.close(); this.es = null; }
}

// ---------- live table ----------
// cols: [{ k, label, unit?: 'alt'|'spd'|'dist', cls?, w?, tip?, get(o) -> string,
//          bar?(o) -> 0..1 (a level bar before the text, width set in place) }]
// Rows are created once per object and only changed cells are touched.
export class LiveTable {
  constructor({ table, empty, count, cols, key, sortPref, descKeys = [], sortVal, match, rowClass, onPick, noun }) {
    Object.assign(this, { table, empty, count, cols, key, sortPref, descKeys, match, rowClass, onPick, noun });
    this.sortVal = sortVal || ((o, k) => o[k]);
    this.tbody = table.querySelector('tbody') || table.appendChild(document.createElement('tbody'));
    let thead = table.querySelector('thead');
    if (!thead) { thead = document.createElement('thead'); table.prepend(thead); }
    thead.innerHTML = '<tr>' + cols.map((c) => `<th data-k="${c.k}"${c.cls ? ` class="${c.cls}"` : ''}${c.w ? ` style="width:${c.w}"` : ''}${c.tip ? ` data-tip="${esc(c.tip)}"` : ''}>${c.label}${c.unit ? `<i class="u" data-u="${c.unit}"></i>` : ''}</th>`).join('') + '</tr>';
    this.rowTpl = cols.map((c) => `<td${c.cls ? ` class="${c.cls}"` : ''}>${c.bar ? '<span class="sbar"><i></i></span><span></span>' : ''}</td>`).join('');
    this.rows = new Map();
    this.order = '';
    this.sel = null;
    this.list = [];
    this.tbody.addEventListener('click', (e) => {
      const tr = e.target.closest('tr');
      if (tr) onPick(tr.dataset.id);
    });
    thead.addEventListener('click', (e) => {
      const th = e.target.closest('th');
      if (!th) return;
      const k = th.dataset.k, cur = prefs.get(sortPref);
      const dir = cur.key === k ? -cur.dir : (descKeys.includes(k) ? -1 : 1);
      prefs.set(sortPref, { key: k, dir });
      this.order = '';
      this.render(this.items, true);
    });
    prefs.on('units', () => { this.order = ''; this.rows.forEach((r) => { r.v = []; r.b = []; }); if (this.items) this.render(this.items, true); });
    this.updateHeaders();
  }

  updateHeaders() {
    for (const i of this.table.querySelectorAll('th .u')) i.textContent = U.unitLabel[i.dataset.u]();
    const s = prefs.get(this.sortPref);
    for (const th of this.table.querySelectorAll('th')) {
      th.classList.toggle('sorted', th.dataset.k === s.key);
      th.classList.toggle('asc', th.dataset.k === s.key && s.dir > 0);
    }
  }

  setSel(id) {
    if (id === this.sel) return;
    this.rows.get(this.sel)?.tr.classList.remove('sel');
    this.sel = id;
    const r = this.rows.get(id);
    if (r) { r.tr.classList.add('sel'); r.cls = r.tr.className; }
  }

  scrollTo(id) { this.rows.get(id)?.tr.scrollIntoView({ block: 'nearest' }); }

  // items: Map(id -> object)
  render(items, force) {
    this.items = items;
    if (force) this.updateHeaders();
    const { key: sk, dir } = prefs.get(this.sortPref);
    const idOf = this.key;
    const list = [];
    for (const o of items.values()) if (this.match(o)) list.push(o);
    const val = (o) => this.sortVal(o, sk);
    list.sort((x, y) => {
      const a = val(x), b = val(y);
      const ix = idOf(x), iy = idOf(y);
      if (a == null && b == null) return ix < iy ? -1 : 1;
      if (a == null) return 1;
      if (b == null) return -1;
      if (a < b) return -dir;
      if (a > b) return dir;
      return ix < iy ? -1 : 1;
    });
    for (const o of list) {
      const id = idOf(o);
      let r = this.rows.get(id);
      if (!r) {
        const tr = document.createElement('tr');
        tr.dataset.id = id;
        tr.innerHTML = this.rowTpl;
        r = { tr, td: [...tr.children], v: [], b: [], cls: '' };
        // bar columns: write into the text span and the bar's <i>
        r.tx = r.td.map((td, i) => (this.cols[i].bar ? td.lastChild : td));
        r.bi = r.td.map((td, i) => (this.cols[i].bar ? td.querySelector('i') : null));
        this.rows.set(id, r);
      }
      for (let i = 0; i < this.cols.length; i++) {
        const c = this.cols[i];
        const v = c.get(o);
        if (r.v[i] !== v) { r.v[i] = v; r.tx[i].textContent = v; }
        if (c.bar) {
          const f = c.bar(o);
          const w = f == null || !isFinite(f) ? '0%' : (Math.max(0, Math.min(1, f)) * 100).toFixed(0) + '%';
          if (r.b[i] !== w) { r.b[i] = w; r.bi[i].style.width = w; }
        }
      }
      const cls = (this.rowClass(o) + (id === this.sel ? ' sel' : '')).trim();
      if (cls !== r.cls) { r.cls = cls; r.tr.className = cls; }
    }
    for (const [id, r] of this.rows) if (!items.has(id)) { r.tr.remove(); this.rows.delete(id); }
    const order = list.map(idOf).join(',');
    if (order !== this.order) {
      this.order = order;
      this.tbody.replaceChildren(...list.map((o) => this.rows.get(idOf(o)).tr));
    }
    this.list = list;
    this.empty.hidden = list.length > 0;
    setText(this.empty, items.size ? 'No matches' : `No ${this.noun}`);
    setText(this.count, list.length === items.size ? String(items.size) : `${list.length}/${items.size}`);
  }
}

// ---------- detail card ----------
// model: { title, sub, tags: [[text, cls]], actions: [[act, icon, tip]],
//          groups: [{ cls, fields: [[label, value, cls]] }] }
// The DOM is rebuilt only when the card layout changes (other object,
// fields appearing); otherwise only changed values are written, so buttons
// under the pointer stay put and tooltips don't flicker.
export class DetailCard {
  constructor(el, onAction) {
    this.el = el;
    this.sig = null;
    el.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (b) onAction(b.dataset.act);
    });
  }

  render(m) {
    const el = this.el;
    if (!m) { if (!el.hidden) { el.hidden = true; el.replaceChildren(); this.sig = null; } return; }
    el.hidden = false;
    const groups = m.groups || [];
    const sig = JSON.stringify([m.id, (m.tags || []), (m.actions || []).map((a) => a[0]),
      groups.map((g) => [g.cls, g.fields.map((f) => f[0] + '|' + (f[2] || ''))])]);
    if (sig !== this.sig) {
      this.sig = sig;
      el.innerHTML = `
        <div class="dt-h"><span class="cs"></span><span class="hx"></span>
          ${(m.tags || []).map(([t, c]) => `<span class="tg ${c || ''}">${esc(t)}</span>`).join('')}
          <span class="sp"></span>
          ${(m.actions || []).map(([a, ic, tip]) => `<button class="ib" data-act="${a}" data-tip="${esc(tip)}">${icon(ic)}</button>`).join('')}
        </div>
        ${groups.map((g) => `<div class="dt-g ${g.cls || ''}">${g.fields.map(([k, , c]) => `<div class="${c || ''}"><span class="k">${esc(k)}</span><span class="v"></span></div>`).join('')}</div>`).join('')}`;
      this.title = el.querySelector('.cs');
      this.sub = el.querySelector('.hx');
      this.vals = [...el.querySelectorAll('.v')];
      this.cur = [];
    }
    setText(this.title, m.title ?? '');
    setText(this.sub, m.sub ?? '');
    let i = 0;
    for (const g of groups) {
      for (const f of g.fields) {
        const v = f[1] === '' || f[1] == null ? '—' : String(f[1]);
        if (this.cur[i] !== v) { this.cur[i] = v; this.vals[i].textContent = v; }
        i++;
      }
    }
  }
}
function setText(n, t) { if (n && n.textContent !== t) n.textContent = t; }

// ---------- canvas helpers ----------
// pts: [[lat, lon, extra?], ...]; colorOf(pt) -> css color (or a fixed string)
export function strokeTrail(ctx, project, pts, width, colorOf, gapDeg = 1.5) {
  if (!pts || pts.length < 2) return;
  const cf = typeof colorOf === 'function' ? colorOf : () => colorOf;
  ctx.lineWidth = width;
  let prev = project(pts[0][0], pts[0][1]);
  let col = cf(pts[0]);
  ctx.beginPath();
  ctx.moveTo(prev.x, prev.y);
  for (let i = 1; i < pts.length; i++) {
    const q = pts[i];
    const pt = project(q[0], q[1]);
    const c = cf(q);
    if (c !== col) {
      ctx.strokeStyle = col; ctx.stroke();
      ctx.beginPath(); ctx.moveTo(prev.x, prev.y);
      col = c;
    }
    // break the line across large gaps (lost coverage)
    if (Math.abs(q[0] - pts[i - 1][0]) + Math.abs(q[1] - pts[i - 1][1]) > gapDeg) ctx.moveTo(pt.x, pt.y);
    else ctx.lineTo(pt.x, pt.y);
    prev = pt;
  }
  ctx.strokeStyle = col;
  ctx.stroke();
}

// corner brackets around a selected object
export function selBrackets(ctx, x, y, r, color) {
  const c = 5;
  ctx.lineWidth = 1.5; ctx.strokeStyle = color;
  ctx.beginPath();
  for (const [sx, sy] of [[-1, -1], [1, -1], [1, 1], [-1, 1]]) {
    ctx.moveTo(x + sx * r, y + sy * (r - c)); ctx.lineTo(x + sx * r, y + sy * r); ctx.lineTo(x + sx * (r - c), y + sy * r);
  }
  ctx.stroke();
}

// two-line haloed label
export function label2(ctx, x, y, l1, c1, l2, c2, halo) {
  ctx.lineWidth = 3; ctx.strokeStyle = halo;
  ctx.strokeText(l1, x, y - 6);
  ctx.fillStyle = c1;
  ctx.fillText(l1, x, y - 6);
  if (l2) {
    ctx.strokeText(l2, x, y + 6);
    ctx.fillStyle = c2;
    ctx.fillText(l2, x, y + 6);
  }
}

// nearest hit within r px; hits: [[id, x, y], ...] in layer px
export function nearest(hits, lp, r = 13) {
  let best = null, bd = r * r;
  for (const [id, x, y] of hits) {
    const d = (x - lp.x) ** 2 + (y - lp.y) ** 2;
    if (d < bd) { bd = d; best = id; }
  }
  return best;
}
