// Pan and zoom of the map sheet (DESIGN §33.15): pointer drag, two-finger pinch, wheel
// and keyboard, no inertia. The transform is an SVG attribute on one <g>, so nothing
// re-renders while the sheet moves and the CSP's ban on style attributes holds.

const FIT_MAX = 2; // the largest scale "fit" picks

/**
 * @param {SVGSVGElement} svg the viewport
 * @param {SVGGElement} g the group that carries the transform
 * @param {{min?: number, max?: number, onChange?: (s: number) => void}} [opt]
 */
export function panZoom(svg, g, opt = {}) {
  const min = opt.min || 0.05, max = opt.max || 8;
  let s = 1, tx = 0, ty = 0, dragged = false;
  /** @type {Map<number, {x: number, y: number}>} */
  const pts = new Map();
  /** @type {any} */
  let start = null;

  function apply() {
    g.setAttribute("transform", "translate(" + tx.toFixed(2) + " " + ty.toFixed(2) + ") scale(" + s.toFixed(5) + ")");
    if (opt.onChange) opt.onChange(s);
  }
  function local(/** @type {{clientX: number, clientY: number}} */ e) {
    const r = svg.getBoundingClientRect();
    return { x: e.clientX - r.left, y: e.clientY - r.top };
  }
  function snap() {
    const p = [...pts.values()];
    if (!p.length) return null;
    const c = { x: p.reduce((a, q) => a + q.x, 0) / p.length, y: p.reduce((a, q) => a + q.y, 0) / p.length };
    const dist = p.length > 1 ? Math.hypot(p[0].x - p[1].x, p[0].y - p[1].y) : 0;
    return { c, dist, s, tx, ty, n: p.length };
  }
  function zoomAt(/** @type {number} */ cx, /** @type {number} */ cy, /** @type {number} */ f) {
    const ns = Math.max(min, Math.min(max, s * f));
    tx = cx - (cx - tx) * ns / s; ty = cy - (cy - ty) * ns / s; s = ns;
    apply();
  }
  const down = (/** @type {PointerEvent} */ e) => {
    if (e.button > 0) return;
    pts.set(e.pointerId, local(e));
    start = snap();
    if (pts.size === 1) dragged = false;
  };
  const move = (/** @type {PointerEvent} */ e) => {
    if (!pts.has(e.pointerId)) return;
    pts.set(e.pointerId, local(e));
    const now = snap();
    if (!start || !now || now.n !== start.n) { start = now; return; }
    const dx = now.c.x - start.c.x, dy = now.c.y - start.c.y;
    if (!dragged && Math.abs(dx) + Math.abs(dy) > 5) {
      dragged = true;
      try { svg.setPointerCapture(e.pointerId); } catch (err) { /* already released */ }
    }
    if (!dragged) return;
    let ns = s;
    if (now.n > 1 && start.dist > 0) ns = Math.max(min, Math.min(max, start.s * now.dist / start.dist));
    const sx = (start.c.x - start.tx) / start.s, sy = (start.c.y - start.ty) / start.s;
    s = ns; tx = now.c.x - sx * s; ty = now.c.y - sy * s;
    apply();
  };
  const up = (/** @type {PointerEvent} */ e) => { pts.delete(e.pointerId); start = snap(); };
  const wheel = (/** @type {WheelEvent} */ e) => {
    e.preventDefault();
    const p = local(e);
    if (e.ctrlKey) zoomAt(p.x, p.y, Math.exp(-e.deltaY * 0.01)); // trackpad pinch
    else if (e.shiftKey) { tx -= e.deltaY; apply(); }
    else zoomAt(p.x, p.y, Math.exp(-e.deltaY * (e.deltaMode ? 0.05 : 0.0015)));
  };
  svg.addEventListener("pointerdown", down);
  svg.addEventListener("pointermove", move);
  svg.addEventListener("pointerup", up);
  svg.addEventListener("pointercancel", up);
  svg.addEventListener("wheel", wheel, { passive: false });

  const api = {
    /**
     * Fits a box into the viewport, leaving the given insets free (the side pane, the sheet).
     * @param {{x: number, y: number, w: number, h: number}} b
     * @param {{left?: number, right?: number, top?: number, bottom?: number}} [inset]
     */
    fit(b, inset = {}) {
      const vw = svg.clientWidth - (inset.left || 0) - (inset.right || 0), vh = svg.clientHeight - (inset.top || 0) - (inset.bottom || 0);
      if (vw <= 0 || vh <= 0) return;
      // a small sheet (one node) stays at a readable size instead of filling the screen
      s = Math.max(min, Math.min(max, FIT_MAX, vw / b.w, vh / b.h));
      tx = (inset.left || 0) + (vw - b.w * s) / 2 - b.x * s;
      ty = (inset.top || 0) + (vh - b.h * s) / 2 - b.y * s;
      apply();
    },
    set(/** @type {number} */ ns, /** @type {number} */ ntx, /** @type {number} */ nty) { s = ns; tx = ntx; ty = nty; apply(); },
    get() { return { s, tx, ty }; },
    zoomBy(/** @type {number} */ f) { zoomAt(svg.clientWidth / 2, svg.clientHeight / 2, f); },
    zoomAt,
    panBy(/** @type {number} */ dx, /** @type {number} */ dy) { tx += dx; ty += dy; apply(); },
    /** Puts a sheet point at a viewport point, optionally at a new scale. */
    centre(/** @type {number} */ x, /** @type {number} */ y, /** @type {number} */ vx, /** @type {number} */ vy, ns = s) {
      s = Math.max(min, Math.min(max, ns)); tx = vx - x * s; ty = vy - y * s; apply();
    },
    wasDrag() { return dragged; },
    destroy() {
      svg.removeEventListener("pointerdown", down);
      svg.removeEventListener("pointermove", move);
      svg.removeEventListener("pointerup", up);
      svg.removeEventListener("pointercancel", up);
      svg.removeEventListener("wheel", wheel);
    },
  };
  return api;
}
