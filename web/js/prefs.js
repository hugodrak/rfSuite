// UI preferences persisted in localStorage (per browser, not server config).
const DEFAULTS = {
  theme: 'dark', labels: true, trails: false, cov: false, units: 'avi', dr: true,
  panel: true, view: null, sort: { key: 'dist', dir: 1 }, posOnly: false, rssiCol: false,
  pview: 'list', mod: 'adsb', shareLayers: true, airports: true,
  aisSort: { key: 'dist', dir: 1 }, aisMoving: false, aisLegend: false,
  confirmSwitch: true, fmVol: 0.8,
  cellView: 'cells', cellSort: { key: 'rsrp', dir: -1 }, cellCarSort: { key: 'mhz', dir: 1 },
  cellRadio: { LTE: true, NR: true, UMTS: true, GSM: true }, cellOpsOff: [],
  tvSort: { key: 'ch', dir: 1 }, tvSvcSort: { key: 'sid', dir: 1 },
};
const subs = new Map();

function load(k) {
  try {
    const v = localStorage.getItem('rf.' + k);
    return v == null ? DEFAULTS[k] : JSON.parse(v);
  } catch { return DEFAULTS[k]; }
}

const cache = {};
export const prefs = {
  get(k) { if (!(k in cache)) cache[k] = load(k); return cache[k]; },
  set(k, v) {
    cache[k] = v;
    try { localStorage.setItem('rf.' + k, JSON.stringify(v)); } catch { /* private mode */ }
    for (const fn of subs.get(k) || []) fn(v);
  },
  toggle(k) { this.set(k, !this.get(k)); },
  on(k, fn) { if (!subs.has(k)) subs.set(k, []); subs.get(k).push(fn); },
};
