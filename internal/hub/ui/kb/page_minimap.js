// A small picture of a map from its view (GET /api/kb/maps/{id}): placements on the grid
// (row, lane, indent steps), region lanes from `shape` with detached pieces, the stored
// hues, the page's item ringed and its other items dotted (DESIGN §33.6, §33.17).
import { html } from "../lib.js";
import { hueClass, itemLabel, contextLabel } from "./page_util.js";
import { mapHref } from "./pages_api.js";
import { t } from "../i18n.js";

// Pixels per width unit and per row, as the layouter's own metrics count them.
const UNIT = 7, ROW = 22;

/** Grid to pixels for one map view: {x(col, indent), y(row), w(item, indent), lane, pitch}. */
export function gridPx(/** @type {any} */ view) {
  const g = view.grid || {};
  const laneW = (g.lane_width || 32) * UNIT, gap = (g.lane_gap || 4) * UNIT, step = (g.indent_step || 2) * UNIT;
  const pitch = laneW + gap;
  const widths = g.widths || {};
  return {
    pitch, lane: laneW,
    x: (/** @type {number} */ col, /** @type {number} */ indent) => col * pitch + (indent || 0) * step,
    y: (/** @type {number} */ row) => row * ROW,
    w: (/** @type {string} */ id, /** @type {number} */ indent) => Math.max(2 * UNIT, Math.min(laneW - (indent || 0) * step, (widths[id] || 8) * UNIT)),
  };
}

/** A region's lanes and detached pieces as rectangles in grid terms {col, row, rows}. */
export function regionPieces(/** @type {any} */ r, /** @type {any} */ head) {
  let shape = r.shape;
  if (typeof shape === "string") { try { shape = JSON.parse(shape); } catch (e) { shape = null; } }
  if (!Array.isArray(shape) || !shape.length || !head) return [{ col: r.col, row: r.row, rows: r.rows, cols: r.cols }];
  const out = [];
  let i = 0;
  for (const s of shape) {
    if (typeof s === "number") {
      if (s > 0) {
        const col = r.side === "left" ? head.col - i : head.col + i;
        const row = r.side === "top" ? head.row - 1 - s : head.row + 2;
        out.push({ col, row, rows: s, cols: 1 });
      }
      i++;
    } else if (s && typeof s === "object") out.push({ col: s.col, row: s.row, rows: s.rows, cols: 1, detached: true });
  }
  return out;
}

/**
 * @param {{view: any, ctx: any, item: string, others: string[], items: Map<string, any>}} p
 *   view: the map view; ctx: the item's ItemContext on this map (breadcrumb, group, index)
 */
export function MiniMap({ view, ctx, item, others, items }) {
  const px = gridPx(view);
  const hues = (view.map && view.map.hues) || {};
  const label = (/** @type {string} */ id) => ((view.items || {})[id] || {}).ja || itemLabel(items, id);
  const placed = (view.placements || []).filter((/** @type {any} */ p) => p.row != null && p.col != null);
  if (!placed.length) return html`<div class="pg-mini-empty muted">${t("kb.mini.empty")}</div>`;
  const by = new Map(placed.map((/** @type {any} */ p) => [p.item_id, p]));
  /** @type {Record<string, {x: number, y: number, w: number, h: number, depth: number, region: string, parent: string}>} */
  const box = {};
  for (const p of placed) {
    box[p.item_id] = { x: px.x(p.col, p.indent), y: px.y(p.row) + 3, w: px.w(p.item_id, p.indent), h: ROW - 6, depth: p.depth, region: p.region || p.item_id, parent: p.parent };
  }
  const rects = [];
  for (const r of view.regions || []) {
    const head = by.get(r.region);
    for (const pc of regionPieces(r, head)) rects.push({ region: r.region, x: pc.col * px.pitch - 4, y: px.y(pc.row) - 4, w: pc.cols * px.pitch - 2 * UNIT, h: pc.rows * ROW + 8, detached: !!pc.detached });
  }
  let x0 = Infinity, y0 = Infinity, x1 = -Infinity, y1 = -Infinity;
  for (const b of [...Object.values(box), ...rects]) { x0 = Math.min(x0, b.x); y0 = Math.min(y0, b.y); x1 = Math.max(x1, b.x + b.w); y1 = Math.max(y1, b.y + b.h); }
  const pad = ROW * 2;
  const vb = [x0 - pad, y0 - pad, x1 - x0 + 2 * pad, y1 - y0 + 2 * pad];
  const u = Math.max(vb[2], vb[3]) / 100;
  const hue = (/** @type {string} */ id) => hueClass(hues[(box[id] || {}).region]);
  const edges = [];
  for (const id of Object.keys(box)) {
    const b = box[id], p = box[b.parent];
    if (!p || b.depth < 2) continue;
    edges.push(html`<path class=${"mm-edge " + hue(id)} d=${`M${p.x + UNIT} ${p.y + p.h} V${b.y + b.h / 2} H${b.x}`} />`);
  }
  const centre = (/** @type {string} */ id) => ({ x: box[id].x + Math.min(box[id].w, 6 * UNIT) / 2, y: box[id].y + box[id].h / 2 });
  const dots = others.filter((id) => id !== item && box[id]).map((id) => { const c = centre(id); return html`<circle class="pg-mini-dot" cx=${c.x} cy=${c.y} r=${u * 0.7} />`; });
  const ring = box[item] ? (() => { const c = centre(item); return html`<circle class="pg-mini-ring" cx=${c.x} cy=${c.y} r=${u * 4} stroke-width=${u * 0.75} />`; })() : null;
  const crumbs = ctx ? (ctx.breadcrumb || []).slice(1).map((/** @type {any} */ c) => c.ja || c.id).concat([label(item)]) : [label(item)];
  const title = (view.map && (view.map.title_ja || view.map.id)) || "";
  return html`<div class="pg-mini-map">
    <div class="pg-mini-name">${title}</div>
    <a class="pg-mini" href=${mapHref(view.map.id, item)} title=${t("kb.mini.open")}>
      <svg viewBox=${vb.join(" ")} role="img" aria-label=${t("kb.mini.pos", { map: title })}>
        ${rects.map((r) => html`<rect class=${"mm-region " + (r.detached ? "mm-detached " : "") + hueClass(hues[r.region])} x=${r.x} y=${r.y} width=${r.w} height=${r.h} rx=${UNIT} />`)}
        ${edges}
        ${Object.keys(box).map((id) => { const b = box[id]; return html`<rect class=${"mm-node mm-d" + Math.min(3, b.depth) + " " + hue(id)} x=${b.x} y=${b.y} width=${b.w} height=${b.h} rx=${b.h / 2} />`; })}
        ${dots}${ring}
      </svg>
    </a>
    <div class="pg-mini-cap">${crumbs.join(" › ")}${ctx ? t("kb.paren", { x: contextLabel(ctx) }) : ""}</div>
  </div>`;
}
