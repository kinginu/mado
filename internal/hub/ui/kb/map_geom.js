// Grid to pixels for the map view (DESIGN §33.6, §33.15, §33.17). The server places every
// node on rows, lanes and indent steps and measures widths in units (a half-width
// character); this module turns those into pixels. It never decides where a node goes.

/** The pixel model: a unit and a row in px (the server's metrics assume 7 and 22). */
export const PX = { unit: 7, row: { ja: 22, en: 22, both: 32 }, gutter: 50, pad: 9 };

/** Grid parameters when a map carries none (the server's defaults). */
const DEFAULT_GRID = { lane_width: 28, lane_gap: 4, indent_step: 2, lane_rows: 10.2, indent_rows: 0.7, widths: {} };

const FS = [24, 18, 14, 12, 12];
const WEIGHT = [700, 650, 550, 400, 400];
export const UNDERLINE = [6, 4.5, 3, 2, 1.25];

/* ---------------------------------------------------------------- text */

/** @type {CanvasRenderingContext2D|null} */
let ctx = null;
let family = "";
const widths = new Map();

/** Width in px of a label at a size and weight, measured with the page's font. */
export function measure(/** @type {string} */ text, /** @type {number} */ px, weight = 400) {
  if (!text) return 0;
  const key = text + "|" + px + "|" + weight;
  let w = widths.get(key);
  if (w != null) return w;
  if (!ctx) {
    ctx = document.createElement("canvas").getContext("2d");
    family = getComputedStyle(document.body).fontFamily || "sans-serif";
  }
  if (ctx) {
    ctx.font = weight + " " + px + "px " + family;
    w = ctx.measureText(text).width;
  } else {
    w = 0;
    for (const ch of text) w += ch.charCodeAt(0) > 0x2e7f ? px : px * 0.56;
  }
  widths.set(key, w);
  return w;
}

/**
 * The longest prefix of text that fits max px with an ellipsis, or text itself.
 * Deterministic: depends only on the text, the font and the lane edge.
 */
export function fit(/** @type {string} */ text, /** @type {number} */ px, /** @type {number} */ weight, /** @type {number} */ max) {
  if (!text || measure(text, px, weight) <= max) return text;
  const chars = [...text];
  let lo = 0, hi = chars.length;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (measure(chars.slice(0, mid).join("") + "…", px, weight) <= max) lo = mid; else hi = mid - 1;
  }
  return chars.slice(0, Math.max(1, lo)).join("").trimEnd() + "…";
}

/**
 * The labels to draw for an item in a language mode.
 * @param {any} item {ja, en} @param {string} lang "ja" | "en" | "both"
 * @returns {{main: string, sub: string|null}}
 */
export function labels(item, lang) {
  const ja = (item && item.ja) || (item && item.id) || "?";
  const en = (item && item.en) || "";
  if (lang === "en") return { main: en || ja, sub: null };
  if (lang === "both" && en) return { main: ja, sub: en };
  return { main: ja, sub: null };
}

/** A map's grid parameters: the view's grid, else Map.layout, else the defaults. */
export function gridOf(/** @type {any} */ tree) {
  let g = tree.grid;
  if (!g || !g.lane_width) {
    try { g = typeof tree.map.layout === "string" ? JSON.parse(tree.map.layout) : tree.map.layout; } catch (e) { g = null; }
  }
  return { ...DEFAULT_GRID, ...(g && g.lane_width ? g : {}) };
}

/* ---------------------------------------------------------- geometry */

const r1 = (/** @type {number} */ v) => Math.round(v * 10) / 10;

/** Rounded polygon through points (the territory outlines and the branches). */
export function roundPath(/** @type {number[][]} */ pts, /** @type {number} */ r, /** @type {boolean} */ closed) {
  const n = pts.length;
  let d = "";
  for (let i = 0; i < n; i++) {
    const V = pts[i];
    if (!closed && (i === 0 || i === n - 1)) { d += (i ? " L" : "M") + r1(V[0]) + " " + r1(V[1]); continue; }
    const P = pts[(i - 1 + n) % n], N = pts[(i + 1) % n];
    const l1 = Math.hypot(P[0] - V[0], P[1] - V[1]) || 1, l2 = Math.hypot(N[0] - V[0], N[1] - V[1]) || 1;
    const rr = Math.min(r, l1 / 2, l2 / 2);
    const A = [V[0] + (P[0] - V[0]) * rr / l1, V[1] + (P[1] - V[1]) * rr / l1];
    const C = [V[0] + (N[0] - V[0]) * rr / l2, V[1] + (N[1] - V[1]) * rr / l2];
    d += (d ? " L" : "M") + r1(A[0]) + " " + r1(A[1]) + " Q" + r1(V[0]) + " " + r1(V[1]) + " " + r1(C[0]) + " " + r1(C[1]);
  }
  return d + (closed ? " Z" : "");
}
function simplify(/** @type {number[][]} */ pts) {
  const out = [];
  for (const p of pts) {
    const q = out[out.length - 1];
    if (q && Math.abs(q[0] - p[0]) < 0.01 && Math.abs(q[1] - p[1]) < 0.01) continue;
    out.push(p);
  }
  let changed = true;
  while (changed && out.length > 3) {
    changed = false;
    for (let i = 0; i < out.length; i++) {
      const a = out[(i - 1 + out.length) % out.length], b = out[i], c = out[(i + 1) % out.length];
      if ((Math.abs(a[0] - b[0]) < 0.01 && Math.abs(b[0] - c[0]) < 0.01) || (Math.abs(a[1] - b[1]) < 0.01 && Math.abs(b[1] - c[1]) < 0.01)) {
        out.splice(i, 1); changed = true; break;
      }
    }
  }
  return out;
}
/** Outline of adjacent lane rectangles sharing one edge (top when hanging, bottom when standing). */
function histogram(/** @type {any[]} */ rects, /** @type {boolean} */ standing) {
  const pts = [];
  const n = rects.length;
  if (!standing) {
    const top = Math.min(...rects.map((r) => r.y0));
    pts.push([rects[0].x0, top]);
    for (const r of rects) { pts.push([r.x0, r.y1]); pts.push([r.x1, r.y1]); }
    pts.push([rects[n - 1].x1, top]);
    pts.reverse();
  } else {
    const bot = Math.max(...rects.map((r) => r.y1));
    pts.push([rects[0].x0, bot]);
    for (const r of rects) { pts.push([r.x0, r.y0]); pts.push([r.x1, r.y0]); }
    pts.push([rects[n - 1].x1, bot]);
  }
  return roundPath(simplify(pts), 14, true);
}
const rectPath = (/** @type {any} */ q) => roundPath([[q.x0, q.y0], [q.x1, q.y0], [q.x1, q.y1], [q.x0, q.y1]], 12, true);

/** A region's `shape` entries: numbers are regular lane heights, objects detached pieces. */
function shapeOf(/** @type {any} */ r) {
  let s = r.shape;
  if (typeof s === "string") { try { s = JSON.parse(s); } catch (e) { s = null; } }
  return Array.isArray(s) ? s : [];
}

/** A layout's regions as the extension baseline: region -> {lanes: regular lane count}. */
export function regionBase(/** @type {any[]} */ regions) {
  const out = new Map();
  for (const r of regions || []) out.set(r.region, { lanes: shapeOf(r).filter((e) => typeof e === "number").length });
  return out;
}

/**
 * Pixel geometry of one map.
 * @param {any} tree MapView {map, grid, placements, links, regions, items}
 * @param {Record<string, any>} items item id -> labels (MapView.items)
 * @param {{lang: string, base?: Map<string, any>|null}} o base: regionBase of the adopted edition
 */
export function geometry(tree, items, o) {
  const lang = o.lang || "ja";
  const grid = gridOf(tree);
  const U = PX.unit;
  const blocks = tree.map.arrangement === "blocks";
  const R = PX.row[/** @type {"ja"} */ (lang)] || 22;
  const B = Math.round(R * 0.72);
  const W = grid.lane_width * U, gap = grid.lane_gap * U, step = grid.indent_step * U;
  const pad = PX.pad, G = blocks ? 0 : PX.gutter;
  const pitch = W + gap;
  const NUM = 2 * U; // the circled sequence number (two units, as the server reserves)

  const byId = new Map();
  /** @type {Map<string, any[]>} */
  const kids = new Map();
  for (const p of tree.placements) {
    byId.set(p.item_id, p);
    if (!kids.has(p.parent)) kids.set(p.parent, []);
    kids.get(p.parent).push(p);
  }
  for (const k of kids.values()) k.sort((a, b) => a.ord - b.ord);
  const children = (/** @type {string} */ id) => kids.get(id) || [];
  const root = (kids.get("") || [])[0];

  // Regions: regular lanes anchored at the heading, then detached pieces.
  const regionLanes = new Map();
  for (const r of tree.regions || []) {
    const head = byId.get(r.region);
    if (!head || head.row == null) continue;
    const standing = !blocks && r.side === "top";
    // Extension areas: lanes beyond the hybrid plan's profile or beyond the adopted edition
    // (o.base), and every detached piece of an overflowing region.
    const base = o.base && o.base.get(r.region);
    const planned = !blocks && grid.plan && grid.plan[r.region] && grid.plan[r.region].shape ? grid.plan[r.region].shape.length : Infinity;
    const plan = Math.min(planned, base ? base.lanes : Infinity);
    const lanes = [], pieces = [];
    let i = 0;
    for (const e of shapeOf(r)) {
      if (typeof e === "number") {
        const col = !blocks && r.side === "left" ? head.col - i : head.col + i;
        lanes.push(standing ? { col, top: head.row - 1 - e, bot: head.row - 1, ext: !!r.overflow && i >= plan }
          : { col, top: head.row + 2, bot: head.row + 2 + e, ext: !!r.overflow && i >= plan });
        i++;
      } else if (e && typeof e === "object") pieces.push({ col: e.col, top: e.row, bot: e.row + e.rows, ext: !!r.overflow });
    }
    regionLanes.set(r.region, { r, head, standing, lanes, pieces });
  }

  // The hub's centre lanes are the regular lanes of the regions above and below it.
  let cmin = -1, cmax = 0;
  const centre = [...regionLanes.values()].filter((x) => x.r.side === "top" || x.r.side === "bottom").flatMap((x) => x.lanes.map((l) => l.col));
  if (!blocks && centre.length) { cmin = Math.min(...centre); cmax = Math.max(...centre); }
  const laneX = (/** @type {number} */ c) => c * pitch + gap / 2 + (c > cmax ? G : c < cmin ? -G : 0);
  const laneRight = (/** @type {number} */ c) => laneX(c) + W;
  const rowY = (/** @type {number} */ r) => r * R + B;

  /** @type {Map<string, any>} */
  const nodes = new Map();
  const seqNum = (/** @type {any} */ p) => {
    const par = byId.get(p.parent);
    return par && par.group === "sequence" && p.depth >= 2 ? p.ord + 1 : 0;
  };
  /** Label box of a node; max clips the label (and the English line) at that width. */
  const box = (/** @type {any} */ p, /** @type {number} */ max = Infinity) => {
    const d = Math.min(p.depth, 4), fs = FS[d];
    const lab = labels(items[p.item_id] || p, lang);
    const num = seqNum(p);
    const numW = num ? NUM : 0;
    const room = max - numW;
    const main = fit(lab.main, fs, WEIGHT[d], room);
    const sub = lab.sub ? fit(lab.sub, fs * 0.78, 400, room) : null;
    const w = Math.max(measure(main, fs, WEIGHT[d]), sub ? measure(sub, fs * 0.78) : 0) + numW;
    const h = fs * 1.2 + (sub ? fs * 0.78 * 1.2 : 0);
    const clipped = main !== lab.main || sub !== lab.sub;
    return { w, h, fs, weight: WEIGHT[d], main, sub, full: lab.main + (lab.sub ? " / " + lab.sub : ""), clipped, num, numW };
  };
  const put = (/** @type {any} */ p, /** @type {number} */ x, max = Infinity) => {
    const b = box(p, max);
    const n = { id: p.item_id, p, x, y: rowY(p.row), depth: p.depth, chip: p.depth <= 1 && !(blocks && p.depth === 0), ...b };
    nodes.set(p.item_id, n);
    return n;
  };

  // Root: the hub between the centre lanes (hybrid) or the masthead (blocks).
  if (root && root.row != null) {
    if (blocks) put(root, laneX(root.col) + 4);
    else { const b = box(root); put(root, (laneX(cmin) + laneRight(cmax)) / 2 - b.w / 2); }
  }
  // Region headings at the hub-side edge of their lanes (hybrid), top left (blocks).
  for (const reg of children(root ? root.item_id : "")) {
    if (reg.row == null) continue;
    const rl = regionLanes.get(reg.item_id);
    const b = box(reg);
    let x = laneX(reg.col) + 8;
    if (rl && !blocks && rl.lanes.length) {
      const cs = rl.lanes.map((/** @type {any} */ l) => l.col);
      if (rl.r.side === "left") x = laneRight(reg.col) - b.w;
      else if (rl.r.side === "right") x = laneX(reg.col);
      else x = (laneX(Math.min(...cs)) + laneRight(Math.max(...cs))) / 2 - b.w / 2;
    } else if (blocks) x = laneX(reg.col) + 6;
    put(reg, x);
  }

  // Everything below a region: the stored lane and indent; labels clipped at the lane edge.
  const pairs = [];
  const walk = (/** @type {any} */ p) => {
    const ks = children(p.item_id).filter((k) => k.row != null);
    const pair = p.group === "tradeoff" && ks.length === 2 && ks[0].row === ks[1].row && ks[0].col === ks[1].col;
    const axisX = pair ? laneX(ks[1].col) + (ks[1].indent - 1) * step : 0;
    ks.forEach((k, i) => {
      const x = laneX(k.col) + (k.indent || 0) * step;
      const max = (pair && i === 0 ? axisX - 10 : laneRight(k.col)) - x - 2;
      put(k, x, Math.max(step, max));
      walk(k);
    });
    if (pair) pairs.push({ id: p.item_id, axisX, row: ks[0].row, a: ks[0].item_id, b: ks[1].item_id });
  };
  for (const reg of children(root ? root.item_id : "")) walk(reg);

  // Region outlines: the rounded histogram of the regular lanes from the heading's row,
  // detached pieces as their own shapes, extension areas listed for the hatch.
  const regions = [];
  for (const [id, rl] of regionLanes) {
    const { r, head, standing, lanes, pieces } = rl;
    const inset = blocks ? gap / 2 - 4 : pad;
    const sorted = [...lanes].sort((a, b) => a.col - b.col);
    const edge = (head.row + 0.5) * R;
    const xs = (/** @type {any} */ l, /** @type {boolean} */ first, /** @type {boolean} */ last) =>
      [laneX(l.col) - (first ? inset : gap / 2), laneRight(l.col) + (last ? inset : gap / 2)];
    const rects = sorted.map((l, i) => {
      const [x0, x1] = xs(l, i === 0, i === sorted.length - 1);
      return standing ? { x0, x1, y0: l.top * R - pad, y1: edge, ext: l.ext } : { x0, x1, y0: edge, y1: l.bot * R + pad, ext: l.ext };
    });
    const parts = pieces.map((l) => { const [x0, x1] = xs(l, true, true); return { x0, x1, y0: l.top * R - pad, y1: l.bot * R + pad, ext: l.ext }; });
    if (!rects.length && !parts.length) continue;
    const all = [...rects, ...parts];
    const ext = all.filter((q) => q.ext).map((q) => ({ d: rectPath(q), x0: q.x0, y0: q.y0, x1: q.x1, y1: q.y1 }));
    regions.push({
      id, r, d: rects.length ? histogram(rects, standing) : "", pieces: parts.map(rectPath), ext,
      x0: Math.min(...all.map((q) => q.x0)), x1: Math.max(...all.map((q) => q.x1)),
      y0: Math.min(...all.map((q) => q.y0)), y1: Math.max(...all.map((q) => q.y1)),
    });
  }

  // Hub and branches (hybrid), masthead (blocks).
  let hub = null, mast = null;
  const branches = [];
  const rootN = root && nodes.get(root.item_id);
  const chipTop = (/** @type {any} */ n) => n.y - n.fs * 0.95 - n.fs * 0.25;
  const chipMid = (/** @type {any} */ n) => chipTop(n) + (n.h + n.fs * 0.5) / 2;
  if (rootN && !blocks) {
    const chipH = rootN.h + rootN.fs * 0.5;
    hub = { cx: rootN.x + rootN.w / 2, cy: chipTop(rootN) + chipH / 2, rx: rootN.w / 2 + rootN.fs * 0.55 + 30, ry: Math.max(R * 1.9, chipH / 2 + 16) };
    const inner = { left: laneX(cmin), right: laneRight(cmax) };
    for (const s of ["left", "right"]) {
      const list = regions.filter((g) => g.r.side === s).sort((a, b) => a.r.ord - b.r.ord);
      const dir = s === "left" ? -1 : 1, n = list.length;
      list.forEach((g, i) => {
        const head = nodes.get(g.id);
        if (!head) return;
        const off = n === 1 ? 0 : (i - (n - 1) / 2) * (24 / Math.max(1, n - 1));
        const ly = hub.cy + off;
        const ex = hub.cx + dir * hub.rx * Math.sqrt(Math.max(0, 1 - Math.pow(off / hub.ry, 2)));
        const outer = i > 0 && i < n - 1;
        const e = s === "left" ? inner.left : inner.right;
        const lane = e + dir * (pad + (outer ? 30 : 14));
        const ty = chipMid(head);
        const tx = s === "left" ? head.x + head.w + head.fs * 0.55 : head.x - head.fs * 0.55;
        branches.push({ id: g.id, d: roundPath(simplify([[ex, ly], [lane, ly], [lane, ty], [tx, ty]]), 16, false) });
      });
    }
    for (const g of regions.filter((x) => x.r.side === "top" || x.r.side === "bottom")) {
      const head = nodes.get(g.id);
      if (!head) continue;
      const top = chipTop(head), bot = top + head.h + head.fs * 0.5;
      const cx = head.x + head.w / 2;
      const y0 = g.r.side === "top" ? hub.cy - hub.ry : hub.cy + hub.ry;
      branches.push({ id: g.id, d: "M" + r1(cx) + " " + r1(y0) + " L" + r1(cx) + " " + r1(g.r.side === "top" ? bot : top) });
    }
  }

  // Bounds.
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  const bump = (/** @type {number} */ a, /** @type {number} */ b, /** @type {number} */ c, /** @type {number} */ d) => {
    x0 = Math.min(x0, a); y0 = Math.min(y0, b); x1 = Math.max(x1, c); y1 = Math.max(y1, d);
  };
  for (const g of regions) bump(g.x0, g.y0, g.x1, g.y1);
  for (const n of nodes.values()) bump(n.x - 14, n.y - n.fs - 10, n.x + n.w + (n.depth <= 1 ? 110 : 20), n.y - n.fs + n.h + 12);
  if (hub) bump(hub.cx - hub.rx, hub.cy - hub.ry, hub.cx + hub.rx, hub.cy + hub.ry);
  if (blocks && rootN) mast = { x0: Math.min(x0, laneX(0) - gap / 2 + 4), x1, y: rowY(rootN.p.row) + 12 };
  if (!isFinite(x0)) { x0 = 0; y0 = 0; x1 = 400; y1 = 300; }
  const M = 36;
  const bounds = { x: x0 - M, y: y0 - M, w: x1 - x0 + 2 * M, h: y1 - y0 + 2 * M };

  return { nodes, regions, hub, mast, branches, pairs, bounds, byId, children, root, R, B, W, U, step, laneX, laneRight, rowY, blocks, lang, grid };
}

/** The pixel box of a region (for zooming to it). */
export function regionBox(/** @type {any} */ g, /** @type {string} */ id) {
  const r = g.regions.find((/** @type {any} */ x) => x.id === id);
  return r ? { x: r.x0 - 20, y: r.y0 - 30, w: r.x1 - r.x0 + 40, h: r.y1 - r.y0 + 50 } : null;
}

/** The pixel box of a node's block: the topic and its subtree (for double-tap zoom). */
export function blockBox(/** @type {any} */ g, /** @type {string} */ id) {
  const p = g.byId.get(id);
  if (!p) return null;
  if (p.depth <= 1) return regionBox(g, id);
  const top = p.depth === 2 ? id : p.block;
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  const visit = (/** @type {string} */ k) => {
    const n = g.nodes.get(k);
    if (n) { x0 = Math.min(x0, n.x); y0 = Math.min(y0, n.y - n.fs); x1 = Math.max(x1, n.x + n.w); y1 = Math.max(y1, n.y + 6); }
    for (const c of g.children(k)) visit(c.item_id);
  };
  visit(top);
  if (!isFinite(x0)) return null;
  return { x: x0 - 30, y: y0 - 30, w: Math.max(x1 - x0, g.W) + 60, h: y1 - y0 + 60 };
}

/* ---------------------------------------------------------- glyphs */

/** Hollow arc across the edges near the parent (alternatives, "arc" notation). */
export function altArc(/** @type {number} */ px, /** @type {number} */ py, /** @type {{x: number, y: number}[]} */ pts, r = 11) {
  if (pts.length < 2) return "";
  const angs = pts.map((p) => Math.atan2(p.y - py, p.x - px)).sort((a, b) => a - b);
  let gapA = -1, at = 0;
  for (let i = 0; i < angs.length; i++) {
    const nx = i + 1 < angs.length ? angs[i + 1] : angs[0] + 2 * Math.PI;
    if (nx - angs[i] > gapA) { gapA = nx - angs[i]; at = i; }
  }
  const a0 = at + 1 < angs.length ? angs[at + 1] : angs[0];
  const a1 = angs[at];
  let span = a1 - a0;
  while (span < 0) span += 2 * Math.PI;
  return "M" + r1(px + r * Math.cos(a0)) + " " + r1(py + r * Math.sin(a0)) + " A" + r + " " + r + " 0 " + (span > Math.PI ? 1 : 0) +
    " 1 " + r1(px + r * Math.cos(a1)) + " " + r1(py + r * Math.sin(a1));
}

/** Thin chevron arrow (sequence). */
export function arrow(/** @type {number} */ x1, /** @type {number} */ y1, /** @type {number} */ x2, /** @type {number} */ y2) {
  const a = Math.atan2(y2 - y1, x2 - x1), k = 4.5;
  return "M" + r1(x1) + " " + r1(y1) + " L" + r1(x2) + " " + r1(y2) + " M" + r1(x2 - k * Math.cos(a - 0.5)) + " " + r1(y2 - k * Math.sin(a - 0.5)) +
    " L" + r1(x2) + " " + r1(y2) + " L" + r1(x2 - k * Math.cos(a + 0.5)) + " " + r1(y2 - k * Math.sin(a + 0.5));
}

/** Curly brace on the vertical span y1..y2 at x, tip toward dir (parts). */
export function brace(/** @type {number} */ x, /** @type {number} */ y1, /** @type {number} */ y2, dir = -1, depth = 7) {
  const a = y1, b = y2, c = x, m = (a + b) / 2, q = depth * dir, e = Math.min(depth, Math.abs(b - a) / 4);
  const P = (/** @type {number} */ s, /** @type {number} */ t) => r1(t) + " " + r1(s);
  return "M" + P(a, c) + " Q" + P(a, c + q / 2) + " " + P(a + e, c + q / 2) + " L" + P(m - e, c + q / 2) + " Q" + P(m, c + q / 2) + " " +
    P(m, c + q) + " Q" + P(m, c + q / 2) + " " + P(m + e, c + q / 2) + " L" + P(b - e, c + q / 2) + " Q" + P(b, c + q / 2) + " " + P(b, c);
}

/** Dashed cross-link curve with its arrow head and the phrase's anchor. */
export function crossLink(/** @type {number} */ x1, /** @type {number} */ y1, /** @type {number} */ x2, /** @type {number} */ y2, bend = 0.16) {
  const mx = (x1 + x2) / 2, my = (y1 + y2) / 2, dx = x2 - x1, dy = y2 - y1;
  const cx = mx - dy * bend, cy = my + dx * bend;
  const d = "M" + r1(x1) + " " + r1(y1) + " Q" + r1(cx) + " " + r1(cy) + " " + r1(x2) + " " + r1(y2);
  const a = Math.atan2(y2 - cy, x2 - cx), k = 5;
  const head = "M" + r1(x2) + " " + r1(y2) + " L" + r1(x2 - k * Math.cos(a - 0.45)) + " " + r1(y2 - k * Math.sin(a - 0.45)) +
    " L" + r1(x2 - k * Math.cos(a + 0.45)) + " " + r1(y2 - k * Math.sin(a + 0.45)) + "Z";
  return { d, head, lx: 0.25 * x1 + 0.5 * cx + 0.25 * x2, ly: 0.25 * y1 + 0.5 * cy + 0.25 * y2 - 4 };
}

/** End points of a cross-link between two nodes (beside the labels, else above or below). */
export function linkEnds(/** @type {any} */ a, /** @type {any} */ b) {
  let x1, y1 = a.y - 4, x2, y2 = b.y - 4;
  if (b.x > a.x + a.w + 10) { x1 = a.x + a.w + 3; x2 = b.x - 3; }
  else if (b.x + b.w + 10 < a.x) { x1 = a.x - 3; x2 = b.x + b.w + 3; }
  else { x1 = a.x + a.w / 2; x2 = b.x + b.w / 2; y1 = b.y > a.y ? a.y + 6 : a.y - 16; y2 = b.y > a.y ? b.y - 16 : b.y + 6; }
  return [x1, y1, x2, y2];
}
