// The drag handle of a resizable column: it sets a CSS variable on <html> (CSSOM, which the
// CSP allows) and keeps the width per device in localStorage. The stylesheet caps the variable.
import { html, useState, useLayoutEffect, useRef } from "../lib.js";
import { t } from "../i18n.js";

const STEP = 16;

/** A width clamped to [min, max] in whole pixels; anything not a finite number is null. */
export function clampWidth(/** @type {any} */ v, /** @type {number} */ min, /** @type {number} */ max) {
  const n = typeof v === "string" ? parseFloat(v) : v;
  if (typeof n !== "number" || !isFinite(n)) return null;
  return Math.round(Math.min(max, Math.max(min, n)));
}

/** The stored width of a column, clamped, or null when there is none. */
export function readWidth(/** @type {string} */ key, /** @type {number} */ min, /** @type {number} */ max) {
  try { return clampWidth(localStorage.getItem(key), min, max); } catch (e) { return null; }
}

function store(/** @type {string} */ key, /** @type {number|null} */ w) {
  try { if (w === null) localStorage.removeItem(key); else localStorage.setItem(key, String(w)); } catch (e) { /* private mode */ }
}

function apply(/** @type {string} */ cssVar, /** @type {number|null} */ w) {
  const s = document.documentElement.style;
  if (w === null) s.removeProperty(cssVar); else s.setProperty(cssVar, w + "px");
}

/**
 * A thin strip over a column's edge. `side` is where it sits in its positioned parent; `grow` is
 * +1 when dragging right widens the column (a left column), -1 for a right column. `target`
 * returns the column element (by default the parent), measured at a drag's start and for aria-valuenow.
 * @param {{name: string, cssVar: string, min: number, max: number, side: "start"|"end", grow: 1|-1,
 *   target?: () => Element|null, label: string, className?: string}} p
 */
export function ResizeHandle({ name, cssVar, min, max, side, grow, target, label, className = "" }) {
  const key = "mado.width." + name;
  const [now, setNow] = useState(0);
  const [on, setOn] = useState(false);
  const drag = useRef(/** @type {{x: number, w: number, id: number}|null} */ (null));
  const self = useRef(/** @type {HTMLDivElement|null} */ (null));
  const measure = () => { const el = target ? target() : self.current && self.current.parentElement; return el ? Math.round(el.getBoundingClientRect().width) : 0; };
  // after a change the column's real width (the stylesheet may cap it) is the value
  const settle = (/** @type {boolean} */ save) => requestAnimationFrame(() => {
    const w = measure();
    if (w) setNow(w);
    if (save && w) store(key, clampWidth(w, min, max));
    window.dispatchEvent(new Event("resize"));
  });
  useLayoutEffect(() => {
    const w = readWidth(key, min, max);
    if (w !== null) apply(cssVar, w);
    setNow(measure() || w || 0);
  }, []);

  const set = (/** @type {number} */ w) => { const c = clampWidth(w, min, max); apply(cssVar, c); return c; };
  const onDown = (/** @type {PointerEvent} */ e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    /** @type {HTMLElement} */ (e.currentTarget).setPointerCapture(e.pointerId);
    drag.current = { x: e.clientX, w: measure(), id: e.pointerId };
    document.documentElement.classList.add("resizing");
    setOn(true);
  };
  const onMove = (/** @type {PointerEvent} */ e) => {
    const d = drag.current;
    if (!d || d.id !== e.pointerId) return;
    const c = set(d.w + grow * (e.clientX - d.x));
    if (c !== null) setNow(c);
  };
  const onUp = (/** @type {PointerEvent} */ e) => {
    const d = drag.current;
    if (!d || d.id !== e.pointerId) return;
    drag.current = null;
    document.documentElement.classList.remove("resizing");
    setOn(false);
    if (e.clientX !== d.x) settle(true);
  };
  const reset = () => { apply(cssVar, null); store(key, null); settle(false); };
  const onKey = (/** @type {KeyboardEvent} */ e) => {
    const cur = measure();
    let w = null;
    if (e.key === "ArrowLeft" || e.key === "ArrowRight") w = cur + (e.key === "ArrowRight" ? STEP : -STEP) * grow;
    else if (e.key === "Home") w = min;
    else if (e.key === "End") w = max;
    if (w === null) return;
    e.preventDefault();
    set(w);
    settle(true);
  };
  return html`<div ref=${self} class=${"rz rz-" + side + (on ? " on" : "") + (className ? " " + className : "")} role="separator" aria-orientation="vertical"
    tabindex="0" aria-label=${label} title=${t("resize.hint")} aria-valuemin=${min} aria-valuemax=${max} aria-valuenow=${now || undefined}
    onPointerDown=${onDown} onPointerMove=${onMove} onPointerUp=${onUp} onPointerCancel=${onUp}
    onLostPointerCapture=${onUp} onDblClick=${reset} onKeyDown=${onKey}></div>`;
}
