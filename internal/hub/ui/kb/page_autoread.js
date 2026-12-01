// The auto-read rule (DESIGN §33.18). Pure: the page view measures the sections every
// tick and feeds the geometry in; tests feed it synthetic geometry.
//
// A section's own block runs from its top to its first nested section (or its end). The
// reading line sits at 40 % of the visible area. On each tick the focus is:
//   * the section whose own block crosses the reading line, and
//   * only when the scroller cannot move further up (at the top), the sections wholly
//     visible above the line, or further down (at the bottom), those wholly visible below
//     it, since those can never reach the line.
// A tick (250 ms) counts only while the tab is visible, outside recall mode, after the
// person scrolled or pressed a key since the last jump (anchor, resume), and within
// IDLE_MS of that input; it is shared among the focus sections. A section becomes read
// when its start and its end were both on screen while armed and its dwell reached
// clamp(characters × 40 ms, 1.5 s, 45 s).

export const MS_PER_CHAR = 40, DWELL_MIN = 1500, DWELL_MAX = 45000, TICK_MS = 250, IDLE_MS = 90000;

/** Dwell (ms) a section of `chars` characters of own text needs. */
export function need(/** @type {number} */ chars) {
  return Math.max(DWELL_MIN, Math.min(DWELL_MAX, chars * MS_PER_CHAR));
}

/** @typedef {{id: string, top: number, bottom: number, chars: number}} Geo  own block, viewport px */
/** @typedef {{start: boolean, end: boolean, dwell: number, need: number}} Track */

/** A fresh tracker over section ids. */
export function tracker() {
  /** @type {Record<string, Track>} */
  const t = {};
  return t;
}

/**
 * Which sections are in focus for this geometry.
 * @param {Geo[]} geo
 * @param {{top: number, bottom: number, atTop: boolean, atBottom: boolean}} view
 */
export function focus(geo, view) {
  const line = view.top + (view.bottom - view.top) * 0.4;
  const out = [];
  for (const g of geo) {
    if (g.bottom <= g.top) continue; // empty own block (only nested sections)
    const visible = g.top >= view.top && g.bottom <= view.bottom;
    if (g.top <= line && g.bottom > line) out.push(g.id);
    else if (visible && view.atTop && g.bottom <= line) out.push(g.id);
    else if (visible && view.atBottom && g.top >= line) out.push(g.id);
  }
  return out;
}

/**
 * Advances the tracker by one tick and returns the ids that became read.
 * @param {Record<string, Track>} t
 * @param {Geo[]} geo
 * @param {{top: number, bottom: number, atTop: boolean, atBottom: boolean, counting: boolean, dt?: number}} view
 * @param {(id: string) => boolean} isRead
 */
export function tick(t, geo, view, isRead) {
  const done = [];
  if (!view.counting) return done;
  const f = focus(geo, view), dt = view.dt || TICK_MS;
  for (const g of geo) {
    const s = t[g.id] || (t[g.id] = { start: false, end: false, dwell: 0, need: need(g.chars) });
    s.need = need(g.chars);
    if (g.top >= view.top && g.top < view.bottom) s.start = true;
    if (s.start && g.bottom <= view.bottom && g.bottom > view.top) s.end = true;
    if (f.includes(g.id)) s.dwell += dt / f.length;
    if (s.start && s.end && s.dwell >= s.need && !isRead(g.id)) done.push(g.id);
  }
  return done;
}
