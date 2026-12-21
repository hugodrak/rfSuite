// DVB-T/T2 module: full-page view (no map). UHF band spectrum from the
// last sweep (multiplex blocks labelled channel/system, waterfall = scan
// history), the multiplex table, a detail card with every decoded
// parameter (CP mode/GI, P1 S1/S2, TPS, CFO, SNR/MER, confidence, what was
// measured vs inferred) and, with an MPEG-TS input, the services with
// now/next. State and spectrum stream only while the page is shown; every
// renderer patches the DOM in place.
import { icon, setIcon } from '../icons.js';
import { LiveTable, DetailCard } from './common.js';
import { Spectrum } from './spectrum.js';
import { D, num, mhz, setText, setW, call, PageStreams, gainOptions, syncGain, upt, renderRunHead, renderTake, renderOffline } from './radio.js';

const chHz = (ch) => 306e6 + 8e6 * ch;
const chOf = (hz) => Math.round((hz - 306e6) / 8e6);
const SYS_SHORT = { 'DVB-T': 'T', 'DVB-T2': 'T2', 'T2-Lite': 'T2L', 'DVB-T2?': 'T2?', unknown: '?', none: '–' };
const SVC_TYPE = { 1: 'SD TV', 2: 'radio', 0x0a: 'radio', 0x0c: 'data', 0x11: 'HD TV', 0x16: 'SD TV', 0x19: 'HD TV', 0x1f: 'UHD TV', 0x20: 'UHD TV' };
const PHASE = { sweep: 'SWEEP', analyze: 'ANALYSE' };
const hm = (ms) => (ms ? new Date(ms).toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' }) : '');
const evTxt = (e) => (e ? `${hm(e.start_ms)} ${e.name || ''}`.trim() : D);

export class TV {
  // opts: { root, getConfig, saveMerged, startStop(), takeover() -> text, banner, onSnapshot, onLink }
  constructor(opts) {
    this.id = 'tv';
    this.page = true;
    this.icon = 'mobile-video';
    this.o = opts;
    this.root = opts.root;
    this.s = null;
    this.sel = null;
    this.started = false;
    this.visible = false;
    this.muxes = new Map();
    this.svcs = new Map();
    this.markers = [];
    this.build();
    this.streams = new PageStreams('api/tv', {
      onState: (s) => this.ingest(s), onSpectrum: (f) => { if (f.seq !== this.seq) { this.seq = f.seq; this.spec.push(f); } }, // a waterfall row per sweep update
      onLink: (ok) => { this.linkOK = ok; opts.onLink?.(ok); this.renderHead(); }, tag: 'tv',
    });
  }

  build() {
    const r = this.root;
    r.innerHTML = `
    <div class="fm-main tv-main">
      <div class="fm-head">
        <button class="b fm-pwr pri" data-act="power">${icon('play')}<span>START DVB-T</span></button>
        <span class="fm-st"><i class="dot stopped"></i><span data-t="state">DVB-T · waiting for data</span></span>
        <span class="fm-take" data-t="take" hidden>${icon('warning-sign')}<span></span></span>
        <span class="sp"></span>
        <span class="fm-keys mut" data-tip="Keyboard: Space scan / cancel · A analyse the selected channel · ↑/↓ select · Esc deselect">${icon('info-sign')}KEYS</span>
        <button class="b" data-act="scan" data-tip="Sweep UHF 21–48 (470–694 MHz) and analyse every occupied channel (Space)">${icon('search')}<span>SCAN</span></button>
      </div>
      <div class="fm-scanp" data-t="scanp" hidden><div class="bar"><i data-b="scan"></i></div><span data-t="scantxt"></span></div>
      <section class="fm-spec tv-spec">
        <canvas class="fm-sc" data-c="spec"></canvas>
        <canvas class="fm-wf" data-c="wf"></canvas>
        <div class="fm-off" data-t="off" hidden></div>
      </section>
      <div class="tw tv-tw">
        <table class="tv-mt"></table>
        <div class="empty" data-t="empty">No multiplexes yet: press SCAN</div>
      </div>
    </div>
    <aside class="fm-side">
      <section class="rx-sec">
        <h3>${icon('mobile-video')}MULTIPLEX<span class="sp"></span><span class="mut" data-t="mcount"></span></h3>
        <div class="tv-det" data-det></div>
        <div class="tv-notes" data-t="notes" hidden></div>
        <div class="empty" data-t="detempty">Select a multiplex (table or spectrum)</div>
      </section>
      <section class="rx-sec tv-tssec" data-t="tssec" hidden>
        <h3>${icon('feed')}SERVICES <span class="mut" data-t="tsinfo"></span></h3>
        <div class="tw tv-stw"><table class="tv-st"></table><div class="empty" data-t="svcempty">No services yet</div></div>
        <div class="tv-nit mut" data-t="nit"></div>
      </section>
      <section class="rx-sec">
        <h3>${icon('antenna')}RECEIVER</h3>
        <div class="dt-g">
          <div class="w2"><span class="k">SOURCE</span><span class="v" data-r="src">${D}</span></div>
          <div class="w2"><span class="k">TUNER</span><span class="v" data-r="tuner">${D}</span></div>
          <div><span class="k">CENTER MHz</span><span class="v" data-r="center">${D}</span></div>
          <div><span class="k">RATE MS/s</span><span class="v" data-r="rate">${D}</span></div>
          <div><span class="k">IQ dBFS</span><span class="v" data-r="iq">${D}</span></div>
          <div><span class="k">CLIP %</span><span class="v" data-r="clip">${D}</span></div>
          <div><span class="k">PPM</span><span class="v" data-r="ppm">${D}</span></div>
          <div><span class="k">FLOOR dBFS</span><span class="v" data-r="floor">${D}</span></div>
          <div class="w2"><span class="k">UPTIME</span><span class="v" data-r="up">${D}</span></div>
        </div>
        <div class="fm-gain"><label>GAIN<select data-gain>${gainOptions('auto (range)')}</select></label></div>
        <p class="hint mut" data-t="hw"></p>
      </section>
    </aside>`;
    const q = (s) => r.querySelector(s);
    this.t = {}; for (const n of r.querySelectorAll('[data-t]')) this.t[n.dataset.t] = n;
    this.rv = {}; for (const n of r.querySelectorAll('[data-r]')) this.rv[n.dataset.r] = n;
    this.bar = q('[data-b="scan"]');
    this.dot = q('.fm-st .dot');
    this.pwr = q('[data-act="power"]');
    this.scanBtn = q('[data-act="scan"]');
    this.gainSel = q('[data-gain]');
    this.spec = new Spectrum({
      spec: q('[data-c="spec"]'), wf: q('[data-c="wf"]'),
      onTune: (hz) => this.pickCh(chOf(hz)),
      tuned: () => (this.sel ? chHz(this.sel) : null),
      markers: () => this.markers,
      snap: (hz) => chHz(Math.max(21, Math.min(69, chOf(hz)))),
      bw: 3.805e6,
      fstep: 8e6, fbase: 470e6,
      label: (hz) => `CH ${chOf(hz)} · ${(hz / 1e6).toFixed(0)} MHz`,
    });
    this.table = new LiveTable({
      table: q('.tv-mt'), empty: this.t.empty, count: this.t.mcount, key: (m) => String(m.channel), sortPref: 'tvSort',
      descKeys: ['pwr', 'cn', 'snr'], noun: 'multiplexes', match: () => true, onPick: (id) => this.pickCh(Number(id)),
      rowClass: (m) => (m.analysis ? '' : 'stale'),
      sortVal: (m, k) => ({ ch: m.channel, pwr: m.power_dbfs, cn: m.cn_db, sys: m.analysis?.system, snr: m.analysis?.cp?.snr_db }[k]),
      cols: [
        { k: 'ch', label: 'CH', w: '38px', get: (m) => String(m.channel) },
        { k: 'mhz', label: 'MHz', cls: 'r', w: '52px', get: (m) => mhz(m.center_hz, 0) },
        { k: 'sys', label: 'SYSTEM', w: '74px', get: (m) => m.analysis?.system || (m.occupied ? 'not analysed' : D) },
        { k: 'mode', label: 'FFT · GI', w: '96px', get: (m) => [m.analysis?.fft, m.analysis?.gi].filter(Boolean).join(' · ') || D },
        { k: 'sig', label: 'SIGNALLING', tip: 'DVB-T: TPS constellation / code rate / cell ID · DVB-T2: S1 / S2 from P1', get: (m) => sigTxt(m.analysis) },
        { k: 'pwr', label: 'dBFS', cls: 'r', w: '52px', tip: 'Channel power over 7.61 MHz (dBFS at the sweep gain, not calibrated)', get: (m) => num(m.power_dbfs, 1) },
        { k: 'cn', label: 'C/N', cls: 'r', w: '46px', tip: 'Median PSD above the band noise floor (dB)', get: (m) => num(m.cn_db, 1) },
        { k: 'snr', label: 'SNR', cls: 'r', w: '46px', tip: 'From the cyclic-prefix correlation (dB)', get: (m) => num(m.analysis?.cp?.snr_db, 1) },
        { k: 'conf', label: 'CONF', w: '52px', get: (m) => (m.analysis?.confidence || D).toUpperCase() },
      ],
    });
    this.det = new DetailCard(q('[data-det]'), (a) => this.act(a));
    this.svcTable = new LiveTable({
      table: q('.tv-st'), empty: this.t.svcempty, count: this.t.tsinfo, key: (s) => String(s.sid), sortPref: 'tvSvcSort',
      noun: 'services', match: () => true, onPick: () => {}, rowClass: (s) => (s.scrambled ? 'stale' : ''),
      sortVal: (s, k) => ({ sid: s.sid, name: s.name, type: s.type }[k]),
      cols: [
        { k: 'sid', label: 'SID', w: '44px', get: (s) => String(s.sid) },
        { k: 'name', label: 'SERVICE', get: (s) => s.name || D },
        { k: 'type', label: 'TYPE', w: '52px', get: (s) => SVC_TYPE[s.type] || (s.type ? '0x' + s.type.toString(16) : D) },
        { k: 'now', label: 'NOW', get: (s) => evTxt(s.now) },
        { k: 'next', label: 'NEXT', get: (s) => evTxt(s.next) },
      ],
    });
    r.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (b && !b.closest('[data-det]')) this.act(b.dataset.act);
    });
    this.gainSel.addEventListener('change', () => this.setGain(this.gainSel.value));
  }

  // ---------- page-module interface (app.js) ----------
  connect() { this.started = true; this.streams.start(); }
  disconnect() { this.started = false; this.streams.stop(); }
  show(on) {
    this.visible = on;
    this.root.hidden = !on;
    this.spec.setActive(on);
    this.streams.show(on);
  }
  onConfig() { if (this.s) this.renderHead(); }
  counts() { return { n: this.muxes.size, pos: [...this.muxes.values()].filter((m) => m.analysis && m.analysis.system !== 'none').length }; }
  setVisible() {}
  hitTest() { return null; }
  select(id) { this.pickCh(id); }
  fitAll() {}
  focusSearch() {}
  escape() { this.pickCh(null); }
  running() { return this.s?.state === 'running'; }
  onKey(e) {
    if (e.key === ' ') { this.act('scan'); return true; }
    if (e.key === 'a' || e.key === 'A') { if (this.sel) this.act('analyze'); return true; }
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      const l = this.table.list;
      if (!l.length) return true;
      const i = l.findIndex((m) => m.channel === this.sel);
      const j = i < 0 ? 0 : Math.max(0, Math.min(l.length - 1, i + (e.key === 'ArrowDown' ? 1 : -1)));
      this.pickCh(l[j].channel);
      this.table.scrollTo(String(l[j].channel));
      return true;
    }
    return false;
  }

  // ---------- data ----------
  ingest(s) {
    this.s = s;
    this.muxes = new Map((s.muxes || []).map((m) => [String(m.channel), m]));
    this.svcs = new Map((s.ts?.services || []).map((x) => [String(x.sid), x]));
    this.o.onSnapshot?.(s);
    if (!this.visible) return;
    this.markers = (s.muxes || []).map((m) => ({
      hz: m.center_hz, open: true, hot: m.channel === this.sel,
      label: `${m.channel} ${SYS_SHORT[m.analysis?.system] ?? '·'}`,
    }));
    this.spec.dirty = true;
    this.renderHead();
    this.table.render(this.muxes);
    this.renderDetail();
    this.renderTS();
    this.renderReceiver();
  }

  async act(a) {
    try {
      if (a === 'power') { await this.o.startStop?.(); return; }
      if (a === 'scan') {
        const busy = this.s?.scan?.running;
        const s = await call(busy ? 'DELETE' : 'POST', 'api/tv/scan');
        if (s) this.ingest(s);
      } else if (a === 'analyze' && this.sel) {
        const s = await call('POST', 'api/tv/analyze', { channel: this.sel });
        if (s) this.ingest(s);
      }
    } catch (e) { this.o.banner?.(e.message); }
  }

  async setGain(v) {
    try { const s = await call('POST', 'api/tv/gain', { gain: v }); if (s) this.ingest(s); } catch (e) { this.o.banner?.('Gain: ' + e.message); }
  }

  pickCh(ch) {
    this.sel = ch == null || !isFinite(ch) || ch < 21 || ch > 69 ? null : ch;
    this.table.setSel(this.sel == null ? null : String(this.sel));
    for (const m of this.markers) m.hot = chOf(m.hz) === this.sel;
    this.spec.dirty = true;
    this.renderDetail();
  }

  // ---------- rendering ----------
  renderHead() {
    const s = this.s || {};
    const src = s.receiver?.source || this.o.getConfig?.()?.tv?.source;
    renderRunHead({ dot: this.dot, state: this.t.state, pwr: this.pwr }, 'DVB-T', s, this.linkOK, src);
    this.renderTake();
    const sc = s.scan || {};
    const busy = !!sc.running;
    setIcon(this.scanBtn, busy ? 'stop' : 'search');
    setText(this.scanBtn.querySelector('span'), busy ? 'CANCEL' : 'SCAN');
    this.scanBtn.classList.toggle('on', busy);
    this.scanBtn.disabled = s.state !== 'running' || src === 'ts';
    this.t.scanp.hidden = !busy;
    if (busy) {
      setW(this.bar, sc.progress || 0);
      setText(this.t.scantxt, `${PHASE[sc.phase] || 'WORKING'}${sc.channel ? ' CH ' + sc.channel + ' · ' + mhz(chHz(sc.channel), 0) + ' MHz' : ''} · ${Math.round((sc.progress || 0) * 100)}%`);
    }
    const run = s.state === 'running';
    renderOffline(this.t.off, !run, 'DVB-T', s, !run ? this.o.takeover?.() || '' : '');
    if (s.hw_note) setText(this.t.hw, s.hw_note);
    syncGain(this.gainSel, s.receiver?.gain, s.receiver?.gain_db);
  }

  renderTake() { renderTake(this.t.take, this.running() ? '' : this.o.takeover?.() || ''); }

  renderDetail() {
    const m = this.sel != null ? this.muxes.get(String(this.sel)) : null;
    this.t.detempty.hidden = !!m;
    if (!m) { this.det.render(null); this.t.notes.hidden = true; return; }
    const a = m.analysis || {};
    const cp = a.cp || {}, p1 = a.p1, tps = a.tps;
    const groups = [
      { fields: [['POWER dBFS', num(m.power_dbfs, 1)], ['C/N dB', num(m.cn_db, 1)], ['FLATNESS dB', num(m.flat_db, 1)], ['BW MHz', m.bw_hz ? (m.bw_hz / 1e6).toFixed(2) : D],
        ['SNR dB (CP)', num(cp.snr_db, 1)], ['MER dB', num(a.mer_db, 1)], ['CFO Hz', num(a.cfo_hz, 0)], ['PPM', num(a.ppm, 2)]] },
      { fields: [['SYSTEM', a.system || D], ['FFT', a.fft || D], ['GI', a.gi || D], ['SISO/MISO', a.miso == null ? D : a.miso ? 'MISO' : 'SISO'],
        ['SYMBOL µs', num(cp.symbol_us, 1)], ['CP ρ', num(cp.rho, 2)], ['CP MARGIN', num(cp.margin, 2)], ['RUNNER-UP', cp.next || D]] },
    ];
    if (p1) {
      groups.push({ fields: [['P1 SEEN', p1.count], ['P1 ρ', num(p1.rho, 2)], ['T2 FRAME ms', num(p1.frame_ms, 2)], ['CARRIER FIT', num(p1.fit, 2)],
        ['S1', p1.s1 == null ? D : `${p1.s1} · ${p1.preamble}`, 'w2'], ['S1 MARGIN', p1.s1 == null ? D : `${num(p1.s1_conf, 2)} (${p1.s1_bits} b)`, 'w2'],
        ['S2', p1.s2 == null ? D : `${p1.s2} · ${p1.fft} · GI ${p1.gi_group}${p1.mixed ? ' · mixed' : ''}`, 'w4'], ['S2 MARGIN', p1.s2 == null ? D : `${num(p1.s2_conf, 2)} (${p1.s2_bits} b)`, 'w2']] });
    }
    if (tps) {
      groups.push({ fields: [['CONSTELLATION', tps.constellation], ['CODE RATE HP', tps.code_rate_hp], ['CODE RATE LP', tps.code_rate_lp || D], ['HIERARCHY', tps.hierarchy],
        ['TPS MODE', tps.mode], ['TPS GI', tps.guard_interval], ['CELL ID', tps.cell_id == null ? D : `${tps.cell_id} (0x${tps.cell_id.toString(16).padStart(4, '0')})`], ['TPS FRAMES', `${tps.frames} ok / ${tps.bad_bch} bad`]] });
    }
    const conf = a.confidence ? [[`${a.confidence.toUpperCase()} ${num(a.score, 2)}`, a.confidence === 'high' ? 'c' : a.confidence === 'low' ? 'm' : '']] : [];
    this.det.render({
      id: m.channel, title: `CH ${m.channel}`, sub: `${mhz(m.center_hz, 0)} MHz${m.updated ? ' · ' + hm(m.updated) : ''}`,
      tags: [[a.system || (m.occupied ? 'NOT ANALYSED' : 'EMPTY'), a.system ? 'c' : ''], ...conf],
      actions: [['analyze', 'refresh', 'Analyse this channel again (A)']], groups,
    });
    const lines = [...(a.measured || []).map((x) => '● ' + x), ...(a.inferred || []).map((x) => '○ inferred: ' + x), ...(a.notes || []).map((x) => '! ' + x)];
    const txt = lines.join('\n');
    this.t.notes.hidden = !txt;
    setText(this.t.notes, txt);
  }

  renderTS() {
    const ts = this.s?.ts;
    this.t.tssec.hidden = !ts;
    if (!ts) return;
    this.svcTable.render(this.svcs);
    const net = [ts.network_name, ts.tsid != null ? `TSID ${ts.tsid}` : '', ts.onid != null ? `ONID ${ts.onid}` : '',
      ts.bitrate_kbps ? `${(ts.bitrate_kbps / 1000).toFixed(2)} Mb/s` : '', ts.cc_errors ? `${ts.cc_errors} CC err` : '', ts.error ? `error: ${ts.error}` : ''].filter(Boolean).join(' · ');
    const nit = (ts.nit_muxes || []).map((x) => (x.delivery || []).map((d) => `${d.system} ${(d.freq_hz || []).map((f) => 'ch' + chOf(f)).join('/')} ${[d.mode, d.guard_interval, d.constellation, d.code_rate_hp].filter(Boolean).join(' ')}`).join(', ')).filter(Boolean);
    setText(this.t.nit, [net, nit.length ? 'NIT: ' + nit.join(' | ') : ''].filter(Boolean).join('\n'));
  }

  renderReceiver() {
    const r = this.s?.receiver || {}, rv = this.rv;
    setText(rv.src, [String(r.source || '').toUpperCase(), r.device_index != null ? '#' + r.device_index : ''].filter(Boolean).join(' ') || D);
    setText(rv.tuner, r.tuner || D);
    setText(rv.center, r.center_hz ? mhz(r.center_hz, 3) : D);
    setText(rv.rate, r.sample_rate ? (r.sample_rate / 1e6).toFixed(4) : D);
    setText(rv.iq, num(r.iq_dbfs, 1));
    setText(rv.clip, num(r.clip_pct, 2));
    setText(rv.ppm, r.ppm ?? D);
    setText(rv.floor, num(this.s?.floor_db, 1));
    setText(rv.up, upt(r.uptime_s));
  }
}

function sigTxt(a) {
  if (!a) return D;
  if (a.tps) return [a.tps.constellation, a.tps.code_rate_hp, a.tps.cell_id != null ? 'cell ' + a.tps.cell_id : ''].filter(Boolean).join(' · ');
  if (a.p1) return [a.p1.preamble, a.p1.s2 != null ? 'S2=' + a.p1.s2 : '', a.p1.mixed ? 'mixed' : ''].filter(Boolean).join(' · ') || 'P1';
  return D;
}

// ---------- settings section (used by settings.js) ----------
export function tvSettingsOpen(F, c) {
  if (c.tv && F.tv_ts) F.tv_ts.value = c.tv.ts_url || '';
}
export function tvSettingsSave(F, c) {
  if (!c.tv || !F.tv_ts) return '';
  const u = F.tv_ts.value.trim();
  if (c.tv.source === 'ts' && !u) return 'DVB-T: enter a TS input (udp://@239.1.1.1:1234, http://… or a file path)';
  c.tv.ts_url = u;
  return '';
}

