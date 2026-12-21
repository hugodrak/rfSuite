// VHF airband channel arithmetic. Europe uses 8.33 kHz channel spacing with
// "channel names" that differ from the carrier: each 25 kHz block X.000 is
// split into X.005 (carrier X.000), X.010 (X.00833) and X.015 (X.01667);
// names ending in .000/.025/.050/.075 are 25 kHz channels (carrier = name).
// The backend works with true carrier frequencies (Hz); the UI shows names.

export const STEP833 = 25000 / 3;
export const AIR_LO = 117.975e6, AIR_HI = 137e6;

// carrier Hz (+ spacing hint 8.33|25) -> channel name "118.505"
export function chanName(hz, spacing) {
  if (hz == null || !isFinite(hz)) return '—';
  if (hz < AIR_LO - 1e5 || hz > AIR_HI + 1e5) return (hz / 1e6).toFixed(3);
  const base = Math.floor((hz + 100) / 25000) * 25000;
  const off = hz - base;
  const idx = Math.round(off / STEP833);
  if (idx > 2 || Math.abs(off - idx * STEP833) > 150) return (hz / 1e6).toFixed(4); // off-grid
  const k = base / 1000 + (idx === 0 ? (spacing === 8.33 ? 5 : 0) : idx === 1 ? 10 : 15);
  return (k / 1000).toFixed(3);
}

// "118.505" / "118.5" / "118.5083" / "118505" (kHz) / Hz -> {hz, spacing}
// (null when unparseable). Names with 3 decimals inside the airband map via
// the 8.33 table; anything finer is taken as a carrier and snapped to the
// 8.33 grid.
export function parseChan(s) {
  const raw = String(s ?? '').trim().replace(',', '.');
  if (!/^\d+(\.\d+)?$/.test(raw)) return null;
  let v = Number(raw);
  if (!isFinite(v) || v <= 0) return null;
  if (v >= 1e6) v /= 1e6; else if (v >= 1e4) v /= 1e3; // Hz or kHz
  const dec = (raw.split('.')[1] || '').length;
  const hz = v * 1e6;
  if (hz < AIR_LO - 1 || hz > AIR_HI + 1) return { hz: Math.round(hz), spacing: 0 };
  if (dec > 3) return { hz: snap833(hz), spacing: 8.33 };
  const k = Math.round(v * 1000); // kHz
  const r = k % 25, base = (k - r) * 1000;
  if (r === 0) return { hz: base, spacing: 25 };
  if (r === 5) return { hz: base, spacing: 8.33 };
  if (r === 10) return { hz: Math.round(base + STEP833), spacing: 8.33 };
  if (r === 15) return { hz: Math.round(base + 2 * STEP833), spacing: 8.33 };
  return { hz: snap833(hz), spacing: 8.33 };
}

export const snap833 = (hz) => Math.round(Math.round(hz / STEP833) * STEP833);
export const snap25 = (hz) => Math.round(hz / 25000) * 25000;
export const inAirband = (hz) => hz >= AIR_LO - 1 && hz <= AIR_HI + 1;
// same channel (carriers within 1 kHz)
export const sameChan = (a, b) => Math.abs(a - b) < 1000;

// great-circle distance in km
export function distKm(lat1, lon1, lat2, lon2) {
  const r = Math.PI / 180;
  const a = Math.sin((lat2 - lat1) * r / 2) ** 2 + Math.cos(lat1 * r) * Math.cos(lat2 * r) * Math.sin((lon2 - lon1) * r / 2) ** 2;
  return 12742 * Math.asin(Math.min(1, Math.sqrt(a)));
}

// timestamps: ISO string, unix seconds or unix ms -> ms (or null)
export function tsMs(v) {
  if (v == null || v === '') return null;
  if (typeof v === 'number') return v > 1e12 ? v : v * 1000;
  const t = Date.parse(v);
  return isNaN(t) ? null : t;
}
