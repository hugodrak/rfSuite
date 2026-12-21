// Blueprint icons (Apache-2.0, Palantir) served from the local sprite.
const SPRITE = 'icons/sprite.svg';

export function icon(name, cls = '') {
  return `<svg class="${cls}" aria-hidden="true"><use href="${SPRITE}#i-${name}"/></svg>`;
}

export function setIcon(el, name) {
  // Only touch the DOM when the icon actually changes: re-setting href on an
  // external-sprite <use> makes the browser re-resolve it and the icon
  // blinks, and callers run this on every 5 Hz state tick.
  const use = el?.querySelector('use');
  const href = `${SPRITE}#i-${name}`;
  if (use && use.getAttribute('href') !== href) use.setAttribute('href', href);
}

// Raw 16px path of the Blueprint "airplane" icon (nose toward the top-right,
// i.e. drawn at a 45 degree heading) for canvas rendering.
export const AIRPLANE_PATH = 'M16 1.5A1.498 1.498 0 0 0 13.44.44L9.91 3.97 2 1 1 3l5.93 3.95L3.88 10H1l-1 1 3 2 2 3 1-1v-2.88l3.05-3.05L13 15l2-1-2.97-7.91 3.53-3.53c.27-.27.44-.65.44-1.06';

export const MODULE_ICONS = { cell: 'cell-tower', adsb: 'airplane', ais: 'ship', fm: 'feed', am: 'headset', atc: 'headset', tv: 'mobile-video', dvbt: 'mobile-video', iot: 'dashboard' };
