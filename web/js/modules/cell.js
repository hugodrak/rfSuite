// Cellular module (LTE/5G NR scanner + OpenCelliD tower map). A map-based
// module like AIS: the tower layer and its toolbar live on the shared map;
// the side panel has scan/monitor controls and three views: CELLS (heard
// cells, sortable, candidates for the selected one), BANDS (band chart from
// the last sweep + live spectrum of the tuned window) and RX (receiver, ppm
// estimate, tower DB, log). The state stream (~2 Hz) runs only while the
// CELL tab is shown, the spectrum stream only while BANDS is shown. Every
// renderer writes the DOM in place and only when a value changes.
import { prefs } from '../prefs.js';
import { icon, setIcon } from '../icons.js';
import { esc, Link, LiveTable, DetailCard } from './common.js';
import { Spectrum } from './spectrum.js';
import { D, num, setText, setW, call, gainOptions, syncGain, upt } from './radio.js';
import { TowerLayer } from './cell-towers.js';
import { BandChart, carrierBw, arfcn } from './cell-bands.js';
import { RADIOS, BANDS, BAND_ORDER, bandNum, bandName, ratLabel, rbMHz, opKey, opLabel, mncsOf, fmtDist, fmtDate } from './cell-ops.js';

const VIEWS = ['cells', 'bands', 'rx'];
const RSRP_LO = -110, RSRP_HI = -30; // RSRP bar scale, dBFS
const STALE_S = 30;
const HW_NOTE = 'RTL-SDR v3 sees 700/800/900 MHz only. 5G at 3.5 GHz (n78) and LTE at 1800/2100/2600 MHz are out of range.';
const CAND_TIP = 'Candidates, not matches: the dongle decodes the PCI (physical cell ID, 0–503 LTE / 0–1007 NR), not the global cell ID that OpenCelliD stores. '
  + 'Candidates are the nearest tower sites of the same operator and technology, ranked by distance from the receiver. The real transmitter is often, but not always, one of the closest.';
const KEYS_TIP = 'Keyboard (CELL tab): Space scan / cancel · M monitor the selected carrier · F fit map to the candidates · 1–4 LTE / NR / UMTS / GSM tower filters · Esc deselect';
const PHASE = { sweep: 'SWEEP', search: 'CELL SEARCH' };

const toSec = (v) => {
  if (v == null || v === '') return null;
  if (typeof v === 'string') { const t = Date.parse(v); return isFinite(t) ? t / 1000 : null; }
  return v > 1e11 ? v / 1000 : v;
};
const sgn = (v, d) => (v == null || !isFinite(v) ? D : (v > 0 ? '+' : '') + Number(v).toFixed(d));

export class Cell {
  // opts: { rfmap, root, mapMount, getConfig, getModules, saveMerged, refreshConfig, startStop,
  //   isRunning, takeover, banner, confirm, onSnapshot, onLink }
  constructor(opts) {
    this.id = 'cell';
    this.icon = 'cell-tower';
    this.noun = 'cells';
    this.o = opts;
    this.root = opts.root;
    this.map = opts.rfmap.map;
    this.s = null;
    this.cells = new Map();
    this.carriers = new Map();
    this.selCell = null;
    this.selCarrier = null;
    this.started = false;   // module live on the backend
    this.shown = false;     // CELL tab active (map layer visible)
    this.view = VIEWS.includes(prefs.get('cellView')) ? prefs.get('cellView') : 'cells';
    this.towers = new TowerLayer({ rfmap: opts.rfmap, mount: opts.mapMount });
    this.link = new Link('api/cell/stream', (s) => this.ingest(s), (ok) => { this.linkOK = ok; opts.onLink?.(ok); this.renderCtl(); }, 'cell');
    this.specLink = new Link('api/cell/spectrum', (f) => { this.specAt = performance.now(); this.spec.push(f); }, null, 'cell spectrum');
    this.streamOn = false;
    this.specOn = false;
    this.build();
    prefs.on('panel', () => this.syncStreams());
    prefs.on('units', () => { this.renderCand(); this.renderDetail(); });
    setInterval(() => { if (this.streamOn && this.view === 'rx') this.fetchLog(); }, 3000);
    setInterval(() => { if (this.shown) this.fetchDB(); }, 30000);
    setInterval(() => { if (this.streamOn && this.view === 'bands') this.syncSpecOff(); }, 1000);
  }

  // ---------- DOM ----------
  build() {
    const r = this.root;
    r.innerHTML = `
      <div class="cl-ctl">
        <div class="cl-row">
          <button class="b pri cl-scan" data-act="scan" data-tip="Sweep the selected bands for carriers, then search them for LTE/NR cells (Space)">${icon('signal-search')}<span>SCAN</span></button>
          <button class="b cl-mon" data-act="monitor" data-tip="Monitor the selected carrier: track its cells continuously (M)">${icon('antenna')}<span>MONITOR</span></button>
          <span class="cl-selc mut" data-t="selc" data-tip="Selected carrier (pick one in BANDS or CELLS)">no carrier selected</span>
          <span class="sp"></span>
          <label class="atc-g" data-tip="Tuner gain. auto = rfSuite auto-range (backs off while clipping)">GAIN<select data-gain>${gainOptions('auto')}</select></label>
        </div>
        <div class="cl-row">
          <span class="fm-st cl-st"><i class="dot stopped"></i><span data-t="state">CELL · waiting for data</span></span>
          <span class="sp"></span>
          ${BAND_ORDER.map((n) => `<label class="chk cl-band" data-tip="${BANDS[n].id} downlink ${(BANDS[n].lo / 1e6).toFixed(0)}–${(BANDS[n].hi / 1e6).toFixed(0)} MHz${BANDS[n].nr ? ' (LTE + 5G NR n28)' : ''}"><input type="checkbox" data-band="${n}"><span></span>${BANDS[n].id} ${BANDS[n].mhz}</label>`).join('')}
          <span class="fm-keys mut" data-tip="${esc(KEYS_TIP)}">${icon('info-sign')}KEYS</span>
        </div>
        <div class="cl-prog" data-t="prog" hidden>
          <span class="bdg on" data-t="phase">SWEEP</span><span data-t="ptxt"></span>
          <span class="bar"><i data-t="pbar"></i></span><span data-t="pct">0%</span>
        </div>
        <div class="fm-take cl-take" data-t="take" hidden>${icon('warning-sign')}<span></span></div>
        <div class="cl-hw">${icon('antenna')}<span>${esc(HW_NOTE)}</span></div>
        <div class="cl-hw" data-t="nrnote" hidden>${icon('info-sign')}<span></span></div>
      </div>
      <div class="ptabs">
        <button class="ptab" data-view="cells">${icon('mobile-phone')}CELLS <span class="mut" data-t="ncell">0</span></button>
        <button class="ptab" data-view="bands">${icon('timeline-area-chart')}BANDS <span class="mut" data-t="ncar">0</span></button>
        <button class="ptab" data-view="rx">${icon('pulse')}RX</button>
      </div>
      <div class="pview" data-view="cells">
        <section class="detail" data-r="detail" hidden></section>
        <section class="cl-cand" data-r="cand" hidden>
          <div class="cl-ch">${icon('target')}CANDIDATE SITES<span class="cl-info" data-tip="${esc(CAND_TIP)}">${icon('info-sign')}</span><span class="mut" data-t="cnote"></span>
            <span class="sp"></span><button class="ib sm" data-act="fit" data-tip="Fit map to the receiver and candidates (F)">${icon('zoom-to-fit')}</button></div>
          <div class="cl-cl" data-r="clist"></div>
        </section>
        <div class="tw"><table class="cl-t"><tbody></tbody></table><div class="empty" data-r="empty">No cells heard yet</div></div>
      </div>
      <div class="pview" data-view="bands" hidden>
        <div class="cl-bh"><span class="k">${icon('timeline-area-chart')}BAND SCAN</span><span class="mut" data-t="bupd"></span><span class="sp"></span>
          <button class="ib sm" data-act="bandscan" data-tip="Reload the band chart">${icon('refresh')}</button></div>
        <canvas class="cl-chart" data-c="chart"></canvas>
        <div class="tw cl-ctw"><table class="cl-ct"><tbody></tbody></table><div class="empty" data-r="cempty">No carriers yet: press SCAN</div></div>
        <section class="fm-spec cl-spec">
          <canvas class="fm-sc" data-c="spec"></canvas>
          <canvas class="fm-wf" data-c="wf"></canvas>
          <div class="fm-off" data-t="soff"><div>${icon('timeline-area-chart')}<b>LIVE SPECTRUM</b></div><div class="mut">Shows the tuned window while scanning or monitoring a carrier.</div></div>
        </section>
      </div>
      <div class="pview cl-rx" data-view="rx" hidden>
        <section class="rx-sec"><h3>${icon('cell-tower')}RECEIVER</h3><div class="rx-g">
          ${[['src', 'SOURCE'], ['tuner', 'TUNER'], ['mode', 'MODE'], ['center', 'CENTER'], ['sr', 'SAMPLE RATE'], ['gain', 'GAIN'], ['ppm', 'PPM APPLIED'], ['iq', 'IQ dBFS'], ['clip', 'CLIPPING'], ['up', 'UPTIME']].map(([k, l]) => `<div><span class="k">${l}</span><span class="v" data-x="${k}">${D}</span></div>`).join('')}
        </div></section>
        <section class="rx-sec"><h3>${icon('wrench')}DONGLE PPM ESTIMATE</h3>
          <div class="cl-ppm"><span class="cl-ppmv" data-x="ppmv">${D}</span><span class="mut" data-x="ppmn">no estimate yet</span></div>
          <p class="hint cl-pad">Estimated from the frequency offset (CFO) of decoded LTE/NR cells. Base stations are locked to precise references, so the remaining offset is mostly the dongle's crystal. More cells and a small spread mean a better estimate.</p>
          <div class="cl-pad cl-apply"><button class="b pri" data-act="applyppm" disabled>${icon('tick')}APPLY PPM TO MODULES</button><span class="mut" data-x="ppmnow"></span></div>
        </section>
        <section class="rx-sec"><h3>${icon('globe-network')}TOWER DATABASE<span class="bdg ct-syn" data-x="syn" hidden>SYNTHETIC</span></h3>
          <div class="rx-g">${[['dbrec', 'CELLS'], ['dbupd', 'UPDATED'], ['dbsrc', 'SOURCE', 'w3']].map(([k, l, w]) => `<div${w ? ` class="${w}"` : ''}><span class="k">${l}</span><span class="v" data-x="${k}">${D}</span></div>`).join('')}</div>
          <p class="hint cl-pad" data-x="dbhint">OpenCelliD (CC BY-SA 4.0). Download or update it in Settings → Cellular.</p>
        </section>
        <section class="rx-sec"><h3>${icon('history')}LOG <span class="mut">last 200</span></h3><pre class="nmea cl-log" data-x="log">${D}</pre></section>
      </div>`;
    const q = (s) => r.querySelector(s);
    this.t = {}; for (const n of r.querySelectorAll('[data-t]')) this.t[n.dataset.t] = n;
    this.x = {}; for (const n of r.querySelectorAll('[data-x]')) this.x[n.dataset.x] = n;
    this.scanBtn = q('.cl-scan');
    this.monBtn = q('.cl-mon');
    this.applyBtn = q('[data-act="applyppm"]');
    this.gainSel = q('[data-gain]');
    this.dot = q('.cl-st .dot');
    this.bandCbs = [...r.querySelectorAll('[data-band]')];
    this.candEl = q('[data-r="cand"]');
    this.clist = q('[data-r="clist"]');

    this.table = new LiveTable({
      table: q('.cl-t'),
      empty: q('[data-r="empty"]'),
      count: this.t.ncell,
      noun: 'cells heard yet',
      key: (c) => String(c.id),
      sortPref: 'cellSort',
      descKeys: ['rsrp', 'sinr', 'mhz', 'seen_n'],
      cols: [
        { k: 'rat', label: 'RAT', w: '8%', cls: 'cl-rat', get: (c) => ratLabel(c.rat) },
        { k: 'pci', label: 'PCI', w: '8%', cls: 'r', get: (c) => (c.pci == null ? '' : String(c.pci)) },
        { k: 'band', label: 'BAND', w: '9%', get: (c) => bandName(c.band) },
        { k: 'mhz', label: 'MHz', w: '12%', cls: 'r', get: (c) => (c.center_hz ? (c.center_hz / 1e6).toFixed(1) : '') },
        { k: 'op', label: 'OP', w: '13%', cls: 'dim', tip: 'Operator; "X?" = band-plan holder guess (not decoded)', get: (c) => opGuess(c, this.carrierOf(c)) },
        { k: 'rsrp', label: 'RSRP', w: '17%', cls: 'cl-rsrp', tip: 'Reference signal received power, dBFS (not calibrated to dBm)', get: (c) => num(c.rsrp_dbfs, 0), bar: (c) => (c.rsrp_dbfs == null ? null : (c.rsrp_dbfs - RSRP_LO) / (RSRP_HI - RSRP_LO)) },
        { k: 'sinr', label: 'SINR', w: '7%', cls: 'r', tip: 'Signal to interference + noise, dB', get: (c) => num(c.sinr_db, 0) },
        { k: 'ppm', label: 'PPM', w: '10%', cls: 'r', tip: 'Carrier frequency offset in ppm (CFO in Hz in the detail card)', get: (c) => sgn(c.ppm, 1) },
        { k: 'bw', label: 'BW', w: '7%', cls: 'r', tip: 'Bandwidth from the decoded MIB (MHz)', get: (c) => (c.mib?.bw_rb != null ? String(rbMHz(c.mib.bw_rb)) : '') },
        { k: 'seen', label: 'SEEN', w: '9%', cls: 'r', get: (c) => this.ago(c.last_seen) },
      ],
      sortVal: (c, k) => (k === 'rsrp' ? c.rsrp_dbfs : k === 'sinr' ? c.sinr_db : k === 'mhz' ? c.center_hz : k === 'op' ? (c.operator || null) : k === 'bw' ? c.mib?.bw_rb : k === 'seen' ? -(toSec(c.last_seen) || 0) : k === 'band' ? bandNum(c.band) : c[k]),
      match: () => true,
      rowClass: (c) => [c.rat === 'NR' ? 'nr' : '', this.age(c.last_seen) > STALE_S ? 'stale' : '', this.monCarrierOf(c) ? 'mon' : ''].filter(Boolean).join(' '),
      onPick: (id) => this.selectCell(id),
    });
    this.ctable = new LiveTable({
      table: q('.cl-ct'),
      empty: q('[data-r="cempty"]'),
      count: this.t.ncar,
      noun: 'carriers yet: press SCAN',
      key: (c) => String(c.id),
      sortPref: 'cellCarSort',
      descKeys: ['pwr'],
      cols: [
        { k: 'band', label: 'BAND', w: '13%', get: (c) => bandName(c.band) },
        { k: 'rat', label: 'RAT', w: '10%', cls: 'cl-rat', get: (c) => ratLabel(c.rat) },
        { k: 'mhz', label: 'MHz', w: '15%', cls: 'r', get: (c) => (c.center_hz / 1e6).toFixed(2) },
        { k: 'bw', label: 'BW', w: '9%', cls: 'r', get: (c) => (c.bw_hz ? String(+(c.bw_hz / 1e6).toFixed(1)) : '') },
        { k: 'arfcn', label: 'ARFCN', w: '15%', cls: 'r', tip: 'EARFCN (LTE) or NR-ARFCN (5G)', get: (c) => String(c.nrarfcn ?? c.earfcn ?? '') },
        { k: 'op', label: 'OP', w: '20%', cls: 'dim', tip: 'Operator; "X?" = band-plan holder guess (not decoded)', get: (c) => opGuess(c, c) },
        { k: 'pwr', label: 'dBFS', w: '10%', cls: 'r', get: (c) => num(c.power_dbfs, 0) },
        { k: 'mon', label: '', w: '8%', cls: 'cl-monc', get: (c) => (c.id === this.monId() ? 'MON' : '') },
      ],
      sortVal: (c, k) => (k === 'mhz' ? c.center_hz : k === 'pwr' ? c.power_dbfs : k === 'bw' ? c.bw_hz : k === 'arfcn' ? (c.nrarfcn ?? c.earfcn) : k === 'op' ? (c.operator || null) : k === 'band' ? c.center_hz : k === 'mon' ? (c.id === this.monId() ? 0 : 1) : c[k]),
      match: () => true,
      rowClass: (c) => [c.rat === 'NR' ? 'nr' : '', c.id === this.monId() ? 'mon' : ''].filter(Boolean).join(' '),
      onPick: (id) => this.pickCarrier(id),
    });
    this.card = new DetailCard(q('[data-r="detail"]'), (act) => {
      if (act === 'close') this.selectCell(null);
      if (act === 'monitor') this.monitorSelected();
      if (act === 'fit') this.fit();
    });
    this.chart = new BandChart({
      canvas: q('[data-c="chart"]'),
      onPick: (id) => this.pickCarrier(id),
      selected: () => this.selCarrier,
      monitored: () => this.monId(),
    });
    this.spec = new Spectrum({
      spec: q('[data-c="spec"]'), wf: q('[data-c="wf"]'),
      onTune: (hz) => { const c = this.carrierAt(hz); if (c) this.pickCarrier(c.id); },
      tuned: () => this.monCarrier()?.center_hz ?? null,
      markers: () => [...this.carriers.values()].map((c) => ({ hz: c.center_hz, label: `${c.operator ? opShort(c) : '?'} ${ratLabel(c.rat)}`, hot: c.id === this.selCarrier || c.id === this.monId() })),
      snap: (hz) => Math.round(hz / 1e5) * 1e5,
      bw: 2.5e6,
      digits: 2,
    });

    r.addEventListener('click', (e) => {
      const b = e.target.closest('[data-act]');
      if (b && r.contains(b) && !e.target.closest('.detail')) { this.act(b.dataset.act); return; }
      const cr = e.target.closest('[data-cand]');
      if (cr) this.pickCandidate(Number(cr.dataset.cand));
    });
    this.gainSel.addEventListener('change', () => this.post('gain', { gain: this.gainSel.value }));
    for (const cb of this.bandCbs) cb.addEventListener('change', () => this.saveBands());
    this.setView(this.view);
    this.onConfig();
  }

  // ---------- module interface (app.js) ----------
  connect() { this.started = true; this.syncStreams(); this.fetchDB(); }
  disconnect() { this.started = false; this.syncStreams(); }
  counts() { return { n: this.cells.size, pos: this.carriers.size }; }
  setVisible(on, dim) {
    const vis = !!on && !dim; // towers are not a shared layer: only on the CELL tab
    this.towers.setVisible(vis);
    if (vis !== this.shown) {
      this.shown = vis;
      if (vis) { this.fetchDB(); this.applyCand(); }
      this.syncStreams();
    }
  }
  hitTest(lp) { return this.towers.hitTest(lp); }
  select(key) { this.towers.select(key); }
  escape() { if (!this.towers.select(null)) this.selectCell(null); }
  focusSearch() { this.setView('cells'); }
  fitAll() { this.fit(); }
  showPanel() { this.setView(this.view); }
  onConfig() {
    const c = this.o.getConfig()?.cell;
    if (c) {
      const set = new Set((Array.isArray(c.bands) ? c.bands : []).map(bandNum));
      const all = !Array.isArray(c.bands) || !c.bands.length;
      for (const cb of this.bandCbs) if (document.activeElement !== cb) cb.checked = all || set.has(Number(cb.dataset.band));
    }
    const rc = this.o.getConfig()?.receiver;
    const key = rc?.set ? `${rc.lat},${rc.lon}` : '';
    if (key !== this.rcvKey) { this.rcvKey = key; if (this.selCell) this.fetchCand(); }
    this.renderCtl();
  }

  setView(v) {
    if (!VIEWS.includes(v)) v = 'cells';
    this.view = v;
    prefs.set('cellView', v);
    for (const b of this.root.querySelectorAll('.ptab')) b.classList.toggle('on', b.dataset.view === v);
    for (const pv of this.root.querySelectorAll('.pview')) pv.hidden = pv.dataset.view !== v;
    this.chart.setActive(v === 'bands');
    this.spec.setActive(v === 'bands');
    if (v === 'bands') this.fetchBandscan();
    if (v === 'rx') { this.fetchLog(); this.renderRX(); this.renderDB(); }
    this.syncStreams();
  }

  syncStreams() {
    const want = this.started && this.shown;
    if (want !== this.streamOn) {
      this.streamOn = want;
      if (want) this.link.connect(); else this.link.close();
    }
    const spec = want && this.view === 'bands' && prefs.get('panel') !== false;
    if (spec !== this.specOn) {
      this.specOn = spec;
      if (spec) this.specLink.connect(); else { this.specLink.close(); this.spec.clear(); this.specAt = 0; this.syncSpecOff(); }
    }
  }

  // ---------- keyboard (CELL tab only; returns true when handled) ----------
  onKey(e) {
    const k = e.key;
    switch (k) {
      case ' ': this.toggleScan(); break;
      case 'm': case 'M': this.monitorSelected(); break;
      case 'f': case 'F': this.fit(); break;
      case '1': case '2': case '3': case '4': this.towers.toggleRadio(RADIOS[Number(k) - 1]); break;
      default: return false;
    }
    return true;
  }

  // ---------- actions ----------
  act(a) {
    switch (a) {
      case 'scan': this.toggleScan(); break;
      case 'monitor': this.monitorSelected(); break;
      case 'fit': this.fit(); break;
      case 'bandscan': this.fetchBandscan(); break;
      case 'applyppm': this.applyPPM(); break;
      default:
    }
  }

  running() { return this.s?.state === 'running' || !!this.o.isRunning?.(); }

  async post(path, body) {
    try { return await call('POST', 'api/cell/' + path, body); } catch (e) { this.o.banner?.('CELL: ' + e.message); return null; }
  }

  // start the module first (with the dongle-switch confirm) when needed
  async ensureRunning() {
    if (this.running()) return true;
    await this.o.startStop();
    return !!this.o.isRunning?.();
  }

  async toggleScan() {
    if (this.s?.scan?.running) {
      try { await call('DELETE', 'api/cell/scan'); } catch (e) { this.o.banner?.('CELL: ' + e.message); }
      return;
    }
    const bands = this.bandList();
    if (!bands.length) { this.o.banner?.('CELL: select at least one band to scan'); return; }
    if (!(await this.ensureRunning())) return;
    this.pendScan = performance.now();
    this.renderCtl();
    await this.post('scan', { bands });
  }

  async monitorSelected() {
    const mon = this.monId();
    const id = this.selCarrier ?? (this.selCell ? this.carrierOf(this.cells.get(this.selCell))?.id : null);
    if (mon != null && (id == null || id === mon)) { await this.post('monitor', { carrier_id: null }); return; }
    if (id == null) { this.o.banner?.('CELL: select a carrier in BANDS or a cell in CELLS first'); return; }
    if (!(await this.ensureRunning())) return;
    await this.post('monitor', { carrier_id: id });
  }

  fit() {
    if (this.towers.fitCandidates()) return;
    const rc = this.o.rfmap.receiver;
    if (!this.selCell) this.o.banner?.('CELL: select a heard cell to show its candidate sites');
    else if (!rc) this.o.banner?.('CELL: set the receiver position in Settings to find candidate sites');
    if (rc) this.map.setView([rc.lat, rc.lon], Math.max(this.map.getZoom(), 11));
  }

  // band selection in config format (same type as the config: "B28" strings or numbers)
  bandList() {
    const sel = this.bandCbs.filter((cb) => cb.checked).map((cb) => Number(cb.dataset.band));
    const cur = this.o.getConfig()?.cell?.bands;
    const sample = Array.isArray(cur) && cur.length ? cur[0] : 'B28';
    return sel.map((n) => (typeof sample === 'number' ? n : BANDS[n].id));
  }
  async saveBands() {
    const bands = this.bandList();
    try { await this.o.saveMerged((c) => { if (c.cell) c.cell.bands = bands; }); } catch (e) { this.o.banner?.('CELL: saving bands failed: ' + e.message); }
  }

  async applyPPM() {
    const est = this.s?.ppm_est;
    if (!est || est.ppm == null) return;
    const me = (this.o.getModules?.() || []).find((m) => m.id === 'cell');
    const dev = me?.device ?? this.o.getConfig()?.cell?.device ?? '0';
    const others = (this.o.getModules?.() || []).filter((m) => m.id !== 'cell' && m.uses_sdr && m.state !== 'planned' && String(m.device ?? '') === String(dev));
    const ppm = est.rounded ?? Math.round(est.ppm);
    const ok = await this.o.confirm('APPLY PPM CORRECTION?',
      `<p>Set the frequency correction of <b>dongle ${esc(dev)}</b> to <b>${esc(sgn(ppm, 0))} ppm</b> (estimate ${esc(sgn(est.ppm, 2))} ppm from ${esc(est.n_cells)} cell${est.n_cells === 1 ? '' : 's'}, spread ±${esc(num(est.spread, 2))}).</p>`
      + `<p>This changes the PPM setting of the other modules on this dongle${others.length ? ` (<b>${others.map((m) => esc(m.name)).join(', ')}</b>)` : ''} in the saved config. Running modules may retune or restart.</p>`
      + '<p class="mut">Undo by setting PPM per module in Settings.</p>', 'APPLY');
    if (!ok) return;
    try {
      const r = await call('POST', 'api/cell/apply-ppm');
      const ap = (r?.applied || []).map((a) => `${String(a.module).toUpperCase()} ${a.old}→${a.new}`).join(', ');
      const sk = (r?.skipped || []).map((a) => `${String(a.module).toUpperCase()} (${a.reason})`).join(', ');
      this.o.banner?.(`PPM ${sgn(r?.ppm ?? ppm, 0)}: ${ap ? 'applied to ' + ap : 'no module changed'}${sk ? ' · skipped ' + sk : ''}`);
      this.o.refreshConfig?.();
    } catch (e) { this.o.banner?.('CELL: ' + e.message); }
  }

  // ---------- selection ----------
  pickCarrier(id) {
    this.selCarrier = this.selCarrier === id ? null : id;
    this.ctable.setSel(this.selCarrier == null ? null : String(this.selCarrier));
    this.chart.refresh();
    this.spec.dirty = true;
    this.renderCtl();
  }

  selectCell(id) {
    id = id == null ? null : String(id);
    if (id === this.selCell) return;
    this.selCell = id;
    this.table.setSel(id);
    if (id) {
      const car = this.carrierOf(this.cells.get(id));
      if (car) { this.selCarrier = car.id; this.ctable.setSel(String(car.id)); this.chart.refresh(); }
      this.table.scrollTo(id);
    }
    this.cand = null;
    this.renderDetail();
    this.renderCand();
    this.applyCand();
    this.renderCtl();
    if (id) this.fetchCand();
  }

  async fetchCand() {
    const c = this.cells.get(this.selCell);
    const rc = this.o.rfmap.receiver;
    if (!c || !rc) { this.cand = c ? { heard: c, list: [], norx: true } : null; this.renderCand(); this.applyCand(); return; }
    const mncs = mncsOf(c, this.carrierOf(c));
    const radio = c.rat === 'NR' ? 'NR' : 'LTE';
    const id = this.selCell;
    const qs = new URLSearchParams({ lat: rc.lat.toFixed(5), lon: rc.lon.toFixed(5), radio, n: '10' });
    if (mncs) qs.set('mnc', mncs.join(','));
    try {
      const d = await call('GET', 'api/cell/towers/near?' + qs);
      if (this.selCell !== id) return;
      const list = (Array.isArray(d) ? d : d?.sites || []).filter((s) => isFinite(s.lat) && isFinite(s.lon))
        .map((s) => ({ ...s, dist_m: s.dist_m ?? s.distance_m })).sort((a, b) => (a.dist_m ?? 0) - (b.dist_m ?? 0));
      this.cand = { heard: c, list, mncs, radio, fromPlan: !c.operator && !!mncs };
    } catch (e) {
      if (this.selCell !== id) return;
      this.cand = { heard: c, list: [], err: e.message };
    }
    this.renderCand();
    this.applyCand();
  }

  applyCand() {
    const c = this.cand;
    this.towers.setCandidates(c && c.list.length ? { heard: c.heard, list: c.list } : null);
  }

  pickCandidate(i) {
    const s = this.cand?.list?.[i];
    if (!s) return;
    const b = this.map.getBounds();
    if (!b.pad(-0.1).contains([s.lat, s.lon])) this.map.setView([s.lat, s.lon], Math.max(this.map.getZoom(), 12));
    this.towers.select(s._key || `s:${Number(s.lat).toFixed(5)},${Number(s.lon).toFixed(5)}`);
  }

  // ---------- carriers ----------
  monId() { return this.s?.monitor?.carrier_id ?? null; }
  monCarrier() { const id = this.monId(); return id == null ? null : this.carriers.get(id) || null; }
  carrierOf(cell) {
    if (!cell) return null;
    if (cell.carrier_id != null && this.carriers.has(cell.carrier_id)) return this.carriers.get(cell.carrier_id);
    let best = null, bd = Infinity;
    for (const c of this.carriers.values()) {
      const d = Math.abs(c.center_hz - cell.center_hz);
      if (d < bd && d <= carrierBw(c) / 2) { bd = d; best = c; }
    }
    return best;
  }
  monCarrierOf(cell) { const m = this.monCarrier(); return !!m && this.carrierOf(cell)?.id === m.id; }
  carrierAt(hz) {
    let best = null;
    for (const c of this.carriers.values()) if (Math.abs(hz - c.center_hz) <= carrierBw(c) / 2 && (!best || carrierBw(c) < carrierBw(best))) best = c;
    return best;
  }

  // ---------- data ----------
  ingest(s) {
    const prev = this.s;
    this.s = s;
    this.now = toSec(s.now) ?? Date.now() / 1000;
    const seen = new Set();
    for (const c of s.cells || []) { const id = String(c.id); this.cells.set(id, c); seen.add(id); }
    for (const id of this.cells.keys()) if (!seen.has(id)) this.cells.delete(id);
    const cs = new Set();
    for (const c of s.carriers || []) { this.carriers.set(c.id, c); cs.add(c.id); }
    for (const id of this.carriers.keys()) if (!cs.has(id)) this.carriers.delete(id);
    if (this.selCarrier != null && !this.carriers.has(this.selCarrier)) this.selCarrier = null;
    this.table.render(this.cells);
    this.ctable.render(this.carriers);
    this.chart.setCarriers([...this.carriers.values()]);
    if (prev?.scan?.running && !s.scan?.running) this.fetchBandscan();
    if (s.scan?.running && this.view === 'bands' && performance.now() - (this.bsAt || 0) > 5000) this.fetchBandscan();
    if (this.pendScan && (s.scan?.running || performance.now() - this.pendScan > 3000)) this.pendScan = 0;
    // the selected heard cell may have gained its operator: refresh candidates once
    const sc = this.selCell && this.cells.get(this.selCell);
    if (sc && this.cand && this.cand.heard && (sc.operator || null) !== (this.cand.heard.operator || null)) this.fetchCand();
    this.renderCtl();
    this.renderDetail();
    if (this.view === 'rx') this.renderRX();
    this.o.onSnapshot?.(s);
  }

  async fetchBandscan() {
    this.bsAt = performance.now();
    try {
      const d = await call('GET', 'api/cell/bandscan');
      const list = Array.isArray(d) ? d : d?.bands || [];
      this.chart.setScan(list);
      const t = Math.max(0, ...list.map((b) => toSec(b.updated) || 0));
      setText(this.t.bupd, t ? 'updated ' + new Date(t * 1000).toISOString().slice(0, 16).replace('T', ' ') + ' UTC' : 'no sweep yet');
    } catch (e) { setText(this.t.bupd, 'unavailable: ' + e.message); }
  }

  async fetchDB() {
    try { this.db = await call('GET', 'api/cell/ocid'); } catch { this.db = null; }
    this.towers.setDB(this.db);
    this.renderDB();
  }

  async fetchLog() {
    try {
      const d = await call('GET', 'api/cell/log?n=200');
      const arr = Array.isArray(d) ? d : d?.lines || d?.entries || [];
      // entries: one per heard cell {rat, freq_hz, pci, band, earfcn, nrarfcn, operator,
      // first_seen, last_seen (ms), max_rsrp_dbfs, max_sinr_db, count}; newest first
      const hhmm = (v) => { const t = toSec(v); return t ? new Date(t * 1000).toISOString().slice(11, 19) : '--:--:--'; };
      const lines = arr.slice().sort((a, b) => (toSec(b?.last_seen) || 0) - (toSec(a?.last_seen) || 0)).map((x) => {
        if (typeof x === 'string') return x;
        if (x.pci == null) return `${hhmm(x.t ?? x.time)} ${x.msg ?? x.text ?? JSON.stringify(x)}`;
        const ar = x.nrarfcn != null ? `NR-ARFCN ${x.nrarfcn}` : x.earfcn != null ? `EARFCN ${x.earfcn}` : '';
        return `${hhmm(x.last_seen)}  ${ratLabel(x.rat).padEnd(3)} PCI ${String(x.pci).padStart(4)}  ${bandName(x.band).padEnd(3)} ${x.freq_hz ? (x.freq_hz / 1e6).toFixed(2) : '?'} MHz  ${ar}  ${x.operator || '?'}  max ${num(x.max_rsrp_dbfs, 0)} dBFS / ${num(x.max_sinr_db, 0)} dB  ${x.count ?? 0}x  first ${hhmm(x.first_seen)}`;
      });
      const txt = lines.length ? lines.slice(0, 200).join('\n') : 'No cells logged yet';
      if (txt !== this.logTxt) { this.logTxt = txt; this.x.log.textContent = txt; }
    } catch { /* keep the last */ }
  }

  age(t) { const s = toSec(t); return s == null || this.now == null ? null : Math.max(0, this.now - s); }
  ago(t) {
    const a = this.age(t);
    if (a == null) return '';
    if (a < 60) return Math.floor(a) + 's';
    if (a < 3600) return Math.floor(a / 60) + 'm';
    return Math.floor(a / 3600) + 'h';
  }

  // ---------- rendering ----------
  renderCtl() {
    const s = this.s || {};
    const run = s.state === 'running';
    const scan = s.scan || {};
    const scanning = !!scan.running || !!this.pendScan;
    this.dot.className = 'dot ' + (this.linkOK === false ? 'lost' : (s.state || 'stopped'));
    const mode = s.mode === 'scan' ? 'SCANNING' : s.mode === 'monitor' ? 'MONITORING' : run ? 'IDLE' : '';
    const src = String(s.receiver?.source || this.o.getConfig()?.cell?.source || '').toUpperCase();
    setText(this.t.state, this.linkOK === false ? 'LINK LOST: reconnecting' : [src, String(s.state || 'stopped').toUpperCase(), mode, s.detail].filter(Boolean).join(' · '));
    setIcon(this.scanBtn, scanning ? 'cross' : 'signal-search');
    setText(this.scanBtn.querySelector('span'), scanning ? 'CANCEL' : 'SCAN');
    this.scanBtn.classList.toggle('on', scanning);
    const mon = this.monCarrier(), monId = this.monId();
    const sel = this.selCarrier != null ? this.carriers.get(this.selCarrier) : null;
    // STOP when the monitored carrier is the selection (or nothing else is selected)
    const stop = monId != null && (!sel || sel.id === monId);
    setText(this.monBtn.querySelector('span'), stop ? 'STOP MON' : 'MONITOR');
    this.monBtn.classList.toggle('on', monId != null);
    this.monBtn.disabled = monId == null && !sel;
    const show = mon && (!sel || sel.id === mon.id) ? mon : sel;
    setText(this.t.selc, show ? `${monId != null && show === mon ? 'MON ' : ''}${bandName(show.band)} ${(show.center_hz / 1e6).toFixed(2)} MHz ${show.operator ? opShort(show) : ''}`.trim() : 'no carrier selected');
    this.t.selc.classList.toggle('mut', !show);
    // progress
    this.t.prog.hidden = !scan.running;
    if (scan.running) {
      const pct = Math.round((scan.progress || 0) * (scan.progress > 1 ? 1 : 100));
      setText(this.t.phase, PHASE[scan.phase] || 'SCAN');
      setText(this.t.ptxt, [scan.band != null ? bandName(scan.band) : '', scan.freq_hz ? (scan.freq_hz / 1e6).toFixed(1) + ' MHz' : ''].filter(Boolean).join(' · '));
      setW(this.t.pbar, pct / 100);
      setText(this.t.pct, pct + '%');
    }
    const take = run ? '' : this.o.takeover?.() || '';
    this.t.take.hidden = !take;
    if (take) setText(this.t.take.querySelector('span'), take);
    const bw = mon ? carrierBw(mon) / 2 : 2.5e6;
    if (this.spec.bw !== bw) { this.spec.bw = bw; this.spec.dirty = true; }
    const cfgGain = this.o.getConfig()?.cell?.gain;
    syncGain(this.gainSel, s.receiver?.gain ?? cfgGain, s.receiver?.gain_db);
    const nr = s.nr_note || '';
    this.t.nrnote.hidden = !nr;
    if (nr) setText(this.t.nrnote.querySelector('span'), nr);
  }

  renderDetail() {
    const c = this.selCell ? this.cells.get(this.selCell) : null;
    const close = ['close', 'cross', 'Deselect (Esc)'];
    if (!this.selCell) { this.card.render(null); return; }
    if (!c) { this.card.render({ id: this.selCell + ':lost', title: 'PCI ?', sub: 'no longer heard', actions: [close] }); return; }
    const mib = c.mib;
    const car = this.carrierOf(c);
    const monitored = !!car && car.id === this.monId();
    const tags = [[bandName(c.band), 'c']];
    if (c.rat === 'NR') tags.push(['5G NR', 'c']);
    if (monitored) tags.push(['MONITORED', 'm']);
    const groups = [
      { fields: [
        ['PCI (NID1/2)', c.pci == null ? '' : `${c.pci}${c.nid1 != null ? ` (${c.nid1}/${c.nid2})` : ''}`],
        ['CENTER MHz', c.center_hz ? (c.center_hz / 1e6).toFixed(3) : ''],
        [c.nrarfcn != null ? 'NR-ARFCN' : 'EARFCN', c.nrarfcn ?? c.earfcn ?? ''],
        ['OPERATOR', c.operator || 'unknown'],
        ['RSRP dBFS', num(c.rsrp_dbfs, 1)], ['SINR dB', num(c.sinr_db, 1)],
        ['CFO Hz', sgn(c.cfo_hz, 0)], ['PPM', sgn(c.ppm, 2)],
      ] },
    ];
    if (c.rat === 'NR') groups.push({ cls: 'dt-enr', fields: [['SSB MHz', c.ssb_hz ? (c.ssb_hz / 1e6).toFixed(3) : ''], ['GSCN', c.gscn ?? ''], ['PBCH', c.pbch_note || (c.pbch_decoded ? 'decoded' : 'not decoded'), 'w2']] });
    else if (!mib) groups.push({ cls: 'dt-enr', fields: [['MIB', c.pbch_note || 'not decoded yet', 'w4']] });
    if (mib) groups.push({ cls: 'dt-enr', fields: [['MIB BW', mib.bw_rb != null ? `${rbMHz(mib.bw_rb)} MHz ${mib.bw_rb}RB` : ''], ['SFN', mib.sfn], ['PHICH', [mib.phich_duration, mib.phich_ng].filter((v) => v != null && v !== '').join(' / ')], ['TX PORTS', mib.ports ?? '']] });
    groups.push({ cls: 'dt-enr', fields: [['FIRST SEEN', this.ago(c.first_seen)], ['LAST SEEN', this.ago(c.last_seen)], ['DETECTIONS', c.seen], ['CARRIER', car ? `${(car.center_hz / 1e6).toFixed(2)}${car.bw_hz ? ' / ' + (car.bw_hz / 1e6) + 'M' : ''}` : '']] });
    this.card.render({
      id: String(c.id),
      title: `${ratLabel(c.rat)} PCI ${c.pci ?? '?'}`,
      sub: c.operator || '',
      tags,
      actions: [['monitor', 'antenna', 'Monitor / stop monitoring this carrier (M)'], ['fit', 'zoom-to-fit', 'Fit map to the candidate sites (F)'], close],
      groups,
    });
  }

  renderCand() {
    const c = this.cand;
    this.candEl.hidden = !this.selCell;
    if (!this.selCell) return;
    let note = '', html;
    if (!c) html = '<div class="mut cl-cn">Looking for candidate sites…</div>';
    else if (c.norx) html = '<div class="mut cl-cn">Set the receiver position in Settings to rank candidate sites by distance.</div>';
    else if (c.err) html = `<div class="mut cl-cn">Unavailable: ${esc(c.err)}</div>`;
    else if (!c.list.length) html = `<div class="mut cl-cn">No ${esc(c.radio)} sites${c.mncs ? ' of this operator' : ''} in the tower database${this.db?.present === false ? ' (not installed: Settings → Cellular)' : ''}.</div>`;
    else {
      const op = !c.mncs ? 'operator unknown: all operators'
        : c.fromPlan ? `band-plan holders MNC ${c.mncs.join('/')}` : opLabel(opKey(null, c.heard.operator));
      note = `${c.radio === 'NR' ? '5G NR' : 'LTE'} · ${op} · nearest ${c.list.length}`;
      html = c.list.map((s, i) => {
        const ops = (s.operators || []).map((o) => o.name || opLabel(opKey(o.mnc))).join(', ');
        const rad = Object.entries(s.radios || {}).filter(([, n]) => n > 0).map(([r, n]) => `${r} ${n}`).join(' ');
        return `<div class="cl-cr" data-cand="${i}" data-tip="Show on map"><b>#${i + 1}</b><span class="d">${esc(fmtDist(s.dist_m))}</span><span class="o">${esc(ops || '?')}</span><span class="mut">${esc(rad)} · ${esc(s.cells ?? '?')} cells · ${esc(fmtDate(s.updated))}</span></div>`;
      }).join('');
    }
    setText(this.t.cnote, note ? ' · ' + note : '');
    if (html !== this.candHtml) { this.candHtml = html; this.clist.innerHTML = html; }
  }

  renderRX() {
    const s = this.s || {}, r = s.receiver || {}, x = this.x;
    setText(x.src, [String(r.source || '').toUpperCase(), r.device_index != null ? '#' + r.device_index : ''].filter(Boolean).join(' ') || D);
    setText(x.tuner, r.tuner || D);
    setText(x.mode, String(s.mode || D).toUpperCase());
    setText(x.center, r.center_hz ? (r.center_hz / 1e6).toFixed(3) + ' MHz' : D);
    setText(x.sr, r.sample_rate ? (r.sample_rate / 1e6).toFixed(3) + ' MS/s' : D);
    setText(x.gain, r.gain_db != null ? num(r.gain_db, 1) + ' dB' : 'auto');
    setText(x.ppm, r.ppm != null ? sgn(r.ppm, 0) : D);
    setText(x.iq, num(r.iq_dbfs, 1));
    setText(x.up, upt(r.uptime_s));
    setText(x.clip, r.clip_pct != null ? num(r.clip_pct, 1) + ' %' : D);
    const e = s.ppm_est;
    setText(x.ppmv, e && e.ppm != null ? `${sgn(e.ppm, 2)} ppm` : D);
    setText(x.ppmn, e && e.ppm != null ? `from ${e.n_cells} cell${e.n_cells === 1 ? '' : 's'} · spread ±${num(e.spread, 2)} ppm` : 'no estimate yet: scan to decode cells');
    const now = e?.applied ?? r.ppm;
    setText(x.ppmnow, now != null ? `dongle correction now ${sgn(now, 0)} ppm${e?.rounded != null ? ` · would write ${sgn(e.rounded, 0)}` : ''}` : '');
    this.applyBtn.disabled = !(e && e.ppm != null && e.n_cells > 0);
  }

  renderDB() {
    const d = this.db, x = this.x;
    setText(x.dbrec, d?.present ? Number(d.records || 0).toLocaleString('en-US') : d?.updating ? 'downloading…' : 'not installed');
    setText(x.dbupd, d?.present ? fmtDate(d.updated) : D);
    setText(x.dbsrc, d?.source ? String(d.source) : D);
    x.syn.hidden = !d?.synthetic;
    setText(x.dbhint, (d?.error ? 'Last update failed: ' + d.error + '. ' : '') + 'OpenCelliD (CC BY-SA 4.0). Download or update it in Settings → Cellular.');
  }

  syncSpecOff() {
    const live = this.specOn && this.specAt && performance.now() - this.specAt < 3000;
    this.t.soff.hidden = !!live;
  }
}

// operator for tables: decoded name, else the band-plan holders of the
// carrier's band for this technology marked with "?" (a guess)
function opGuess(o, carrier) {
  if (o.operator) return opShort(o);
  const hs = (carrier?.operator_candidates || []).filter((h) => !h.rat || h.rat === o.rat);
  if (!hs.length) return '?';
  return [...new Set(hs.map((h) => opShort({ operator: h.operator, mnc: h.mnc?.[0] })))].join('/') + '?';
}

// short operator name for tables
function opShort(c) {
  const k = opKey(c.mnc, c.operator);
  return k === 'other' ? String(c.operator || '?') : k === 'net4' ? 'Net4M' : opLabel(k);
}
