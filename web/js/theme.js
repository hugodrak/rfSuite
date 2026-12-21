// Theme palettes for canvas/map drawing (CSS vars cover the DOM).
// Red theme: every color must be pure rgb(r,0,0).
import { prefs } from './prefs.js';

export const PAL = {
  dark: {
    land: '#10171b', border: '#2c3c43', lake: '#070b0e', lakeEdge: '#1d2b31',
    ring: '#3c5a63', ringFill: 'transparent', recv: '#ffb020', label: '#d6e2e7', halo: '#000000',
    sel: '#ffffff', emerg: '#ff3b30', mil: '#ffb020', ground: '#8a9499', nopos: '#55646b',
    cov: '#ffb020', grid: '#1e282d', axis: '#55646b', spark: '#8fd0e0', sparkFill: 'rgba(143,208,224,0.12)',
    apt: '#8fb4c2', aptDim: '#5f7c87', aptLabel: '#a9c3cc', rwy: '#a9bcc4', rwySoft: '#5d6f66',
    vec: '#d6e2e7',
  },
  red: {
    land: '#120000', border: '#4a0000', lake: '#000000', lakeEdge: '#2a0000',
    ring: '#600000', ringFill: 'transparent', recv: '#ff0000', label: '#d00000', halo: '#000000',
    sel: '#ff0000', emerg: '#ff0000', mil: '#ff0000', ground: '#500000', nopos: '#400000',
    cov: '#a00000', grid: '#2a0000', axis: '#600000', spark: '#d00000', sparkFill: 'rgba(208,0,0,0.15)',
    apt: '#a00000', aptDim: '#700000', aptLabel: '#a00000', rwy: '#900000', rwySoft: '#500000',
    vec: '#c00000',
  },
};

export const pal = () => PAL[prefs.get('theme')] || PAL.dark;

// altitude -> color. dark: hue ramp (orange low ... magenta high);
// red: brightness ramp in pure red.
const HUES = [[0, 20], [2000, 32], [4000, 43], [6000, 54], [8000, 72], [9000, 85], [11000, 140], [20000, 190], [30000, 230], [40000, 300]];
const cache = { dark: new Map(), red: new Map() };

export function altColor(alt, gnd) {
  const theme = prefs.get('theme') === 'red' ? 'red' : 'dark';
  if (gnd) return PAL[theme].ground;
  if (alt == null) return theme === 'red' ? '#900000' : '#b0bcc2';
  const b = Math.max(0, Math.min(45000, Math.round(alt / 250) * 250));
  const m = cache[theme];
  let c = m.get(b);
  if (c) return c;
  if (theme === 'red') {
    const r = Math.round(110 + 145 * Math.min(1, b / 40000));
    c = `rgb(${r},0,0)`;
  } else {
    let h = 300;
    for (let i = 1; i < HUES.length; i++) {
      if (b <= HUES[i][0]) {
        const [a0, h0] = HUES[i - 1], [a1, h1] = HUES[i];
        h = h0 + (h1 - h0) * (b - a0) / (a1 - a0);
        break;
      }
    }
    c = `hsl(${Math.round(h)},85%,58%)`;
  }
  m.set(b, c);
  return c;
}
