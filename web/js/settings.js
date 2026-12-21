// Settings dialog: server config (receiver, per-module source + dongle
// hardware, online switches) plus browser-local display prefs.
import { prefs } from './prefs.js';
import { api } from './api.js';
import { iotSettingsOpen, iotSettingsSave, iotAddKeyRow } from './modules/iot.js';
import { tvSettingsOpen, tvSettingsSave } from './modules/tv.js';

const GEO_OFF_TIP = 'Disabled while online features are off: the browser location API may ask an online location service. Turn on ALLOW NETWORK ACCESS below to use it, or type the position / use the map center.';
const GEO_ON_TIP = "Uses the browser's location API. Depending on the browser this may query an online location service.";
const BT_WARN = 'Only enable with an LNA/active antenna that needs power; never with a DC-shorted antenna.';
const OCID_OFF_TIP = 'Turn on ALLOW NETWORK ACCESS below and SAVE to download the tower list.';
const OCID_NOTOK_TIP = 'Enter your OpenCelliD API token and SAVE first.';
const OCID_ON_TIP = 'Sends your token and MCC 240 to opencellid.org once, then stores the tower list for offline use.';
const CELL_BANDS = [[28, 'B28'], [20, 'B20'], [8, 'B8']];

// Per-module hardware sections. `p` is the form-field prefix.
const HW = {
  adsb: { p: '', net: ['avr', 'beast'], sdr: ['rtlsdr', 'rtl_adsb'], defGain: 'max (49.6)' },
  ais: { p: 'ais_', net: ['nmea-udp', 'nmea-tcp'], sdr: ['rtlsdr'], defGain: '40.2' },
  fm: { p: 'fm_', net: [], sdr: ['rtltcp', 'rtlsdr'], defGain: 'auto' },
  atc: { p: 'atc_', net: [], sdr: ['rtltcp', 'rtlsdr'], defGain: 'auto' },
  cell: { p: 'cell_', net: [], sdr: ['rtltcp', 'rtlsdr'], defGain: 'auto' },
  iot: { p: 'iot_', net: ['net'], sdr: ['rtl433'], defGain: 'auto' },
  tv: { p: 'tv_', net: ['ts'], sdr: ['rtltcp'], defGain: 'auto' },
};
const sfx = (mod) => (mod === 'adsb' ? '' : '-' + mod); // element id suffix
const CLS = { adsb: 'src', ais: 'ais', fm: 'fm', atc: 'atc', cell: 'cell', iot: 'iot', tv: 'tv' }; // row class prefix

const MOD_NAMES = { adsb: 'ADS-B', ais: 'AIS', fm: 'FM', atc: 'ATC', am: 'ATC', tv: 'DVB-T', cell: 'CELL', iot: 'IoT' };

// The device list offers a serial spec when the serial is unique among
// attached dongles (stable across replugging), otherwise the index.
function deviceOptions(devs, self) {
  const cnt = {};
  for (const d of devs) if (d.serial) cnt[d.serial] = (cnt[d.serial] || 0) + 1;
  return devs.map((d) => {
    const bySerial = d.serial && cnt[d.serial] === 1;
    const holders = Array.isArray(d.in_use_by) ? d.in_use_by : d.in_use_by ? [d.in_use_by] : [];
    const busy = holders.filter((h) => h !== self);
    return {
      value: bySerial ? 'serial:' + d.serial : String(d.index),
      alt: [String(d.index), d.serial ? 'serial:' + d.serial : null].filter(Boolean),
      text: `#${d.index} ${d.name || 'RTL-SDR'}${d.serial ? ' · SN ' + d.serial : ''}${bySerial ? '' : d.serial ? ' (serial not unique, by index)' : ''}${busy.length ? ' · in use by ' + busy.map((h) => MOD_NAMES[h] || String(h).toUpperCase()).join(', ') : ''}`,
    };
  });
}

export class Settings {
  constructor({ getConfig, saveConfig, getSystem, getCenter }) {
    this.dlg = document.getElementById('settings');
    this.form = document.getElementById('sform');
    this.err = document.getElementById('s-err');
    this.getConfig = getConfig;
    this.saveConfig = saveConfig;
    this.getSystem = getSystem;
    const F = this.form.elements;
    this.F = F;
    this.form.noValidate = true;
    this.devType = {};

    for (const [mod, h] of Object.entries(HW)) {
      F[h.p + 'source'].addEventListener('change', () => this.syncSource(mod));
      F[h.p + 'bias_tee'].addEventListener('change', () => this.syncBias(mod));
    }
    F.online.addEventListener('change', () => this.syncOnline());
    document.getElementById('s-iot-addkey').addEventListener('click', () => iotAddKeyRow());
    F.cell_token.addEventListener('input', () => this.syncOcid());
    document.getElementById('s-ocid-clr').addEventListener('click', () => {
      this.tokClear = true;
      F.cell_token.value = '';
      F.cell_token.placeholder = 'removed on SAVE';
      this.syncOcid();
    });
    document.getElementById('s-ocid-up').addEventListener('click', async () => {
      try {
        const r = await fetch('api/cell/ocid/update', { method: 'POST' });
        if (!r.ok) { this.err.textContent = 'Tower DB: ' + (await r.text()).trim(); return; }
        this.err.textContent = '';
      } catch (e) { this.err.textContent = 'Tower DB: ' + e.message; return; }
      this.pollOcid();
    });
    document.getElementById('s-center').addEventListener('click', () => {
      const c = getCenter();
      F.rlat.value = c.lat.toFixed(5);
      F.rlon.value = c.lon.toFixed(5);
    });
    document.getElementById('s-clear').addEventListener('click', () => { F.rlat.value = ''; F.rlon.value = ''; });
    document.getElementById('s-geo').addEventListener('click', () => {
      if (!F.online.checked) return; // blocked while offline (button is disabled too)
      if (!navigator.geolocation) { this.err.textContent = 'Geolocation not available'; return; }
      this.err.textContent = 'Locating…';
      navigator.geolocation.getCurrentPosition(
        (p) => { F.rlat.value = p.coords.latitude.toFixed(5); F.rlon.value = p.coords.longitude.toFixed(5); this.err.textContent = ''; },
        (e) => { this.err.textContent = 'Geolocation failed: ' + e.message; },
        { timeout: 15000 },
      );
    });
    document.getElementById('s-dbup').addEventListener('click', async () => {
      const r = await fetch('api/acdb/update', { method: 'POST' });
      if (!r.ok) { this.err.textContent = (await r.text()).trim(); return; }
      this.err.textContent = '';
      this.pollDB();
    });
    this.form.addEventListener('submit', (e) => {
      if (e.submitter?.value !== 'save') return; // cancel: let the dialog close
      e.preventDefault();
      this.save();
    });
  }

  async pollDB() {
    const el = document.getElementById('s-db');
    try {
      const st = await (await fetch('api/acdb')).json();
      el.textContent = st.updating ? 'Aircraft DB: downloading…'
        : st.present ? `Aircraft DB: ${st.records.toLocaleString()} records · ${String(st.updated).slice(0, 10)}`
          : 'Aircraft DB: not installed';
      if (st.error) el.textContent += ' · error: ' + st.error;
      if (st.updating && this.dlg.open) setTimeout(() => this.pollDB(), 1500);
    } catch { el.textContent = 'Aircraft DB: unknown'; }
  }

  async pollOcid() {
    const el = document.getElementById('s-ocid');
    clearTimeout(this.ocidT);
    try {
      const r = await fetch('api/cell/ocid', { cache: 'no-store' });
      if (!r.ok) throw new Error(String(r.status));
      const st = await r.json();
      this.ocidBusy = !!st.updating;
      el.textContent = st.updating ? 'Tower DB: downloading…'
        : st.present ? `Tower DB: ${Number(st.records || 0).toLocaleString('en-US')} cells${st.updated ? ' · ' + new Date(typeof st.updated === 'number' ? st.updated : Date.parse(st.updated)).toISOString().slice(0, 10) : ''}`
          : 'Tower DB: not installed';
      if (st.error) el.textContent += ' · error: ' + st.error;
      document.getElementById('s-ocid-syn').hidden = !st.synthetic;
      if (st.updating && this.dlg.open) this.ocidT = setTimeout(() => this.pollOcid(), 1500);
    } catch { el.textContent = 'Tower DB: unknown'; this.ocidBusy = false; }
    this.syncOcid();
  }

  // DOWNLOAD/UPDATE: only with network access allowed (form + saved config)
  // and a saved token; typing a new token needs a SAVE first
  syncOcid() {
    const F = this.F;
    const savedOnline = !!this.getConfig()?.online?.enabled;
    const online = savedOnline && F.online.checked;
    const typed = F.cell_token.value.trim() !== '' || this.tokClear;
    const ok = online && this.tokSaved && !typed && !this.ocidBusy;
    const b = document.getElementById('s-ocid-up');
    b.disabled = !ok;
    document.getElementById('s-ocid-w').dataset.tip = !online ? OCID_OFF_TIP : !this.tokSaved || typed ? OCID_NOTOK_TIP : OCID_ON_TIP;
    document.getElementById('s-ocid-tok').textContent = this.tokClear ? 'The saved token will be removed when you SAVE.'
      : F.cell_token.value.trim() ? 'New token: stored in the config file when you SAVE.'
        : this.tokSaved ? 'A token is saved (hidden). Type a new one to replace it.' : 'No token saved. A free token is available from opencellid.org.';
  }

  open() {
    this.pollDB();
    const c = this.getConfig() || {};
    const F = this.F, o = c.online || {}, r = c.receiver || {};
    F.rlat.value = r.set ? r.lat : '';
    F.rlon.value = r.set ? r.lon : '';
    const sys = this.getSystem() || {};
    // bias-tee capability: {available} (or a bool); unknown -> allowed
    const bt = sys.bias_tee;
    this.btSupported = bt == null ? null : typeof bt === 'object' ? !!(bt.available ?? bt.supported) : !!bt;
    // AIS section only when the backend has an AIS config
    document.getElementById('s-ais').hidden = !c.ais;
    document.getElementById('s-fm').hidden = !c.fm;
    document.getElementById('s-atc').hidden = !c.atc;
    document.getElementById('s-cell').hidden = !c.cell;
    document.getElementById('s-iot').hidden = !c.iot;
    document.getElementById('s-tv').hidden = !c.tv;
    const devs = this.loadDevices();
    for (const [mod, h] of Object.entries(HW)) {
      const a = c[mod];
      if (!a) continue;
      const src = F[h.p + 'source'];
      if (a.source && ![...src.options].some((x) => x.value === a.source)) src.add(new Option(a.source, a.source));
      src.value = a.source || src.options[0].value;
      if (F[h.p + 'addr']) F[h.p + 'addr'].value = a.addr || '';
      if (F[h.p + 'file']) F[h.p + 'file'].value = a.file || '';
      this.devType[mod] = typeof a.device; // old backends store an int
      F[h.p + 'gain'].value = a.gain || '';
      F[h.p + 'gain'].placeholder = h.defGain;
      F[h.p + 'ppm'].value = a.ppm ?? 0;
      F[h.p + 'autostart'].checked = !!a.autostart;
      F[h.p + 'bias_tee'].checked = !!a.bias_tee;
      this.fillDevices(mod, a.device, devs);
      this.syncSource(mod);
      this.syncBias(mod);
    }
    if (c.fm) {
      F.fm_deemph.value = String(c.fm.deemphasis_us === 75 ? 75 : 50);
      F.fm_stereo.checked = c.fm.stereo !== false;
    }
    if (c.atc) F.atc_record.checked = !!c.atc.record;
    iotSettingsOpen(F, c);
    tvSettingsOpen(F, c);
    if (c.cell) {
      const bl = Array.isArray(c.cell.bands) ? c.cell.bands.map((b) => parseInt(String(b).replace(/\D/g, ''), 10)) : [];
      for (const [n] of CELL_BANDS) F['cell_b' + n].checked = !bl.length || bl.includes(n);
      // the backend may return the token redacted: never show it, send it back unchanged
      this.tokSaved = !!String(c.cell.opencellid_token ?? '').trim();
      this.tokClear = false;
      F.cell_token.value = '';
      F.cell_token.placeholder = this.tokSaved ? 'saved (hidden)' : 'not set';
      this.pollOcid();
    }
    F.confirm_switch.checked = prefs.get('confirmSwitch') !== false;
    F.rate.value = c.adsb?.rate_ms || 1000;
    F.online.checked = !!o.enabled;
    F.tiles.checked = !!o.tiles;
    F.enrich.checked = !!o.enrich;
    F.units.value = prefs.get('units');
    F.labels.checked = prefs.get('labels');
    F.trails.checked = prefs.get('trails');
    F.dr.checked = prefs.get('dr');
    F.cov.checked = prefs.get('cov');
    F.airports.checked = prefs.get('airports');
    F.share.checked = prefs.get('shareLayers');
    this.err.textContent = '';
    const tools = sys.tools || {};
    const t = Object.entries(tools).map(([k, v]) => `${k}: ${v ? 'found' : 'missing'}`).join(' · ');
    const ov = sys.overrides || [];
    document.getElementById('s-tools').textContent = (t ? 'Host tools: ' + t : '')
      + (ov.length ? ` · Command-line overrides active (not saved unless changed here): ${ov.join(', ')}` : '');
    this.markOverrides(ov);
    this.syncOnline();
    this.dlg.showModal();
  }

  // fields set by command-line flags for this run get a small CLI tag
  markOverrides(ov) {
    for (const t of this.form.querySelectorAll('.cli')) t.remove();
    for (const name of ov) {
      const [mod, key] = String(name).split('.');
      const h = HW[mod];
      const el = h && key ? this.F[h.p + key] : null;
      const label = el?.closest('label');
      if (!label) continue;
      const tag = document.createElement('span');
      tag.className = 'cli';
      tag.textContent = 'CLI';
      tag.dataset.tip = `Set by a command-line flag for this run (${name}). Not saved unless you change it here.`;
      label.insertBefore(tag, el);
    }
  }

  // one /api/devices request per dialog open, shared by both sections
  async loadDevices() {
    try {
      const d = await api.get('api/devices');
      this.devCache = Array.isArray(d) ? d : [];
      return { devs: this.devCache };
    } catch (e) {
      return { devs: null, err: e.message };
    }
  }

  async fillDevices(mod, cur, pending) {
    const h = HW[mod];
    const sel = this.F[h.p + 'device'], hint = document.getElementById('s-devhint' + sfx(mod));
    const curS = cur == null || cur === '' ? '0' : String(cur);
    const render = (devs, note) => {
      sel.replaceChildren();
      let found = null;
      for (const o of devs ? deviceOptions(devs, mod) : []) {
        // the configured device keeps its spec as written (no silent index->serial change)
        const v = o.value === curS || o.alt.includes(curS) ? curS : o.value;
        sel.add(new Option(o.text, v));
        if (v === curS) found = v;
      }
      if (!devs) for (let i = 0; i < 4; i++) { sel.add(new Option(`#${i}`, String(i))); if (String(i) === curS) found = String(i); }
      if (found == null) { sel.add(new Option(`${curS} (not connected)`, curS)); found = curS; }
      sel.value = found;
      hint.textContent = note;
    };
    render(this.devCache || null, this.devCache ? '' : 'Looking for dongles…');
    const { devs, err } = await pending;
    let note;
    if (!devs) note = 'Device list unavailable (' + err + '); choose a device index.';
    else if (!devs.length) note = 'No dongles found. The setting is kept for when one is plugged in.';
    else if (devs.length > 1 && new Set(devs.map((d) => d.serial)).size < devs.length) note = 'Dongles share a serial: pick by index, or give each a unique serial with rtl_eeprom -s (see README).';
    else note = '';
    render(devs, note);
  }

  syncBias(mod) {
    const h = HW[mod], cb = this.F[h.p + 'bias_tee'];
    const unsupported = this.btSupported === false;
    cb.disabled = unsupported && !cb.checked;
    cb.closest('label').classList.toggle('dis', cb.disabled);
    const w = document.getElementById('s-btwarn' + sfx(mod));
    w.classList.toggle('hot', cb.checked);
    w.querySelector('span').textContent = (unsupported ? 'Bias-tee control is not available on this host (no rtl_biast or -T support). ' : '') + BT_WARN;
  }

  syncSource(mod) {
    const h = HW[mod], s = this.F[h.p + 'source'].value, k = CLS[mod];
    for (const n of this.form.querySelectorAll(`.${k}-net`)) n.hidden = !h.net.includes(s);
    for (const n of this.form.querySelectorAll(`.${k}-file`)) n.hidden = s !== 'replay';
    for (const n of this.form.querySelectorAll(`.${k}-sdr`)) n.hidden = !h.sdr.includes(s);
  }

  syncOnline() {
    const on = this.F.online.checked;
    this.form.querySelector('fieldset.online').classList.toggle('off', !on);
    const geo = document.getElementById('s-geo');
    geo.disabled = !on;
    document.getElementById('s-geo-w').dataset.tip = on ? GEO_ON_TIP : GEO_OFF_TIP;
    if (this.getConfig()?.cell) this.syncOcid();
  }

  async save() {
    const F = this.F;
    // merge-save: start from the server's current copy so state changed
    // elsewhere since the dialog opened (ATC channels, FM presets, tuned
    // frequencies) survives
    let c;
    try { c = await api.get('api/config'); } catch { c = structuredClone(this.getConfig() || {}); }
    const lat = F.rlat.value.trim(), lon = F.rlon.value.trim();
    if (lat || lon) {
      const la = Number(lat), lo = Number(lon);
      if (!lat || !lon || !isFinite(la) || !isFinite(lo) || Math.abs(la) > 90 || Math.abs(lo) > 180) {
        this.err.textContent = 'Receiver position: lat -90..90, lon -180..180';
        return;
      }
      c.receiver = { lat: la, lon: lo, set: true };
    } else {
      c.receiver = { ...(c.receiver || {}), set: false };
    }
    const intOr = (v, d) => (Number.isFinite(parseInt(v, 10)) ? parseInt(v, 10) : d);
    for (const [mod, h] of Object.entries(HW)) {
      if (!c[mod]) continue;
      const gain = F[h.p + 'gain'].value.trim().toLowerCase();
      if (gain && gain !== 'auto' && gain !== 'max' && !isFinite(Number(gain))) {
        this.err.textContent = `${MOD_NAMES[mod]} gain: dB, "auto" (tuner AGC), "max", or empty for the default`;
        return;
      }
      const dev = F[h.p + 'device'].value;
      c[mod] = {
        ...c[mod],
        source: F[h.p + 'source'].value,
        ...(F[h.p + 'addr'] ? { addr: F[h.p + 'addr'].value.trim(), file: F[h.p + 'file'].value.trim() } : {}),
        // keep an int for old backends that still store the device as a number
        device: this.devType[mod] === 'number' && /^\d+$/.test(dev) ? parseInt(dev, 10) : dev,
        bias_tee: F[h.p + 'bias_tee'].checked,
        gain,
        ppm: intOr(F[h.p + 'ppm'].value, 0),
        autostart: F[h.p + 'autostart'].checked,
      };
    }
    if (c.fm) {
      c.fm.deemphasis_us = F.fm_deemph.value === '75' ? 75 : 50;
      c.fm.stereo = F.fm_stereo.checked;
    }
    if (c.atc) c.atc.record = F.atc_record.checked;
    if (c.cell) {
      const sel = CELL_BANDS.filter(([n]) => F['cell_b' + n].checked);
      if (!sel.length) { this.err.textContent = 'Cellular: select at least one band'; return; }
      const cur = Array.isArray(c.cell.bands) && c.cell.bands.length ? c.cell.bands[0] : 'B28';
      c.cell.bands = sel.map(([n, id]) => (typeof cur === 'number' ? n : id));
      const tok = F.cell_token.value.trim();
      if (tok) c.cell.opencellid_token = tok;
      else if (this.tokClear) c.cell.opencellid_token = '';
      // else: keep whatever GET /api/config returned (possibly a redaction marker)
    }
    const iotErr = iotSettingsSave(F, c);
    if (iotErr) { this.err.textContent = iotErr; return; }
    const tvErr = tvSettingsSave(F, c);
    if (tvErr) { this.err.textContent = tvErr; return; }
    c.adsb.rate_ms = Math.max(200, Math.min(10000, intOr(F.rate.value, 1000)));
    if (c.ais) c.ais.rate_ms = c.adsb.rate_ms;
    c.online = { enabled: F.online.checked, tiles: F.tiles.checked, enrich: F.enrich.checked };
    const btn = document.getElementById('s-save');
    btn.disabled = true;
    try {
      await this.saveConfig(c);
      prefs.set('units', F.units.value);
      prefs.set('labels', F.labels.checked);
      prefs.set('trails', F.trails.checked);
      prefs.set('dr', F.dr.checked);
      prefs.set('cov', F.cov.checked);
      prefs.set('airports', F.airports.checked);
      prefs.set('shareLayers', F.share.checked);
      prefs.set('confirmSwitch', F.confirm_switch.checked);
      this.dlg.close('save');
    } catch (e) {
      this.err.textContent = 'Save failed: ' + e.message;
    } finally {
      btn.disabled = false;
    }
  }
}
