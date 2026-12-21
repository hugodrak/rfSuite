// ATC airband module: full-page scanner view (no map). Header controls (mode,
// channel readout, gain + clipping, global squelch, audio, record), the
// channel grid (one card per configured channel with activity light, level vs
// noise/squelch, toggles), activity log with recordings, and the tuner
// spectrum/waterfall with channel markers. State arrives over SSE (~5 Hz),
// the spectrum over a second SSE (~12 Hz); both only while the page is shown.
import { prefs } from '../prefs.js';
import { icon, setIcon } from '../icons.js';
import { esc } from './common.js';
import { Spectrum } from './spectrum.js';
import { AudioPlayer } from '../audio.js';
import { D, num, clamp01, setText, setW, call, PageStreams, gainOptions, syncGain, audioPanelHTML, AudioUI, receiverHTML, renderReceiver } from './radio.js';
import { chanName, parseChan, snap833, snap25, STEP833, inAirband, sameChan, tsMs } from './airband.js';
import { ChannelPicker, ChannelEditor } from './atc-picker.js';

const MODES = ['single', 'monitor', 'scan'];
const LV_LO = -100, LV_HI = -20; // level bar scale, dBFS
const SQ_LO = -100, SQ_HI = -20;
const GLOW_S = 60; // "recently active" glow fades over this many seconds
const REC_NOTE = "Recording is stored locally. Receiving is legal; don't publish recordings of others' communications.";
const lvFrac = (db) => clamp01((db - LV_LO) / (LV_HI - LV_LO));
// channel designator: the backend's label, else computed from the carrier
const lbl = (c) => c.label || chanName(c.freq_hz, c.spacing_khz);
// ids are the carrier in Hz (as a string); the config list carries none
const withId = (c) => (c.id != null ? c : { ...c, id: String(c.freq_hz) });

function dur(s) {
  if (s == null || !isFinite(s) || s < 0) return D;
  s = Math.round(s);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}
function ago(s) {
  if (s == null || !isFinite(s)) return '';
  if (s < 60) return `${Math.max(0, Math.round(s))}s ago`;
  if (s < 3600) return `${Math.round(s / 60)}m ago`;
  if (s < 86400) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

export class ATC {
  // opts: { root, getConfig, saveMerged, startStop, takeover, banner, onSnapshot, onLink }
  constructor(opts) {
    this.id = 'atc';
    this.page = true;
    this.icon = 'headset';
    this.o = opts;
    this.root = opts.root;
    this.s = null;
    this.chans = []; // configured channels (stream, else GET /api/atc/channels)
    this.log = [];
    this.pending = null; // optimistic single-mode carrier while a tune is in flight
    this.pendingAt = 0;
    this.pendMode = null; this.pendModeAt = 0;
    this.spacing = 8.33; // spacing hint for naming a free-tuned carrier
    this.skew = 0; // server clock - local clock (ms)
    this.started = false;
    this.visible = false;
    this.cards = new Map();
    this.cardSig = '';
    this.audio = new AudioPlayer('api/atc/audio');
    this.build();
    this.streams = new PageStreams('api/atc', { onState: (s) => this.ingest(s), onSpectrum: (f) => this.spec.push(f), onLink: (ok) => { this.linkOK = ok; opts.onLink?.(ok); }, tag: 'atc' });
    this.picker = new ChannelPicker({
      channels: () => this.chans,
      add: (list) => this.addChannels(list),
      receiver: () => this.o.getConfig()?.receiver,
    });
    this.editor = new ChannelEditor({
      save: (id, patch) => this.patch(id, patch),
      remove: (id) => this.removeChannel(id),
      globalSquelch: () => (this.sqSetting() == null ? 'auto' : `${num(this.sqSetting(), 0)} dBFS`),
    });
    setInterval(() => { if (this.visible && this.started) this.fetchLog(); }, 2000);
    setInterval(() => { if (this.visible) this.tickCards(); }, 1000); // glow fade + "ago" texts without new frames
  }

  // ---------- DOM ----------
  build() {
    const r = this.root;
    r.innerHTML = `
    <div class="fm-main">
      <div class="fm-head">
        <button class="b fm-pwr" data-act="power">${icon('play')}<span>START ATC</span></button>
        <span class="fm-st"><i class="dot stopped"></i><span data-t="state">ATC · waiting for data</span></span>
        <span class="fm-take" data-t="take" hidden>${icon('warning-sign')}<span></span></span>
        <span class="sp"></span>
        <span class="fm-keys mut" data-tip="Keyboard: 1/2/3 single · monitor · scan · ←/→ ±1 channel (8.33 kHz), shift ±25 kHz · ↑/↓ next/previous configured channel · M mute · Space audio · R record · A add channels">${icon('info-sign')}KEYS</span>
      </div>
      <div class="atc-ctl">
        <div class="seg" data-seg="mode">
          <button data-mode="single" data-tip="Single channel (1)">SINGLE</button><button data-mode="monitor" data-tip="Monitor every configured channel inside the tuner window at once (2)">MONITOR</button><button data-mode="scan" data-tip="Scan the configured channels, stop on activity (3)">SCAN</button>
        </div>
        <div class="atc-freq" data-tip="Wheel: ±1 channel (shift: ±25 kHz) · click to type a channel" tabindex="0">
          <span class="atc-fq" data-t="fq">${D}</span><span class="atc-fn" data-t="fn"></span>
          <input class="fm-fin atc-fin" type="text" inputmode="decimal" spellcheck="false" autocomplete="off" hidden>
        </div>
        <div class="atc-mon" data-t="mon" hidden></div>
        <span class="fm-sep"></span>
        <label class="atc-g" data-tip="Tuner gain. auto = rfSuite auto-range (backs off while clipping)">GAIN<select data-gain>${gainOptions('auto')}</select></label>
        <span class="bdg atc-clip" data-t="clip" data-tip="ADC clipping: lower the gain" hidden>CLIP</span>
        <span class="fm-sep"></span>
        <label class="atc-g atc-sq" data-tip="Global squelch threshold (dBFS). Channels with their own squelch ignore it.">SQL<input type="range" data-sq min="${SQ_LO}" max="${SQ_HI}" step="1"><span class="v" data-t="sq">${D}</span></label>
        <button class="b atc-auto" data-act="sqauto" data-tip="Automatic squelch: tracks each channel's noise floor">AUTO</button>
        <span class="fm-sep"></span>
        <button class="b fm-play atc-play" data-act="play" data-tip="Play / stop audio in this browser (Space)">${icon('play')}<span>PLAY</span></button>
        <button class="ib" data-act="mute" data-tip="Mute (M)">${icon('volume-up')}</button>
        <input type="range" class="fm-vol atc-vol" min="0" max="100" step="1" aria-label="Volume" data-tip="Volume">
        <span class="fm-sep"></span>
        <button class="b atc-rec" data-act="rec" data-tip="${esc('Record each transmission as a WAV file (R). ' + REC_NOTE)}">${icon('record')}<span>REC</span></button>
      </div>
      <div class="atc-recnote" data-t="recnote" hidden>${icon('record')}<span>RECORDING · ${esc(REC_NOTE)}</span></div>
      <div class="atc-gh">
        <span class="k">${icon('grid-view')}CHANNELS</span><span data-t="cnt" class="mut"></span>
        <span class="atc-act" data-t="act"></span>
        <span class="sp"></span>
        <button class="b pri" data-act="add" data-tip="Add channels from the offline airport list or by frequency (A)">${icon('add')}ADD CHANNELS</button>
      </div>
      <div class="atc-grid" data-grid></div>
      <section class="fm-spec atc-spec">
        <canvas class="fm-sc" data-c="spec"></canvas>
        <canvas class="fm-wf" data-c="wf"></canvas>
        <div class="fm-off" data-t="off" hidden></div>
      </section>
    </div>
    <aside class="fm-side">
      <section class="rx-sec atc-log">
        <h3>${icon('history')}ACTIVITY<span class="mut" data-t="lcnt"></span><span class="sp"></span>
          <select class="atc-lf" data-lf data-tip="Filter by channel"><option value="">ALL CHANNELS</option></select>
          <button class="b" data-act="tz" data-tip="Times in UTC / local time"><span data-t="tz">UTC</span></button></h3>
        <div class="tw atc-lw"><table class="fm-stt atc-lt"><thead><tr><th style="width:72px">TIME</th><th>CHANNEL</th><th class="r" style="width:44px">DUR</th><th class="r" style="width:46px">PEAK</th><th style="width:30px"></th></tr></thead><tbody data-log></tbody></table>
        <div class="empty" data-t="lempty">No transmissions yet</div></div>
      </section>
      ${audioPanelHTML()}
      ${receiverHTML()}
    </aside>
    <audio data-recaudio preload="none" hidden></audio>`;
    const q = (sel) => r.querySelector(sel);
    this.t = {}; for (const n of r.querySelectorAll('[data-t]')) this.t[n.dataset.t] = n;
    this.rv = {}; for (const n of r.querySelectorAll('[data-r]')) this.rv[n.dataset.r] = n;
    this.dot = q('.fm-st .dot');
    this.pwr = q('.fm-pwr');
    this.freqEl = q('.atc-freq');
    this.fin = q('.atc-fin');
    this.gainSel = q('[data-gain]');
    this.sq = q('[data-sq]');
    this.grid = q('[data-grid]');
    this.logBody = q('[data-log]');
    this.lf = q('[data-lf]');
    this.recAudio = q("[data-recaudio]");
    this.spec = new Spectrum({
      spec: q('[data-c="spec"]'), wf: q('[data-c="wf"]'),
      onTune: (hz) => this.tune(hz, 8.33, true),
      onWheel: (e) => this.wheel(e),
      tuned: () => this.tunedHz(),
      markers: () => this.markers(),
      window: () => this.s?.window,
      snap: snap833,
      bw: 4000,
      label: (hz) => chanName(hz, 8.33),
    });

    r.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (b) { e.stopPropagation(); this.act(b.dataset.act, b, e); return; }
      const m = e.target.closest('[data-mode]');
      if (m) { this.setMode(m.dataset.mode); return; }
      const c = e.target.closest('.ac-card');
      if (c) this.solo(c.dataset.id);
    });
    this.gainSel.addEventListener('change', () => this.post('gain', { gain: this.gainSel.value }));
    this.sq.addEventListener('input', () => { setText(this.t.sq, this.sq.value); this.sqDrag = performance.now(); });
    this.sq.addEventListener('change', () => this.setSquelch(Number(this.sq.value)));
    this.lf.addEventListener('change', () => { prefs.set('atcLogCh', this.lf.value); this.renderLog(); });
    this.freqEl.addEventListener('wheel', (e) => this.wheel(e), { passive: false });
    this.freqEl.addEventListener('click', () => this.editFreq());
    this.freqEl.addEventListener('keydown', (e) => { if (e.key === 'Enter' && e.target === this.freqEl) { e.preventDefault(); this.editFreq(); } });
    this.fin.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Enter') { e.preventDefault(); this.commitFreq(); } else if (e.key === 'Escape') { e.preventDefault(); this.endEdit(); }
    });
    this.fin.addEventListener('blur', () => this.endEdit());
    this.recAudio.addEventListener('ended', () => { this.playing = null; this.renderLog(); });
    this.recAudio.addEventListener('error', () => { if (this.playing) this.o.banner?.('ATC: recording could not be played'); this.playing = null; this.renderLog(); });
    this.aui = new AudioUI(r, this.audio, prefs, 'atcVol');
    this.render();
  }

  // ---------- lifecycle ----------
  connect() { this.started = true; this.streams.start(); if (this.visible) { this.fetchChannels(); this.fetchLog(); } }
  disconnect() { this.started = false; this.streams.stop(); }
  show(on) {
    this.visible = on;
    this.root.hidden = !on;
    this.spec.setActive(on);
    this.streams.show(on);
    if (on && this.started) { this.fetchChannels(); this.fetchLog(); }
    if (!on) { this.recAudio.pause(); this.playing = null; }
  }
  onConfig() { if (this.s) this.render(); }
  counts() { return { n: this.chans.length, pos: 0 }; }
  setVisible() {}
  hitTest() { return null; }
  select() {}
  fitAll() {}
  focusSearch() {}

  // ---------- data ----------
  ingest(s) {
    const prevOpen = new Set((this.s?.channels || []).filter((c) => c.open).map((c) => String(c.id)));
    this.s = s;
    const now = tsMs(s.now);
    if (now) this.skew = now - Date.now();
    if (Array.isArray(s.channels)) this.chans = s.channels.filter((c) => !c.adhoc); // adhoc = free-tuned single channel
    if (this.pending != null && s.freq_hz != null && sameChan(s.freq_hz, this.pending)) this.pending = null;
    if (this.pendMode && s.mode === this.pendMode) this.pendMode = null;
    // a channel closed: its transmission is in the log now
    if (this.visible && (s.channels || []).some((c) => !c.open && prevOpen.has(String(c.id)))) setTimeout(() => this.fetchLog(), 300);
    this.o.onSnapshot?.(s);
    this.render();
  }

  async fetchChannels() {
    let l;
    try { l = await call('GET', 'api/atc/channels'); } catch { return; }
    if (!Array.isArray(l)) return;
    // the stream carries live fields; use the config list only until it arrives
    if (!this.s?.channels) { this.chans = l.map(withId); this.renderCards(); }
    this.cfgChans = l;
  }

  async fetchLog() {
    if (this.logBusy) return;
    this.logBusy = true;
    try {
      const l = await call('GET', 'api/atc/log?n=100');
      if (Array.isArray(l)) { this.log = l; this.renderLog(); }
    } catch { /* keep last */ } finally { this.logBusy = false; }
  }

  // ---------- helpers ----------
  mode() { return this.pendMode || this.s?.mode || this.o.getConfig()?.atc?.mode || 'single'; }
  freq() { return this.pending ?? this.s?.freq_hz ?? this.o.getConfig()?.atc?.freq_hz ?? null; }
  running() { return this.s?.state === 'running'; }
  tunedHz() {
    const m = this.mode();
    if (m === 'single') return this.freq();
    return null; // monitor/scan: the shaded window shows what is decoded
  }
  chanAt(hz) { return hz == null ? null : this.chans.find((c) => sameChan(c.freq_hz, hz)) || null; }
  sorted() { return [...this.chans].sort((a, b) => a.freq_hz - b.freq_hz); }
  sqSetting() {
    if (this.s && 'squelch_db' in this.s) return this.s.squelch_db;
    return this.o.getConfig()?.atc?.squelch_db ?? null;
  }
  recording() {
    if (this.s && 'record' in this.s) return !!this.s.record;
    return !!this.o.getConfig()?.atc?.record;
  }
  markers() {
    const t = this.tunedHz();
    return this.sorted().map((c) => ({ hz: c.freq_hz, label: c.name || lbl(c), open: !!c.open, hot: t != null && sameChan(c.freq_hz, t), dim: c.locked_out || c.muted }));
  }
  err(e) { this.o.banner?.('ATC: ' + e.message); }
  async post(what, body) { try { await call('POST', 'api/atc/' + what, body); } catch (e) { this.err(e); } }

  // ---------- actions ----------
  act(a, b, e) {
    switch (a) {
      case 'power': this.o.startStop(); break;
      case 'play': this.aui.toggle(); break;
      case 'mute': this.aui.toggleMute(); break;
      case 'rec': this.toggleRec(); break;
      case 'sqauto': this.setSquelch(this.sqSetting() == null ? Number(this.sq.value) : null); break;
      case 'add': this.picker.open(); break;
      case 'tz': prefs.set('atcUtc', !(prefs.get('atcUtc') ?? true)); this.renderLog(); break;
      case 'prio': case 'cmute': case 'lock': this.toggleFlag(b.closest('.ac-card').dataset.id, a); break;
      case 'edit': { const c = this.chans.find((x) => String(x.id) === b.closest('.ac-card').dataset.id); if (c) this.editor.open(c); break; }
      case 'lplay': this.playRec(b.dataset.rec); break;
      default:
    }
    void e;
  }

  setMode(m) {
    if (!MODES.includes(m) || m === this.mode()) return;
    this.pendMode = m; this.pendModeAt = performance.now();
    this.render();
    this.post('mode', { mode: m });
  }

  // tune a carrier in single mode (switches mode when needed)
  tune(hz, spacing, snapIt) {
    if (hz == null || !isFinite(hz)) return;
    if (snapIt) hz = snap833(hz);
    hz = Math.round(hz);
    const c = this.chanAt(hz);
    this.spacing = c?.spacing_khz || spacing || this.spacing;
    this.pending = hz; this.pendingAt = performance.now();
    if (this.mode() !== 'single') { this.pendMode = 'single'; this.pendModeAt = performance.now(); } // tune switches to single
    this.render();
    this.nextTune = hz;
    if (!this.tuning) this.flushTune();
  }
  async flushTune() {
    this.tuning = true;
    while (this.nextTune != null) {
      const hz = this.nextTune;
      this.nextTune = null;
      try { await call('POST', 'api/atc/tune', { freq_hz: hz }); } catch (e) { this.pending = null; this.err(e); }
    }
    this.tuning = false;
  }
  solo(id) { const c = this.chans.find((x) => String(x.id) === String(id)); if (c) this.tune(c.freq_hz, c.spacing_khz); }

  step(dir, wide) {
    if (this.mode() !== 'single') return;
    const f = this.freq();
    if (f == null) return;
    const hz = wide ? snap25(f) + dir * 25000 : Math.round((Math.round(f / STEP833) + dir) * STEP833);
    if (!inAirband(hz)) return;
    this.tune(hz, wide ? 25 : 8.33);
  }
  // next/previous configured channel (by frequency)
  nextChan(dir) {
    const l = this.sorted().filter((c) => !c.locked_out);
    if (!l.length) return;
    const f = this.mode() === 'single' ? this.freq() : null;
    const i = f == null ? -1 : l.findIndex((c) => sameChan(c.freq_hz, f));
    let n;
    if (i >= 0) n = l[(i + dir + l.length) % l.length];
    else if (dir > 0) n = l.find((c) => c.freq_hz > (f ?? 0)) || l[0];
    else n = [...l].reverse().find((c) => c.freq_hz < (f ?? Infinity)) || l[l.length - 1];
    this.tune(n.freq_hz, n.spacing_khz);
  }
  wheel(e) {
    e.preventDefault();
    const d = e.deltaY || e.deltaX;
    if (!d) return;
    const now = performance.now();
    if (now - (this.wheelAt || 0) > 400) this.wheelAcc = 0;
    this.wheelAt = now;
    this.wheelAcc = (this.wheelAcc || 0) + (e.deltaMode === 1 ? d * 40 : d);
    if (Math.abs(this.wheelAcc) < 40) return;
    const dir = this.wheelAcc < 0 ? 1 : -1;
    this.wheelAcc = 0;
    this.step(dir, e.shiftKey);
  }

  setSquelch(db) {
    if (this.s) this.s.squelch_db = db; // optimistic until the next frame
    this.sqDrag = 0;
    this.render();
    this.post('squelch', { db });
  }
  toggleRec() {
    const en = !this.recording();
    if (this.s) this.s.record = en;
    this.render();
    this.post('record', { enabled: en });
  }

  // ---------- channel list ----------
  // full list for PUT (config fields only), from the freshest source
  async baseList() {
    let l = null;
    try { l = await call('GET', 'api/atc/channels'); } catch { /* fall back to the stream */ }
    if (!Array.isArray(l)) l = this.chans;
    return l.map((c) => ({ id: c.id, freq_hz: c.freq_hz, name: c.name || '', squelch_db: c.squelch_db ?? null, priority: !!c.priority, locked_out: !!c.locked_out, muted: !!c.muted, ...(c.spacing_khz ? { spacing_khz: c.spacing_khz } : {}) }));
  }
  async putList(list) {
    const body = list.map(({ id, ...c }) => c); // eslint-disable-line no-unused-vars
    const r = await call('PUT', 'api/atc/channels', body);
    if (Array.isArray(r)) this.cfgChans = r;
    if (!this.running() || !this.s?.channels) { // no live frames to pick it up
      this.chans = (Array.isArray(r) ? r : body).map(withId);
      this.renderCards();
    }
  }
  async addChannels(add) {
    const list = await this.baseList();
    for (const c of add) if (!list.some((x) => sameChan(x.freq_hz, c.freq_hz))) list.push({ squelch_db: null, priority: false, locked_out: false, muted: false, ...c });
    list.sort((a, b) => a.freq_hz - b.freq_hz);
    await this.putList(list);
    // reflect immediately in the picker (stream catches up within ~200 ms)
    for (const c of add) if (!this.chans.some((x) => sameChan(x.freq_hz, c.freq_hz))) this.chans = [...this.chans, withId(c)];
  }
  async removeChannel(id) {
    const ch = this.chans.find((c) => String(c.id) === String(id));
    if (!ch) return;
    const list = (await this.baseList()).filter((c) => !sameChan(c.freq_hz, ch.freq_hz));
    await this.putList(list);
    this.chans = this.chans.filter((c) => String(c.id) !== String(id));
    this.renderCards();
  }
  async patch(id, p) {
    await call('PATCH', `api/atc/channels/${encodeURIComponent(id)}`, p);
    const c = this.chans.find((x) => String(x.id) === String(id));
    if (c) Object.assign(c, p);
    this.renderCards();
  }
  async toggleFlag(id, a) {
    const k = { prio: 'priority', cmute: 'muted', lock: 'locked_out' }[a];
    const c = this.chans.find((x) => String(x.id) === String(id));
    if (!c) return;
    try { await this.patch(id, { [k]: !c[k] }); } catch (e) { this.err(e); }
  }

  // ---------- frequency entry ----------
  editFreq() {
    if (!this.fin.hidden) return;
    const f = this.freq();
    this.fin.value = this.pending == null && this.s?.label ? this.s.label : f ? chanName(f, this.spacing) : '';
    this.fin.hidden = false;
    this.freqEl.classList.add('edit');
    this.fin.focus();
    this.fin.select();
  }
  endEdit() { this.fin.hidden = true; this.freqEl.classList.remove('edit'); this.fin.classList.remove('bad'); }
  commitFreq() {
    const p = parseChan(this.fin.value);
    if (!p || !inAirband(p.hz)) { this.fin.classList.add('bad'); return; }
    this.endEdit();
    this.freqEl.focus();
    this.tune(p.hz, p.spacing);
  }

  // ---------- recordings ----------
  playRec(path) {
    const a = this.recAudio;
    if (this.playing === path) { a.pause(); this.playing = null; this.renderLog(); return; }
    this.playing = path;
    a.src = 'api/atc/recordings/' + String(path).split('/').map(encodeURIComponent).join('/');
    a.play().catch((e) => { if (e.name !== 'AbortError') this.err(e); this.playing = null; this.renderLog(); });
    this.renderLog();
  }

  // ---------- keyboard (only while the ATC tab is active) ----------
  onKey(e) {
    if (!this.fin.hidden) return false;
    const k = e.key;
    switch (k) {
      case 'ArrowLeft': this.step(-1, e.shiftKey); break;
      case 'ArrowRight': this.step(1, e.shiftKey); break;
      case 'ArrowUp': this.nextChan(1); break;
      case 'ArrowDown': this.nextChan(-1); break;
      case 'm': case 'M': this.aui.toggleMute(); break;
      case ' ': this.aui.toggle(); break;
      case 'r': case 'R': this.toggleRec(); break;
      case 'a': case 'A': this.picker.open(); break;
      case '1': case '2': case '3': this.setMode(MODES[Number(k) - 1]); break;
      default: return false;
    }
    return true;
  }

  // ---------- rendering ----------
  render() {
    const s = this.s || {};
    const r = s.receiver || {};
    const run = s.state === 'running';
    const now = performance.now();
    if (this.pending != null && now - this.pendingAt > 2500) this.pending = null;
    if (this.pendMode && now - this.pendModeAt > 2500) this.pendMode = null;
    this.dot.className = 'dot ' + (this.linkOK === false ? 'lost' : (s.state || 'stopped'));
    const src = String(r.source || this.o.getConfig()?.atc?.source || '').toUpperCase();
    setText(this.t.state, this.linkOK === false ? 'ATC · LINK LOST: reconnecting' : ['ATC', src, String(s.state || '').toUpperCase(), s.detail].filter(Boolean).join(' · '));
    setIcon(this.pwr, run ? 'stop' : 'play');
    setText(this.pwr.querySelector('span'), run ? 'STOP ATC' : 'START ATC');
    this.pwr.classList.toggle('pri', !run);
    this.renderTake();
    // mode + readout
    const m = this.mode();
    for (const b of this.root.querySelectorAll('[data-mode]')) b.classList.toggle('on', b.dataset.mode === m);
    this.freqEl.hidden = m !== 'single';
    this.t.mon.hidden = m === 'single';
    if (m === 'single') {
      const f = this.freq(), c = this.chanAt(f);
      const label = this.pending == null && s.label ? s.label : f ? (c ? lbl(c) : chanName(f, this.spacing)) : D;
      if (this.fin.hidden) setText(this.t.fq, label);
      setText(this.t.fn, c?.name || '');
      this.freqEl.classList.toggle('pend', this.pending != null);
      this.freqEl.classList.toggle('open', !!c?.open);
    } else if (m === 'scan') {
      const sc = s.scan || {}, w = s.window;
      const op = this.chans.filter((c) => c.open);
      const html = `<span class="k">${sc.running ? 'SCANNING' : 'SCAN'}</span>${sc.windows ? `<span>window ${(sc.window ?? 0) + 1}/${sc.windows}</span>` : ''}${w ? `<span class="mut">${(w.lo_hz / 1e6).toFixed(2)}–${(w.hi_hz / 1e6).toFixed(2)}</span>` : ''}${op.length ? `<span class="atc-fn">${esc(op.map((c) => c.name || lbl(c)).join(' · '))}</span>` : ''}`;
      if (this.t.mon.dataset.h !== html) { this.t.mon.dataset.h = html; this.t.mon.innerHTML = html; }
      this.t.mon.classList.toggle('open', op.length > 0);
    } else {
      const w = s.window;
      const inw = this.chans.filter((c) => c.in_window && !c.locked_out).length;
      const html = `<span class="k">MONITOR</span><span>${inw}/${this.chans.length} IN WINDOW</span>${w ? `<span class="mut">${(w.lo_hz / 1e6).toFixed(2)}–${(w.hi_hz / 1e6).toFixed(2)}</span>` : ''}`;
      if (this.t.mon.dataset.h !== html) { this.t.mon.dataset.h = html; this.t.mon.innerHTML = html; }
      this.t.mon.classList.remove('open');
    }
    // gain + clipping
    syncGain(this.gainSel, s.gain ?? this.o.getConfig()?.atc?.gain, s.gain_db ?? r.gain_db);
    const clip = s.clip_pct;
    this.t.clip.hidden = !(clip > 0.05);
    if (clip > 0.05) setText(this.t.clip, `CLIP ${num(clip, 1)}%`);
    this.t.clip.classList.toggle('hot', clip > 1);
    // squelch
    const sq = this.sqSetting();
    const auto = sq == null;
    this.root.querySelector('.atc-auto').classList.toggle('on', auto);
    this.sq.classList.toggle('auto', auto);
    if (document.activeElement !== this.sq && !(this.sqDrag && now - this.sqDrag < 1500)) {
      let v = sq;
      if (auto) { // show the median effective threshold of channels without an override
        const e = this.chans.filter((c) => c.squelch_db == null && c.squelch_eff_db != null).map((c) => c.squelch_eff_db).sort((a, b) => a - b);
        v = e.length ? e[e.length >> 1] : null;
      }
      if (v != null) this.sq.value = Math.round(v);
      setText(this.t.sq, v == null ? 'AUTO' : (auto ? '≈' : '') + Math.round(v));
    }
    // record
    const rec = this.recording();
    const rb = this.root.querySelector('.atc-rec');
    rb.classList.toggle('on', rec);
    rb.dataset.on = rec ? '1' : '';
    this.t.recnote.hidden = !rec;
    this.renderCards();
    this.spec.dirty = true;
    renderReceiver(this.rv, r, s.gain_db);
    // stopped overlay on the spectrum
    const off = this.t.off;
    off.hidden = run;
    if (!run) {
      const take = this.o.takeover?.() || '';
      const html = `<div>${icon('offline')}<b>ATC ${esc(String(s.state || 'stopped').toUpperCase())}</b></div><div class="mut">${esc(s.detail || 'Press START ATC (top left) or the play button in the top bar.')}</div>${take ? `<div class="fm-take">${icon('warning-sign')}<span>${esc(take)}</span></div>` : ''}`;
      if (off.dataset.h !== html) { off.dataset.h = html; off.innerHTML = html; }
    }
  }

  renderTake() {
    const txt = this.running() ? '' : this.o.takeover?.() || '';
    this.t.take.hidden = !txt;
    if (txt) setText(this.t.take.querySelector('span'), txt);
  }

  // cards are rebuilt only when the channel set changes; live fields are
  // written in place
  renderCards() {
    const list = this.sorted();
    const sig = list.map((c) => `${c.id}|${c.freq_hz}|${c.name}|${c.spacing_khz || ''}`).join(',');
    if (sig !== this.cardSig) {
      this.cardSig = sig;
      this.cards.clear();
      this.grid.innerHTML = list.map((c) => `
        <div class="ac-card" data-id="${esc(c.id)}">
          <div class="ac-top"><i class="ac-led"></i><span class="ac-nm">${esc(c.name || lbl(c))}</span>
            <span class="ac-btns"><button class="ib sm" data-act="prio" data-tip="Priority: ducks other channels while open">${icon('flag')}</button><button class="ib sm" data-act="cmute" data-tip="Mute this channel (still logged)">${icon('volume-off')}</button><button class="ib sm" data-act="lock" data-tip="Lock out: skip this channel">${icon('disable')}</button><button class="ib sm" data-act="edit" data-tip="Edit name / squelch, remove">${icon('edit')}</button></span></div>
          <div class="ac-mid"><span class="ac-fq">${esc(lbl(c))}</span><span class="ac-win" data-tip="Inside the tuner window (monitored)">WIN</span><span class="sp"></span><span class="ac-st"></span></div>
          <div class="ac-lvl" data-tip="Level vs noise floor (tick) and squelch threshold (bar)"><i></i><b class="nz"></b><b class="sq"></b></div>
        </div>`).join('') || `<div class="empty atc-none">No channels configured.<br><button class="b pri" data-act="add">${icon('add')}ADD CHANNELS</button></div>`;
      for (const el of this.grid.querySelectorAll('.ac-card')) {
        this.cards.set(el.dataset.id, { el, led: el.querySelector('.ac-led'), st: el.querySelector('.ac-st'), lv: el.querySelector('.ac-lvl i'), nz: el.querySelector('.ac-lvl .nz'), sq: el.querySelector('.ac-lvl .sq'), btn: [...el.querySelectorAll('.ac-btns .ib')], cls: '', glow: '' });
      }
    }
    const m = this.mode(), t = this.tunedHz();
    let open = 0;
    for (const c of list) {
      const k = this.cards.get(String(c.id));
      if (!k) continue;
      if (c.open) open++;
      const tuned = t != null && sameChan(c.freq_hz, t);
      const cls = ['ac-card', c.open ? 'open' : '', c.muted ? 'muted' : '', c.locked_out ? 'lo' : '', c.priority ? 'prio' : '',
        tuned ? 'tuned' : '', m === 'monitor' ? 'mon' : '', m === 'monitor' && !c.in_window ? 'out' : '', c.in_window ? 'inw' : ''].filter(Boolean).join(' ');
      if (cls !== k.cls) { k.cls = cls; k.el.className = cls; }
      k.btn[0].classList.toggle('on', !!c.priority);
      k.btn[1].classList.toggle('on', !!c.muted);
      k.btn[2].classList.toggle('on', !!c.locked_out);
      setW(k.lv, c.level_dbfs == null ? 0 : lvFrac(c.level_dbfs));
      const nz = c.noise_dbfs == null ? '' : (lvFrac(c.noise_dbfs) * 100).toFixed(1) + '%';
      if (k.nz.style.left !== nz) { k.nz.style.left = nz; k.nz.hidden = !nz; }
      const sq = c.squelch_eff_db == null ? '' : (lvFrac(c.squelch_eff_db) * 100).toFixed(1) + '%';
      if (k.sq.style.left !== sq) { k.sq.style.left = sq; k.sq.hidden = !sq; }
      k.el.dataset.tip = `${c.name || ''} ${lbl(c)} · carrier ${(c.freq_hz / 1e6).toFixed(5)} MHz · level ${num(c.level_dbfs)} / noise ${num(c.noise_dbfs)} / squelch ${num(c.squelch_eff_db)} dBFS${c.squelch_db != null ? ' (own)' : ''} · click: listen (single mode)`;
    }
    setText(this.t.cnt, list.length ? String(list.length) : '');
    const names = list.filter((c) => c.open).map((c) => c.name || lbl(c));
    setText(this.t.act, names.length ? `${open} OPEN · ${names.join(' · ')}` : '');
    this.tickCards();
  }

  // time-dependent parts: open duration, "ago", fading glow
  tickCards() {
    const now = Date.now() + this.skew;
    for (const c of this.chans) {
      const k = this.cards.get(String(c.id));
      if (!k) continue;
      let txt, g = 0;
      if (c.open) {
        const t0 = tsMs(c.active_since);
        txt = t0 ? dur((now - t0) / 1000) : num(c.level_dbfs);
        g = 1;
      } else {
        const t1 = tsMs(c.last_active);
        const age = t1 ? (now - t1) / 1000 : null;
        txt = age != null ? ago(age) : '';
        if (age != null && age < GLOW_S) g = 0.85 * (1 - age / GLOW_S) ** 1.5;
      }
      setText(k.st, txt);
      const gs = g.toFixed(2);
      if (gs !== k.glow) { k.glow = gs; k.el.style.setProperty('--glow', gs); }
    }
  }

  renderLog() {
    const utc = prefs.get('atcUtc') ?? true;
    setText(this.t.tz, utc ? 'UTC' : 'LOCAL');
    // channel filter options (configured + seen in the log)
    const opts = new Map();
    for (const c of this.sorted()) opts.set(String(c.freq_hz), `${c.name || ''} ${lbl(c)}`.trim());
    for (const e of this.log) if (![...opts.keys()].some((k) => sameChan(Number(k), e.freq_hz))) opts.set(String(e.freq_hz), `${e.name || ''} ${chanName(e.freq_hz)}`.trim());
    const want = prefs.get('atcLogCh') || '';
    const oh = '<option value="">ALL CHANNELS</option>' + [...opts].map(([v, l]) => `<option value="${esc(v)}">${esc(l)}</option>`).join('');
    if (oh !== this.lfHtml) { this.lfHtml = oh; this.lf.innerHTML = oh; }
    if (this.lf.value !== want) this.lf.value = [...this.lf.options].some((o) => o.value === want) ? want : '';
    const f = this.lf.value ? Number(this.lf.value) : null;
    const l = f == null ? this.log : this.log.filter((e) => sameChan(e.freq_hz, f));
    const tf = (v) => {
      const ms = tsMs(v);
      if (ms == null) return D;
      const d = new Date(ms);
      return utc ? d.toISOString().slice(11, 19) : d.toLocaleTimeString('en-GB', { hour12: false });
    };
    const h = l.map((e) => {
      const c = this.chanAt(e.freq_hz);
      const nm = e.name || c?.name || '';
      const rec = e.recording;
      const el = e.label || (c ? lbl(c) : chanName(e.freq_hz));
      const tip = `${new Date(tsMs(e.t_start) ?? 0).toISOString().replace('T', ' ').slice(0, 19)} UTC · ${el} · ${num(e.dur_s, 1)} s · peak ${num(e.peak_dbfs)} dBFS`;
      return `<tr data-tip="${esc(tip)}"${this.playing && this.playing === rec ? ' class="sel"' : ''}><td>${tf(e.t_start)}</td><td class="ps"><span class="ln">${esc(nm || el)}</span> <span class="mut">${esc(el)}</span></td><td class="r">${dur(e.dur_s)}</td><td class="r dim">${num(e.peak_dbfs, 0)}</td><td>${rec ? `<button class="ib sm" data-act="lplay" data-rec="${esc(rec)}" data-tip="Play recording">${icon(this.playing === rec ? 'stop' : 'play')}</button>` : ''}</td></tr>`;
    }).join('');
    if (h !== this.logHtml) { this.logHtml = h; this.logBody.innerHTML = h; }
    setText(this.t.lcnt, this.log.length ? (f == null ? String(this.log.length) : `${l.length}/${this.log.length}`) : '');
    this.t.lempty.hidden = l.length > 0;
    setText(this.t.lempty, this.log.length ? 'No transmissions on this channel' : 'No transmissions yet');
  }
}
