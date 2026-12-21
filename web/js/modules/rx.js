// RX view: receiver/dongle quality stats, history sparklines and polar
// range plot. All fields are optional; missing values render as "—".
import { api } from '../api.js';
import { prefs } from '../prefs.js';
import { pal } from '../theme.js';
import { icon } from '../icons.js';
import * as U from '../units.js';

const D = '—';
const num = (v, d = 1) => (v == null || !isFinite(v) ? D : Number(v).toFixed(d));
const int = (v) => (v == null || !isFinite(v) ? D : Math.round(v).toLocaleString('en-US'));

// Attached dongles and which module holds each one, shared by all RX views.
const devStore = {
  list: null, err: null, at: 0, subs: new Set(), busy: false,
  async refresh(force) {
    if (this.busy || (!force && Date.now() - this.at < 4000)) return;
    this.busy = true;
    try { const d = await api.get('api/devices'); this.list = Array.isArray(d) ? d : []; this.err = null; } catch (e) { this.list = null; this.err = e.message; }
    this.at = Date.now();
    this.busy = false;
    for (const fn of this.subs) fn();
  },
};

// opts: { mod, name, histUrl, objIcon, objLabel, objKey, getModules }
export class RXView {
  constructor(el, opts = {}) {
    this.o = { mod: 'adsb', name: 'ADS-B', histUrl: 'api/adsb/stats/history', objIcon: 'airplane', objLabel: 'AIRCRAFT', objKey: 'aircraft', getModules: () => [], ...opts };
    const ais = this.o.mod === 'ais';
    this.el = el;
    this.rx = null;
    this.stats = null;
    this.hist = [];
    el.innerHTML = `
      <section class="rx-sec"><h3>${icon('cell-tower')}TUNER</h3><div class="rx-g">
        ${this.f('freq', 'FREQUENCY')}${this.f('sr', 'SAMPLE RATE')}${this.f('gain', 'GAIN')}
        ${this.f('ppm', 'PPM')}${this.f('tuner', 'TUNER')}${this.f('dev', 'DEVICE')}
        ${this.f('src', 'SOURCE')}${this.f('up', 'UPTIME')}${this.f('drop', 'DROPPED SAMPLES')}
        ${this.f('bt', 'BIAS-TEE')}
      </div></section>
      <section class="rx-sec"><h3>${icon('signal-search')}SIGNAL <span class="mut">dBFS, not calibrated to dBm</span></h3><div class="rx-g">
        ${this.f('sig', 'SIGNAL', true)}${this.f('noise', 'NOISE', true)}${this.f('snr', 'SNR')}
        ${this.f('peak', 'PEAK')}${this.f('strong', 'STRONG >-3dBFS')}
      </div><div class="rx-warn" data-w="strong" hidden>${icon('warning-sign')}<span>Over 10% strong signals: gain is probably too high, try lowering it.</span></div></section>
      <section class="rx-sec"><h3>${icon('pulse')}MESSAGES</h3><div class="rx-g">
        ${this.f('rate', 'MSG/S')}${this.f('total', 'TOTAL')}${this.f('valid', 'VALID')}
        ${ais ? this.f('cha', 'CH A 161.975') + this.f('chb', 'CH B 162.025') : this.f('fixed', 'CRC FIXED')}${this.f('rej', 'CRC FAIL')}${ais ? '' : this.f('pre', 'PREAMBLES')}
      </div></section>
      <section class="rx-sec"><h3>${icon(this.o.objIcon)}${this.o.objLabel}</h3><div class="rx-g">
        ${this.f('acnow', 'NOW')}${this.f('acu', 'UNIQUE')}${this.f('range', 'MAX RANGE')}
      </div></section>
      <section class="rx-sec"><h3>${icon('antenna')}DONGLES <span class="mut">who holds which device</span></h3><div class="rx-dev" data-dev></div></section>
      <section class="rx-sec"><h3>${icon('timeline-line-chart')}LAST 60 MIN</h3>
        ${this.s('rate', 'MSG/S')}${this.s('aircraft', this.o.objLabel)}${this.s('signal', 'SIGNAL / NOISE dBFS')}
      </section>
      <section class="rx-sec"><h3>${icon('target')}RANGE BY BEARING</h3><div class="polar"><canvas data-c="polar"></canvas></div></section>
      ${this.o.nmeaUrl ? `<section class="rx-sec"><h3>${icon('code-block')}RAW NMEA <span class="mut">last 50</span></h3><pre class="nmea" data-nmea>${D}</pre></section>` : ''}`;
    this.v = {};
    for (const n of el.querySelectorAll('[data-f]')) this.v[n.dataset.f] = n;
    this.m = {};
    for (const n of el.querySelectorAll('[data-m]')) this.m[n.dataset.m] = n;
    this.c = {};
    for (const n of el.querySelectorAll('[data-c]')) this.c[n.dataset.c] = n;
    this.sl = {};
    for (const n of el.querySelectorAll('[data-sl]')) this.sl[n.dataset.sl] = n;
    this.warn = el.querySelector('[data-w="strong"]');
    this.devEl = el.querySelector('[data-dev]');
    devStore.subs.add(() => { if (this.visible) this.renderDevices(); });
    prefs.on('theme', () => this.draw());
    prefs.on('units', () => { if (this.visible) this.render(); });
    this.histOK = true;
    this.enabled = !this.o.lazy; // lazy views poll only once their module is live
    if (this.enabled) this.fetchHistory();
    // poll slowly if the backend doesn't provide history (yet)
    setInterval(() => { if (this.enabled && (this.histOK || Math.random() < 0.1)) this.fetchHistory(); }, 30000);
    setInterval(() => { if (this.visible) devStore.refresh(); }, 5000);
    this.nmeaEl = el.querySelector('[data-nmea]');
    if (this.nmeaEl) setInterval(() => { if (this.visible && this.enabled) this.fetchNmea(); }, 3000);
  }

  async fetchNmea() {
    let rows;
    try { rows = await api.get(this.o.nmeaUrl); } catch { return; }
    if (!Array.isArray(rows)) return;
    const atBottom = this.nmeaEl.scrollTop + this.nmeaEl.clientHeight >= this.nmeaEl.scrollHeight - 4;
    const txt = rows.map((r) => {
      const t = r.t ? new Date(r.t).toISOString().slice(11, 19) : '--:--:--';
      return `${t} ${r.channel || ' '} ${r.signal_dbfs != null ? Number(r.signal_dbfs).toFixed(1).padStart(6) : '     -'}  ${r.sentence || ''}`;
    }).join('\n') || 'no messages yet';
    if (this.nmeaEl.textContent !== txt) {
      this.nmeaEl.textContent = txt;
      if (atBottom) this.nmeaEl.scrollTop = this.nmeaEl.scrollHeight;
    }
  }

  enable(on) {
    if (on === this.enabled) return;
    this.enabled = on;
    if (on) this.fetchHistory();
  }

  f(id, label, meter) {
    return `<div><span class="k">${label}</span><span class="v" data-f="${id}">${D}</span>${meter ? `<div class="meter"><i data-m="${id}"></i></div>` : ''}</div>`;
  }
  s(id, label) {
    return `<div class="spark"><div class="sl"><span>${label}</span><span data-sl="${id}">${D}</span></div><canvas data-c="${id}"></canvas></div>`;
  }

  get visible() { return !this.el.hidden && this.el.offsetParent !== null; }

  async fetchHistory() {
    try {
      const h = await api.get(this.o.histUrl);
      this.hist = Array.isArray(h) ? h : [];
      this.histOK = true;
    } catch { this.hist = []; this.histOK = false; }
    if (this.visible) this.drawSparks();
  }

  update(snap, count) {
    this.rx = snap.receiver || null;
    this.stats = snap.stats || null;
    this.count = count;
    if (this.visible) this.render();
  }

  set(id, txt) { const n = this.v[id]; if (n && n.innerHTML !== txt) n.innerHTML = txt; }

  render() {
    const r = this.rx || {}, s = this.stats || {};
    const sm = (v, u) => (v === D ? D : `${v} <small>${u}</small>`);
    this.set('freq', sm(r.center_hz ? (r.center_hz / 1e6).toFixed(3) : D, 'MHz'));
    this.set('sr', sm(r.sample_rate ? (r.sample_rate / 1e6).toFixed(3) : D, 'Msps'));
    this.set('gain', r.gain_db == null ? (/rtl/.test(r.source || '') ? 'auto' : D) : sm(num(r.gain_db), 'dB'));
    this.set('ppm', r.ppm == null ? D : String(r.ppm));
    this.set('tuner', r.tuner ? escHtml(r.tuner) : D);
    this.set('dev', r.device_index == null ? (r.device ? escHtml(r.device) : D) : '#' + r.device_index + (r.device_serial ? ` <small>SN ${escHtml(r.device_serial)}</small>` : ''));
    this.set('src', r.source ? escHtml(r.source) : D);
    this.set('up', r.uptime_s == null ? D : U.dur(r.uptime_s));
    this.set('drop', int(r.samples_dropped));
    this.set('bt', r.bias_tee == null ? D : r.bias_tee ? '<b class="hot">ON</b>' : 'OFF');
    this.set('sig', sm(num(r.signal_dbfs), 'dBFS'));
    this.set('noise', sm(num(r.noise_dbfs), 'dBFS'));
    const snr = r.signal_dbfs != null && r.noise_dbfs != null ? r.signal_dbfs - r.noise_dbfs : null;
    this.set('snr', sm(num(snr), 'dB'));
    this.set('peak', sm(num(r.peak_dbfs), 'dBFS'));
    this.set('strong', sm(num(r.strong_pct), '%'));
    this.warn.hidden = !(r.strong_pct > 10);
    for (const k of ['sig', 'noise']) {
      const v = k === 'sig' ? r.signal_dbfs : r.noise_dbfs;
      if (this.m[k]) this.m[k].style.width = v == null ? '0' : Math.max(0, Math.min(100, (v + 50) * 2)) + '%';
    }
    const rate = r.rate ?? s.rate;
    this.set('rate', num(rate));
    this.set('total', int(r.msgs_total ?? s.messages));
    const pct = (v) => (v != null && r.msgs_total ? ` <small>${((v / r.msgs_total) * 100).toFixed(1)}%</small>` : '');
    this.set('valid', int(r.msgs_valid) + pct(r.msgs_valid));
    this.set('fixed', int(r.msgs_fixed) + pct(r.msgs_fixed));
    const ch = channelCounts(r);
    this.set('cha', ch.A == null ? D : int(ch.A) + pct(ch.A));
    this.set('chb', ch.B == null ? D : int(ch.B) + pct(ch.B));
    this.set('rej', int(r.msgs_rejected) + pct(r.msgs_rejected));
    this.set('pre', r.preambles != null ? int(r.preambles) : '—');
    const k = this.o.objKey;
    this.set('acnow', int(r[k + '_now'] ?? s[k] ?? this.count));
    this.set('acu', int(r[k + '_unique']));
    this.set('range', r.max_range_nm == null ? D : sm(U.dist(r.max_range_nm, 0), U.unitLabel.dist()));
    this.drawPolar();
  }

  show() { this.render(); this.drawSparks(); this.renderDevices(); devStore.refresh(true); if (this.nmeaEl && this.enabled) this.fetchNmea(); }

  renderDevices() {
    const el = this.devEl;
    const L = devStore.list;
    if (!L) {
      const t = devStore.err ? 'Device list unavailable: ' + devStore.err : 'Loading…';
      if (el.textContent !== t) el.innerHTML = `<div class="mut rx-pad">${escHtml(t)}</div>`;
      return;
    }
    if (!L.length) { el.innerHTML = '<div class="mut rx-pad">No RTL-SDR dongles found.</div>'; return; }
    const names = {};
    for (const m of this.o.getModules() || []) names[m.id] = m.name;
    const mine = this.rx?.device_index;
    const html = '<table class="devt"><tbody>' + L.map((d) => {
      const holders = Array.isArray(d.in_use_by) ? d.in_use_by : d.in_use_by ? [d.in_use_by] : [];
      const who = holders.length ? holders.map((h) => escHtml(names[h] || String(h).toUpperCase())).join(', ') : '<span class="mut">free</span>';
      const me = holders.includes(this.o.mod) || (mine != null && mine === d.index && holders.length === 0);
      return `<tr class="${me ? 'me' : ''}"><td>#${escHtml(d.index)}</td><td class="dn">${escHtml(d.name || 'RTL-SDR')}</td><td class="mut">SN ${escHtml(d.serial || '—')}</td><td class="r">${who}</td></tr>`;
    }).join('') + '</tbody></table>';
    if (el.innerHTML !== html) el.innerHTML = html;
  }
  draw() { if (this.visible) { this.drawSparks(); this.drawPolar(); } }

  drawSparks() {
    const h = this.hist;
    const last = (k) => { for (let i = h.length - 1; i >= 0; i--) if (h[i][k] != null) return h[i][k]; return null; };
    this.sl.rate.textContent = num(last('rate'));
    const k = this.o.objKey;
    this.sl.aircraft.textContent = int(last(k));
    const sg = last('signal_dbfs'), nz = last('noise_dbfs');
    this.sl.signal.textContent = `${num(sg)} / ${num(nz)}`;
    spark(this.c.rate, [h.map((x) => x.rate)]);
    spark(this.c.aircraft, [h.map((x) => x[k]), h.map((x) => x.with_pos)]);
    spark(this.c.signal, [h.map((x) => x.signal_dbfs), h.map((x) => x.noise_dbfs)]);
  }

  drawPolar() {
    const cv = this.c.polar;
    const ctx = fit(cv);
    if (!ctx) return;
    const p = pal(), W = cv.clientWidth, H = cv.clientHeight;
    const cx = W / 2, cy = H / 2, R = Math.min(W, H) / 2 - 14;
    const rb = Array.isArray(this.rx?.range_by_bearing) ? this.rx.range_by_bearing : null;
    const max = rb ? Math.max(0, ...rb.map((x) => x || 0)) : 0;
    const step = max > 250 ? 100 : 50;
    const top = Math.max(step, Math.ceil(max / step) * step);
    ctx.strokeStyle = p.grid; ctx.fillStyle = p.axis; ctx.lineWidth = 1;
    ctx.font = '9px ui-monospace, Menlo, monospace'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
    for (let d = step; d <= top; d += step) {
      ctx.beginPath(); ctx.arc(cx, cy, (R * d) / top, 0, 2 * Math.PI); ctx.stroke();
      ctx.fillText(U.dist(d, 0), cx + 2 + (R * d) / top * Math.SQRT1_2, cy - (R * d) / top * Math.SQRT1_2);
    }
    for (let b = 0; b < 360; b += 30) {
      const a = (b - 90) * Math.PI / 180;
      ctx.beginPath(); ctx.moveTo(cx, cy); ctx.lineTo(cx + R * Math.cos(a), cy + R * Math.sin(a)); ctx.stroke();
    }
    for (const [t, b] of [['N', 0], ['E', 90], ['S', 180], ['W', 270]]) {
      const a = (b - 90) * Math.PI / 180;
      ctx.fillText(t, cx + (R + 8) * Math.cos(a), cy + (R + 8) * Math.sin(a));
    }
    if (!rb || !max) {
      ctx.fillText('no range data yet', cx, cy + 12);
      return;
    }
    const n = rb.length, w = (2 * Math.PI) / n;
    ctx.beginPath();
    for (let i = 0; i < n; i++) {
      const r = (R * (rb[i] || 0)) / top;
      const a0 = i * w - Math.PI / 2;
      ctx.arc(cx, cy, r, a0, a0 + w);
    }
    ctx.closePath();
    ctx.fillStyle = p.sparkFill; ctx.fill();
    ctx.strokeStyle = p.cov; ctx.lineWidth = 1.5; ctx.stroke();
  }
}

// per-channel AIS counts; accepts {channels:{A:n,B:n}}, [{name|channel, msgs|count}], or msgs_a/msgs_b
function channelCounts(r) {
  const out = { A: null, B: null };
  const c = r.channels;
  if (Array.isArray(c)) {
    for (const x of c) { const n = String(x.name ?? x.channel ?? x.id ?? '').toUpperCase(); if (n in out) out[n] = x.msgs ?? x.count ?? x.messages ?? null; }
  } else if (c && typeof c === 'object') {
    for (const [k, v] of Object.entries(c)) { const n = k.toUpperCase(); if (n in out) out[n] = typeof v === 'object' ? (v?.msgs ?? v?.count ?? null) : v; }
  }
  out.A ??= r.msgs_a ?? r.channel_a ?? null;
  out.B ??= r.msgs_b ?? r.channel_b ?? null;
  return out;
}

function escHtml(s) { return String(s).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`); }

function fit(cv) {
  const w = cv.clientWidth, h = cv.clientHeight;
  if (!w || !h) return null;
  const dpr = window.devicePixelRatio || 1;
  if (cv.width !== Math.round(w * dpr) || cv.height !== Math.round(h * dpr)) {
    cv.width = Math.round(w * dpr); cv.height = Math.round(h * dpr);
  }
  const ctx = cv.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, w, h);
  return ctx;
}

// series[0] is drawn filled, series[1] (optional) as a thin dim line
function spark(cv, series) {
  const ctx = fit(cv);
  if (!ctx) return;
  const p = pal(), W = cv.clientWidth, H = cv.clientHeight;
  const all = series.flat().filter((v) => v != null && isFinite(v));
  ctx.strokeStyle = p.grid; ctx.lineWidth = 1;
  ctx.beginPath(); ctx.moveTo(0, H - 0.5); ctx.lineTo(W, H - 0.5); ctx.stroke();
  if (all.length < 2) {
    ctx.fillStyle = p.axis; ctx.font = '9px ui-monospace, Menlo, monospace'; ctx.textBaseline = 'middle';
    ctx.fillText('collecting…', 2, H / 2);
    return;
  }
  let lo = Math.min(...all), hi = Math.max(...all);
  if (lo >= 0 && lo < hi * 0.5) lo = 0;
  if (hi - lo < 1e-9) { hi += 1; lo -= 1; }
  const n = Math.max(...series.map((s) => s.length));
  const X = (i) => (n <= 1 ? W : (i / (n - 1)) * (W - 1));
  const Y = (v) => H - 2 - ((v - lo) / (hi - lo)) * (H - 4);
  series.forEach((s, si) => {
    ctx.beginPath();
    let started = false, first = 0, lastX = 0;
    s.forEach((v, i) => {
      if (v == null || !isFinite(v)) return;
      if (!started) { ctx.moveTo(X(i), Y(v)); started = true; first = X(i); } else ctx.lineTo(X(i), Y(v));
      lastX = X(i);
    });
    if (!started) return;
    ctx.strokeStyle = si === 0 ? p.spark : p.axis;
    ctx.lineWidth = si === 0 ? 1.5 : 1;
    ctx.stroke();
    if (si === 0) {
      ctx.lineTo(lastX, H); ctx.lineTo(first, H); ctx.closePath();
      ctx.fillStyle = p.sparkFill; ctx.fill();
    }
  });
}
