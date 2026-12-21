// IoT / ISM sensor module: full-page view (no map). Device table grouped
// by category (weather, thermometers, tyre-pressure sensors, remotes,
// security, meters), a detail pane with the latest payload, an OWN DEVICE
// toggle, a user label and sparklines, a frequency preset selector and a
// live event ticker. State arrives over SSE (~1 Hz) only while the page is
// shown. Everything updates the DOM in place: rows, buttons and icons are
// created once and only changed text/classes are written (rewriting icon
// hrefs or button innerHTML on every tick makes them blink).
//
// Wireless M-Bus meters of others show header fields only (manufacturer,
// ID, type, RSSI); decoded values appear only for the user's own meters
// with a configured key (Swedish LEK: don't use content not meant for you).
import { icon, setIcon } from '../icons.js';
import { esc, Link } from './common.js';
import { D, num, setText, call } from './radio.js';

export const IOT_PRESETS = [
  ['433', '433.92 MHz · EU sensors'],
  ['868', '868.95 MHz · wM-Bus T1/C1'],
  ['868s', '868.3 MHz · EU sensors, wM-Bus S'],
  ['hop', 'HOP 433.92 / 868.95 MHz'],
  ['915', '915 MHz · US ISM'],
  ['345', '345 MHz · US security'],
];
const CATS = {
  weather: ['WEATHER', 'cloud'],
  temperature: ['TEMPERATURE', 'temperature'],
  tpms: ['TYRE PRESSURE', 'drive-time'],
  remote: ['REMOTES / BUTTONS', 'notifications'],
  security: ['DOOR / SECURITY', 'shield'],
  meter: ['ENERGY / METERS', 'tint'],
  other: ['OTHER', 'pulse'],
};
const CAT_ORDER = Object.keys(CATS);
const REDACTED = '********';
const MAX_SPARK = 6;

const age = (ms, now) => {
  if (!ms) return D;
  const s = Math.max(0, Math.round((now - ms) / 1000));
  if (s < 60) return s + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm';
  if (s < 86400) return Math.floor(s / 3600) + 'h';
  return Math.floor(s / 86400) + 'd';
};
const clock = (ms) => (ms ? new Date(ms).toLocaleTimeString('en-GB', { hour12: false }) : D);
const mhz = (hz) => (hz ? (hz / 1e6).toFixed(3) : D);
const fmtVal = (v) => (typeof v === 'number' ? (Number.isInteger(v) ? String(v) : String(Math.round(v * 1000) / 1000)) : typeof v === 'object' && v !== null ? JSON.stringify(v) : String(v ?? D));

// one-line summary of the most useful fields
function reading(d) {
  const f = d.fields || {};
  const m = d.meter;
  if (m) {
    const vals = (m.values || []).filter((v) => typeof v.value === 'number' && !v.storage && !v.function && !v.tariff);
    if (vals.length) return vals.slice(0, 2).map((v) => `${fmtVal(v.value)} ${v.unit || ''}`.trim()).join(' · ');
    return [m.manufacturer, m.type_text, m.encrypted ? 'ENCRYPTED' : ''].filter(Boolean).join(' · ');
  }
  const out = [];
  const add = (k, fn) => { if (f[k] != null && f[k] !== '') out.push(fn(f[k])); };
  add('temperature_C', (v) => `${num(v, 1)}°C`);
  if (f.temperature_C == null) add('temperature_F', (v) => `${num(v, 1)}°F`);
  add('humidity', (v) => `${num(v, 0)}%`);
  add('pressure_kPa', (v) => `${num(v, 0)} kPa`);
  add('pressure_hPa', (v) => `${num(v, 0)} hPa`);
  add('wind_avg_m_s', (v) => `${num(v, 1)} m/s`);
  if (f.wind_avg_m_s == null) add('wind_avg_km_h', (v) => `${num(v, 1)} km/h`);
  add('rain_mm', (v) => `${num(v, 1)} mm`);
  add('power_W', (v) => `${num(v, 0)} W`);
  add('energy_kWh', (v) => `${num(v, 2)} kWh`);
  if (f.opened != null) out.push(Number(f.opened) ? 'OPEN' : 'CLOSED');
  else add('contact_open', (v) => (Number(v) ? 'OPEN' : 'CLOSED'));
  add('class', (v) => String(v).toUpperCase());
  if (!out.length) add('state', (v) => String(v).toUpperCase());
  if (!out.length) add('cmd', (v) => `cmd ${v}`);
  if (!out.length) add('button', (v) => `button ${v}`);
  return out.join(' · ') || D;
}

// colours from the active theme (the red theme must stay pure red)
const cssVar = (n) => getComputedStyle(document.documentElement).getPropertyValue(n).trim();

function drawSpark(cv, pts) {
  const dpr = window.devicePixelRatio || 1;
  const w = cv.clientWidth, h = cv.clientHeight;
  if (!w || !h) return;
  if (cv.width !== Math.round(w * dpr)) cv.width = Math.round(w * dpr);
  if (cv.height !== Math.round(h * dpr)) cv.height = Math.round(h * dpr);
  const ctx = cv.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, w, h);
  if (!pts || pts.length < 2) {
    ctx.fillStyle = cssVar('--dim');
    ctx.font = '10px ui-monospace, Menlo, monospace';
    ctx.fillText('collecting…', 4, h / 2 + 3);
    return;
  }
  let lo = Infinity, hi = -Infinity;
  for (const p of pts) { lo = Math.min(lo, p.v); hi = Math.max(hi, p.v); }
  if (hi - lo < 1e-9) { hi += 0.5; lo -= 0.5; }
  const t0 = pts[0].t, t1 = pts[pts.length - 1].t || t0 + 1;
  const x = (t) => 2 + ((t - t0) / Math.max(1, t1 - t0)) * (w - 4);
  const y = (v) => h - 3 - ((v - lo) / (hi - lo)) * (h - 6);
  ctx.strokeStyle = cssVar('--line2');
  ctx.lineWidth = 1;
  ctx.beginPath(); ctx.moveTo(0, h - 0.5); ctx.lineTo(w, h - 0.5); ctx.stroke();
  ctx.strokeStyle = cssVar('--acc');
  ctx.lineWidth = 1.5;
  ctx.beginPath();
  pts.forEach((p, i) => (i ? ctx.lineTo(x(p.t), y(p.v)) : ctx.moveTo(x(p.t), y(p.v))));
  ctx.stroke();
}

export class IoT {
  // opts: { root, getConfig, saveMerged, startStop(), takeover() -> text, banner, confirm(title, html, ok) -> Promise<bool>, onSnapshot, onLink }
  constructor(opts) {
    this.id = 'iot';
    this.page = true;
    this.icon = 'dashboard';
    this.o = opts;
    this.root = opts.root;
    this.s = null;
    this.sel = null;
    this.cat = 'all';
    this.q = '';
    this.started = false;
    this.visible = false;
    this.rows = new Map(); // key -> { tr, td[], v[] }
    this.groups = new Map(); // cat -> { tr, cnt }
    this.order = '';
    this.evSeen = new Set();
    this.spark = { key: null, on: false, data: {}, at: 0 };
    this.build();
    this.link = new Link('api/iot/stream', (s) => this.ingest(s), (ok) => { this.linkOK = ok; opts.onLink?.(ok); this.renderHead(); }, 'iot');
    this.linkOn = false;
    setInterval(() => this.tick(), 2000);
  }

  // ---------- DOM ----------
  build() {
    const r = this.root;
    const chip = (c, label, ic) => `<button class="b iot-chip${c === 'all' ? ' on' : ''}" data-cat="${c}">${ic ? icon(ic) : ''}<span>${label}</span><span class="mut" data-cn="${c}"></span></button>`;
    r.innerHTML = `
    <div class="fm-main iot-main">
      <div class="fm-head">
        <button class="b fm-pwr pri" data-act="power">${icon('play')}<span>START IOT</span></button>
        <span class="fm-st"><i class="dot stopped"></i><span data-t="state">IoT · waiting for data</span></span>
        <span class="fm-take" data-t="take" hidden>${icon('warning-sign')}<span></span></span>
        <span class="sp"></span>
        <label class="iot-preset" data-tip="Frequency plan. Restarts rtl_433 when running. 868.95 MHz is Wireless M-Bus T1/C1 (water/heat meters).">FREQ<select data-preset>${IOT_PRESETS.map(([v, l]) => `<option value="${v}">${l}</option>`).join('')}<option value="custom" disabled>custom (Settings)</option></select></label>
      </div>
      <div class="iot-stats">
        <span><span class="k">DEVICES</span><span data-t="ndev">${D}</span></span>
        <span><span class="k">OWN</span><span data-t="nmine">${D}</span></span>
        <span><span class="k">EVENTS</span><span data-t="nev">${D}</span></span>
        <span data-tip="Events per minute (last minute)"><span class="k">RATE/MIN</span><span data-t="rate">${D}</span></span>
        <span data-tip="Frequencies (MHz) and hop interval"><span class="k">MHz</span><span data-t="freq">${D}</span></span>
        <span data-tip="rtl_433 noise estimate (dB, uncalibrated)"><span class="k">NOISE</span><span data-t="noise">${D}</span></span>
      </div>
      <div class="iot-filter">
        ${chip('all', 'ALL')}${CAT_ORDER.map((c) => chip(c, CATS[c][0].split(' ')[0], CATS[c][1])).join('')}
        <span class="sp"></span>
        <label class="search"><svg><use href="icons/sprite.svg#i-search"/></svg><input data-q type="search" placeholder="model id label  ( / )" autocomplete="off" spellcheck="false"></label>
      </div>
      <div class="tw iot-tw">
        <table class="iot-t"><thead><tr>
          <th style="width:22%">MODEL</th><th style="width:13%">ID</th><th style="width:14%">LABEL</th><th>READING</th>
          <th style="width:46px" data-tip="Battery">BATT</th><th class="r" style="width:54px" data-tip="RSSI (dB, rtl_433 level)">RSSI</th>
          <th class="r" style="width:46px" data-tip="Last heard">SEEN</th><th class="r" style="width:44px" data-tip="Messages">N</th>
        </tr></thead><tbody data-tb></tbody></table>
        <div class="empty" data-t="empty">No devices yet</div>
      </div>
    </div>
    <aside class="fm-side iot-side">
      <section class="rx-sec iot-det">
        <h3>${icon('info-sign')}DEVICE<span class="sp"></span><span class="mut" data-t="dkey"></span></h3>
        <div class="iot-dbody" data-det><div class="empty">Select a device</div></div>
      </section>
      <section class="rx-sec iot-evsec">
        <h3>${icon('list-detail-view')}EVENTS <span class="mut">latest first</span></h3>
        <div class="iot-evs" data-evs><div class="empty" data-t="evempty">No events</div></div>
      </section>
      <section class="rx-sec">
        <h3>${icon('antenna')}RECEIVER</h3>
        <div class="dt-g iot-rx">
          <div class="w2"><span class="k">SOURCE</span><span class="v" data-r="source">${D}</span></div>
          <div class="w2"><span class="k">TUNER</span><span class="v" data-r="tuner">${D}</span></div>
          <div><span class="k">CENTER MHz</span><span class="v" data-r="center">${D}</span></div>
          <div><span class="k">RATE kS/s</span><span class="v" data-r="rate">${D}</span></div>
          <div><span class="k">GAIN</span><span class="v" data-r="gain">${D}</span></div>
          <div><span class="k">UPTIME</span><span class="v" data-r="up">${D}</span></div>
          <div class="w4"><span class="k">METER KEYS</span><span class="v" data-r="keys">${D}</span></div>
        </div>
      </section>
    </aside>`;
    const q = (s) => r.querySelector(s);
    this.t = {}; for (const n of r.querySelectorAll('[data-t]')) this.t[n.dataset.t] = n;
    this.rv = {}; for (const n of r.querySelectorAll('[data-r]')) this.rv[n.dataset.r] = n;
    this.cn = {}; for (const n of r.querySelectorAll('[data-cn]')) this.cn[n.dataset.cn] = n;
    this.dot = q('.fm-st .dot');
    this.pwr = q('[data-act="power"]');
    this.presetSel = q('[data-preset]');
    this.tb = q('[data-tb]');
    this.det = q('[data-det]');
    this.evs = q('[data-evs]');
    this.qIn = q('[data-q]');
    r.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (b) { this.act(b.dataset.act, b); return; }
      const c = e.target.closest('[data-cat]');
      if (c) { this.setCat(c.dataset.cat); return; }
      const tr = e.target.closest('tr[data-key]');
      if (tr) { this.select(tr.dataset.key === this.sel ? null : tr.dataset.key); return; }
      const ev = e.target.closest('.iot-ev[data-key]');
      if (ev && this.devs?.has(ev.dataset.key)) { this.select(ev.dataset.key); this.rows.get(ev.dataset.key)?.tr.scrollIntoView({ block: 'nearest' }); }
    });
    this.presetSel.addEventListener('change', () => this.setPreset(this.presetSel.value));
    this.qIn.addEventListener('input', () => { this.q = this.qIn.value.trim().toLowerCase(); this.renderTable(); });
    this.qIn.addEventListener('keydown', (e) => { if (e.key === 'Escape') { this.qIn.value = ''; this.q = ''; this.qIn.blur(); this.renderTable(); } });
  }

  // ---------- lifecycle (page-module interface used by app.js) ----------
  connect() { this.started = true; this.syncLink(); }
  disconnect() { this.started = false; this.syncLink(); }
  show(on) {
    this.visible = on;
    this.root.hidden = !on;
    this.syncLink();
    if (on) this.fetchEvents();
  }
  syncLink() {
    const want = this.started && this.visible;
    if (want === this.linkOn) return;
    this.linkOn = want;
    if (want) this.link.connect(); else this.link.close();
  }
  onConfig() { this.syncPreset(); }
  counts() { return { n: this.s?.stats?.devices ?? 0, pos: this.s?.stats?.mine ?? 0 }; }
  setVisible() {}
  hitTest() { return null; }
  fitAll() {}
  focusSearch() { this.qIn.focus(); }
  escape() { if (this.sel) this.select(null); }
  onKey(e) {
    if (e.key === '/') { this.qIn.focus(); return true; }
    if (e.key === ' ') { this.o.startStop?.(); return true; }
    return false;
  }
  running() { return this.s?.state === 'running'; }

  // ---------- data ----------
  ingest(s) {
    this.s = s;
    this.devs = new Map((s.devices || []).map((d) => [d.key, d]));
    this.o.onSnapshot?.(s);
    if (!this.visible) return;
    this.renderHead();
    this.renderTable();
    this.renderDetail();
    this.renderReceiver();
  }

  tick() {
    if (!this.visible) return;
    if (this.started) this.fetchEvents();
    if (this.sel && this.spark.on && Date.now() - this.spark.at > 10000) this.fetchHistory();
  }

  async act(a, b) {
    try {
      if (a === 'power') { await this.o.startStop?.(); return; }
      const d = this.devs?.get(this.sel);
      if (!d) return;
      if (a === 'mine') {
        const nd = await call('PATCH', `api/iot/devices/${encodeURIComponent(d.key)}`, { mine: !d.mine });
        this.devs.set(nd.key, { ...d, ...nd });
        this.spark.on = nd.mine || this.spark.on;
        this.renderDetail(true);
        if (this.spark.on) this.fetchHistory();
      } else if (a === 'forget') {
        const ok = await (this.o.confirm ? this.o.confirm('FORGET DEVICE?', `<p>Remove <b>${esc(d.label || d.model)}</b> (${esc(d.id || d.key)}) from the list? It reappears when heard again.</p>`, 'FORGET') : Promise.resolve(true));
        if (!ok) return;
        await call('DELETE', `api/iot/devices/${encodeURIComponent(d.key)}`);
        this.devs.delete(d.key);
        this.select(null);
      } else if (a === 'graphs') {
        this.spark.on = true;
        this.renderDetail(true);
        this.fetchHistory();
      }
    } catch (e) { this.o.banner?.(e.message); }
  }

  async setPreset(p) {
    try {
      const s = await call('POST', 'api/iot/freq', { preset: p });
      if (s) this.ingest(s);
      this.o.saveMerged && this.o.refreshConfig?.();
    } catch (e) { this.o.banner?.('Frequency: ' + e.message); this.syncPreset(); }
  }

  syncPreset() {
    if (document.activeElement === this.presetSel) return;
    const c = this.o.getConfig?.()?.iot;
    const v = this.s?.preset || (c?.freq_hz?.length ? 'custom' : c?.preset) || '433';
    if (this.presetSel.value !== v) this.presetSel.value = v;
  }

  setCat(c) {
    this.cat = c;
    for (const b of this.root.querySelectorAll('.iot-chip')) b.classList.toggle('on', b.dataset.cat === c);
    this.renderTable();
  }

  select(key) {
    this.sel = key;
    for (const [k, r] of this.rows) r.tr.classList.toggle('sel', k === key);
    const d = key && this.devs?.get(key);
    this.spark = { key, on: !!d?.mine, data: {}, at: 0 };
    this.renderDetail(true);
    if (this.spark.on) this.fetchHistory();
  }

  async fetchEvents() {
    if (this.evBusy) return;
    this.evBusy = true;
    try {
      const evs = await call('GET', 'api/iot/events?n=40');
      this.renderEvents(Array.isArray(evs) ? evs : []);
    } catch { /* backend down: keep last */ } finally { this.evBusy = false; }
  }

  async fetchHistory() {
    const d = this.devs?.get(this.sel);
    if (!d) return;
    const key = d.key;
    this.spark.at = Date.now();
    const fields = this.sparkFields(d);
    const res = await Promise.all(fields.map((f) => call('GET', `api/iot/devices/${encodeURIComponent(key)}/history?field=${encodeURIComponent(f)}`).catch(() => null)));
    if (this.sel !== key) return;
    fields.forEach((f, i) => { this.spark.data[f] = res[i]?.points || []; });
    this.drawSparks();
  }

  sparkFields(d) {
    const hf = d.hist_fields || [];
    const pri = (f) => (f.startsWith('meter.') ? 0 : /temperature|humidity|pressure|wind_avg/.test(f) ? 1 : f === 'rssi' ? 3 : 2);
    return [...hf].sort((a, b) => pri(a) - pri(b) || a.localeCompare(b)).slice(0, MAX_SPARK);
  }

  // ---------- rendering ----------
  renderHead() {
    const s = this.s || {};
    const run = s.state === 'running';
    this.dot.className = 'dot ' + (this.linkOK === false ? 'lost' : (s.state || 'stopped'));
    const src = String(s.receiver?.source || this.o.getConfig?.()?.iot?.source || '').toUpperCase();
    setText(this.t.state, this.linkOK === false ? 'IoT · LINK LOST: reconnecting' : ['IoT', src, String(s.state || '').toUpperCase(), s.detail].filter(Boolean).join(' · '));
    setIcon(this.pwr, run ? 'stop' : 'play');
    setText(this.pwr.querySelector('span'), run ? 'STOP IOT' : 'START IOT');
    this.pwr.classList.toggle('pri', !run);
    this.renderTake();
    this.syncPreset();
    const st = s.stats || {};
    setText(this.t.ndev, st.devices ?? D);
    setText(this.t.nmine, st.mine ?? D);
    setText(this.t.nev, st.events ?? D);
    setText(this.t.rate, st.rate != null ? (st.rate * 60).toFixed(1) : D);
    const fq = (s.freq_hz || []).map((f) => (f / 1e6).toFixed(2)).join(' / ');
    setText(this.t.freq, fq ? fq + (s.hop_s ? ` · hop ${s.hop_s}s` : '') : D);
    setText(this.t.noise, s.receiver?.noise_db != null ? num(s.receiver.noise_db, 1) + ' dB' : D);
    const bc = st.by_category || {};
    setText(this.cn.all, st.devices ? String(st.devices) : '');
    for (const c of CAT_ORDER) setText(this.cn[c], bc[c] ? String(bc[c]) : '');
  }

  renderTake() {
    const txt = this.running() ? '' : this.o.takeover?.() || '';
    this.t.take.hidden = !txt;
    if (txt) setText(this.t.take.querySelector('span'), txt);
  }

  match(d) {
    if (this.cat !== 'all' && d.category !== this.cat) return false;
    if (!this.q) return true;
    return `${d.model} ${d.id} ${d.label} ${d.channel || ''} ${d.meter?.manufacturer || ''}`.toLowerCase().includes(this.q);
  }

  groupRow(cat) {
    let g = this.groups.get(cat);
    if (!g) {
      const tr = document.createElement('tr');
      tr.className = 'iot-grp';
      tr.innerHTML = `<td colspan="8">${icon(CATS[cat]?.[1] || 'pulse')}<span>${CATS[cat]?.[0] || cat.toUpperCase()}</span><span class="mut"></span></td>`;
      g = { tr, cnt: tr.querySelector('.mut') };
      this.groups.set(cat, g);
    }
    return g;
  }

  row(d) {
    let r = this.rows.get(d.key);
    if (!r) {
      const tr = document.createElement('tr');
      tr.dataset.key = d.key;
      tr.innerHTML = '<td></td><td></td><td></td><td></td><td></td><td class="r"></td><td class="r"></td><td class="r"></td>';
      r = { tr, td: [...tr.children], v: [], cls: '' };
      this.rows.set(d.key, r);
    }
    return r;
  }

  renderTable() {
    const now = this.s?.now || Date.now();
    // stable order inside a group (own devices first, then model/ID) so rows
    // don't jump around under the pointer whenever a sensor transmits
    const list = [...(this.devs?.values() || [])].filter((d) => this.match(d))
      .sort((a, b) => (b.mine - a.mine) || a.model.localeCompare(b.model) || String(a.id).localeCompare(String(b.id), undefined, { numeric: true }) || a.key.localeCompare(b.key));
    const byCat = new Map();
    for (const d of list) {
      if (!byCat.has(d.category)) byCat.set(d.category, []);
      byCat.get(d.category).push(d);
    }
    const nodes = [];
    for (const c of [...CAT_ORDER, ...[...byCat.keys()].filter((k) => !CAT_ORDER.includes(k))]) {
      const ds = byCat.get(c);
      if (!ds?.length) continue;
      const g = this.groupRow(c);
      setText(g.cnt, String(ds.length));
      nodes.push(g.tr);
      for (const d of ds) {
        const r = this.row(d);
        const batt = d.battery_ok == null ? '' : d.battery_ok ? 'OK' : 'LOW';
        const vals = [d.model + (d.channel ? ` ch${d.channel}` : ''), d.id || D, d.label || (d.mine ? 'own' : ''), reading(d), batt,
          d.rssi != null ? num(d.rssi, 1) : D, age(d.last_seen, now), String(d.count)];
        for (let i = 0; i < vals.length; i++) if (r.v[i] !== vals[i]) { r.v[i] = vals[i]; r.td[i].textContent = vals[i]; }
        const stale = now - d.last_seen > 15 * 60e3;
        const cls = [d.mine ? 'mine' : '', stale ? 'stale' : '', d.battery_ok === false ? 'blow' : '', d.key === this.sel ? 'sel' : ''].filter(Boolean).join(' ');
        if (r.cls !== cls) { r.cls = cls; r.tr.className = cls; }
        nodes.push(r.tr);
      }
    }
    for (const [k, r] of this.rows) if (!this.devs?.has(k)) { r.tr.remove(); this.rows.delete(k); }
    const order = nodes.map((n) => n.dataset.key || 'g').join(',') + '|' + [...byCat.keys()].join(',');
    if (order !== this.order) {
      // move only misplaced rows: re-inserting every row (and its <use> icons) makes icons blink
      this.order = order;
      nodes.forEach((n, i) => { if (this.tb.children[i] !== n) this.tb.insertBefore(n, this.tb.children[i] || null); });
      while (this.tb.children.length > nodes.length) this.tb.lastElementChild.remove();
    }
    this.t.empty.hidden = list.length > 0;
    setText(this.t.empty, this.devs?.size ? 'No matches' : this.running() ? 'Listening… no devices heard yet' : 'No devices yet: press START IOT');
    if (this.sel && !this.devs?.has(this.sel)) this.select(null);
  }

  // detail pane: rebuilt only when its layout changes, values written in place
  renderDetail(force) {
    const d = this.sel ? this.devs?.get(this.sel) : null;
    setText(this.t.dkey, d ? d.key : '');
    if (!d) {
      if (this.detSig !== 'none') { this.detSig = 'none'; this.det.innerHTML = '<div class="empty">Select a device</div>'; }
      return;
    }
    const m = d.meter;
    const fkeys = Object.keys(d.fields || {}).filter((k) => k !== 'model').sort();
    const mvals = (m?.values || []).map((v) => v.name + v.storage + (v.function || '') + v.tariff);
    const sparks = this.spark.on ? this.sparkFields(d) : [];
    const sig = JSON.stringify([d.key, !!m, fkeys, mvals, sparks, this.spark.on]);
    const typing = this.lblIn && document.activeElement === this.lblIn && this.det.contains(this.lblIn);
    if (force || (sig !== this.detSig && !typing)) {
      this.detSig = sig;
      const kv = (k, label, cls = '') => `<div class="${cls}"><span class="k">${esc(label)}</span><span class="v" data-d="${esc(k)}"></span></div>`;
      this.det.innerHTML = `
        <div class="dt-h"><span class="cs" data-d="title"></span><span class="hx" data-d="sub"></span><span class="tg" data-d="cat"></span><span class="sp"></span>
          <button class="ib" data-act="forget" data-tip="Forget this device">${icon('trash')}</button></div>
        <div class="iot-own">
          <button class="b iot-minebtn" data-act="mine" data-tip="Mark as your own device: history graphs are kept and own meters can be decoded with your key">${icon('home')}<span data-d="minetxt"></span></button>
          <label class="iot-lbl">LABEL<input data-lbl maxlength="64" placeholder="e.g. Balcony" spellcheck="false"></label>
        </div>
        <div class="dt-g">${kv('freq', 'MHz')}${kv('rssi', 'RSSI dB')}${kv('snr', 'SNR dB')}${kv('count', 'MSGS')}${kv('first', 'FIRST', 'w2')}${kv('last', 'LAST', 'w2')}${kv('proto', 'PROTOCOL')}${kv('batt', 'BATTERY')}</div>
        ${m ? `<div class="iot-meter">
          <div class="iot-mh">${icon('tint')}<span>WIRELESS M-BUS</span><span class="bdg" data-d="enc"></span><span class="bdg" data-d="dec"></span></div>
          <div class="dt-g">${kv('m_man', 'MANUFACTURER', 'w2')}${kv('m_id', 'METER ID', 'w2')}${kv('m_type', 'TYPE', 'w2')}${kv('m_ver', 'VERSION')}${kv('m_acc', 'ACCESS #')}${kv('m_mode', 'SECURITY', 'w4')}${kv('m_st', 'STATUS', 'w2')}${kv('m_err', 'NOTE', 'w2')}</div>
          ${m.values?.length ? `<table class="iot-mv"><tbody>${m.values.map((v, i) => `<tr><td>${esc(v.name.replace(/_/g, ' '))}${v.function ? ' (' + esc(v.function) + ')' : ''}${v.storage ? ` <span class="mut">s${v.storage}</span>` : ''}${v.tariff ? ` <span class="mut">t${v.tariff}</span>` : ''}</td><td class="r" data-d="mv${i}"></td></tr>`).join('')}</tbody></table>`
            : `<p class="hint mut">${m.encrypted ? 'Encrypted. Values are only decoded for your own meter with its key (Settings → IoT → meter keys).' : 'Payload is shown only for meters marked as your own.'}</p>`}
        </div>` : ''}
        <div class="iot-sparks">${this.spark.on ? (sparks.length ? sparks.map((f, i) => `<div class="iot-sp"><span class="k">${esc(f.replace(/^meter\./, '').replace(/_/g, ' '))}</span><span class="v" data-d="sv${i}"></span><canvas data-sp="${i}"></canvas></div>`).join('') : '<p class="hint mut">No numeric history yet.</p>')
          : `<button class="b" data-act="graphs" data-tip="Load the stored history of this device's numeric fields">${icon('timeline-line-chart')}<span>SHOW GRAPHS</span></button>`}</div>
        <h4 class="iot-h4">LATEST PAYLOAD</h4>
        <div class="dt-g iot-pl">${fkeys.map((k) => kv('f_' + k, k, 'w2')).join('')}</div>`;
      this.dv = {}; for (const n of this.det.querySelectorAll('[data-d]')) this.dv[n.dataset.d] = n;
      this.lblIn = this.det.querySelector('[data-lbl]');
      this.lblIn.value = d.label || '';
      const commit = async () => {
        const cur = this.devs?.get(this.sel);
        const v = this.lblIn.value.trim();
        if (!cur || v === (cur.label || '')) return;
        try { const nd = await call('PATCH', `api/iot/devices/${encodeURIComponent(cur.key)}`, { label: v }); this.devs.set(nd.key, { ...cur, ...nd }); this.renderTable(); } catch (e) { this.o.banner?.(e.message); }
      };
      this.lblIn.addEventListener('keydown', (e) => { e.stopPropagation(); if (e.key === 'Enter') { e.preventDefault(); commit(); this.lblIn.blur(); } if (e.key === 'Escape') { this.lblIn.value = this.devs?.get(this.sel)?.label || ''; this.lblIn.blur(); } });
      this.lblIn.addEventListener('blur', commit);
      this.sparkCv = [...this.det.querySelectorAll('canvas[data-sp]')];
      if (this.spark.on) this.drawSparks();
    }
    const v = this.dv, now = this.s?.now || Date.now();
    const set = (k, t) => { if (v[k]) setText(v[k], t === '' || t == null ? D : t); };
    set('title', d.label || d.model);
    set('sub', [d.label ? d.model : '', d.id, d.channel ? 'ch' + d.channel : ''].filter(Boolean).join(' · '));
    set('cat', CATS[d.category]?.[0] || d.category);
    set('minetxt', d.mine ? 'OWN DEVICE' : 'MARK AS OWN');
    this.det.querySelector('.iot-minebtn')?.classList.toggle('on', !!d.mine);
    if (document.activeElement !== this.lblIn && this.lblIn.value !== (d.label || '')) this.lblIn.value = d.label || '';
    set('freq', mhz(d.freq_hz));
    set('rssi', num(d.rssi, 1));
    set('snr', num(d.snr, 1));
    set('count', d.count);
    set('first', `${clock(d.first_seen)} (${age(d.first_seen, now)} ago)`);
    set('last', `${clock(d.last_seen)} (${age(d.last_seen, now)} ago)`);
    set('proto', d.protocol || D);
    set('batt', d.battery_ok == null ? D : d.battery_ok ? 'OK' : 'LOW');
    if (m) {
      set('m_man', m.manufacturer + (m.manufacturer_name ? ' · ' + m.manufacturer_name : ''));
      set('m_id', m.id);
      set('m_type', m.type_text);
      set('m_ver', m.version);
      set('m_acc', m.access);
      set('m_mode', m.mode_text || (m.encrypted ? 'encrypted' : 'none'));
      set('m_st', m.status || D);
      set('m_err', m.error || D);
      set('enc', m.encrypted ? 'ENCRYPTED' : 'PLAIN');
      set('dec', m.decrypted ? 'DECRYPTED' : m.encrypted ? 'NO KEY' : 'HEADER ONLY');
      v.enc?.classList.toggle('on', !!m.encrypted);
      v.dec?.classList.toggle('on', !!m.decrypted);
      (m.values || []).forEach((x, i) => set('mv' + i, `${fmtVal(x.value)}${x.unit ? ' ' + x.unit : ''}`));
    }
    for (const k of fkeys) set('f_' + k, fmtVal(d.fields[k]));
  }

  drawSparks() {
    const d = this.devs?.get(this.sel);
    if (!d || !this.sparkCv) return;
    const fields = this.sparkFields(d);
    this.sparkCv.forEach((cv, i) => {
      const pts = this.spark.data[fields[i]];
      drawSpark(cv, pts);
      const last = pts?.length ? pts[pts.length - 1].v : null;
      if (this.dv['sv' + i]) setText(this.dv['sv' + i], last == null ? D : fmtVal(last));
    });
  }

  renderEvents(evs) {
    // entries are immutable: add new lines at the top, drop old ones
    const fresh = [];
    for (const e of evs) {
      const id = e.t + '|' + e.key;
      if (this.evSeen.has(id)) continue;
      this.evSeen.add(id);
      fresh.push(e);
    }
    if (!fresh.length) { this.t.evempty.hidden = this.evs.children.length > 1; return; }
    for (const e of fresh) {
      const div = document.createElement('div');
      div.className = 'iot-ev' + (e.category === 'meter' ? ' m' : '');
      div.dataset.key = e.key;
      div.dataset.id = e.t + '|' + e.key;
      const d = { fields: e.fields || {}, meter: null };
      const txt = e.category === 'meter' ? [e.fields?.M, e.fields?.type_string].filter(Boolean).join(' · ') : reading(d);
      div.innerHTML = `<span class="mut">${esc(clock(e.t))}</span><span class="em">${esc(e.model)}</span><span>${esc(e.id || '')}${e.channel ? ' ch' + esc(e.channel) : ''}</span><span class="et">${esc(txt === D ? '' : txt)}</span><span class="mut r">${e.rssi != null ? esc(num(e.rssi, 1)) : ''}</span>`;
      this.evs.insertBefore(div, this.t.evempty.nextSibling);
    }
    const items = this.evs.querySelectorAll('.iot-ev');
    for (let i = 40; i < items.length; i++) { this.evSeen.delete(items[i].dataset.id); items[i].remove(); }
    this.t.evempty.hidden = true;
  }

  renderReceiver() {
    const r = this.s?.receiver || {};
    const s = this.s || {};
    setText(this.rv.source, [r.source, r.device_index != null ? '#' + r.device_index : '', r.device_name].filter((x) => x !== '' && x != null).join(' · ') || D);
    setText(this.rv.tuner, r.tuner || D);
    setText(this.rv.center, r.center_hz ? (r.center_hz / 1e6).toFixed(3) : D);
    setText(this.rv.rate, r.sample_rate ? (r.sample_rate / 1000).toFixed(0) : D);
    setText(this.rv.gain, r.gain_db != null ? r.gain_db.toFixed(1) + ' dB' : String(r.gain || 'auto').toUpperCase());
    const up = r.uptime_s;
    setText(this.rv.up, up ? `${Math.floor(up / 3600)}:${String(Math.floor(up / 60) % 60).padStart(2, '0')}:${String(Math.floor(up % 60)).padStart(2, '0')}` : D);
    setText(this.rv.keys, `${s.meter_keys ?? 0} configured${s.bad_meter_keys ? ` · ${s.bad_meter_keys} invalid (ignored)` : ''}`);
  }
}

// ---------- settings section (used by settings.js) ----------
// Source/dongle/gain/ppm/bias-tee/autostart are handled by the shared
// hardware rows (prefix iot_); this fills the IoT-specific part.
export function iotSettingsOpen(F, c) {
  const a = c.iot;
  if (!a) return;
  F.iot_preset.value = a.freq_hz?.length ? 'custom' : (a.preset || '433');
  F.iot_freqs.value = (a.freq_hz || []).map((f) => (f / 1e6).toFixed(3)).join(', ');
  F.iot_hop.value = a.hop_s || 30;
  F.iot_expire.value = a.expire_min ?? 360;
  const box = document.getElementById('s-iot-keys');
  box.replaceChildren();
  for (const k of a.meter_keys || []) addKeyRow(box, k);
}

export function iotAddKeyRow() { addKeyRow(document.getElementById('s-iot-keys'), { id: '', key: '', label: '' }); }

function addKeyRow(box, k) {
  const row = document.createElement('div');
  row.className = 'row iot-krow';
  const saved = !!k.key;
  row.dataset.saved = saved ? '1' : '';
  row.dataset.origId = k.id || '';
  row.innerHTML = `<label>METER ID<input data-k="id" maxlength="8" spellcheck="false" placeholder="12345678"></label>
    <label class="w">KEY (32 hex)<input data-k="key" type="password" autocomplete="off" spellcheck="false" maxlength="40"></label>
    <label>LABEL<input data-k="label" maxlength="64" spellcheck="false"></label>
    <button type="button" class="ib" data-tip="Remove this key">${icon('trash')}</button>`;
  row.querySelector('[data-k="id"]').value = k.id || '';
  row.querySelector('[data-k="label"]').value = k.label || '';
  row.querySelector('[data-k="key"]').placeholder = saved ? 'saved (hidden)' : 'not set';
  row.querySelector('button').addEventListener('click', () => row.remove());
  box.appendChild(row);
}

// returns an error string, or '' after writing the IoT fields into cfg
export function iotSettingsSave(F, cfg) {
  if (!cfg.iot) return '';
  const p = F.iot_preset.value;
  if (p === 'custom') {
    const fs = F.iot_freqs.value.split(/[ ,;]+/).filter(Boolean).map(Number);
    if (!fs.length || fs.some((f) => !isFinite(f) || f < 24 || f > 1766)) return 'IoT: custom frequencies in MHz (24–1766), comma-separated';
    cfg.iot.freq_hz = fs.map((f) => Math.round(f * 1e6));
  } else {
    cfg.iot.preset = p;
    cfg.iot.freq_hz = [];
  }
  const hop = parseInt(F.iot_hop.value, 10);
  if (!(hop >= 5 && hop <= 3600)) return 'IoT: hop interval 5–3600 s';
  cfg.iot.hop_s = hop;
  const exp = parseInt(F.iot_expire.value, 10);
  if (!(exp >= 0 && exp <= 525600)) return 'IoT: forget after 0–525600 minutes';
  cfg.iot.expire_min = exp;
  const keys = [];
  for (const row of document.querySelectorAll('#s-iot-keys .iot-krow')) {
    const id = row.querySelector('[data-k="id"]').value.trim().toUpperCase();
    const typed = row.querySelector('[data-k="key"]').value.replace(/\s+/g, '');
    const label = row.querySelector('[data-k="label"]').value.trim();
    if (!id && !typed) continue;
    if (!/^[0-9A-F]{1,8}$/.test(id)) return `IoT meter key: meter ID "${id}" must be up to 8 digits`;
    let key = typed;
    if (!key) {
      // keep the stored key only for the same meter ID (the server pairs masked keys by ID)
      if (!row.dataset.saved || row.dataset.origId.toUpperCase() !== id) return `IoT meter key for ${id}: enter the 32-digit hex key`;
      key = REDACTED;
    } else if (!/^[0-9a-fA-F]{32}$/.test(key)) return `IoT meter key for ${id}: 32 hex digits (AES-128)`;
    keys.push({ id, key, label });
  }
  cfg.iot.meter_keys = keys;
  return '';
}
