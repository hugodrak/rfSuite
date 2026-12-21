// Unit conversion/formatting. Backend always reports aviation units.
import { prefs } from './prefs.js';

const met = () => prefs.get('units') === 'met';

export const unitLabel = {
  alt: () => (met() ? 'm' : 'ft'),
  spd: () => (met() ? 'km/h' : 'kt'),
  dist: () => (met() ? 'km' : 'NM'),
  vr: () => (met() ? 'm/s' : 'fpm'),
  sog: () => (met() ? 'km/h' : 'kn'), // marine speed
};

export function alt(ft, gnd) {
  if (gnd) return 'GND';
  if (ft == null) return '';
  return met() ? String(Math.round(ft * 0.3048)) : String(ft);
}
export function spd(kt) { return kt == null ? '' : String(Math.round(met() ? kt * 1.852 : kt)); }
export function dist(nm, d = 1) { return nm == null ? '' : (met() ? nm * 1.852 : nm).toFixed(d); }
export function vr(fpm) {
  if (fpm == null) return '';
  return met() ? (fpm * 0.00508).toFixed(1) : String(fpm);
}
export function seen(s) {
  if (s == null) return '';
  if (s < 60) return Math.floor(s) + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm';
  return Math.floor(s / 3600) + 'h';
}
export function dur(s) {
  if (s == null) return '';
  s = Math.floor(s);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = s % 60;
  return h ? `${h}h${String(m).padStart(2, '0')}m` : `${m}m${String(x).padStart(2, '0')}s`;
}
export function fl(ft, gnd) {
  // compact label: FL above 10k ft (aviation), plain otherwise
  if (gnd) return 'GND';
  if (ft == null) return '';
  if (met()) return Math.round(ft * 0.3048) + 'm';
  return ft >= 10000 ? 'FL' + String(Math.round(ft / 100)).padStart(3, '0') : String(ft);
}
