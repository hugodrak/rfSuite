// Themed tooltips for [data-tip] (native title tooltips are OS-styled white,
// which would break the red night-vision theme).
export function initTooltips() {
  const tip = document.getElementById('tip');
  let cur = null;
  const show = (el) => {
    const txt = el.dataset.tip;
    if (!txt) return;
    cur = el;
    tip.textContent = txt;
    tip.hidden = false;
    const r = el.getBoundingClientRect(), t = tip.getBoundingClientRect();
    let x = r.left + r.width / 2 - t.width / 2, y = r.bottom + 6;
    if (y + t.height > innerHeight - 4) y = r.top - t.height - 6;
    x = Math.max(4, Math.min(x, innerWidth - t.width - 4));
    tip.style.left = x + 'px';
    tip.style.top = y + 'px';
  };
  const hide = () => { cur = null; tip.hidden = true; };
  document.addEventListener('pointerover', (e) => {
    const el = e.target.closest?.('[data-tip]');
    if (el && el !== cur) show(el); else if (!el && cur) hide();
  });
  document.addEventListener('pointerdown', hide);
  document.addEventListener('scroll', hide, true);
}
