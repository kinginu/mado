// Checks of the auto-read rule (page_autoread.js) on synthetic geometry. Run in a browser by
// importing this module from the hub's /ui/<version>/kb/ path and calling run() → [{name, ok, detail}].
import { tick, tracker, need, TICK_MS } from "./page_autoread.js";

/** A page: sections with document offsets of their own block and their text length. */
function page(/** @type {[string, number, number, number][]} */ spec, /** @type {number} */ height) {
  return { secs: spec.map(([id, top, bottom, chars]) => ({ id, top, bottom, chars })), height };
}

/**
 * Scrolls the page along `path` (a list of [scrollTop, ms held]) in ticks and returns the
 * ids read, in order.
 */
function simulate(/** @type {any} */ pg, /** @type {[number, number][]} */ path, view = { h: 800, top: 0 }, counting = true) {
  const t = tracker(), read = new Set(), order = [];
  const max = Math.max(0, pg.height - view.h);
  for (const [y0, ms] of path) {
    const y = Math.min(max, Math.max(0, y0));
    for (let s = 0; s < ms; s += TICK_MS) {
      const geo = pg.secs.map((/** @type {any} */ g) => ({ id: g.id, top: g.top - y, bottom: g.bottom - y, chars: g.chars }));
      const done = tick(t, geo, { top: view.top, bottom: view.h, atTop: y <= 0, atBottom: y >= max, counting }, (id) => read.has(id));
      for (const id of done) { read.add(id); order.push(id); }
    }
  }
  return { order, t };
}

/** Scroll from 0 to the end at `pxPerSec`, in 250 ms steps. */
function scroll(/** @type {number} */ height, /** @type {number} */ pxPerSec, /** @type {number} */ endHold = 0) {
  const path = [];
  for (let y = 0; y < height; y += (pxPerSec * TICK_MS) / 1000) path.push([y, TICK_MS]);
  if (endHold) path.push([height, endHold]);
  return /** @type {[number, number][]} */ (path);
}

export function run() {
  const out = [];
  const check = (/** @type {string} */ name, /** @type {boolean} */ ok, /** @type {any} */ detail) => out.push({ name, ok, detail });
  // A page of six sections, 300 to 900 px of own text each (about 120 to 400 characters).
  const pg = page([["a", 40, 340, 120], ["b", 360, 1060, 300], ["c", 1080, 1980, 400], ["d", 2000, 2400, 160],
    ["e", 2420, 2700, 110], ["f", 2720, 2900, 60]], 3000);

  // Slow read: about 40 px/s (a phone screen in roughly 20 s) reads everything.
  const slow = simulate(pg, [[0, 6000], ...scroll(3000, 40, 8000)]);
  check("slow read marks every section", slow.order.length === 6, slow.order);

  // Fast skip: 1500 px/s marks nothing.
  const fast = simulate(pg, scroll(3000, 1500));
  check("fast skip marks nothing", fast.order.length === 0, fast.order);

  // Neighbour below: "c" crosses the reading line for a minute; "d" sits fully visible
  // below it. Only "c" may become read ("b" ends above the line and is not in focus).
  const pg2 = page([["b", 0, 500, 2000], ["c", 520, 1100, 300], ["d", 1120, 1300, 60], ["z", 1320, 4000, 2000]], 4000);
  const nb = simulate(pg2, [[400, 3000], [600, 60000]]);
  check("the section crossing the line is read", nb.order.includes("c"), nb.order);
  check("the fully visible section below it is not", !nb.order.includes("d") && nb.t.d.dwell === 0, { order: nb.order, dwellD: nb.t.d.dwell });

  // Bottom of the page: short sections that can never reach the line count once the
  // scroller is at its end.
  const pg3 = page([["x", 0, 1700, 300], ["y", 1720, 1800, 30], ["z", 1820, 1900, 30]], 2000);
  const bot = simulate(pg3, [[0, 3000], [400, 3000], [800, 3000], [1200, 6000], [1200, 4000]]);
  check("sections below the line at the bottom are read", bot.order.includes("y") && bot.order.includes("z"), bot.order);

  // Top of the page: a short summary above the line is read while the page sits at the top.
  const pg4 = page([["summary", 60, 200, 60], ["long", 220, 3000, 4000]], 3000);
  const top = simulate(pg4, [[0, 6000]]);
  check("a short section above the line at the top is read", top.order.includes("summary"), top.order);

  // Not counting (no input since a jump, idle, hidden tab, recall mode): nothing.
  const idle = simulate(pg, scroll(3000, 40, 8000), { h: 800, top: 0 }, false);
  check("no dwell while not counting", idle.order.length === 0, idle.order);

  // Shared tick: at the top, two short sections above the line and the one crossing it
  // are in focus together; each gets a third.
  const pg5 = page([["p", 0, 100, 10], ["q", 120, 200, 10], ["r", 220, 3000, 4000]], 3000);
  const sh = simulate(pg5, [[0, 1500]]);
  check("a tick is shared among focus sections", [sh.t.p, sh.t.q, sh.t.r].every((x) => Math.abs(x.dwell - 500) < 1),
    { p: sh.t.p.dwell, q: sh.t.q.dwell, r: sh.t.r.dwell });

  check("dwell bounds", need(0) === 1500 && need(100) === 4000 && need(10000) === 45000, [need(0), need(100), need(10000)]);
  return out;
}
