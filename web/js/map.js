// Map shell: Leaflet with an offline vector basemap (Natural Earth, drawn on a
// canvas renderer), optional opt-in CARTO raster tiles, receiver marker with
// range rings and a coverage polygon, plus a fast canvas overlay layer class
// used by modules to draw hundreds of objects without DOM churn.
/* global L */
import { prefs } from './prefs.js';
import { pal } from './theme.js';
import { icon } from './icons.js';

const NM = 1852;
const RINGS_NM = [50, 100, 150, 200];

// CanvasOverlay: a padded canvas in its own pane, positioned like Leaflet's
// renderers (so panning is free and zoom animates via CSS transform). `draw`
// is called with (ctx, project) where project(lat, lon) -> canvas px point.
export const CanvasOverlay = L.Layer.extend({
  options: { padding: 0.25, pane: 'overlayPane' },
  initialize(draw, options) { this._drawFn = draw; L.setOptions(this, options); },
  onAdd() {
    this._canvas = L.DomUtil.create('canvas', 'rf-canvas leaflet-zoom-animated');
    this._ctx = this._canvas.getContext('2d');
    this.getPane().appendChild(this._canvas);
    this._reset();
  },
  onRemove() { L.DomUtil.remove(this._canvas); this._canvas = null; },
  getEvents() {
    const ev = { moveend: this._reset, viewreset: this._reset, resize: this._reset };
    if (this._map.options.zoomAnimation) ev.zoomanim = this._onZoomAnim;
    return ev;
  },
  _onZoomAnim(e) {
    const map = this._map;
    const scale = map.getZoomScale(e.zoom, this._zoom);
    const viewHalf = map.getSize().multiplyBy(0.5 + this.options.padding);
    const cur = map.project(this._center, e.zoom);
    const off = viewHalf.multiplyBy(-scale).add(cur).subtract(map._getNewPixelOrigin(e.center, e.zoom));
    L.DomUtil.setTransform(this._canvas, off, scale);
  },
  _reset() {
    const map = this._map;
    if (!map || !this._canvas) return;
    const p = this.options.padding, size = map.getSize();
    const min = map.containerPointToLayerPoint(size.multiplyBy(-p)).round();
    const sz = size.multiplyBy(1 + 2 * p).round();
    const dpr = window.devicePixelRatio || 1;
    this._origin = min;
    this._center = map.getCenter();
    this._zoom = map.getZoom();
    this._w = sz.x; this._h = sz.y; this._dpr = dpr;
    L.DomUtil.setPosition(this._canvas, min);
    this._canvas.width = Math.round(sz.x * dpr);
    this._canvas.height = Math.round(sz.y * dpr);
    this._canvas.style.width = sz.x + 'px';
    this._canvas.style.height = sz.y + 'px';
    this.redraw();
  },
  // layer point (Leaflet) of the canvas origin, for hit testing
  origin() { return this._origin; },
  redraw() {
    const map = this._map;
    if (!map || !this._canvas || map._animatingZoom) return;
    const ctx = this._ctx, o = this._origin;
    ctx.setTransform(this._dpr, 0, 0, this._dpr, 0, 0);
    ctx.clearRect(0, 0, this._w, this._h);
    const project = (lat, lon) => {
      const pt = map.latLngToLayerPoint([lat, lon]);
      pt.x -= o.x; pt.y -= o.y;
      return pt;
    };
    this._drawFn(ctx, project, this._w, this._h, o);
  },
});

// destination point given start, bearing (deg) and distance (NM), great circle
export function destPoint(lat, lon, brg, nm) {
  const R = 3440.065, d = nm / R, t = brg * Math.PI / 180;
  const p1 = lat * Math.PI / 180, l1 = lon * Math.PI / 180;
  const p2 = Math.asin(Math.sin(p1) * Math.cos(d) + Math.cos(p1) * Math.sin(d) * Math.cos(t));
  const l2 = l1 + Math.atan2(Math.sin(t) * Math.sin(d) * Math.cos(p1), Math.cos(d) - Math.sin(p1) * Math.sin(p2));
  return [p2 * 180 / Math.PI, ((l2 * 180 / Math.PI + 540) % 360) - 180];
}

// Scale bar that follows the unit preference: NM (ft below 1 NM) for
// aviation units, km (m below 1 km) for metric.
const NICE = [1, 2, 3, 5];
function niceBelow(x) {
  const e = Math.pow(10, Math.floor(Math.log10(x)));
  let best = e;
  for (const n of NICE) if (n * e <= x) best = n * e;
  return best;
}
const ScaleBar = L.Control.extend({
  options: { position: 'bottomleft', maxWidth: 120 },
  onAdd(map) {
    this._el = L.DomUtil.create('div', 'leaflet-control-scale leaflet-control');
    this._line = L.DomUtil.create('div', 'leaflet-control-scale-line', this._el);
    map.on('move zoomend', this._update, this);
    this._unsub = () => this._update();
    prefs.on('units', this._unsub);
    this._update();
    return this._el;
  },
  onRemove(map) { map.off('move zoomend', this._update, this); },
  _update() {
    const map = this._map;
    if (!map) return;
    const y = map.getSize().y / 2, w = this.options.maxWidth;
    const m = map.distance(map.containerPointToLatLng([0, y]), map.containerPointToLatLng([w, y]));
    if (!(m > 0)) return;
    let val, unit, perUnit;
    if (prefs.get('units') === 'met') {
      if (m >= 1000) { perUnit = 1000; unit = 'km'; } else { perUnit = 1; unit = 'm'; }
    } else if (m >= NM) { perUnit = NM; unit = 'NM'; } else { perUnit = 0.3048; unit = 'ft'; }
    val = niceBelow(m / perUnit);
    this._line.style.width = Math.round(w * (val * perUnit) / m) + 'px';
    this._line.textContent = `${val} ${unit}`;
  },
});

export class RFMap {
  constructor(el) {
    const v = prefs.get('view');
    this.hadView = !!v;
    this.map = L.map(el, {
      zoomControl: false, attributionControl: true, worldCopyJump: true,
      minZoom: 2, maxZoom: 16, zoomSnap: 0.5, wheelPxPerZoomLevel: 90,
      center: v ? [v.lat, v.lon] : [56, 15], zoom: v ? v.z : 5,
      keyboard: true, fadeAnimation: false,
    });
    this.map.attributionControl.setPrefix(false);
    L.control.zoom({ position: 'bottomleft' }).addTo(this.map);
    new ScaleBar({ position: 'bottomleft', maxWidth: 120 }).addTo(this.map);

    const pane = (name, z) => { const p = this.map.createPane(name); p.style.zIndex = z; return p; };
    pane('basemap', 150);
    pane('rings', 380);
    pane('apt', 390).classList.add('leaflet-nohit-pane');
    pane('trails', 410).classList.add('leaflet-nohit-pane');
    pane('vsl', 415).classList.add('leaflet-nohit-pane');
    pane('ac', 420).classList.add('leaflet-nohit-pane');

    this.vecRenderer = L.canvas({ pane: 'basemap', padding: 0.5 });
    this.ringRenderer = L.canvas({ pane: 'rings', padding: 0.5 });
    this.receiver = null;
    this.rcvLayer = L.layerGroup().addTo(this.map);
    this.covLayer = L.layerGroup().addTo(this.map);
    this.tiles = null;
    this.rangeByBearing = null;

    let t = 0;
    this.map.on('moveend', () => {
      clearTimeout(t);
      t = setTimeout(() => {
        const c = this.map.getCenter();
        prefs.set('view', { lat: +c.lat.toFixed(4), lon: +c.lng.toFixed(4), z: this.map.getZoom() });
      }, 400);
    });
    prefs.on('theme', () => this.applyTheme());
    prefs.on('units', () => this.drawReceiver());
    prefs.on('cov', () => this.drawCoverage());
  }

  async loadBasemap() {
    const get = (u) => fetch(u).then((r) => (r.ok ? r.json() : null)).catch(() => null);
    const [countries, lakes] = await Promise.all([get('data/countries.geojson'), get('data/lakes.geojson')]);
    const opts = { pane: 'basemap', renderer: this.vecRenderer, interactive: false, smoothFactor: 1.5 };
    if (countries) this.countries = L.geoJSON(countries, { ...opts, style: () => this._landStyle() }).addTo(this.map);
    if (lakes) this.lakes = L.geoJSON(lakes, { ...opts, style: () => this._lakeStyle() }).addTo(this.map);
  }

  _landStyle() { const p = pal(); return { color: p.border, weight: 1, fillColor: p.land, fillOpacity: 1 }; }
  _lakeStyle() { const p = pal(); return { color: p.lakeEdge, weight: 1, fillColor: p.lake, fillOpacity: 1 }; }

  applyTheme() {
    this.countries?.setStyle(this._landStyle());
    this.lakes?.setStyle(this._lakeStyle());
    this.drawReceiver();
    this.drawCoverage();
  }

  setConfig(cfg) {
    const want = !!(cfg.online?.enabled && cfg.online?.tiles);
    if (want && !this.tiles) {
      this.tiles = L.tileLayer('https://{s}.basemaps.cartocdn.com/dark_all/{z}/{x}/{y}{r}.png', {
        subdomains: 'abcd', maxZoom: 19,
        attribution: '&copy; <a href="https://www.openstreetmap.org/copyright" target="_blank" rel="noopener">OpenStreetMap</a> contributors &copy; <a href="https://carto.com/attributions" target="_blank" rel="noopener">CARTO</a>',
      }).addTo(this.map);
    } else if (!want && this.tiles) {
      this.tiles.remove();
      this.tiles = null;
    }
    const r = cfg.receiver;
    this.receiver = r && r.set ? { lat: r.lat, lon: r.lon } : null;
    this.drawReceiver();
    this.drawCoverage();
  }

  drawReceiver() {
    this.rcvLayer.clearLayers();
    const r = this.receiver;
    if (!r) return;
    const p = pal();
    for (const nm of RINGS_NM) {
      L.circle([r.lat, r.lon], {
        radius: nm * NM, renderer: this.ringRenderer, pane: 'rings', interactive: false,
        color: p.ring, weight: 1, fill: false, dashArray: '4 4',
      }).addTo(this.rcvLayer);
      const lbl = prefs.get('units') === 'met' ? `${Math.round(nm * 1.852)} km` : `${nm} NM`;
      L.marker(destPoint(r.lat, r.lon, 0, nm), {
        interactive: false, keyboard: false, pane: 'rings',
        icon: L.divIcon({ className: 'ring-lbl', html: `<span>${lbl}</span>`, iconSize: null }),
      }).addTo(this.rcvLayer);
    }
    L.marker([r.lat, r.lon], {
      interactive: false, keyboard: false, pane: 'rings',
      icon: L.divIcon({ className: 'rcv-icon', html: icon('target'), iconSize: [18, 18], iconAnchor: [9, 9] }),
    }).addTo(this.rcvLayer);
  }

  setCoverage(rangeByBearing) {
    const key = rangeByBearing ? rangeByBearing.join(',') : '';
    if (key === this._covKey) return;
    this._covKey = key;
    this.rangeByBearing = rangeByBearing;
    this.drawCoverage();
  }

  drawCoverage() {
    this.covLayer.clearLayers();
    const r = this.receiver, rb = this.rangeByBearing;
    if (!prefs.get('cov') || !r || !Array.isArray(rb) || !rb.some((x) => x > 0)) return;
    const n = rb.length, pts = [];
    for (let i = 0; i < n; i++) {
      const nm = rb[i] || 0;
      // each sector spans [i*w, (i+1)*w); draw its arc edges
      const w = 360 / n;
      pts.push(destPoint(r.lat, r.lon, i * w, nm), destPoint(r.lat, r.lon, (i + 1) * w, nm));
    }
    const p = pal();
    L.polygon(pts, {
      renderer: this.ringRenderer, pane: 'rings', interactive: false,
      color: p.cov, weight: 1, fillColor: p.cov, fillOpacity: 0.07,
    }).addTo(this.covLayer);
  }

  center() { const c = this.map.getCenter(); return { lat: c.lat, lon: c.lng }; }
  locateReceiver() { if (this.receiver) this.map.setView([this.receiver.lat, this.receiver.lon], Math.max(this.map.getZoom(), 7)); }
}

