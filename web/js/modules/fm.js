// FM broadcast module: full-page tactical radio view (no map). Frequency
// readout + RDS, tuning (buttons, wheel, typing, keyboard), meters, presets,
// spectrum/waterfall, band scan + station list, browser audio and receiver
// stats. State arrives over SSE (~5 Hz), spectrum over a second SSE (~12 Hz,
// only while the view is visible). All fields are optional; missing values
// render as "—".
import { prefs } from '../prefs.js';
import { icon, setIcon } from '../icons.js';
import { esc } from './common.js';
import { Spectrum } from './spectrum.js';
import { AudioPlayer } from '../audio.js';
import { D, num, mhz, clamp01, setText, setW, call, PageStreams, gainOptions, syncGain, audioPanelHTML, AudioUI, receiverHTML, renderReceiver } from './radio.js';

const BAND_LO = 87.5e6, BAND_HI = 108e6;
const TYPE_LO = 64e6, TYPE_HI = 108.1e6;
const snap = (hz) => Math.round(hz / 1e4) * 1e4;

function ctTime(iso) {
  if (!iso) return D;
  const d = new Date(iso);
  if (isNaN(d)) return D;
  return d.toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit' });
}

export class FM {
  // opts: { root, getConfig, saveMerged(mutator), startStop(), takeover() -> text, onSnapshot, onLink, banner }
  constructor(opts) {
    this.id = 'fm';
    this.page = true; // full-page module (no map)
    this.icon = 'feed';
    this.o = opts;
    this.root = opts.root;
    this.s = null;
    this.stations = [];
    this.pending = null; // optimistic tuned frequency while a tune is in flight
    this.pendingAt = 0;
    this.seek = null; // {dir, from, until}
    this.started = false;
    this.visible = false;
    this.lastScan = null;
    this.audio = new AudioPlayer('api/fm/audio');
    this.build();
    this.streams = new PageStreams('api/fm', { onState: (s) => this.ingest(s), onSpectrum: (f) => this.spec.push(f), onLink: (ok) => { this.linkOK = ok; opts.onLink?.(ok); }, tag: 'fm' });
    setInterval(() => { if (this.visible && this.started) this.fetchStations(); }, 15000);
    setInterval(() => this.renderDisplay(), 500); // pending/seek timeouts, CT
  }

  // ---------- DOM ----------
  build() {
    const r = this.root;
    const meter = (k, label, unit) => `<div class="fm-m" data-mk="${k}"><span class="k">${label}</span><span class="v" data-v="${k}">${D}</span>${unit ? `<span class="u">${unit}</span>` : ''}<div class="bar"><i data-b="${k}"></i></div></div>`;
    r.innerHTML = `
    <div class="fm-main">
      <div class="fm-head">
        <button class="b fm-pwr" data-act="power">${icon('play')}<span>START FM</span></button>
        <span class="fm-st"><i class="dot stopped"></i><span data-t="state">FM · waiting for data</span></span>
        <span class="fm-take" data-t="take" hidden>${icon('warning-sign')}<span></span></span>
        <span class="sp"></span>
        <span class="fm-keys mut" data-tip="Keyboard: ←/→ ±100 kHz · shift ±1 MHz · ↑/↓ seek · 1–9 presets · M mute · S stereo/mono · F favourite · Space audio">${icon('info-sign')}KEYS</span>
      </div>
      <section class="fm-disp">
        <div class="fm-row1">
          <div class="fm-freq" data-tip="Wheel: ±100 kHz (shift: ±1 MHz) · click to type a frequency" tabindex="0">
            <span class="fm-mhz" data-t="mhz">${D}</span><span class="fm-unit">MHz</span>
            <input class="fm-fin" type="text" inputmode="decimal" spellcheck="false" autocomplete="off" hidden>
          </div>
          <div class="fm-id">
            <div class="fm-ps" data-t="ps">${D}</div>
            <div class="fm-badges">
              <span class="bdg" data-g="st" data-tip="Stereo pilot (19 kHz)">MONO</span>
              <span class="bdg" data-g="rds" data-tip="RDS decoding">RDS</span>
              <span class="bdg" data-g="tp" data-tip="Traffic programme">TP</span>
              <span class="bdg" data-g="ta" data-tip="Traffic announcement">TA</span>
              <span class="bdg" data-g="ms" data-tip="Music / speech">M/S</span>
              <span class="bdg" data-g="seek" hidden>SEEK</span>
            </div>
          </div>
          <button class="ib fm-fav" data-act="fav" data-tip="Favourite: add to / remove from presets (F)">${icon('star-empty')}</button>
        </div>
        <div class="fm-rt" data-tip="RadioText"><span data-t="rt">${D}</span></div>
        <div class="fm-meta">
          <span><span class="k">PTY</span><span data-t="pty">${D}</span></span>
          <span><span class="k">PI</span><span data-t="pi">${D}</span></span>
          <span data-tip="RDS clock time (CT)"><span class="k">CT</span><span data-t="ct">${D}</span></span>
          <span data-tip="Alternative frequencies"><span class="k">AF</span><span data-t="af">${D}</span></span>
        </div>
      </section>
      <div class="fm-tune">
        <button class="b" data-act="seek-" data-tip="Seek down (↓)">${icon('fast-backward')}</button>
        <button class="b" data-act="step-" data-tip="−100 kHz (←, shift: −1 MHz)">${icon('step-backward')}</button>
        <button class="b" data-act="step+" data-tip="+100 kHz (→, shift: +1 MHz)">${icon('step-forward')}</button>
        <button class="b" data-act="seek+" data-tip="Seek up (↑)">${icon('fast-forward')}</button>
        <span class="fm-sep"></span>
        <button class="b" data-act="stereo" data-tip="Stereo decoding on/off (S)"><span data-t="stbtn">STEREO</span></button>
        <span class="sp"></span>
        <div class="fm-pres" data-pres></div>
      </div>
      <section class="fm-spec">
        <canvas class="fm-sc" data-c="spec"></canvas>
        <canvas class="fm-wf" data-c="wf"></canvas>
        <div class="fm-off" data-t="off" hidden></div>
      </section>
    </div>
    <aside class="fm-side">
${audioPanelHTML()}
      <section class="rx-sec">
        <h3>${icon('signal-search')}SIGNAL <span class="mut">dBFS, not calibrated</span></h3>
        <div class="fm-meters">
          ${meter('rssi', 'RSSI', 'dBFS')}${meter('snr', 'SNR', 'dB')}${meter('pilot', 'PILOT', 'dB')}
          ${meter('rds', 'RDS BLOCKS', '%')}${meter('clip', 'CLIPPING', '%')}
        </div>
        <div class="rx-warn" data-w="clip" hidden>${icon('warning-sign')}<span>Clipping: lower the gain.</span></div>
        <div class="fm-gain"><label>GAIN<select data-gain>${gainOptions()}</select></label></div>
      </section>
      <section class="rx-sec fm-stsec">
        <h3>${icon('list-detail-view')}STATIONS <span class="mut" data-t="stcount"></span><span class="sp"></span>
          <button class="b fm-scan" data-act="scan" data-tip="Scan the band for stations (RDS names are collected)">${icon('search')}<span>SCAN</span></button></h3>
        <div class="fm-scanp" data-t="scanp" hidden><div class="bar"><i data-b="scan"></i></div><span data-t="scantxt"></span></div>
        <div class="tw fm-stw"><table class="fm-stt"><thead><tr><th class="r" style="width:58px">MHz</th><th>PS</th><th>PTY</th><th style="width:70px">RSSI</th><th style="width:26px">ST</th></tr></thead><tbody data-st></tbody></table>
        <div class="empty" data-t="stempty">No stations yet: press SCAN</div></div>
      </section>
      ${receiverHTML()}
    </aside>`;
    const q = (sel) => r.querySelector(sel);
    this.t = {}; for (const n of r.querySelectorAll('[data-t]')) this.t[n.dataset.t] = n;
    this.v = {}; for (const n of r.querySelectorAll('[data-v]')) this.v[n.dataset.v] = n;
    this.b = {}; for (const n of r.querySelectorAll('[data-b]')) this.b[n.dataset.b] = n;
    this.g = {}; for (const n of r.querySelectorAll('[data-g]')) this.g[n.dataset.g] = n;
    this.rv = {}; for (const n of r.querySelectorAll('[data-r]')) this.rv[n.dataset.r] = n;
    this.dot = q('.fm-st .dot');
    this.pwr = q('.fm-pwr');
    this.freqEl = q('.fm-freq');
    this.fin = q('.fm-fin');
    this.favBtn = q('.fm-fav');
    this.gainSel = q('[data-gain]');
    this.stBody = q('[data-st]');
    this.presEl = q('[data-pres]');
    this.clipWarn = q('[data-w="clip"]');
    this.rtBox = q('.fm-rt');
    this.spec = new Spectrum({
      spec: q('[data-c="spec"]'), wf: q('[data-c="wf"]'),
      onTune: (hz) => this.tune(hz),
      onWheel: (e) => this.wheel(e),
      tuned: () => this.freq(),
      markers: () => this.markers,
    });
    this.markers = [];

    r.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (b) { this.act(b.dataset.act, e); return; }
      const tr = e.target.closest('tr[data-hz]');
      if (tr) { this.tune(Number(tr.dataset.hz)); return; }
      const p = e.target.closest('[data-pi]');
      if (p) this.presetClick(Number(p.dataset.pi), e);
    });
    this.presEl.addEventListener('contextmenu', (e) => {
      const p = e.target.closest('[data-pi]');
      if (!p) return;
      e.preventDefault();
      this.presetClear(Number(p.dataset.pi));
    });
    this.gainSel.addEventListener('change', () => this.setGain(this.gainSel.value));
    // frequency readout: wheel + click-to-type
    this.freqEl.addEventListener('wheel', (e) => this.wheel(e), { passive: false });
    this.freqEl.addEventListener('click', () => this.editFreq());
    this.freqEl.addEventListener('keydown', (e) => { if (e.key === 'Enter' && e.target === this.freqEl) { e.preventDefault(); this.editFreq(); } });
    this.fin.addEventListener('keydown', (e) => {
      e.stopPropagation();
      if (e.key === 'Enter') { e.preventDefault(); this.commitFreq(); } else if (e.key === 'Escape') { e.preventDefault(); this.endEdit(); }
    });
    this.fin.addEventListener('blur', () => this.endEdit());
    this.renderPresets();
    this.aui = new AudioUI(r, this.audio, prefs, 'fmVol');
    this.renderDisplay();
  }

  // ---------- lifecycle ----------
  connect() { this.started = true; this.streams.start(); this.fetchStations(); }
  disconnect() { this.started = false; this.streams.stop(); }
  show(on) {
    this.visible = on;
    this.root.hidden = !on;
    this.spec.setActive(on);
    this.streams.show(on);
    if (on && this.started) this.fetchStations();
  }
  onConfig() { this.renderPresets(); this.updateMarkers(); if (this.s) this.renderDisplay(); }
  counts() { return { n: this.stations.length, pos: 0 }; }
  // map-module interface (no-ops: FM has no map layer)
  setVisible() {}
  hitTest() { return null; }
  select() {}
  fitAll() {}
  focusSearch() {}

  // ---------- data ----------
  ingest(s) {
    const prevFreq = this.s?.freq_hz;
    this.s = s;
    if (this.pending != null && s.freq_hz === this.pending) this.pending = null;
    if (this.seek && s.freq_hz !== this.seek.from) this.seek = null;
    if (s.freq_hz !== prevFreq) this.updateMarkers();
    const sc = s.scan || {};
    if (this.lastScan && this.lastScan.running && !sc.running) this.fetchStations();
    else if (sc.running && sc.found !== this.lastScan?.found) this.fetchStations();
    this.lastScan = sc;
    this.o.onSnapshot?.(s);
    this.render();
  }

  async fetchStations() {
    let l;
    try { l = await call('GET', 'api/fm/stations'); } catch { return; }
    if (!Array.isArray(l)) return;
    l.sort((a, b) => a.freq_hz - b.freq_hz);
    this.stations = l;
    this.updateMarkers();
    this.renderStations();
  }

  updateMarkers() {
    const f = this.freq();
    const pres = this.presets();
    const m = this.stations.map((x) => ({ hz: x.freq_hz, label: (x.ps || '').trim() || mhz(x.freq_hz, 1), hot: Math.abs(x.freq_hz - f) < 5e4 }));
    for (const p of pres) if (!m.some((x) => Math.abs(x.hz - p.freq_hz) < 5e4)) m.push({ hz: p.freq_hz, label: p.name || mhz(p.freq_hz, 1), hot: Math.abs(p.freq_hz - f) < 5e4 });
    m.sort((a, b) => a.hz - b.hz);
    this.markers = m;
    this.spec.dirty = true;
  }

  freq() { return this.pending ?? this.s?.freq_hz ?? null; }
  running() { return this.s?.state === 'running'; }

  // ---------- actions ----------
  act(a, e) {
    switch (a) {
      case 'power': this.o.startStop(); break;
      case 'seek-': this.doSeek(-1); break;
      case 'seek+': this.doSeek(1); break;
      case 'step-': this.step(e?.shiftKey ? -1e6 : -1e5); break;
      case 'step+': this.step(e?.shiftKey ? 1e6 : 1e5); break;
      case 'stereo': this.toggleStereo(); break;
      case 'fav': this.toggleFav(); break;
      case 'play': this.togglePlay(); break;
      case 'mute': this.toggleMute(); break;
      case 'scan': this.toggleScan(); break;
      default:
    }
  }

  err(e) { this.o.banner?.('FM: ' + e.message); }

  tune(hz) {
    if (!isFinite(hz)) return;
    hz = snap(hz);
    this.pending = hz;
    this.pendingAt = performance.now();
    this.seek = null;
    this.updateMarkers();
    this.renderDisplay();
    this.nextTune = hz;
    if (!this.tuning) this.flushTune();
  }

  async flushTune() {
    this.tuning = true;
    while (this.nextTune != null) {
      const hz = this.nextTune;
      this.nextTune = null;
      try { await call('POST', 'api/fm/tune', { freq_hz: hz }); } catch (e) { this.pending = null; this.err(e); }
    }
    this.tuning = false;
  }

  step(d) {
    const cur = this.freq();
    if (cur == null) return;
    let hz = cur + d;
    if (hz > BAND_HI + 1) hz = BAND_LO; else if (hz < BAND_LO - 1) hz = BAND_HI;
    this.tune(hz);
  }

  wheel(e) {
    e.preventDefault();
    const d = e.deltaY || e.deltaX;
    if (!d) return;
    // trackpads send many small deltas: accumulate to ~one notch
    const now = performance.now();
    if (now - (this.wheelAt || 0) > 400) this.wheelAcc = 0;
    this.wheelAt = now;
    this.wheelAcc = (this.wheelAcc || 0) + (e.deltaMode === 1 ? d * 40 : d);
    if (Math.abs(this.wheelAcc) < 40) return;
    const dir = this.wheelAcc < 0 ? 1 : -1; // wheel up = higher frequency
    this.wheelAcc = 0;
    this.step(dir * (e.shiftKey ? 1e6 : 1e5));
  }

  async doSeek(dir) {
    this.pending = null;
    this.seek = { dir, from: this.s?.freq_hz, until: performance.now() + 8000 };
    this.renderDisplay();
    try { await call('POST', 'api/fm/seek', { dir }); } catch (e) { this.seek = null; this.err(e); }
  }

  async toggleStereo() {
    const en = !(this.s?.stereo_enabled ?? true);
    if (this.s) { this.s.stereo_enabled = en; this.renderDisplay(); } // optimistic until the next frame
    try { await call('POST', 'api/fm/stereo', { enabled: en }); } catch (e) { this.err(e); }
  }

  async setGain(g) {
    try { await call('POST', 'api/fm/gain', { gain: g }); } catch (e) { this.err(e); }
  }

  async toggleScan() {
    const running = !!this.s?.scan?.running;
    try { await call(running ? 'DELETE' : 'POST', 'api/fm/scan'); } catch (e) { this.err(e); }
  }

  togglePlay() { this.aui.toggle(); }
  toggleMute() { this.aui.toggleMute(); }

  // ---------- frequency entry ----------
  editFreq() {
    if (!this.fin.hidden) return;
    const f = this.freq();
    this.fin.value = f ? mhz(f, 2) : '';
    this.fin.hidden = false;
    this.freqEl.classList.add('edit');
    this.fin.focus();
    this.fin.select();
  }
  endEdit() { this.fin.hidden = true; this.freqEl.classList.remove('edit'); }
  commitFreq() {
    const raw = this.fin.value.trim().replace(',', '.');
    let v = Number(raw);
    if (!raw || !isFinite(v)) { this.fin.classList.add('bad'); return; }
    // accept MHz (103.3), kHz (103300) or Hz (103300000)
    if (v < 1000) v *= 1e6; else if (v < 1e6) v *= 1e3;
    if (v < TYPE_LO || v > TYPE_HI) { this.fin.classList.add('bad'); return; }
    this.fin.classList.remove('bad');
    this.endEdit();
    this.freqEl.focus();
    this.tune(v);
  }

  // ---------- presets (config fm.presets, compact list of up to 9) ----------
  presets() {
    const p = this.o.getConfig()?.fm?.presets;
    return Array.isArray(p) ? p.filter((x) => x && x.freq_hz).slice(0, 9) : [];
  }
  async savePresets(list) {
    try {
      await this.o.saveMerged((cfg) => { cfg.fm = { ...(cfg.fm || {}), presets: list }; });
    } catch (e) { this.err(e); }
    this.renderPresets();
    this.updateMarkers();
  }
  curName() {
    const f = this.freq();
    const ps = (this.s?.rds?.ps || '').trim();
    if (ps && this.s?.freq_hz === f) return ps;
    const st = this.stations.find((x) => Math.abs(x.freq_hz - f) < 5e4);
    return (st?.ps || '').trim() || mhz(f, 1);
  }
  presetClick(i, e) {
    const list = this.presets();
    const f = this.freq();
    if (list[i] && !e.shiftKey) { this.tune(list[i].freq_hz); return; }
    if (f == null) return;
    const entry = { name: this.curName(), freq_hz: f };
    if (list[i]) list[i] = entry; else list.push(entry);
    this.savePresets(list);
  }
  presetClear(i) {
    const list = this.presets();
    if (!list[i]) return;
    list.splice(i, 1);
    this.savePresets(list);
  }
  favIndex() {
    const f = this.freq();
    return f == null ? -1 : this.presets().findIndex((p) => Math.abs(p.freq_hz - f) < 5e3);
  }
  toggleFav() {
    const f = this.freq();
    if (f == null) return;
    const list = this.presets();
    const i = this.favIndex();
    if (i >= 0) list.splice(i, 1);
    else if (list.length < 9) list.push({ name: this.curName(), freq_hz: f });
    else { this.err(new Error('all 9 presets are used; right-click one to clear it')); return; }
    this.savePresets(list);
  }

  // ---------- keyboard (only while the FM tab is active) ----------
  onKey(e) {
    if (!this.fin.hidden) return false;
    const k = e.key;
    switch (k) {
      case 'ArrowLeft': this.step(e.shiftKey ? -1e6 : -1e5); break;
      case 'ArrowRight': this.step(e.shiftKey ? 1e6 : 1e5); break;
      case 'ArrowUp': this.doSeek(1); break;
      case 'ArrowDown': this.doSeek(-1); break;
      case 'm': case 'M': this.toggleMute(); break;
      case 's': case 'S': this.toggleStereo(); break;
      case 'f': case 'F': this.toggleFav(); break;
      case ' ': this.togglePlay(); break;
      default:
        if (k >= '1' && k <= '9') {
          const p = this.presets()[Number(k) - 1];
          if (p) this.tune(p.freq_hz);
          break;
        }
        return false;
    }
    return true;
  }

  // ---------- rendering ----------
  render() {
    const s = this.s || {};
    const rds = s.rds || {};
    const r = s.receiver || {};
    const run = s.state === 'running';
    // head
    this.dot.className = 'dot ' + (this.linkOK === false ? 'lost' : (s.state || 'stopped'));
    const src = String(r.source || this.o.getConfig()?.fm?.source || '').toUpperCase();
    setText(this.t.state, this.linkOK === false ? 'FM · LINK LOST: reconnecting' : ['FM', src, String(s.state || '').toUpperCase(), s.detail].filter(Boolean).join(' · '));
    setIcon(this.pwr, run ? 'stop' : 'play');
    setText(this.pwr.querySelector('span'), run ? 'STOP FM' : 'START FM');
    this.pwr.classList.toggle('pri', !run);
    this.renderTake();
    this.renderDisplay();
    // meters
    const m = (k, v, d, frac) => { setText(this.v[k], num(v, d)); setW(this.b[k], v == null ? 0 : frac); };
    m('rssi', s.rssi_dbfs, 1, (s.rssi_dbfs + 100) / 100);
    m('snr', s.snr_db, 1, s.snr_db / 50);
    m('pilot', s.pilot_db, 1, s.pilot_snr_db != null ? s.pilot_snr_db / 40 : ((s.pilot_db ?? -40) + 40) / 40); // pilot_db is relative (negative); prefer pilot SNR for the bar
    m('rds', rds.block_rate == null ? null : rds.block_rate * 100, 0, rds.block_rate);
    m('clip', s.clip_pct, 2, (s.clip_pct ?? 0) / 5);
    const hotClip = (s.clip_pct ?? 0) > 1;
    this.clipWarn.hidden = !hotClip;
    this.root.querySelector('[data-mk="clip"]').classList.toggle('hot', hotClip);
    syncGain(this.gainSel, s.gain ?? this.o.getConfig()?.fm?.gain, s.gain_db ?? r.gain_db);
    // scan
    const sc = s.scan || {};
    const scanBtn = this.root.querySelector('.fm-scan');
    setIcon(scanBtn, sc.running ? 'cross' : 'search');
    setText(scanBtn.querySelector('span'), sc.running ? 'CANCEL' : 'SCAN');
    scanBtn.classList.toggle('on', !!sc.running);
    this.t.scanp.hidden = !sc.running;
    if (sc.running) {
      setW(this.b.scan, sc.progress || 0);
      setText(this.t.scantxt, `${Math.round((sc.progress || 0) * 100)}% · ${mhz(sc.freq_hz, 1)} · ${sc.found || 0} found`);
    }
    renderReceiver(this.rv, r, s.gain_db);
    this.renderStationsHot();
  }

  renderTake() {
    const run = this.running();
    const txt = run ? '' : this.o.takeover?.() || '';
    this.t.take.hidden = !txt;
    if (txt) setText(this.t.take.querySelector('span'), txt);
  }

  renderDisplay() {
    const s = this.s || {};
    const rds = s.rds || {};
    const now = performance.now();
    if (this.pending != null && now - this.pendingAt > 2500) this.pending = null;
    if (this.seek && now > this.seek.until) this.seek = null;
    const f = this.freq();
    if (this.fin.hidden) setText(this.t.mhz, f ? mhz(f, 2) : D);
    this.freqEl.classList.toggle('pend', this.pending != null || !!this.seek);
    const onAir = this.running() && this.pending == null && !this.seek;
    const ps = onAir ? (rds.ps || '').trim() : '';
    setText(this.t.ps, ps || D);
    this.t.ps.classList.toggle('mut', !ps);
    const rt = onAir ? (rds.rt || '').trim() : '';
    if (rt !== this.rt) {
      this.rt = rt;
      const span = this.t.rt;
      span.textContent = rt || D;
      span.classList.remove('mq');
      this.rtBox.classList.toggle('mut', !rt);
      // marquee only if it overflows
      requestAnimationFrame(() => {
        const over = span.scrollWidth - this.rtBox.clientWidth;
        if (over > 4) {
          span.style.setProperty('--mq', `-${over + 24}px`);
          span.style.setProperty('--mqt', `${Math.max(6, (over + 24) / 30)}s`);
          span.classList.add('mq');
        }
      });
    }
    setText(this.t.pty, (onAir && rds.pty_text) || D);
    setText(this.t.pi, (onAir && rds.pi) ? String(rds.pi).toUpperCase() : D);
    setText(this.t.ct, onAir ? ctTime(rds.ct) : D);
    setText(this.t.af, onAir && Array.isArray(rds.af) && rds.af.length ? String(rds.af.length) : D);
    if (Array.isArray(rds.af) && rds.af.length) this.t.af.parentElement.dataset.tip = 'Alternative frequencies: ' + rds.af.map((x) => mhz(x, 1)).join(' ');
    const g = this.g;
    const st = onAir && !!s.stereo;
    setText(g.st, s.stereo_enabled === false ? 'MONO*' : st ? 'ST' : 'MONO');
    g.st.dataset.tip = s.stereo_enabled === false ? 'Stereo decoding switched off (S to enable)' : 'Stereo pilot (19 kHz)';
    g.st.classList.toggle('on', st && s.stereo_enabled !== false);
    g.rds.classList.toggle('on', onAir && (!!rds.synced || (rds.block_rate ?? 0) > 0.2));
    g.tp.classList.toggle('on', onAir && !!rds.tp);
    g.ta.classList.toggle('on', onAir && !!rds.ta);
    g.ta.classList.toggle('hot', onAir && !!rds.ta);
    setText(g.ms, rds.ms === false ? 'SPEECH' : 'MUSIC');
    g.ms.classList.toggle('on', onAir && rds.ms != null);
    g.seek.hidden = !this.seek;
    if (this.seek) setText(g.seek, this.seek.dir > 0 ? 'SEEK ▲' : 'SEEK ▼');
    setText(this.t.stbtn, s.stereo_enabled === false ? 'MONO' : 'STEREO');
    this.root.querySelector('[data-act="stereo"]').classList.toggle('on', s.stereo_enabled !== false);
    const fav = this.favIndex() >= 0;
    setIcon(this.favBtn, fav ? 'star' : 'star-empty');
    this.favBtn.classList.toggle('on', fav);
    // presets highlight
    for (const b of this.presEl.children) b.classList.toggle('on', f != null && Math.abs(Number(b.dataset.hz) - f) < 5e3);
    // stopped overlay on the spectrum
    const off = this.t.off;
    const showOff = !this.running();
    off.hidden = !showOff;
    if (showOff) {
      const take = this.o.takeover?.() || '';
      const html = `<div>${icon('offline')}<b>FM ${esc(String(s.state || 'stopped').toUpperCase())}</b></div><div class="mut">${esc(s.detail || 'Press START FM (top left) or the play button in the top bar.')}</div>${take ? `<div class="fm-take">${icon('warning-sign')}<span>${esc(take)}</span></div>` : ''}`;
      if (off.dataset.h !== html) { off.dataset.h = html; off.innerHTML = html; }
    }
  }

  renderPresets() {
    const list = this.presets();
    const f = this.freq();
    let h = '';
    for (let i = 0; i < 9; i++) {
      const p = list[i];
      h += p
        ? `<button class="fm-pre${f != null && Math.abs(p.freq_hz - f) < 5e3 ? ' on' : ''}" data-pi="${i}" data-hz="${p.freq_hz}" data-tip="${esc(`${i + 1}: ${p.name || ''} ${mhz(p.freq_hz)} MHz · click: tune · shift+click: store current · right-click: clear`)}"><b>${i + 1}</b><span class="nm">${esc(p.name || mhz(p.freq_hz, 1))}</span><span class="fq">${mhz(p.freq_hz, 1)}</span></button>`
        : `<button class="fm-pre empty" data-pi="${i}" data-hz="0" data-tip="Empty preset ${i + 1}: click to store the current frequency"><b>${i + 1}</b><span class="nm">—</span><span class="fq">&nbsp;</span></button>`;
    }
    if (h !== this.presHtml) { this.presHtml = h; this.presEl.innerHTML = h; }
  }

  renderStations() {
    const l = this.stations;
    setText(this.t.stcount, l.length ? String(l.length) : '');
    this.t.stempty.hidden = l.length > 0;
    const h = l.map((x) => {
      const rssi = x.rssi_dbfs;
      const w = rssi == null ? 0 : clamp01((rssi + 100) / 100) * 100;
      const tip = [x.rt, x.pi ? 'PI ' + String(x.pi).toUpperCase() : '', x.snr_db != null ? `SNR ${num(x.snr_db)} dB` : ''].filter(Boolean).join(' · ');
      return `<tr data-hz="${x.freq_hz}"${tip ? ` data-tip="${esc(tip)}"` : ''}><td class="r">${mhz(x.freq_hz, 1)}</td><td class="ps">${esc((x.ps || '').trim() || D)}</td><td class="dim">${esc(x.pty_text || '')}</td><td><div class="sbar"><i style="width:${w.toFixed(0)}%"></i></div><span class="sv">${num(rssi, 0)}</span></td><td>${x.stereo ? 'ST' : ''}</td></tr>`;
    }).join('');
    if (h !== this.stHtml) { this.stHtml = h; this.stBody.innerHTML = h; this.hotRow = null; }
    this.renderStationsHot();
  }

  renderStationsHot() {
    const f = this.freq();
    let hot = null;
    for (const tr of this.stBody.children) if (f != null && Math.abs(Number(tr.dataset.hz) - f) < 5e4) { hot = tr; break; }
    if (hot === this.hotRow) return;
    this.hotRow?.classList.remove('sel');
    hot?.classList.add('sel');
    this.hotRow = hot;
  }
}
