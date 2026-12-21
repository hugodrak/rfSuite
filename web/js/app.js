// rfSuite shell: top bar, module tabs, theme, status, keyboard, settings,
// shared map click arbitration (aircraft > vessels > airports).
import { api } from './api.js';
import { prefs } from './prefs.js';
import { icon, setIcon, MODULE_ICONS } from './icons.js';
import { initTooltips } from './tooltip.js';
import { RFMap } from './map.js';
import { Settings } from './settings.js';
import { Airports } from './airports.js';
import { ADSB } from './modules/adsb.js';
import { AIS } from './modules/ais.js';
import { RXView } from './modules/rx.js';
import { FM } from './modules/fm.js';
import { ATC } from './modules/atc.js';
import { Cell } from './modules/cell.js';
import { IoT } from './modules/iot.js';
import { TV } from './modules/tv.js';
import { chanName } from './modules/airband.js';
import { esc } from './modules/common.js';

const $ = (id) => document.getElementById(id);
const state = { config: null, modules: [], system: null, link: {}, snap: {} };
let devAlias = {}; // "serial:XXX" -> "N" from the last /api/devices
const MOD_NAME = { adsb: 'ADS-B', ais: 'AIS', fm: 'FM', atc: 'ATC', am: 'ATC', tv: 'DVB-T', cell: 'CELL', iot: 'IoT' };
const PAGE_IDS = ['fm', 'atc', 'iot', 'tv']; // full-page modules

// ---------- theme / toggles ----------
function applyTheme() {
  const t = prefs.get('theme') === 'red' ? 'red' : 'dark';
  document.documentElement.dataset.theme = t;
  setIcon($('btn-theme'), t === 'red' ? 'eye-open' : 'moon');
  $('btn-theme').classList.toggle('on', t === 'red');
}
function bindToggle(btnId, key) {
  const b = $(btnId);
  const sync = () => b.classList.toggle('on', !!prefs.get(key));
  b.addEventListener('click', () => prefs.toggle(key));
  prefs.on(key, sync);
  sync();
}
function applyPanel() {
  const on = prefs.get('panel');
  document.body.classList.toggle('nopanel', !on);
  setIcon($('btn-panel'), on ? 'menu-closed' : 'menu-open');
  rfmap.map.invalidateSize({ pan: false });
}

applyTheme();
initTooltips();
prefs.on('theme', applyTheme);

const rfmap = new RFMap($('map'));
const getModules = () => state.modules;
const rx = new RXView($('view-rx'), { getModules });
const mods = {};
const active = () => mods[state.active] || mods.adsb;

mods.adsb = new ADSB({
  rfmap,
  onSnapshot: (s) => {
    state.snap.adsb = s;
    rx.update(s, mods.adsb.ac.size);
    if (state.active === 'adsb') { renderStatus(); rfmap.setCoverage(s.receiver?.range_by_bearing); }
  },
  onLink: (ok) => { state.link.adsb = ok; if (state.active === 'adsb') renderStatus(); },
});
mods.ais = new AIS({
  rfmap,
  root: $('mp-ais'),
  getModules,
  onSnapshot: (s) => {
    state.snap.ais = s;
    if (state.active === 'ais') { renderStatus(); rfmap.setCoverage(s.receiver?.range_by_bearing); }
  },
  onLink: (ok) => { state.link.ais = ok; if (state.active === 'ais') renderStatus(); },
});
mods.fm = new FM({
  root: $('fmview'),
  getConfig: () => state.config,
  saveMerged,
  startStop: () => runToggle('fm'),
  takeover: () => takeoverHint('fm'),
  banner: (m) => banner(m),
  onSnapshot: (s) => { state.snap.fm = s; if (state.active === 'fm') renderStatus(); },
  onLink: (ok) => { state.link.fm = ok; if (state.active === 'fm') renderStatus(); },
});
mods.atc = new ATC({
  root: $('atcview'),
  getConfig: () => state.config,
  saveMerged,
  startStop: () => runToggle('atc'),
  takeover: () => takeoverHint('atc'),
  banner: (m) => banner(m),
  onSnapshot: (s) => { state.snap.atc = s; if (state.active === 'atc') renderStatus(); },
  onLink: (ok) => { state.link.atc = ok; if (state.active === 'atc') renderStatus(); },
});
mods.cell = new Cell({
  rfmap,
  root: $('mp-cell'),
  mapMount: document.querySelector('main'),
  getConfig: () => state.config,
  getModules,
  saveMerged,
  refreshConfig: async () => { try { applyConfig(await api.get('api/config')); } catch { /* keep */ } },
  startStop: () => runToggle('cell'),
  isRunning: () => state.modules.find((m) => m.id === 'cell')?.state === 'running',
  takeover: () => takeoverHint('cell'),
  banner: (m) => banner(m),
  confirm: (title, html, ok) => askSwitch(title, html, { ok, icon: 'tick', noAsk: false }),
  onSnapshot: (s) => { state.snap.cell = s; if (state.active === 'cell') renderStatus(); },
  onLink: (ok) => { state.link.cell = ok; if (state.active === 'cell') renderStatus(); },
});
mods.iot = new IoT({
  root: $('iotview'),
  getConfig: () => state.config,
  saveMerged,
  refreshConfig: async () => { try { applyConfig(await api.get('api/config')); } catch { /* keep */ } },
  startStop: () => runToggle('iot'),
  takeover: () => takeoverHint('iot'),
  banner: (m) => banner(m),
  confirm: (title, html, ok) => askSwitch(title, html, { ok, icon: 'trash', noAsk: false }),
  onSnapshot: (s) => { state.snap.iot = s; if (state.active === 'iot') renderStatus(); },
  onLink: (ok) => { state.link.iot = ok; if (state.active === 'iot') renderStatus(); },
});
mods.tv = new TV({
  root: $('tvview'),
  getConfig: () => state.config,
  saveMerged,
  startStop: () => runToggle('tv'),
  takeover: () => takeoverHint('tv'),
  banner: (m) => banner(m),
  onSnapshot: (s) => { state.snap.tv = s; if (state.active === 'tv') renderStatus(); },
  onLink: (ok) => { state.link.tv = ok; if (state.active === 'tv') renderStatus(); },
});
const MAP_STREAMED = ['ais', 'cell']; // map modules with a stream gated by backend liveness
const isPage = (id) => !!mods[id]?.page;
const airports = new Airports(rfmap);
if (new URLSearchParams(location.search).has('debug')) window.rf = { mods, rfmap, rx, airports, prefs, state }; // console handle, ?debug only
mods.adsb.connect(); // aircraft ASAP, before anything else loads
rfmap.loadBasemap();

bindToggle('btn-labels', 'labels');
bindToggle('btn-trails', 'trails');
bindToggle('btn-cov', 'cov');
bindToggle('btn-posonly', 'posOnly');
bindToggle('btn-rssicol', 'rssiCol');
bindToggle('btn-apt', 'airports');
bindToggle('btn-share', 'shareLayers');
$('btn-theme').addEventListener('click', toggleTheme);
$('btn-panel').addEventListener('click', () => prefs.toggle('panel'));
prefs.on('panel', applyPanel);
applyPanel();
$('btn-locate').addEventListener('click', () => rfmap.locateReceiver());
$('btn-fit').addEventListener('click', () => active().fitAll());
prefs.on('shareLayers', () => applyLayers());

function toggleTheme() { prefs.set('theme', prefs.get('theme') === 'red' ? 'dark' : 'red'); }

// ---------- module switching ----------
const isLive = (id) => { const m = state.modules.find((x) => x.id === id); return !!m && m.state !== 'planned'; };

function applyLayers() {
  const share = !!prefs.get('shareLayers');
  const page = isPage(state.active);
  for (const [id, m] of Object.entries(mods)) {
    if (m.page) continue;
    const live = id === 'adsb' || isLive(id);
    const on = !page && live && (id === state.active || share);
    m.setVisible(on, on && id !== state.active);
  }
}

function setActive(id) {
  if (!mods[id] || (id !== 'adsb' && !isLive(id))) id = 'adsb';
  const changed = state.active !== id;
  const wasPage = isPage(state.active);
  state.active = id;
  prefs.set('mod', id);
  const page = isPage(id);
  // full-page modules (FM) replace the map + side panel
  document.body.classList.toggle('pagemod', page);
  for (const [k, m] of Object.entries(mods)) if (m.page) m.show(k === id);
  if (wasPage && !page) requestAnimationFrame(() => rfmap.map.invalidateSize({ pan: false }));
  // browsers allow ~6 HTTP/1.1 connections per host: while a full-page module
  // is shown, pause the map modules' SSE streams (they resume with a fresh snapshot)
  if (page && !wasPage) { mods.adsb.link.close(); if (mods.ais.started) mods.ais.link.close(); }
  else if (!page && wasPage) { mods.adsb.connect(); if (mods.ais.started) mods.ais.link.connect(); }
  for (const k of ['adsb', 'ais', 'cell']) $('mp-' + k).hidden = id !== k;
  for (const b of $('tabs').querySelectorAll('.tab')) b.classList.toggle('on', b.dataset.id === id);
  if (page) {
    applyLayers();
    if (changed) renderStatus();
    return;
  }
  setIcon($('btn-fit'), mods[id].icon);
  $('btn-fit').dataset.tip = id === 'ais' ? 'Fit all vessels' : id === 'cell' ? 'Fit map to the candidate sites of the selected heard cell (F)' : 'Fit all aircraft';
  $('btn-posonly').hidden = id !== 'adsb';
  applyLayers();
  if (id === 'cell') mods.cell.showPanel(); else setView(prefs.get('pview'));
  if (changed) {
    rfmap.setCoverage(state.snap[id]?.receiver?.range_by_bearing);
    renderStatus();
  }
}

// panel views (list / RX) inside the active module panel
function setView(v) {
  if (state.active === 'cell') { mods.cell.setView(v === 'list' ? 'cells' : v); return; } // CELLS / BANDS / RX (own pref)
  v = v === 'rx' ? 'rx' : 'list';
  prefs.set('pview', v);
  if (isPage(state.active)) return;
  const root = $('mp-' + (state.active || 'adsb'));
  for (const b of root.querySelectorAll('.ptab')) b.classList.toggle('on', b.dataset.view === v);
  for (const pv of root.querySelectorAll('.pview')) pv.hidden = pv.dataset.view !== v;
  if (v === 'rx') (state.active === 'ais' ? mods.ais.rx : rx).show();
  else if (state.active === 'ais') mods.ais.showPanel();
}
$('panel').addEventListener('click', (e) => {
  const b = e.target.closest('.ptab');
  if (b) setView(b.dataset.view);
});

// ---------- shared map clicks ----------
function hitAny(lp) {
  const order = [state.active, ...Object.keys(mods).filter((k) => k !== state.active)];
  for (const id of order) { const h = mods[id].hitTest(lp); if (h) return [id, h]; }
  return null;
}
rfmap.map.on('click', (e) => {
  const hit = hitAny(e.layerPoint);
  if (hit) {
    const [id, key] = hit;
    if (id !== state.active) setActive(id);
    mods[id].select(key, { scroll: true });
    airports.closeCard();
    return;
  }
  active().select(null);
  const apt = airports.hitTest(e.layerPoint);
  if (apt) airports.openCard(apt); else airports.closeCard();
});
rfmap.map.on('mousemove', (e) => {
  rfmap.map.getContainer().style.cursor = hitAny(e.layerPoint) || airports.hitTest(e.layerPoint) ? 'pointer' : '';
});

// ---------- status bar ----------
function renderStatus() {
  const id = state.active || 'adsb';
  const s = state.snap[id];
  const m = mods[id];
  const name = MOD_NAME[id] || id.toUpperCase();
  const dot = $('st-src').querySelector('.dot');
  const txt = $('st-src-txt');
  const src = String(state.config?.[id]?.source || '').toUpperCase();
  const fm = id === 'fm', atc = id === 'atc', cell = id === 'cell';
  $('st-rate').parentElement.hidden = fm || atc || cell;
  $('st-cnt').hidden = fm || atc;
  if (state.link[id] === false) {
    dot.className = 'dot lost';
    txt.textContent = 'LINK LOST: reconnecting';
  } else if (s) {
    dot.className = 'dot ' + (s.state || 'stopped');
    txt.textContent = [name, src, (s.state || '').toUpperCase(), s.detail].filter(Boolean).join(' · ');
  } else {
    dot.className = 'dot stopped';
    txt.textContent = name + ' · waiting for data';
  }
  $('st-src').dataset.tip = txt.textContent;
  const running = s?.state === 'running';
  setIcon($('btn-run'), running ? 'stop' : 'play');
  $('btn-run').dataset.tip = `${running ? 'Stop' : 'Start'} ${name}`;
  setTxt($('st-cntk'), id === 'ais' ? 'VSL' : cell ? 'CELLS' : id === 'iot' ? 'DEV' : 'AC');
  $('st-cnt').dataset.tip = id === 'ais' ? 'Vessels tracked / with position' : cell ? 'Cells heard / carriers detected' : id === 'iot' ? 'Devices heard / marked as own' : 'Aircraft tracked / with position';
  const r = s?.receiver || {};
  const c = m.counts();
  if (id === 'tv') {
    $('st-rate').parentElement.hidden = true;
    setTxt($('st-cntk'), 'MUX');
    $('st-cnt').dataset.tip = 'Occupied channels / analysed multiplexes';
    $('st-freq').parentElement.dataset.tip = 'Tuner center frequency';
    setTxt($('st-freq'), r.center_hz ? (r.center_hz / 1e6).toFixed(3) : '--');
    setTxt($('st-ac'), `${c.n}/${c.pos}`);
    setTxt($('st-sig'), r.iq_dbfs != null ? r.iq_dbfs.toFixed(1) : '--');
    $('st-sig').parentElement.dataset.tip = 'IQ level (dBFS)';
    return;
  }
  if (fm) {
    $('st-freq').textContent = s?.freq_hz ? (s.freq_hz / 1e6).toFixed(2) : '--';
    $('st-sig').textContent = s?.rssi_dbfs != null ? s.rssi_dbfs.toFixed(1) : '--';
    return;
  }
  if (cell) {
    $('st-freq').parentElement.dataset.tip = 'Tuner center frequency';
    setTxt($('st-freq'), r.center_hz ? (r.center_hz / 1e6).toFixed(3) : '--');
    setTxt($('st-ac'), `${c.n}/${c.pos}`);
    setTxt($('st-sig'), r.iq_dbfs != null ? r.iq_dbfs.toFixed(1) : '--');
    $('st-sig').parentElement.dataset.tip = 'IQ level (dBFS)';
    return;
  }
  $('st-sig').parentElement.dataset.tip = 'Signal level (dBFS, uncalibrated)';
  if (atc) {
    const single = (s?.mode || 'single') === 'single';
    $('st-freq').textContent = single ? (s?.freq_hz ? s.label || chanName(s.freq_hz, s.spacing_khz) : '--') : (s?.center_hz ? (s.center_hz / 1e6).toFixed(3) : '--');
    $('st-freq').parentElement.dataset.tip = single ? 'Tuned channel' : 'Tuner center frequency';
    $('st-sig').textContent = r.signal_dbfs != null ? r.signal_dbfs.toFixed(1) : '--';
    return;
  }
  $('st-freq').parentElement.dataset.tip = 'Tuned frequency';
  $('st-freq').textContent = r.center_hz ? (r.center_hz / 1e6).toFixed(3) : '--';
  $('st-rate').textContent = Number(r.rate ?? s?.stats?.rate ?? 0).toFixed(1);
  $('st-ac').textContent = `${c.n}/${c.pos}`;
  $('st-sig').textContent = r.signal_dbfs != null ? r.signal_dbfs.toFixed(1) : '--';
}

function setTxt(n, t) { if (n.textContent !== t) n.textContent = t; }

function clock() {
  $('st-clock').textContent = new Date().toISOString().slice(11, 19);
  setTimeout(clock, 1000 - (Date.now() % 1000) + 5);
}
clock();

$('btn-run').addEventListener('click', () => runToggle(state.active || 'adsb'));

// ---------- start/stop with dongle arbitration ----------
async function refreshDevAlias() {
  try {
    const d = await api.get('api/devices');
    devAlias = {};
    for (const x of Array.isArray(d) ? d : []) if (x.serial) devAlias['serial:' + x.serial] = String(x.index);
  } catch { /* keep last */ }
}
const devKey = (d) => { const s = String(d ?? '').trim(); return devAlias[s] || s; };
const devLabel = (d) => { const s = String(d ?? ''); return /^\d+$/.test(s) ? 'dongle ' + s : s.startsWith('serial:') ? 'dongle SN ' + s.slice(7) : 'dongle ' + s; };

// running SDR modules that starting `id` would stop (same dongle)
function conflicts(id) {
  const me = state.modules.find((m) => m.id === id);
  if (!me || !me.uses_sdr || !me.device) return { me, list: [] };
  const k = devKey(me.device);
  return { me, list: state.modules.filter((m) => m.id !== id && m.state === 'running' && m.uses_sdr && m.device && devKey(m.device) === k) };
}
async function liveInfo(id) {
  // map streams may be paused (FM page): ask the backend for current counts
  if (id === 'adsb' || id === 'ais') {
    let n = mods[id].counts().n;
    try { const s = await api.get(id === 'adsb' ? 'api/adsb/aircraft' : 'api/ais/vessels'); n = s?.stats?.[id === 'adsb' ? 'aircraft' : 'vessels'] ?? n; } catch { /* use last */ }
    return `${n} ${id === 'adsb' ? 'aircraft' : 'vessels'} tracked`;
  }
  if (id === 'fm') { const s = state.snap.fm; return s?.freq_hz ? `tuned to ${(s.freq_hz / 1e6).toFixed(2)} MHz${s.rds?.ps?.trim() ? ' ' + s.rds.ps.trim() : ''}` : ''; }
  if (id === 'cell') {
    let s = state.snap.cell;
    try { s = await api.get('api/cell/state'); } catch { /* use last (stream runs only on the CELL tab) */ }
    if (!s) return '';
    if (s.mode === 'scan' || s.scan?.running) return `scanning${s.scan?.band != null ? ' ' + String(s.scan.band).toUpperCase() : ''}`;
    if (s.mode === 'monitor') return `monitoring a carrier, ${(s.cells || []).length} cells heard`;
    return `${(s.cells || []).length} cells heard`;
  }
  if (id === 'tv') {
    let s = state.snap.tv;
    try { s = await api.get('api/tv/state'); } catch { /* use last (stream paused while hidden) */ }
    if (!s) return '';
    if (s.scan?.running) return `${s.scan.mode === 'scan' ? 'scanning' : 'analysing'} UHF${s.scan.channel ? ' ch ' + s.scan.channel : ''}`;
    return `${(s.muxes || []).length} multiplexes found`;
  }
  if (id === 'iot') {
    let s = state.snap.iot;
    try { s = await api.get('api/iot/state'); } catch { /* use last (stream paused while hidden) */ }
    return s ? `${s.stats?.devices ?? 0} devices heard` : '';
  }
  if (id === 'atc') {
    let s = state.snap.atc;
    try { s = await api.get('api/atc/state'); } catch { /* use last (stream paused while hidden) */ }
    if (!s) return '';
    if ((s.mode || 'single') === 'single') return s.freq_hz ? `listening to ${s.label || chanName(s.freq_hz, s.spacing_khz)}` : '';
    return `${s.mode === 'scan' ? 'scanning' : 'monitoring'} ${(s.channels || []).length} channels`;
  }
  return '';
}
function takeoverHint(id) {
  const { me, list } = conflicts(id);
  if (!list.length) return '';
  return `Starting ${MOD_NAME[id] || id} takes over ${devLabel(me.device)} from ${list.map((m) => MOD_NAME[m.id] || m.name).join(', ')}, which will stop.`;
}

// themed confirm modal; resolves true on the OK button (default SWITCH).
// opts: { ok: button label, icon, noAsk: show the "don't ask again" box }
function askSwitch(title, html, { ok = 'SWITCH', icon: ic = 'refresh', noAsk = true } = {}) {
  const dlg = $('confirm');
  $('cf-title').textContent = title;
  $('cf-body').innerHTML = html;
  $('cf-oklbl').textContent = ok;
  setIcon($('cf-ok'), ic);
  $('cf-noask').closest('label').hidden = !noAsk;
  $('cf-noask').checked = false;
  dlg.returnValue = '';
  dlg.showModal();
  $('cf-cancel').focus();
  return new Promise((res) => {
    dlg.addEventListener('close', () => {
      const ok = dlg.returnValue === 'switch';
      if (ok && $('cf-noask').checked) prefs.set('confirmSwitch', false);
      res(ok);
    }, { once: true });
  });
}

async function runToggle(id) {
  if (runToggle.busy) return;
  runToggle.busy = true;
  try {
    const running = state.snap[id]?.state === 'running' || state.modules.find((m) => m.id === id)?.state === 'running';
    if (!running && prefs.get('confirmSwitch') !== false) {
      try { state.modules = await api.get('api/modules'); } catch { /* use last */ }
      await refreshDevAlias();
      const { me, list } = conflicts(id);
      if (list.length) {
        const nm = MOD_NAME[id] || me.name;
        const infos = await Promise.all(list.map((m) => liveInfo(m.id)));
        const who = list.map((m, i) => {
          const info = infos[i];
          return `<b>${esc(MOD_NAME[m.id] || m.name)}</b> (running${info ? ', ' + esc(info) : ''})`;
        }).join(', ');
        const ok = await askSwitch(`START ${nm.toUpperCase()}?`,
          `<p>Start <b>${esc(nm)}</b> on <b>${esc(devLabel(me.device))}</b>? This will stop ${who}.</p><p class="mut">One dongle serves one module at a time. To run both, give ${esc(nm)} another dongle in Settings.</p>`);
        if (!ok) return;
      }
    }
    state.modules = await api.post(`api/modules/${id}/${running ? 'stop' : 'start'}`);
    renderTabs();
  } catch (e) { banner(e.message); } finally { runToggle.busy = false; }
}

// ---------- module tabs ----------
function renderTabs() {
  const nav = $('tabs');
  const list = [...state.modules].sort((a, b) => a.order - b.order);
  // Same set of tabs as last time: patch class/tooltip/status dot in place.
  // Rebuilding innerHTML re-creates the <use> icons and makes them blink.
  const shape = list.map((m) => `${m.id}:${m.state === 'planned' || !mods[m.id]}`).join(',');
  if (shape === renderTabs.shape && nav.children.length === list.length) {
    list.forEach((m, i) => {
      const b = nav.children[i];
      const tip = m.state === 'planned' ? `${m.name}: planned. ${m.detail || ''}` : `${m.name}: ${m.state}${m.detail ? ' · ' + m.detail : ''}${mods[m.id] ? '' : ' (no UI yet)'}`;
      b.classList.toggle('on', m.id === state.active);
      if (b.dataset.tip !== tip) b.dataset.tip = tip;
      const dot = b.querySelector('i.dot');
      const cls = `dot ${m.state}`;
      if (dot && dot.className !== cls) dot.className = cls;
    });
    return;
  }
  renderTabs.shape = shape;
  const html = list.map((m) => {
    const planned = m.state === 'planned' || !mods[m.id];
    const tip = m.state === 'planned' ? `${m.name}: planned. ${m.detail || ''}` : `${m.name}: ${m.state}${m.detail ? ' · ' + m.detail : ''}${mods[m.id] ? '' : ' (no UI yet)'}`;
    return `<button class="tab${m.id === state.active ? ' on' : ''}${planned ? ' planned' : ''}" data-id="${esc(m.id)}" data-tip="${esc(tip)}" ${planned ? 'aria-disabled="true"' : ''}>${icon(MODULE_ICONS[m.id] || 'pulse')}${esc(m.name)}${m.state === 'planned' ? '' : `<i class="dot ${esc(m.state)}"></i>`}</button>`;
  }).join('');
  if (html !== renderTabs.last) { renderTabs.last = html; nav.innerHTML = html; }
}
$('tabs').addEventListener('click', (e) => {
  const b = e.target.closest('.tab');
  if (b && !b.classList.contains('planned')) setActive(b.dataset.id);
});

async function loadModules() {
  try { state.modules = await api.get('api/modules'); } catch { return; /* backend down */ }
  // AIS/CELL: stream only while the backend provides the module (CELL also
  // only while its tab is shown, see Cell.syncStreams)
  for (const id of MAP_STREAMED) {
    if (isLive(id) && !mods[id].started) mods[id].connect();
    else if (!isLive(id) && mods[id].started) mods[id].disconnect();
  }
  for (const id of PAGE_IDS) {
    if (isLive(id) && !mods[id].started) mods[id].connect();
    else if (!isLive(id) && mods[id].started) mods[id].disconnect();
  }
  if (isPage(state.active)) { mods.adsb.link.close(); mods.ais.link.close(); mods[state.active].renderTake(); } // see setActive
  if (!state.active) setActive(prefs.get('mod'));
  else if (state.active !== 'adsb' && !isLive(state.active)) setActive('adsb');
  else applyLayers();
  renderTabs();
}

// ---------- config ----------
function applyConfig(cfg) {
  state.config = cfg;
  rfmap.setConfig(cfg);
  for (const id of PAGE_IDS) mods[id].onConfig();
  mods.cell.onConfig();
  renderStatus();
}

// read-modify-write against the server copy so other modules' settings survive
async function saveMerged(mutate) {
  const cfg = await api.get('api/config');
  mutate(cfg);
  applyConfig(await api.put('api/config', cfg));
}

let lastRate = null;
async function saveConfig(cfg) {
  const saved = await api.put('api/config', cfg);
  applyConfig(saved);
  if (saved.adsb?.rate_ms !== lastRate && !isPage(state.active)) { lastRate = saved.adsb?.rate_ms; mods.adsb.connect(); if (mods.ais.started) mods.ais.connect(); } // SSE interval is fixed per connection
  setTimeout(loadModules, 500);
}

const settings = new Settings({
  getConfig: () => state.config,
  saveConfig,
  getSystem: () => state.system,
  getCenter: () => rfmap.center(),
});
$('btn-settings').addEventListener('click', async () => {
  try { state.system = await api.get('api/system'); } catch { /* keep last */ }
  settings.open();
});

function banner(msg) {
  const b = $('banner');
  if (!msg) { b.hidden = true; return; }
  b.innerHTML = icon('warning-sign') + '<span></span>';
  b.querySelector('span').textContent = msg;
  b.hidden = false;
  clearTimeout(banner.t);
  banner.t = setTimeout(() => { b.hidden = true; }, 8000);
}

(async () => {
  try {
    const cfg = await api.get('api/config');
    lastRate = cfg.adsb?.rate_ms;
    applyConfig(cfg);
    if (!rfmap.hadView && cfg.receiver?.set) {
      rfmap.map.setView([cfg.receiver.lat, cfg.receiver.lon], 7);
      mods.adsb.autoFit = false;
    }
  } catch (e) { banner('Backend unreachable: ' + e.message); }
  await loadModules();
  if (!state.active) setActive('adsb');
  setInterval(loadModules, 5000);
  try { state.system = await api.get('api/system'); } catch { /* optional */ }
})();

// ---------- keyboard ----------
document.addEventListener('keydown', (e) => {
  if (e.ctrlKey || e.metaKey || e.altKey) return;
  const tag = e.target.tagName;
  const typing = tag === 'INPUT' || tag === 'SELECT' || tag === 'TEXTAREA';
  if (document.querySelector('dialog[open]')) return; // settings, confirm, ATC channel dialogs
  if (e.key === 'Escape') { if (typing) e.target.blur(); if (active().escape) active().escape(); else active().select(null); airports.closeCard(); return; }
  if (typing) return;
  if (isPage(state.active)) {
    // full-page modules own the keyboard (no map toggles like S = shared layers)
    if (e.target.tagName === 'BUTTON' && e.key === 'Enter') return;
    if (active().onKey?.(e)) { e.preventDefault(); return; }
    if (e.key === 't' || e.key === 'T') toggleTheme();
    return;
  }
  // map modules with their own keys (CELL: Space, M, F, 1-4 filters) go first
  if (active().onKey) {
    if (e.key === ' ' && e.target.tagName === 'BUTTON') e.target.blur();
    if (active().onKey(e)) { e.preventDefault(); return; }
  }
  switch (e.key) {
    case '/': e.preventDefault(); if (!prefs.get('panel')) prefs.set('panel', true); setView('list'); active().focusSearch(); break;
    case 't': case 'T': toggleTheme(); break;
    case 'l': case 'L': prefs.toggle('labels'); break;
    case 'a': case 'A': prefs.toggle('trails'); break;
    case 'c': case 'C': prefs.toggle('cov'); break;
    case 'p': case 'P': prefs.toggle('panel'); break;
    case 'r': case 'R': prefs.toggle('airports'); break;
    case 's': case 'S': prefs.toggle('shareLayers'); break;
    case '1': setActive('adsb'); break;
    case '2': if (isLive('ais')) setActive('ais'); break;
    case '3': if (isLive('fm')) setActive('fm'); break;
    case '4': if (isLive('atc')) setActive('atc'); break;
    case '7': if (isLive('cell')) setActive('cell'); break;
    case '6': if (isLive('iot')) setActive('iot'); break;
    case '5': if (isLive('tv')) setActive('tv'); break;
    default: return;
  }
});
