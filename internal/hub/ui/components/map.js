// The day map (DESIGN §30.12): MapLibre GL, imported on first use, over raster tiles
// the hub proxies. The path is a line, trips are coloured by mode, stays are numbered
// markers; selecting one here or in the list highlights it in both.
import { html, useEffect, useRef, useState } from "../lib.js";
import { modeOf } from "../locutil.js";

/** @type {Promise<any>|null} */
let libP = null;

/** The MapLibre module and its stylesheet, loaded once. */
export function loadMapLibre() {
  if (!libP) {
    const href = new URL("../vendor/maplibre-gl.css", import.meta.url).href;
    if (!document.querySelector(`link[href="${href}"]`)) {
      const link = document.createElement("link");
      link.rel = "stylesheet";
      link.href = href;
      document.head.appendChild(link);
    }
    libP = import("../vendor/maplibre-gl.mjs");
    libP.catch(() => { libP = null; });
  }
  return libP;
}

const dark = () => !!(window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches);

function cssVar(/** @type {string} */ name, /** @type {string} */ fallback) {
  const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  return v || fallback;
}

/** The style: one raster source; in dark mode the tiles are inverted and turned back to their hues. */
function mapStyle(/** @type {any} */ cfg) {
  const d = dark();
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

function bounds(/** @type {any} */ day) {
  const b = day.bbox;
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
        map = new ml.Map({ container: box.current, style: mapStyle(cfg), bounds: bounds(day) || undefined,
          fitBoundsOptions: { padding: 36, maxZoom: 16 }, center: day.bbox ? undefined : [139.767, 35.681], zoom: day.bbox ? undefined : 10,
          maxZoom: Math.max(cfg.max_zoom + 2, 18), attributionControl: { compact: false }, cooperativeGestures: true,
          dragRotate: false, pitchWithRotate: false, touchPitch: false });
      } catch (e) {
        setFailed("This browser cannot show the map (WebGL is off or unavailable).");
        return;
      }
      mapRef.current = map;
      map.touchZoomRotate.disableRotation();
      map.addControl(new ml.NavigationControl({ showCompass: false }), "top-right");
      map.on("load", () => {
        if (gone) return;
        const muted = cssVar("--muted", "#73706a"), accent = cssVar("--accent", "#c6613f");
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
      map.on("error", (/** @type {any} */ e) => {
        // A missing tile is not worth a message; the line and markers still show.
        if (e && e.error && /webgl/i.test(String(e.error.message))) setFailed("This browser cannot show the map (WebGL failed).");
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
