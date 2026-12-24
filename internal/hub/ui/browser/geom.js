// The live view's geometry (DESIGN §36.23): where a frame is drawn on the canvas
// (letterboxed, with the person's local zoom and pan) and how a canvas point maps to
// the page's viewport in CSS pixels. Pure functions, tested by browser_test.js.

export const MIN_ZOOM = 1;
export const MAX_ZOOM = 6;

/**
 * A view: the frame's image drawn at (ox, oy) with s canvas CSS pixels per image pixel.
 * @typedef {{z: number, ox: number, oy: number, s: number}} View
 */

/** The letterboxed fit of a w×h image in a cw×ch canvas (zoom 1, centred). */
export function fit(/** @type {number} */ cw, /** @type {number} */ ch, /** @type {number} */ w, /** @type {number} */ h) {
  if (!(w > 0 && h > 0 && cw > 0 && ch > 0)) return { z: 1, ox: 0, oy: 0, s: 1 };
  const s = Math.min(cw / w, ch / h);
  return { z: 1, ox: (cw - w * s) / 2, oy: (ch - h * s) / 2, s };
}

/**
 * Keeps a zoomed view inside the canvas: an axis larger than the canvas may not show
 * a gap at either side; a smaller axis stays centred.
 * @param {View} v @param {number} cw @param {number} ch @param {number} w @param {number} h
 * @returns {View}
 */
export function clampView(v, cw, ch, w, h) {
  const dw = w * v.s, dh = h * v.s;
  const ox = dw <= cw ? (cw - dw) / 2 : Math.min(0, Math.max(cw - dw, v.ox));
  const oy = dh <= ch ? (ch - dh) / 2 : Math.min(0, Math.max(ch - dh, v.oy));
  return { ...v, ox, oy };
}

/**
 * Zooms by factor k about the canvas point (fx, fy), within MIN_ZOOM..MAX_ZOOM of the fit.
 * @param {View} v @param {number} k @param {number} fx @param {number} fy
 * @param {number} cw @param {number} ch @param {number} w @param {number} h
 * @returns {View}
 */
export function zoomAt(v, k, fx, fy, cw, ch, w, h) {
  const base = fit(cw, ch, w, h);
  const z = Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, v.z * k));
  const s = base.s * z;
  const ix = (fx - v.ox) / v.s, iy = (fy - v.oy) / v.s;
  return clampView({ z, s, ox: fx - ix * s, oy: fy - iy * s }, cw, ch, w, h);
}

/** Pans by (dx, dy) canvas CSS pixels. */
export function panBy(/** @type {View} */ v, /** @type {number} */ dx, /** @type {number} */ dy,
  /** @type {number} */ cw, /** @type {number} */ ch, /** @type {number} */ w, /** @type {number} */ h) {
  return clampView({ ...v, ox: v.ox + dx, oy: v.oy + dy }, cw, ch, w, h);
}

/** Refits a view after the canvas or the frame size changed, keeping the zoom level. */
export function refit(/** @type {View} */ v, /** @type {number} */ cw, /** @type {number} */ ch,
  /** @type {number} */ w, /** @type {number} */ h) {
  const base = fit(cw, ch, w, h);
  if (v.z <= 1) return base;
  const cx = cw / 2, cy = ch / 2;
  return zoomAt(base, v.z, cx, cy, cw, ch, w, h);
}

/**
 * CSS pixels of the viewport per JPEG pixel: the JPEG is the viewport scaled uniformly
 * (proto.MediaHeader.ViewportPoint is the Go mirror; DESIGN §36.25 has the derivation).
 * @param {{w: number, h: number, dw?: number, dh?: number}} hd
 */
export function scaleOf(hd) {
  if (hd.w > 0 && hd.dw && hd.dw > 0) return hd.dw / hd.w;
  if (hd.h > 0 && hd.dh && hd.dh > 0) return hd.dh / hd.h;
  return 1;
}

/**
 * Maps a canvas point (CSS pixels from the canvas's top left) to the page's viewport
 * in CSS pixels through the frame header (w, h: the JPEG; dw: the viewport's width).
 * offsetTop, pageScale and the scroll offsets do not enter. Null outside the frame.
 * @param {View} v @param {number} px @param {number} py
 * @param {{w: number, h: number, dw?: number, dh?: number, ot?: number}} hd
 * @returns {{x: number, y: number}|null}
 */
export function toPage(v, px, py, hd) {
  if (!hd || !(hd.w > 0 && hd.h > 0)) return null;
  const ix = (px - v.ox) / v.s, iy = (py - v.oy) / v.s;
  if (ix < 0 || iy < 0 || ix > hd.w || iy > hd.h) return null;
  return pageOf(ix, iy, hd);
}

/** Like toPage, but clamps a point outside the frame to its edge (drags leaving it). */
export function toPageClamped(/** @type {View} */ v, /** @type {number} */ px, /** @type {number} */ py, /** @type {any} */ hd) {
  if (!hd || !(hd.w > 0 && hd.h > 0)) return null;
  const ix = Math.min(hd.w, Math.max(0, (px - v.ox) / v.s)), iy = Math.min(hd.h, Math.max(0, (py - v.oy) / v.s));
  return pageOf(ix, iy, hd);
}

/** A JPEG point to the viewport's CSS pixels (the one mapping). */
export function pageOf(/** @type {number} */ ix, /** @type {number} */ iy, /** @type {any} */ hd) {
  const k = scaleOf(hd);
  return { x: Math.round(ix * k * 100) / 100, y: Math.round(iy * k * 100) / 100 };
}

/** The page's point back on the canvas (the touch marker, tests). */
export function fromPage(/** @type {View} */ v, /** @type {number} */ x, /** @type {number} */ y, /** @type {any} */ hd) {
  const k = scaleOf(hd);
  return { px: v.ox + (x / k) * v.s, py: v.oy + (y / k) * v.s };
}

/**
 * Wheel deltas in CSS pixels: line mode × 40 (Chromium's line step), page mode × the
 * viewport height; each axis capped so one notch of a free-spinning wheel stays sane.
 */
export function wheelDelta(/** @type {number} */ dx, /** @type {number} */ dy, /** @type {number} */ mode, /** @type {number} */ pageH) {
  const k = mode === 1 ? 40 : mode === 2 ? (pageH || 800) : 1;
  const cap = (/** @type {number} */ n) => Math.max(-2000, Math.min(2000, n * k));
  return { dx: cap(dx), dy: cap(dy) };
}
