// Cellular helpers shared by the tower layer, the band chart and the panel:
// Swedish operators (MCC 240) with their dark-theme colour and red-theme
// shape, radio technologies, the bands an RTL-SDR v3 can see, and small
// formatters. In the red theme every colour is pure rgb(r,0,0); operators
// are told apart by glyph shape instead.
import { prefs } from '../prefs.js';

// key -> label, dark colour, red shape + shade
export const OPS = {
  telia: { lbl: 'Telia', dark: '#c77dff', shape: 'circle', red: 230 },
  tele2: { lbl: 'Tele2', dark: '#4a9ff5', shape: 'square', red: 230 },
  telenor: { lbl: 'Telenor', dark: '#3cc8c8', shape: 'diamond', red: 230 },
  tre: { lbl: 'Tre', dark: '#f08c3a', shape: 'triangle', red: 230 },
  net4: { lbl: 'Net4Mobility', dark: '#f2d43a', shape: 'hex', red: 200, tip: 'Tele2 + Telenor shared network' },
  shared: { lbl: 'Shared', dark: '#4cc16a', shape: 'ring', red: 200, tip: 'Other shared networks (Sweden 3G, 3GIS)' },
  other: { lbl: 'Other', dark: '#9aa7ad', shape: 'cross', red: 150 },
};
export const OP_KEYS = Object.keys(OPS);
// MCC 240 network codes
const MNC_OP = { 1: 'telia', 2: 'tre', 4: 'shared', 5: 'shared', 6: 'telenor', 7: 'tele2', 8: 'telenor', 24: 'net4' };
// Net4Mobility is Tele2 + Telenor's shared network: its cells appear under all three codes
const OP_MNCS = { telia: [1], tre: [2], telenor: [8], tele2: [7], net4: [7, 8, 24] };

export function opKey(mnc, name) {
  const n = String(name || '').toLowerCase();
  if (n) {
    if (n.includes('net4') || n.includes('net 4')) return 'net4';
    if (n.includes('telia')) return 'telia';
    if (n.includes('tele2')) return 'tele2';
    if (n.includes('telenor')) return 'telenor';
    if (n === '3' || n.includes('tre') || n.includes('hi3g') || n.startsWith('3 ')) return 'tre';
    if (n.includes('3gis') || n.includes('sweden 3g') || n.includes('svenska umts')) return 'shared';
  }
  const m = parseInt(mnc, 10);
  return MNC_OP[m] || 'other';
}
// MNCs to look up for a heard cell: its mnc if the backend sends one, else
// from the operator label, else the band-plan holders of its carrier's band
// (operator_candidates, same technology). null = unknown (all operators).
export function mncsOf(o, carrier) {
  if (o?.mnc != null && o.mnc !== '') return [Number(o.mnc)];
  if (o?.operator) { const k = opKey(null, o.operator); if (OP_MNCS[k]) return OP_MNCS[k]; }
  const cands = (carrier?.operator_candidates || []).filter((h) => !h.rat || h.rat === o?.rat || o?.rat === '?');
  const set = new Set();
  for (const h of cands) for (const m of h.mnc || []) set.add(Number(m));
  return set.size ? [...set].sort((a, b) => a - b) : null;
}
export const opLabel = (k) => OPS[k]?.lbl || 'Other';

export const isRed = () => prefs.get('theme') === 'red';
export function opColor(k, red = isRed()) {
  const o = OPS[k] || OPS.other;
  return red ? `rgb(${o.red},0,0)` : o.dark;
}

// radio technologies with their filter keys (1-4)
export const RADIOS = ['LTE', 'NR', 'UMTS', 'GSM'];
export const RADIO_TXT = { LTE: 'LTE (4G)', NR: 'NR (5G)', UMTS: 'UMTS (3G)', GSM: 'GSM (2G)' };
export const ratLabel = (r) => (r === 'NR' ? '5G' : r === 'LTE' ? 'LTE' : r || '?');

// Downlink bands visible to an RTL-SDR v3 in Sweden (Hz)
export const BANDS = {
  28: { id: 'B28', mhz: '700', lo: 758e6, hi: 788e6, nr: 'n28' },
  20: { id: 'B20', mhz: '800', lo: 791e6, hi: 821e6 },
  8: { id: 'B8', mhz: '900', lo: 925e6, hi: 960e6 },
};
export const BAND_ORDER = [28, 20, 8];
// "B28", "b28", "n28", 28, "700" -> 28 (null if unknown)
export function bandNum(b) {
  if (b == null) return null;
  const s = String(b).trim().toLowerCase();
  if (s === '700') return 28;
  if (s === '800') return 20;
  if (s === '900') return 8;
  const m = s.match(/(\d+)/);
  const n = m ? Number(m[1]) : null;
  return BANDS[n] ? n : null;
}
export const bandName = (b) => { const n = bandNum(b); return n ? BANDS[n].id : b == null ? '—' : String(b).toUpperCase(); };

// LTE MIB bandwidth (resource blocks) -> MHz
const RB_MHZ = { 6: 1.4, 15: 3, 25: 5, 50: 10, 75: 15, 100: 20 };
export const rbMHz = (rb) => (rb == null ? null : RB_MHZ[rb] ?? rb * 0.18);

// distances in metres following the unit preference (km / NM, m below 1 km)
export function fmtDist(m) {
  if (m == null || !isFinite(m)) return '—';
  if (prefs.get('units') === 'met') return m < 1000 ? `${Math.round(m)} m` : `${(m / 1000).toFixed(m < 10000 ? 2 : 1)} km`;
  const nm = m / 1852;
  return `${nm.toFixed(nm < 10 ? 2 : 1)} NM`;
}

// "2026-11-03T…" / unix seconds / ms -> YYYY-MM-DD
export function fmtDate(v) {
  if (v == null || v === '') return '—';
  if (typeof v === 'number') return new Date(v < 1e12 ? v * 1000 : v).toISOString().slice(0, 10);
  return String(v).slice(0, 10);
}

// operator glyph at (x, y), radius r. Dark: filled colour (pie wedges for
// several operators). Red: the dominant operator's shape; several operators
// = outlined shape with a centre dot (the card lists them all).
// ops: [[key, n], ...] sorted by n desc
export function drawSite(ctx, x, y, r, ops, red, halo) {
  if (!ops.length) ops = [['other', 1]];
  if (!red) {
    ctx.beginPath(); ctx.arc(x, y, r + 1.5, 0, 2 * Math.PI); ctx.fillStyle = halo; ctx.fill();
    if (ops.length === 1) {
      ctx.beginPath(); ctx.arc(x, y, r, 0, 2 * Math.PI); ctx.fillStyle = opColor(ops[0][0], false); ctx.fill();
    } else {
      const tot = ops.reduce((a, o) => a + o[1], 0) || 1;
      let a0 = -Math.PI / 2;
      for (const [k, n] of ops) {
        const a1 = a0 + (n / tot) * 2 * Math.PI;
        ctx.beginPath(); ctx.moveTo(x, y); ctx.arc(x, y, r, a0, a1); ctx.closePath();
        ctx.fillStyle = opColor(k, false); ctx.fill();
        a0 = a1;
      }
    }
    return;
  }
  const k = ops[0][0];
  const multi = ops.length > 1;
  shapePath(ctx, OPS[k]?.shape || 'cross', x, y, r);
  ctx.lineWidth = 3; ctx.strokeStyle = halo; ctx.stroke();
  const col = opColor(k, true);
  if (OPS[k]?.shape === 'cross') { ctx.lineWidth = 1.6; ctx.strokeStyle = col; ctx.stroke(); return; }
  if (multi || OPS[k]?.shape === 'ring') {
    ctx.fillStyle = halo; ctx.fill();
    ctx.lineWidth = 1.6; ctx.strokeStyle = col; ctx.stroke();
    if (multi) { ctx.beginPath(); ctx.arc(x, y, Math.max(1.2, r * 0.3), 0, 2 * Math.PI); ctx.fillStyle = col; ctx.fill(); }
  } else {
    ctx.fillStyle = col; ctx.fill();
  }
}

export function shapePath(ctx, shape, x, y, r) {
  ctx.beginPath();
  switch (shape) {
    case 'square': ctx.rect(x - r * 0.85, y - r * 0.85, r * 1.7, r * 1.7); break;
    case 'diamond': ctx.moveTo(x, y - r * 1.15); ctx.lineTo(x + r * 1.15, y); ctx.lineTo(x, y + r * 1.15); ctx.lineTo(x - r * 1.15, y); ctx.closePath(); break;
    case 'triangle': ctx.moveTo(x, y - r * 1.2); ctx.lineTo(x + r * 1.1, y + r * 0.8); ctx.lineTo(x - r * 1.1, y + r * 0.8); ctx.closePath(); break;
    case 'hex':
      for (let i = 0; i < 6; i++) { const a = Math.PI / 6 + i * Math.PI / 3; const px = x + r * 1.05 * Math.cos(a), py = y + r * 1.05 * Math.sin(a); if (i) ctx.lineTo(px, py); else ctx.moveTo(px, py); }
      ctx.closePath(); break;
    case 'cross': ctx.moveTo(x - r, y - r); ctx.lineTo(x + r, y + r); ctx.moveTo(x + r, y - r); ctx.lineTo(x - r, y + r); break;
    default: ctx.arc(x, y, r, 0, 2 * Math.PI);
  }
}

// small legend swatch canvas for an operator (redrawn on theme change)
export function drawSwatch(cv, k, halo = '#000000') {
  const dpr = window.devicePixelRatio || 1;
  const s = 14;
  if (cv.width !== s * dpr) { cv.width = s * dpr; cv.height = s * dpr; }
  const ctx = cv.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, s, s);
  drawSite(ctx, s / 2, s / 2, 4.5, [[k, 1]], isRed(), halo);
}
