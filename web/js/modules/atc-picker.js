// ATC channel management dialogs: the ADD CHANNELS picker (offline
// OurAirports frequency list, search by ICAO/name, country filter, nearest
// airports to the receiver, frequencies grouped by type, manual entry) and the
// per-channel editor (name, squelch override, toggles, remove).
import { icon } from '../icons.js';
import { prefs } from '../prefs.js';
import { esc, country } from './common.js';
import { chanName, parseChan, inAirband, sameChan, distKm } from './airband.js';

const TYPE_ORDER = ['ATIS', 'DEL', 'CLD', 'GND', 'TWR', 'AFIS', 'APP', 'ARR', 'DEP', 'DIR', 'ACC', 'INFO', 'RDO', 'RADIO', 'CTAF', 'UNIC'];
const typeRank = (t) => { const i = TYPE_ORDER.indexOf(t); return i < 0 ? 99 : i; };
const NEAR_N = 6;

function dialog(id, title, ic, body, foot) {
  const d = document.createElement('dialog');
  d.id = id;
  d.className = 'atc-dlg';
  d.innerHTML = `<form method="dialog" autocomplete="off">
    <div class="dh">${icon(ic)}<span>${title}</span><span class="sp"></span><button class="ib" value="cancel" data-tip="Close (Esc)">${icon('cross')}</button></div>
    <div class="db">${body}</div>
    <div class="df">${foot}</div></form>`;
  document.body.appendChild(d);
  return d;
}

export class ChannelPicker {
  // o: { channels() -> [{freq_hz,...}], add(list) -> Promise, receiver() -> {lat,lon,set}|null }
  constructor(o) {
    this.o = o;
    this.data = null;
    this.sel = null;
    this.d = dialog('atc-add', 'ADD CHANNELS', 'add', `
      <div class="ap-top">
        <label class="search"><svg><use href="icons/sprite.svg#i-search"/></svg><input data-k="q" type="search" placeholder="ICAO or airport name, e.g. ESSA, Bromma" spellcheck="false"></label>
        <select data-k="cc" data-tip="Country"><option value="">ALL COUNTRIES</option></select>
      </div>
      <div class="ap-body">
        <div class="ap-list tw" data-k="list"><div class="empty">Loading frequency list…</div></div>
        <div class="ap-freqs" data-k="freqs"><div class="empty">Pick an airport</div></div>
      </div>
      <div class="ap-man">
        <span class="k">MANUAL</span>
        <input data-k="mf" placeholder="118.505" inputmode="decimal" spellcheck="false" data-tip="Channel (8.33 kHz name like 118.505, or MHz)">
        <input data-k="mn" placeholder="NAME" spellcheck="false" maxlength="24">
        <button type="button" class="b" data-act="man">${icon('add')}ADD</button>
        <span class="err" data-k="merr"></span>
      </div>`,
    `<span class="mut ap-src" data-k="src"></span><span class="sp"></span><button class="b pri" value="cancel">DONE</button>`);
    this.k = {};
    for (const n of this.d.querySelectorAll('[data-k]')) this.k[n.dataset.k] = n;
    this.k.q.addEventListener('input', () => this.renderList());
    this.k.cc.addEventListener('change', () => { prefs.set('atcCC', this.k.cc.value); this.renderList(); });
    this.k.q.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') { e.preventDefault(); const first = this.k.list.querySelector('[data-apt]'); if (first) this.pick(first.dataset.apt); }
    });
    this.k.mf.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); this.manual(); } });
    this.k.mn.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); this.manual(); } });
    this.d.addEventListener('click', (e) => {
      const a = e.target.closest('[data-apt]');
      if (a) { this.pick(a.dataset.apt); return; }
      const b = e.target.closest('[data-act]');
      if (!b) return;
      if (b.dataset.act === 'man') this.manual();
      else if (b.dataset.act === 'one') this.addFreq(Number(b.dataset.i));
      else if (b.dataset.act === 'all') this.addAll();
    });
  }

  async load() {
    if (this.data) return;
    const r = await fetch('data/frequencies.json');
    if (!r.ok) throw new Error('frequency list: HTTP ' + r.status);
    const j = await r.json();
    this.data = j.rows.map(([ident, name, cc, lat, lon, freqs]) => ({
      ident, name, cc, lat, lon, key: (ident + ' ' + name).toUpperCase(),
      freqs: freqs.map(([type, desc, mhz]) => ({ type, desc, mhz, ...(parseChan(mhz) || { hz: 0, spacing: 0 }) })),
    }));
    this.k.src.textContent = `${this.data.length} airports · ${j.src}`;
    const ccs = [...new Set(this.data.map((a) => a.cc))].sort();
    this.k.cc.innerHTML = '<option value="">ALL COUNTRIES</option>' + ccs.map((c) => `<option value="${esc(c)}">${esc(c)} · ${esc(country(c))}</option>`).join('');
  }

  async open(q) {
    this.d.showModal();
    try { await this.load(); } catch (e) { this.k.list.innerHTML = `<div class="empty err">${esc(e.message)}</div>`; return; }
    const rc = this.o.receiver();
    this.rc = rc?.set ? rc : null;
    for (const a of this.data) a.km = this.rc ? distKm(this.rc.lat, this.rc.lon, a.lat, a.lon) : null;
    this.near = new Set(this.rc ? [...this.data].sort((a, b) => a.km - b.km).slice(0, NEAR_N).map((a) => a.ident) : []);
    this.k.cc.value = prefs.get('atcCC') || '';
    if (q != null) this.k.q.value = q;
    this.renderList();
    if (!this.sel) {
      const first = this.rc ? [...this.near][0] : null;
      if (first) this.pick(first);
    } else this.renderFreqs();
    this.k.q.focus();
    this.k.q.select();
  }

  dist(km) {
    if (km == null) return '';
    return prefs.get('units') === 'met' ? `${Math.round(km)} km` : `${Math.round(km / 1.852)} NM`;
  }

  renderList() {
    if (!this.data) return;
    const q = this.k.q.value.trim().toUpperCase();
    const cc = this.k.cc.value;
    let l = this.data.filter((a) => (!cc || a.cc === cc) && (!q || a.ident.startsWith(q) || a.key.includes(q)));
    if (q) l.sort((a, b) => (b.ident === q) - (a.ident === q) || (b.ident.startsWith(q)) - (a.ident.startsWith(q)) || (a.km ?? 0) - (b.km ?? 0) || (a.ident < b.ident ? -1 : 1));
    else if (this.rc) l.sort((a, b) => a.km - b.km);
    const n = l.length;
    l = l.slice(0, 300);
    const html = l.map((a) => `<div class="ap-row${this.near.has(a.ident) ? ' near' : ''}${this.sel?.ident === a.ident ? ' sel' : ''}" data-apt="${esc(a.ident)}">
      <b>${esc(a.ident)}</b><span class="nm">${esc(a.name)}</span>${this.near.has(a.ident) ? '<span class="tg">NEAR</span>' : ''}<span class="d">${esc(this.dist(a.km))}</span><span class="c">${esc(a.cc)} · ${a.freqs.length}</span></div>`).join('');
    this.k.list.innerHTML = html || '<div class="empty">No airports match</div>';
    if (n > l.length) this.k.list.insertAdjacentHTML('beforeend', `<div class="empty">${n - l.length} more: refine the search</div>`);
  }

  pick(ident) {
    this.sel = this.data.find((a) => a.ident === ident) || null;
    for (const r of this.k.list.querySelectorAll('.ap-row')) r.classList.toggle('sel', r.dataset.apt === ident);
    this.renderFreqs();
  }

  have(hz) { return this.o.channels().some((c) => sameChan(c.freq_hz, hz)); }

  renderFreqs() {
    const a = this.sel;
    if (!a) { this.k.freqs.innerHTML = '<div class="empty">Pick an airport</div>'; return; }
    const groups = new Map();
    a.freqs.forEach((f, i) => { if (!groups.has(f.type)) groups.set(f.type, []); groups.get(f.type).push([f, i]); });
    const types = [...groups.keys()].sort((x, y) => typeRank(x) - typeRank(y) || (x < y ? -1 : 1));
    const addable = a.freqs.filter((f) => inAirband(f.hz) && !this.have(f.hz)).length;
    let h = `<div class="ap-fh"><b>${esc(a.ident)}</b><span class="nm">${esc(a.name)}</span><span class="mut">${esc(country(a.cc))}${a.km != null ? ' · ' + esc(this.dist(a.km)) : ''}</span><span class="sp"></span>
      <button type="button" class="b pri" data-act="all"${addable ? '' : ' disabled'}>${icon('add')}ADD ALL FOR ${esc(a.ident)}${addable ? ` (${addable})` : ''}</button></div><div class="ap-fl">`;
    for (const t of types) {
      h += `<div class="ap-ty">${esc(t || '—')}</div>`;
      for (const [f, i] of groups.get(t)) {
        const ok = inAirband(f.hz), have = ok && this.have(f.hz);
        const tip = ok ? `${chanName(f.hz, f.spacing)} · carrier ${(f.hz / 1e6).toFixed(5)} MHz${f.spacing ? ` · ${f.spacing} kHz channel` : ''}` : 'Outside the VHF AM airband (118–137 MHz): not receivable by the ATC module';
        h += `<div class="ap-f${ok ? '' : ' out'}${have ? ' have' : ''}" data-tip="${esc(tip)}"><span class="fq">${esc(ok ? chanName(f.hz, f.spacing) : f.mhz)}</span><span class="ds">${esc(f.desc || t)}</span>
          ${have ? `<span class="hv">${icon('tick')}ADDED</span>` : `<button type="button" class="ib sm" data-act="one" data-i="${i}" data-tip="Add ${esc(a.ident)} ${esc(t)}"${ok ? '' : ' disabled'}>${icon('add')}</button>`}</div>`;
      }
    }
    this.k.freqs.innerHTML = h + '</div>';
  }

  entry(a, f) { return { freq_hz: f.hz, name: `${a.ident} ${f.type}`.trim().slice(0, 24), spacing_khz: f.spacing || undefined }; }

  async commit(list) {
    if (!list.length) return;
    try { await this.o.add(list); } catch (e) { this.k.merr.textContent = e.message; return; }
    this.k.merr.textContent = '';
    this.renderFreqs();
  }
  addFreq(i) { const a = this.sel, f = a?.freqs[i]; if (f && inAirband(f.hz) && !this.have(f.hz)) this.commit([this.entry(a, f)]); }
  addAll() {
    const a = this.sel; if (!a) return;
    const seen = [];
    const list = a.freqs.filter((f) => inAirband(f.hz) && !this.have(f.hz) && !seen.some((h) => sameChan(h, f.hz)) && seen.push(f.hz)).map((f) => this.entry(a, f));
    this.commit(list);
  }
  manual() {
    const p = parseChan(this.k.mf.value);
    const name = this.k.mn.value.trim().slice(0, 24);
    if (!p || !inAirband(p.hz)) { this.k.merr.textContent = 'Channel: 118.000–136.990 (e.g. 118.505)'; this.k.mf.focus(); return; }
    if (this.have(p.hz)) { this.k.merr.textContent = `${chanName(p.hz, p.spacing)} is already configured`; return; }
    this.commit([{ freq_hz: p.hz, name: name || chanName(p.hz, p.spacing), spacing_khz: p.spacing || undefined }]).then(() => {
      if (!this.k.merr.textContent) { this.k.mf.value = ''; this.k.mn.value = ''; }
    });
  }
}

export class ChannelEditor {
  // o: { save(id, patch) -> Promise, remove(id) -> Promise, globalSquelch() -> text }
  constructor(o) {
    this.o = o;
    this.d = dialog('atc-edit', 'EDIT CHANNEL', 'edit', `
      <div class="row"><label>NAME<input name="nm" maxlength="24" spellcheck="false"></label><label>CHANNEL<input name="fq" disabled></label></div>
      <div class="row"><label>SQUELCH dBFS<input name="sq" type="number" step="1" min="-120" max="0" placeholder="global"></label></div>
      <p class="hint" data-k="sqh"></p>
      <div class="row"><label class="chk"><input type="checkbox" name="pr"><span></span>PRIORITY (ducks other channels)</label></div>
      <div class="row"><label class="chk"><input type="checkbox" name="mu"><span></span>MUTED (logged, not audible)</label><label class="chk"><input type="checkbox" name="lo"><span></span>LOCKED OUT (skipped)</label></div>`,
    `<button type="button" class="b" data-act="rm">${icon('trash')}REMOVE</button><span class="err" data-k="err"></span><span class="sp"></span><button class="b" value="cancel">CANCEL</button><button class="b pri" value="save">SAVE</button>`);
    this.f = this.d.querySelector('form').elements;
    this.err = this.d.querySelector('[data-k="err"]');
    this.sqh = this.d.querySelector('[data-k="sqh"]');
    this.d.querySelector('form').addEventListener('submit', (e) => {
      if (e.submitter?.value !== 'save') return;
      e.preventDefault();
      this.save();
    });
    this.d.querySelector('[data-act="rm"]').addEventListener('click', () => this.remove());
  }
  open(c) {
    this.c = c;
    const f = this.f;
    f.nm.value = c.name || '';
    f.fq.value = `${chanName(c.freq_hz, c.spacing_khz)}  (${(c.freq_hz / 1e6).toFixed(5)} MHz)`;
    f.sq.value = c.squelch_db ?? '';
    f.pr.checked = !!c.priority; f.mu.checked = !!c.muted; f.lo.checked = !!c.locked_out;
    this.sqh.textContent = `Empty = global squelch (${this.o.globalSquelch()}). The channel opens when its level exceeds the threshold.`;
    this.err.textContent = '';
    this.d.querySelector('[data-act="rm"]').classList.remove('pri');
    this.armed = false;
    this.d.showModal();
    f.nm.focus();
  }
  async save() {
    const f = this.f, sq = f.sq.value.trim();
    if (sq && !isFinite(Number(sq))) { this.err.textContent = 'Squelch: dBFS number or empty'; return; }
    const patch = { name: f.nm.value.trim().slice(0, 24), squelch_db: sq ? Number(sq) : null, priority: f.pr.checked, muted: f.mu.checked, locked_out: f.lo.checked };
    try { await this.o.save(this.c.id, patch); this.d.close('save'); } catch (e) { this.err.textContent = e.message; }
  }
  async remove() {
    const b = this.d.querySelector('[data-act="rm"]');
    if (!this.armed) { this.armed = true; b.classList.add('pri'); this.err.textContent = 'Click REMOVE again to confirm'; return; }
    try { await this.o.remove(this.c.id); this.d.close('rm'); } catch (e) { this.err.textContent = e.message; }
  }
}
