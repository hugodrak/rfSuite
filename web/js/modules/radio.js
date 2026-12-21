// Shared building blocks for the full-page radio modules (FM, ATC, CELL,
// IoT): value formatting, JSON calls, stream lifecycle (pause while
// hidden), head bar (status + START/STOP), takeover hint, stopped overlay,
// gain selector, audio panel and receiver stats grid. All renderers write
// the DOM in place and only when a value changes.
import { icon, setIcon } from '../icons.js';
import { esc, Link } from './common.js';

export const D = '—';
// RTL-SDR R820T/R828D gain steps (dB)
export const GAINS = [0.0, 0.9, 1.4, 2.7, 3.7, 7.7, 8.7, 12.5, 14.4, 15.7, 16.6, 19.7, 20.7, 22.9, 25.4, 28.0, 29.7, 32.8, 33.8, 36.4, 37.2, 38.6, 40.2, 42.1, 43.4, 43.9, 44.5, 48.0, 49.6];
export const num = (v, d = 1) => (v == null || !isFinite(v) ? D : Number(v).toFixed(d));
export const mhz = (hz, d = 2) => (hz == null || !isFinite(hz) ? D : (hz / 1e6).toFixed(d));
export const clamp01 = (v) => Math.max(0, Math.min(1, v));

export function setText(n, t) { t = String(t); if (n.textContent !== t) n.textContent = t; }
export function setW(n, f) { const w = (clamp01(f) * 100).toFixed(1) + '%'; if (n.style.width !== w) n.style.width = w; }
export function upt(s) {
  if (s == null || !isFinite(s)) return D;
  s = Math.floor(s);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = s % 60;
  return `${h}:${String(m).padStart(2, '0')}:${String(x).padStart(2, '0')}`;
}

// JSON request; throws with the server's error text
export async function call(method, path, body) {
  const r = await fetch(path, {
    method, cache: 'no-store',
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
  });
  const txt = await r.text();
  if (!r.ok) throw new Error(txt.trim() || `${r.status} ${r.statusText}`);
  try { return txt ? JSON.parse(txt) : null; } catch { return null; }
}

// State stream (~5 Hz) + spectrum stream (~12 Hz) of a page module. Both run
// only while the module is live *and* its page is shown: browsers allow ~6
// HTTP/1.1 connections per host, and FM + ATC + map streams + audio would
// exhaust them. Audio is separate and keeps playing in the background.
export class PageStreams {
  constructor(base, { onState, onSpectrum, onLink, tag }) {
    this.state = new Link(`${base}/stream`, onState, onLink, tag);
    this.spec = new Link(`${base}/spectrum`, onSpectrum, null, tag + ' spectrum');
    this.started = false;
    this.visible = false;
    this.on = false;
  }
  start() { this.started = true; this.sync(); }
  stop() { this.started = false; this.sync(); }
  show(v) { this.visible = v; this.sync(); }
  sync() {
    const want = this.started && this.visible;
    if (want === this.on) return;
    this.on = want;
    if (want) { this.state.connect(); this.spec.connect(); } else { this.state.close(); this.spec.close(); }
  }
}

// Head bar of a page module: status dot, "NAME · SRC · STATE · detail" line
// and the START/STOP button. h = { dot, state, pwr }; src is the source name.
export function renderRunHead(h, name, s, linkOK, src) {
  const run = s.state === 'running';
  const cls = 'dot ' + (linkOK === false ? 'lost' : (s.state || 'stopped'));
  if (h.dot.className !== cls) h.dot.className = cls;
  setText(h.state, linkOK === false ? `${name} · LINK LOST: reconnecting` : [name, String(src || '').toUpperCase(), String(s.state || '').toUpperCase(), s.detail].filter(Boolean).join(' · '));
  if (!h.pwr) return;
  setIcon(h.pwr, run ? 'stop' : 'play');
  setText(h.pwr.querySelector('span'), `${run ? 'STOP' : 'START'} ${name.toUpperCase()}`);
  h.pwr.classList.toggle('pri', !run);
}

// Takeover hint ("starting stops X on the same dongle"): el holds a <span>.
export function renderTake(el, txt) {
  el.hidden = !txt;
  if (txt) setText(el.querySelector('span'), txt);
}

// "Stopped" overlay over a page's spectrum; rebuilt only when its text changes.
export function renderOffline(off, show, name, s, take) {
  off.hidden = !show;
  if (!show) return;
  const html = `<div>${icon('offline')}<b>${name} ${esc(String(s.state || 'stopped').toUpperCase())}</b></div><div class="mut">${esc(s.detail || `Press START ${name} (top left) or the play button in the top bar.`)}</div>${take ? `<div class="fm-take">${icon('warning-sign')}<span>${esc(take)}</span></div>` : ''}`;
  if (off.dataset.h !== html) { off.dataset.h = html; off.innerHTML = html; }
}

// gain <select>: auto + the tuner's steps
export const gainOptions = (autoLabel = 'auto (AGC)') => `<option value="auto">${autoLabel}</option>${GAINS.map((g) => `<option value="${g.toFixed(1)}">${g.toFixed(1)} dB</option>`).join('')}`;

// follow the backend's gain setting ("auto" / "40.2"), else snap gain_db;
// leaves the control alone while the user is using it
export function syncGain(sel, setting, gainDb) {
  if (document.activeElement === sel) return;
  const set = String(setting ?? '').trim().toLowerCase();
  let v = set === 'auto' || set === '' ? 'auto' : isFinite(Number(set)) ? Number(set).toFixed(1) : null;
  if (v && ![...sel.options].some((o) => o.value === v)) sel.add(new Option(v + ' dB', v));
  if (!v && gainDb != null) {
    let best = GAINS[0];
    for (const g of GAINS) if (Math.abs(g - gainDb) < Math.abs(best - gainDb)) best = g;
    v = best.toFixed(1);
  }
  if (v && sel.value !== v) sel.value = v;
}

// ---------- audio panel ----------
export function audioPanelHTML(key = 'Space') {
  return `
      <section class="rx-sec fm-audio">
        <h3>${icon('headset')}AUDIO<span class="sp"></span><span class="mut" data-a="fmt"></span></h3>
        <div class="fm-arow">
          <button class="b pri fm-play" data-act="play" data-tip="Play / stop audio in this browser (${key})">${icon('play')}<span>PLAY</span></button>
          <button class="ib" data-act="mute" data-tip="Mute (M)">${icon('volume-up')}</button>
          <input type="range" class="fm-vol" min="0" max="100" step="1" aria-label="Volume" data-tip="Volume">
        </div>
        <div class="fm-buf" data-tip="Jitter buffer fill (target marked). Underruns rebuffer with silence.">
          <div class="bar"><i data-a="buf"></i><b data-a="buft"></b></div>
          <span data-a="txt">AUDIO OFF</span>
        </div>
      </section>`;
}

// Binds an AudioPlayer to the controls found under `root` ([data-act=play],
// [data-act=mute], .fm-vol, [data-a=...]). Volume persists in prefs[volKey].
export class AudioUI {
  constructor(root, player, prefs, volKey) {
    this.p = player;
    this.a = {};
    for (const n of root.querySelectorAll('[data-a]')) this.a[n.dataset.a] = n;
    this.playBtns = [...root.querySelectorAll('[data-act="play"]')];
    this.muteBtns = [...root.querySelectorAll('[data-act="mute"]')];
    const vol = prefs.get(volKey) ?? 0.8;
    player.setVolume(vol);
    for (const v of root.querySelectorAll('.fm-vol')) {
      v.value = Math.round(vol * 100);
      v.addEventListener('input', () => {
        const x = v.value / 100;
        player.setVolume(x);
        prefs.set(volKey, x);
        for (const o of root.querySelectorAll('.fm-vol')) if (o !== v) o.value = v.value;
      });
    }
    player.onStat = (st) => this.render(st);
    this.render(player.stat);
  }
  toggle() { if (this.p.playing) this.p.stop(); else this.p.start(); this.render(this.p.stat); }
  toggleMute() { this.p.setMuted(!this.p.muted); this.render(this.p.stat); }
  render(st) {
    const on = this.p.playing, a = this.a;
    for (const b of this.playBtns) {
      setIcon(b, on ? 'stop' : 'play');
      const s = b.querySelector('span'); if (s) setText(s, on ? 'STOP' : 'PLAY');
      b.classList.toggle('on', on);
    }
    for (const b of this.muteBtns) { setIcon(b, this.p.muted ? 'volume-off' : 'volume-up'); b.classList.toggle('on', this.p.muted); }
    if (!a.txt) return;
    const target = st.targetMs || 200;
    setW(a.buf, (st.fillMs || 0) / (target * 2.5));
    a.buft.style.left = (100 / 2.5).toFixed(1) + '%';
    const lbl = { off: 'AUDIO OFF', connecting: 'CONNECTING…', buffering: 'BUFFERING', playing: 'PLAYING', retry: 'NO STREAM: retrying', error: 'ERROR' }[st.state] || st.state;
    const parts = [lbl];
    if (on && st.state !== 'retry') parts.push(`${Math.round(st.fillMs || 0)} ms`, `${st.underruns || 0} underruns`);
    if (st.err) parts.push(st.err);
    if (this.p.muted && on) parts.push('MUTED');
    setText(a.txt, parts.join(' · '));
    const health = st.state === 'playing' ? ((st.fillMs || 0) < target * 0.4 ? 'warn' : 'ok') : st.state === 'retry' || st.state === 'error' ? 'bad' : '';
    a.buf.parentElement.parentElement.dataset.h = health;
    if (a.fmt) setText(a.fmt, on ? `${(st.rate / 1000).toFixed(0)} kHz · ${st.channels === 1 ? 'mono' : 'stereo'}${st.kbps ? ` · ${Math.round(st.kbps)} kb/s` : ''}` : '');
  }
}

// ---------- receiver stats ----------
const RX_FIELDS = [['center', 'CENTER'], ['sr', 'SAMPLE RATE'], ['gain', 'GAIN'], ['tuner', 'TUNER'], ['ppm', 'PPM'], ['src', 'SOURCE'],
  ['sig', 'SIGNAL dBFS'], ['noise', 'NOISE dBFS'], ['up', 'UPTIME'], ['drop', 'DROPPED'], ['iq', 'IQ dBFS'], ['lst', 'AUDIO LISTENERS'], ['adrop', 'AUDIO DROPPED']];
export function receiverHTML() {
  return `
      <section class="rx-sec">
        <h3>${icon('cell-tower')}RECEIVER</h3>
        <div class="rx-g">${RX_FIELDS.map(([k, l]) => `<div><span class="k">${l}</span><span class="v" data-r="${k}">${D}</span></div>`).join('')}</div>
      </section>`;
}
export function renderReceiver(rv, r, gainDb) {
  const cnt = (v) => (v != null ? Number(v).toLocaleString('en-US') : D);
  setText(rv.center, r.center_hz ? mhz(r.center_hz, 3) + ' MHz' : D);
  setText(rv.sr, r.sample_rate ? (r.sample_rate / 1e6).toFixed(3) + ' MS/s' : D);
  setText(rv.gain, r.gain_db != null ? num(r.gain_db, 1) + ' dB' : gainDb != null ? num(gainDb, 1) + ' dB' : 'auto');
  setText(rv.tuner, r.tuner || D);
  setText(rv.ppm, r.ppm ?? D);
  setText(rv.src, [String(r.source || '').toUpperCase(), r.device_index != null ? '#' + r.device_index : ''].filter(Boolean).join(' ') || D);
  setText(rv.sig, num(r.signal_dbfs));
  setText(rv.noise, num(r.noise_dbfs));
  setText(rv.up, upt(r.uptime_s));
  setText(rv.drop, cnt(r.samples_dropped));
  setText(rv.iq, num(r.iq_dbfs));
  setText(rv.lst, r.audio_listeners ?? D);
  setText(rv.adrop, cnt(r.audio_dropped));
}
