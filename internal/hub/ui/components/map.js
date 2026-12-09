// The day map (DESIGN §30.12): MapLibre GL, imported on first use, over the basemap
// the hub describes. The path is a line, trips are coloured by mode, stays are numbered
// markers; selecting one here or in the list highlights it in both. RecordMap pins the
// rows of a page's records table (DESIGN §38.2) over the same basemap.
import { html, useEffect, useRef, useState } from "../lib.js";
import { modeOf } from "../locutil.js";
import { api, get } from "../api.js";
import { locale, t } from "../i18n.js";

/** @type {Promise<any>|null} */
let libP = null;
/** @type {any} the Protomaps style module, set once loadMapLibre resolved */
let pm = null;

/** The MapLibre module and its stylesheet, loaded once, with the basemap style module. */
export function loadMapLibre() {
  if (!libP) {
    const href = new URL("../vendor/maplibre-gl.css", import.meta.url).href;
    if (!document.querySelector(`link[href="${href}"]`)) {
      const link = document.createElement("link");
      link.rel = "stylesheet";
      link.href = href;
      document.head.appendChild(link);
    }
    libP = Promise.all([import("../vendor/maplibre-gl.mjs"), import("../vendor/protomaps-basemaps.mjs")])
      .then(([ml, p]) => { pm = p; return ml; });
    libP.catch(() => { libP = null; });
  }
  return libP;
}

/** @type {Promise<any>|null} */
let statusP = null;

/**
 * GET /api/tiles/status: {map, coverage, job, can_fetch}. Its map is the one the day page
 * gets too, and it answers whether or not the location history is on.
 */
export function loadMapConfig(force = false) {
  if (force || !statusP) {
    statusP = get("/api/tiles/status");
    statusP.catch(() => { statusP = null; });
  }
  return statusP;
}

const dark = () => document.documentElement.getAttribute("data-theme") === "dark"; // theme_boot.js

function cssVar(/** @type {string} */ name, /** @type {string} */ fallback) {
  const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return v || fallback;
}

const BASE = "protomaps"; // the vector source; every other source is an overlay of ours

/**
 * The style of the basemap the hub describes. Vector: the Protomaps layers in the app's
 * theme and locale, glyphs and sprites from the hub. Raster: one source; in dark mode the
 * tiles are inverted and turned back to their hues.
 */
function mapStyle(/** @type {any} */ cfg) {
  const d = dark();
  if (cfg.kind === "vector") {
    const flavor = d ? "dark" : "light";
    return {
      version: 8,
      glyphs: location.origin + cfg.glyphs,
      sprite: new URL("../vendor/protomaps-sprites/" + flavor, import.meta.url).href,
      sources: {
        [BASE]: { type: "vector", tiles: [location.origin + cfg.tiles], minzoom: cfg.min_zoom || 0, maxzoom: cfg.max_zoom,
          attribution: cfg.attribution },
      },
      layers: pm.layers(BASE, pm.namedFlavor(flavor), { lang: locale() === "ja" ? "ja" : "en" }),
    };
  }
  return {
    version: 8,
    sources: {
      base: { type: "raster", tiles: [location.origin + cfg.tiles], tileSize: cfg.tile_size || 256, maxzoom: cfg.max_zoom,
        attribution: cfg.attribution },
    },
    layers: [{ id: "base", type: "raster", source: "base",
      paint: d ? { "raster-brightness-min": 0.92, "raster-brightness-max": 0.12, "raster-hue-rotate": 180, "raster-saturation": -0.35, "raster-contrast": 0.05 }
        : { "raster-saturation": -0.2 } }],
  };
}

/** The trips as lines: the path points inside each trip's span, else its two ends (dashed). */
function tripFeatures(/** @type {any} */ day) {
  const path = day.path || [];
  return (day.trips || []).map((/** @type {any} */ v) => {
    const d = v.data || {};
    const end = d.end ? Date.parse(d.end) : v.ts + (d.duration || 0) * 1000;
    let coords = path.filter((/** @type {any} */ p) => p[2] >= v.ts && p[2] <= end).map((/** @type {any} */ p) => [p[1], p[0]]);
    let guessed = false;
    if (coords.length < 2 && typeof d.start_lat === "number" && typeof d.end_lat === "number") {
      coords = [[d.start_lon, d.start_lat], ...coords, [d.end_lon, d.end_lat]];
      guessed = true;
    }
    if (coords.length < 2) return null;
    const m = modeOf(d.mode);
    return { type: "Feature", properties: { id: v.id, color: m.color, dashed: !!(m.dashed || guessed) },
      geometry: { type: "LineString", coordinates: coords } };
  }).filter(Boolean);
}

/** A map over the hub's basemap; the one place that sets up MapLibre for every map here. */
function newMap(/** @type {any} */ ml, /** @type {HTMLElement} */ container, /** @type {any} */ cfg, /** @type {any} */ view,
  /** @type {() => void} */ onWebGLError) {
  // The Protomaps glyphs hold no kana or kanji: those come from the browser's fonts.
  // A vector style waits for the view: its source depth depends on where the map looks.
  const map = new ml.Map({ container, style: cfg.kind === "vector" ? undefined : mapStyle(cfg), ...view, localIdeographFontFamily: CJK_FONTS,
    maxZoom: Math.max(cfg.max_zoom + 2, 18), attributionControl: { compact: false }, cooperativeGestures: true,
    dragRotate: false, pitchWithRotate: false, touchPitch: false });
  map.touchZoomRotate.disableRotation();
  map.addControl(new ml.NavigationControl({ showCompass: false }), "top-right");
  if (cfg.kind === "vector") {
    // MapLibre draws a missing vector tile (404) as an empty one, not from its parent, so
    // the source stops at the deepest zoom every part of the view has and overscales from there.
    let cur = cfg, shown = cfg.max_zoom;
    const fit = (/** @type {boolean} */ force) => {
      const z = viewDeepest(cur.coverage || [], map, cur.max_zoom);
      if (!force && z === shown) return;
      shown = z;
      restyle(map, { ...cur, max_zoom: z });
    };
    map.on("moveend", () => fit(false));
    fit(true);
    map.addControl(new FetchControl((/** @type {any} */ next) => { cur = next; fit(true); }), "bottom-left");
  }
  map.on("error", (/** @type {any} */ e) => {
    // A missing tile is not worth a message; the lines and markers still show.
    if (e && e.error && /webgl/i.test(String(e.error.message))) onWebGLError();
  });
  return map;
}

const CJK_FONTS = '"Hiragino Sans", "Hiragino Kaku Gothic ProN", "Noto Sans CJK JP", "Noto Sans JP", "Yu Gothic", Meiryo, sans-serif';

/** A new basemap under the overlays already on the map (sources and layers not of BASE). */
function restyle(/** @type {any} */ map, /** @type {any} */ cfg) {
  map.setStyle(mapStyle(cfg), { transformStyle: (/** @type {any} */ prev, /** @type {any} */ next) => {
    if (!prev) return next;
    const sources = { ...next.sources };
    for (const [k, v] of Object.entries(prev.sources)) if (k !== BASE) sources[k] = v;
    const mine = prev.layers.filter((/** @type {any} */ l) => l.source && l.source !== BASE);
    return { ...next, sources, layers: [...next.layers, ...mine] };
  } });
}

/** The bounds [w, s, e, n] of the zoom-z tile under p. */
function tileBox(/** @type {{lng:number, lat:number}} */ p, /** @type {number} */ z) {
  const n = 2 ** z, lat = Math.max(-85.0511, Math.min(85.0511, p.lat)) * Math.PI / 180;
  const x = Math.min(n - 1, Math.max(0, Math.floor((p.lng + 180) / 360 * n)));
  const y = Math.min(n - 1, Math.max(0, Math.floor((1 - Math.asinh(Math.tan(lat)) / Math.PI) / 2 * n)));
  const latOf = (/** @type {number} */ t) => Math.atan(Math.sinh(Math.PI * (1 - 2 * t / n))) * 180 / Math.PI;
  return [x / n * 360 - 180, latOf(y + 1), (x + 1) / n * 360 - 180, latOf(y)];
}

/**
 * The deepest zoom whose tile under p some basemap file holds; -1 when none does. A file
 * holds every tile that touches its bounds, so a point just outside still has its shallower zooms.
 */
function deepestAt(/** @type {any[]} */ coverage, /** @type {{lng:number, lat:number}} */ p) {
  let best = -1;
  for (const v of coverage) {
    const b = v.bounds;
    for (let z = v.max_zoom; z >= v.min_zoom && z > best; z--) {
      const t = tileBox(p, z);
      if (t[0] <= b[2] && t[2] >= b[0] && t[1] <= b[3] && t[3] >= b[1]) { best = z; break; }
    }
  }
  return best;
}

/** The shallowest of the deepest zooms at nine points of the view, capped; parts outside every file do not count. */
function viewDeepest(/** @type {any[]} */ coverage, /** @type {any} */ map, /** @type {number} */ cap) {
  const b = map.getBounds(), w = b.getWest(), e = b.getEast(), s = b.getSouth(), n = b.getNorth();
  let z = cap;
  for (const lng of [w, (w + e) / 2, e]) {
    for (const lat of [s, (s + n) / 2, n]) {
      const d = deepestAt(coverage, { lng, lat });
      if (d >= 0) z = Math.min(z, d);
    }
  }
  return z;
}

const mb = (/** @type {number} */ n) => (n >= 1 << 30 ? (n / (1 << 30)).toFixed(1) + " GB" : Math.max(1, Math.round(n / (1 << 20))) + " MB");

/**
 * "Fetch this area": shown to admins when the view is deeper than the hub's files cover
 * at its centre. Nothing is fetched until it is pressed; progress comes from the status.
 */
class FetchControl {
  constructor(/** @type {(cfg:any) => void} */ onTiles) {
    this.onTiles = onTiles;
    /** @type {any} */ this.st = null;
    /** @type {any} */ this.map = null;
    this.err = "";
    this.mine = ""; // the id of a job this control started
    /** @type {any} */ this.timer = 0;
    this.box = document.createElement("div");
    this.box.className = "maplibregl-ctrl maplibregl-ctrl-group map-fetch";
    this.box.hidden = true;
    this.btn = document.createElement("button");
    this.btn.type = "button";
    this.btn.className = "map-fetch-btn";
    this.btn.textContent = t("geo.fetch");
    this.btn.title = t("geo.fetch_hint");
    this.btn.addEventListener("click", () => this.press());
    this.stop = document.createElement("button");
    this.stop.type = "button";
    this.stop.className = "map-fetch-btn";
    this.stop.textContent = t("geo.fetch_cancel");
    this.stop.addEventListener("click", () => { api("DELETE", "/api/tiles/fetch").catch(() => {}); });
    this.msg = document.createElement("span");
    this.msg.className = "map-fetch-msg";
    this.msg.setAttribute("role", "status");
    this.box.append(this.btn, this.msg, this.stop);
    this.render = this.render.bind(this);
  }

  onAdd(/** @type {any} */ map) {
    this.map = map;
    map.on("moveend", this.render);
    loadMapConfig(true).then((st) => {
      this.st = st;
      if (st.job && st.job.state === "running") this.poll();
      this.render();
    }, () => {});
    return this.box;
  }

  onRemove() {
    clearTimeout(this.timer);
    this.map.off("moveend", this.render);
    this.box.remove();
    this.map = null;
  }

  render() {
    const st = this.st, map = this.map;
    if (!map || !st || !st.can_fetch) { this.box.hidden = true; return; }
    const job = st.job, running = !!(job && job.state === "running");
    const best = deepestAt(st.coverage || [], map.getCenter());
    // One zoom beyond the files is still readable overscaled; z15 is the deepest Protomaps has.
    const want = best < 15 && map.getZoom() >= best + 1;
    this.btn.hidden = running || !want;
    this.stop.hidden = !running;
    this.msg.textContent = running ? (job.total ? t("geo.fetching", { done: mb(job.done), total: mb(job.total) }) : t("geo.fetch_planning")) : this.err;
    this.box.hidden = !running && !want && !this.err;
  }

  async press() {
    const b = this.map.getBounds();
    const dx = (b.getEast() - b.getWest()) * 0.1, dy = (b.getNorth() - b.getSouth()) * 0.1;
    const bbox = [Math.max(-180, b.getWest() - dx), Math.max(-85.05, b.getSouth() - dy),
      Math.min(180, b.getEast() + dx), Math.min(85.05, b.getNorth() + dy)];
    this.err = "";
    try {
      const job = await api("POST", "/api/tiles/fetch", { bbox });
      this.mine = job.id;
      this.st = { ...this.st, job };
    } catch (/** @type {any} */ e) {
      this.err = e.status === 409 ? t("geo.fetch_busy") : t("geo.fetch_failed", { error: e.message });
    }
    this.render();
    if (this.mine) this.poll();
  }

  poll() {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => {
      loadMapConfig(true).then((st) => {
        if (!this.map) return;
        this.st = st;
        const job = st.job;
        if (job && job.state === "running") { this.poll(); this.render(); return; }
        if (job && job.id === this.mine) {
          this.mine = "";
          if (job.state === "done" && st.map && st.map.kind === "vector") this.onTiles(st.map);
          else if (job.too_large) this.err = t("geo.fetch_too_large", { size: mb(job.planned), limit: mb(job.limit) });
          else if (job.state === "failed") this.err = t("geo.fetch_failed", { error: job.error });
        }
        this.render();
      }, () => { if (this.map) this.poll(); });
    }, 1500);
  }
}

function bounds(/** @type {any} */ b) {
  if (!b) return null;
  // A single point still needs an area to fit: about 300 m around it.
  const pad = (/** @type {number} */ a, /** @type {number} */ z) => (a === z ? 0.0015 : 0);
  return [[b.min_lon - pad(b.min_lon, b.max_lon), b.min_lat - pad(b.min_lat, b.max_lat)],
    [b.max_lon + pad(b.min_lon, b.max_lon), b.max_lat + pad(b.min_lat, b.max_lat)]];
}

/**
 * @param {{cfg:any, day:any, stays:any[], selected:number, onSelect:(id:number)=>void}} props
 * stays: the day's stays in list order (their marker numbers).
 */
export function DayMap({ cfg, day, stays, selected, onSelect }) {
  const box = useRef(/** @type {HTMLElement|null} */ (null));
  const mapRef = useRef(/** @type {any} */ (null));
  const markers = useRef(/** @type {Map<number, HTMLElement>} */ (new Map()));
  const sel = useRef(onSelect);
  sel.current = onSelect;
  const [failed, setFailed] = useState("");
  const [ready, setReady] = useState(false);

  // Build the map once per day.
  useEffect(() => {
    let gone = false;
    setReady(false); setFailed("");
    loadMapLibre().then((ml) => {
      if (gone || !box.current) return;
      let map;
      try {
        map = newMap(ml, box.current, cfg, { bounds: bounds(day.bbox) || undefined,
          fitBoundsOptions: { padding: 36, maxZoom: 16 }, center: day.bbox ? undefined : [139.767, 35.681], zoom: day.bbox ? undefined : 10 },
        () => setFailed("This browser cannot show the map (WebGL failed)."));
      } catch (e) {
        setFailed("This browser cannot show the map (WebGL is off or unavailable).");
        return;
      }
      mapRef.current = map;
      map.on("load", () => {
        if (gone) return;
        const muted = cssVar("--muted", "#5c5c5c"), accent = cssVar("--accent", "#7649df");
        const line = (/** @type {any} */ p) => ({ type: "Feature", properties: {}, geometry: { type: "LineString", coordinates: p } });
        const path = (day.path || []).map((/** @type {any} */ p) => [p[1], p[0]]);
        map.addSource("path", { type: "geojson", data: { type: "FeatureCollection", features: path.length > 1 ? [line(path)] : [] } });
        map.addSource("trips", { type: "geojson", data: { type: "FeatureCollection", features: tripFeatures(day) } });
        map.addLayer({ id: "path", type: "line", source: "path", layout: { "line-join": "round", "line-cap": "round" },
          paint: { "line-color": muted, "line-width": 2, "line-opacity": 0.7 } });
        map.addLayer({ id: "trip-sel", type: "line", source: "trips", filter: ["==", ["get", "id"], -1],
          layout: { "line-join": "round", "line-cap": "round" }, paint: { "line-color": accent, "line-width": 10, "line-opacity": 0.35 } });
        map.addLayer({ id: "trips", type: "line", source: "trips", filter: ["!", ["get", "dashed"]], layout: { "line-join": "round", "line-cap": "round" },
          paint: { "line-color": ["get", "color"], "line-width": 4 } });
        map.addLayer({ id: "trips-dashed", type: "line", source: "trips", filter: ["get", "dashed"],
          paint: { "line-color": ["get", "color"], "line-width": 3, "line-dasharray": [2, 1.5] } });
        // A wide invisible line makes trips easy to tap.
        map.addLayer({ id: "trip-hit", type: "line", source: "trips", paint: { "line-color": "#000", "line-width": 22, "line-opacity": 0 } });
        map.on("click", "trip-hit", (/** @type {any} */ e) => {
          const f = e.features && e.features[0];
          if (f) sel.current(Number(f.properties.id));
        });
        map.on("mouseenter", "trip-hit", () => { map.getCanvas().classList.add("map-pointer"); });
        map.on("mouseleave", "trip-hit", () => { map.getCanvas().classList.remove("map-pointer"); });
        stays.forEach((/** @type {any} */ v, /** @type {number} */ i) => {
          const d = v.data || {};
          if (typeof d.lat !== "number" || typeof d.lon !== "number") return;
          const el = document.createElement("button");
          el.type = "button";
          el.className = "map-stay" + (d.place ? " named" : "");
          el.textContent = String(i + 1);
          el.title = d.place || "Unnamed place";
          el.setAttribute("aria-label", `Stay ${i + 1}: ${d.place || "unnamed place"}`);
          el.addEventListener("click", (ev) => { ev.stopPropagation(); sel.current(v.id); });
          markers.current.set(v.id, el);
          new ml.Marker({ element: el }).setLngLat([d.lon, d.lat]).addTo(map);
        });
        setReady(true);
      });
    }, () => { if (!gone) setFailed("The map library could not be loaded."); });
    return () => {
      gone = true;
      markers.current = new Map();
      if (mapRef.current) { mapRef.current.remove(); mapRef.current = null; }
    };
  }, [day]);

  // Reflect the selection: the marker's class, the trip's halo, and bring it into view.
  useEffect(() => {
    const map = mapRef.current;
    if (!map || !ready) return;
    markers.current.forEach((el, id) => el.classList.toggle("on", id === selected));
    map.setFilter("trip-sel", ["==", ["get", "id"], selected || -1]);
    if (!selected) return;
    const stay = stays.find((/** @type {any} */ v) => v.id === selected);
    if (stay && typeof stay.data.lat === "number") {
      const c = map.getBounds();
      if (!c.contains([stay.data.lon, stay.data.lat])) map.easeTo({ center: [stay.data.lon, stay.data.lat] });
      return;
    }
    const f = tripFeatures(day).find((/** @type {any} */ x) => x.properties.id === selected);
    if (f) {
      const cs = f.geometry.coordinates;
      const lons = cs.map((/** @type {number[]} */ c) => c[0]), lats = cs.map((/** @type {number[]} */ c) => c[1]);
      map.fitBounds([[Math.min(...lons), Math.min(...lats)], [Math.max(...lons), Math.max(...lats)]], { padding: 48, maxZoom: 16 });
    }
  }, [selected, ready]);

  if (failed) return html`<div class="day-map map-failed muted small">${failed}</div>`;
  return html`<div class="day-map" ref=${box} role="region" aria-label="Map of the day"></div>`;
}

/**
 * A records table as a map: a pin per point, a line to a trip's end, fitted to all of
 * them; onFail when MapLibre cannot draw, so the caller falls back to the table.
 * @param {{cfg:any, points:any[], labelOf:(row:number)=>string, selected:number, onSelect:(row:number)=>void, onFail:()=>void, label:string}} props
 * points: {row, lat, lon, lat2?, lon2?} as GET /api/kb/pages/{id}/records gives them.
 */
export function RecordMap({ cfg, points, labelOf, selected, onSelect, onFail, label }) {
  const box = useRef(/** @type {HTMLElement|null} */ (null));
  const mapRef = useRef(/** @type {any} */ (null));
  const markers = useRef(/** @type {Map<number, HTMLElement>} */ (new Map()));
  const sel = useRef(onSelect), fail = useRef(onFail);
  sel.current = onSelect; fail.current = onFail;

  useEffect(() => {
    let gone = false;
    const ends = (/** @type {any} */ p) => p.lat2 != null && p.lon2 != null;
    loadMapLibre().then((ml) => {
      if (gone || !box.current) return;
      const cs = points.flatMap((/** @type {any} */ p) => ends(p) ? [[p.lon, p.lat], [p.lon2, p.lat2]] : [[p.lon, p.lat]]);
      const lons = cs.map((c) => c[0]), lats = cs.map((c) => c[1]);
      const bbox = { min_lon: Math.min(...lons), max_lon: Math.max(...lons), min_lat: Math.min(...lats), max_lat: Math.max(...lats) };
      let map;
      try {
        map = newMap(ml, box.current, cfg, { bounds: bounds(bbox), fitBoundsOptions: { padding: 36, maxZoom: 16 } }, () => fail.current());
      } catch (e) {
        fail.current();
        return;
      }
      mapRef.current = map;
      map.on("load", () => {
        if (gone) return;
        const lines = points.filter(ends).map((/** @type {any} */ p) => ({ type: "Feature", properties: { row: p.row },
          geometry: { type: "LineString", coordinates: [[p.lon, p.lat], [p.lon2, p.lat2]] } }));
        map.addSource("lines", { type: "geojson", data: { type: "FeatureCollection", features: lines } });
        map.addLayer({ id: "lines", type: "line", source: "lines", layout: { "line-join": "round", "line-cap": "round" },
          paint: { "line-color": cssVar("--accent", "#7649df"), "line-width": 3, "line-opacity": 0.75 } });
      });
      for (const p of points) {
        const el = document.createElement("button");
        el.type = "button";
        el.className = "map-stay map-pin";
        el.title = labelOf(p.row);
        el.setAttribute("aria-label", labelOf(p.row));
        el.addEventListener("click", (ev) => { ev.stopPropagation(); sel.current(p.row); });
        markers.current.set(p.row, el);
        new ml.Marker({ element: el }).setLngLat([p.lon, p.lat]).addTo(map);
      }
    }, () => { if (!gone) fail.current(); });
    return () => {
      gone = true;
      markers.current = new Map();
      if (mapRef.current) { mapRef.current.remove(); mapRef.current = null; }
    };
  }, [cfg, points]);

  useEffect(() => {
    markers.current.forEach((el, row) => el.classList.toggle("on", row === selected));
    const p = points.find((/** @type {any} */ x) => x.row === selected), map = mapRef.current;
    if (p && map && !map.getBounds().contains([p.lon, p.lat])) map.easeTo({ center: [p.lon, p.lat] });
  }, [selected]);

  return html`<div class="day-map pg-recmap" ref=${box} role="region" aria-label=${label}></div>`;
}
