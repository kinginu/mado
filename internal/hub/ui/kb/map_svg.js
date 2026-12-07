// The map sheet as SVG (DESIGN §33.15): region shapes with their extension hatch, hub or
// masthead, branches, the outline-free nodes, relation glyphs, cross-links, tallies,
// growth marks and a proposal's preview. Positions come from map_geom.js.
import { html } from "../lib.js";
import { t } from "../i18n.js";
import { hueClass, nodeStrength } from "./colors.js";
import { UNDERLINE, altArc, arrow, brace, crossLink, linkEnds, measure } from "./map_geom.js";

const r1 = (/** @type {number} */ v) => Math.round(v * 10) / 10;

/**
 * @typedef {object} SheetProps
 * @property {any} g geometry
 * @property {Record<string, number>} hues region -> hue
 * @property {Map<string, any>} states item -> MapView node {has_page, unread, level, status}
 * @property {Record<string, any>} tallies region -> Tally (subject maps)
 * @property {boolean} [project] colour by status instead of understanding
 * @property {Map<string, {hue: number|null, diff: boolean, maps: string[]}>} shared
 * @property {string} sel selected item ("" none)
 * @property {string} alt "dividers" | "arc"
 * @property {Set<string>} newIds
 * @property {Map<string, {x: number, y: number}>|null} ghosts old pixel spots of moved nodes
 * @property {Set<string>} hits search matches
 * @property {any} [proposal] {g, added: Set, moved: Map id -> {x, y}} preview overlay
 * @property {string} dropTarget item the dragged node would go under
 * @property {string} linkOn cross-link shown with its phrase ("from>to")
 * @property {string} idp prefix for ids inside the SVG (two sheets on one page)
 */

/** Region tallies of a project map from the node statuses. */
export function projectTallies(/** @type {any} */ g, /** @type {Map<string, any>} */ states) {
  /** @type {Record<string, any>} */
  const out = {};
  for (const [id, p] of g.byId) {
    if (p.depth < 2) continue;
    const t = out[p.region] || (out[p.region] = { total: 0, known: 0, vague: 0, other: 0, refuted: 0 });
    const s = nodeStrength(states.get(id), true);
    t.total++;
    if (s.refuted) t.refuted++;
    else t[s.u]++;
  }
  return out;
}

/** @param {SheetProps} o */
export function sheetParts(o) {
  const { g } = o;
  const regionHue = (/** @type {string} */ id) => {
    const p = g.byId.get(id);
    if (!p) return null;
    return o.hues[p.depth === 1 ? p.item_id : p.region] ?? null;
  };
  const nodeCls = (/** @type {any} */ n) => "kb-c " + hueClass(n.depth === 0 ? null : regionHue(n.id));
  const hatch = "kbm-hatch-" + o.idp;

  const regions = [];
  const warn = [];
  for (const r of g.regions) {
    const cls = "kbm-region kb-c " + hueClass(o.hues[r.id]);
    if (r.d) regions.push(html`<path key=${"r" + r.id} class=${cls} data-d="1" d=${r.d} />`);
    r.pieces.forEach((/** @type {string} */ d, /** @type {number} */ i) => regions.push(html`<path key=${"p" + r.id + i} class=${cls + " piece"} data-d="1" d=${d} />`));
    r.ext.forEach((/** @type {any} */ e, /** @type {number} */ i) => regions.push(html`<path key=${"h" + r.id + i} class="kbm-ext" fill=${"url(#" + hatch + ")"} d=${e.d} />`));
    if (r.r.overflow) {
      if (r.d) warn.push(html`<path key=${"w" + r.id} class="kbm-warn-line" d=${r.d} />`);
      r.pieces.forEach((/** @type {string} */ d, /** @type {number} */ i) => warn.push(html`<path key=${"wp" + r.id + i} class="kbm-warn-line" d=${d} />`));
    }
  }
  const defs = html`<defs><pattern id=${hatch} width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
    <line class="kbm-hatch-line" x1="0" y1="0" x2="0" y2="7" /></pattern></defs>`;

  const hub = g.hub && html`<ellipse class="kbm-hub" cx=${r1(g.hub.cx)} cy=${r1(g.hub.cy)} rx=${r1(g.hub.rx)} ry=${r1(g.hub.ry)} />`;
  const mast = g.mast && html`<g class="kbm-mast"><line x1=${r1(g.mast.x0)} x2=${r1(g.mast.x1)} y1=${r1(g.mast.y)} y2=${r1(g.mast.y)} />
    <line class="thin" x1=${r1(g.mast.x0)} x2=${r1(g.mast.x1)} y1=${r1(g.mast.y + 4)} y2=${r1(g.mast.y + 4)} /></g>`;
  const branches = g.branches.map((/** @type {any} */ b) => html`<path key=${"b" + b.id} class=${"kbm-branch kb-c " + hueClass(o.hues[b.id])} data-d="1" d=${b.d} />`);

  // Group glyphs, coloured by the parent.
  const glyphs = [];
  const pairOf = new Map(g.pairs.map((/** @type {any} */ p) => [p.id, p]));
  for (const n of g.nodes.values()) {
    const ks = g.children(n.id).map((/** @type {any} */ k) => g.nodes.get(k.item_id)).filter(Boolean);
    if (!ks.length || n.depth < 1) continue;
    const grp = n.p.group || "plain";
    const parts = glyphFor(g, n, ks, grp, o.alt, pairOf.get(n.id));
    if (parts) glyphs.push(html`<g key=${"g" + n.id} class=${"kbm-glyphs " + nodeCls(n)} data-d=${Math.min(n.depth, 4)}>${parts}</g>`);
  }

  const nodes = [];
  for (const n of g.nodes.values()) nodes.push(nodeEl(o, n, nodeCls(n), o.states.get(n.id)));

  // Tallies and overflow badges beside the region headings.
  const labels = [];
  const tallies = o.project ? projectTallies(g, o.states) : o.tallies;
  for (const r of g.regions) {
    const head = g.nodes.get(r.id);
    if (!head) continue;
    const left = r.r.side === "left";
    const x = left ? head.x - head.fs * 0.55 - 8 : head.x + head.w + head.fs * 0.55 + 8;
    const y = head.y - head.fs * 0.35;
    labels.push(tally(r.id, tallies[r.id], x, y, left, hueClass(o.hues[r.id]), r.r.overflow, r.r, !!o.project));
  }

  const links = (/** @type {any[]} */ (o.links || [])).map((l) => {
    const a = g.nodes.get(l.from), b = g.nodes.get(l.to);
    if (!a || !b) return null;
    const [x1, y1, x2, y2] = linkEnds(a, b);
    const c = crossLink(x1, y1, x2, y2, 0.16);
    const key = l.from + ">" + l.to;
    const on = o.linkOn === key || o.sel === l.from || o.sel === l.to;
    const phrase = g.lang === "en" ? l.en || l.ja : g.lang === "both" && l.en ? l.ja + " / " + l.en : l.ja;
    return html`<g key=${"x" + key} class=${"kbm-xlink" + (on ? " on" : "")} data-link=${key}>
      <path class="hit" d=${c.d} /><path d=${c.d} /><path class="head" d=${c.head} />
      <text class="kbm-halo" x=${r1(c.lx)} y=${r1(c.ly)} text-anchor="middle">${phrase}</text></g>`;
  });

  const marks = [];
  if (o.ghosts) {
    for (const [id, old] of o.ghosts) {
      const n = g.nodes.get(id);
      if (!n) continue;
      marks.push(html`<g key=${"m" + id} class="kbm-ghost"><line x1=${r1(old.x - 10)} y1=${r1(old.y - 4.5)} x2=${r1(n.x - 10)} y2=${r1(n.y - 4.5)} />
        <circle cx=${r1(old.x - 10)} cy=${r1(old.y - 4.5)} r="4" /></g>`);
    }
  }
  for (const id of o.newIds) {
    const n = g.nodes.get(id);
    if (!n) continue;
    marks.push(html`<g key=${"n" + id} class="kbm-new"><circle class="ring" cx=${r1(n.x - 10)} cy=${r1(n.y - n.fs * 0.35)} r="6" />
      <circle class="dot" cx=${r1(n.x - 10)} cy=${r1(n.y - n.fs * 0.35)} r="3" /></g>`);
  }
  if (o.proposal) marks.push(...proposalMarks(g, o.proposal));
  // The selected node's full label when the lane edge clipped it.
  const sn = o.sel && g.nodes.get(o.sel);
  if (sn && sn.clipped) {
    const w = measure(sn.full, sn.fs, sn.weight) + sn.numW;
    marks.push(html`<g key="full" class=${"kbm-fullabel " + nodeCls(sn)} data-d=${Math.min(sn.depth, 4)} data-u="known">
      <rect x=${r1(sn.x + sn.numW - 4)} y=${r1(sn.y - sn.fs * 1.05)} width=${r1(w - sn.numW + 8)} height=${r1(sn.fs * 1.45)} rx="4" />
      <text class="kbm-t" x=${r1(sn.x + sn.numW)} y=${r1(sn.y)} font-size=${sn.fs} font-weight="700">${sn.full}</text></g>`);
  }
  return { defs, regions, warn, hub, mast, branches, glyphs, nodes, labels, links, marks };
}

/** Added nodes in a distinct style at their proposed spots; moving nodes with a ghost there. */
function proposalMarks(/** @type {any} */ g, /** @type {any} */ pr) {
  const out = [];
  for (const id of pr.added) {
    const n = pr.g.nodes.get(id);
    if (!n) continue;
    out.push(html`<g key=${"pa" + id} class="kbm-proposed"><rect x=${r1(n.x - 4)} y=${r1(n.y - n.fs - 2)} width=${r1(n.w + 8)} height=${r1(n.fs + 8)} rx="5" />
      <text x=${r1(n.x + n.numW)} y=${r1(n.y)} font-size=${n.fs}>${n.main}</text></g>`);
  }
  for (const [id, to] of pr.moved) {
    const n = g.nodes.get(id);
    if (!n) continue;
    out.push(html`<g key=${"pm" + id} class="kbm-proposed move"><line x1=${r1(n.x - 6)} y1=${r1(n.y - 4.5)} x2=${r1(to.x - 6)} y2=${r1(to.y - 4.5)} />
      <rect x=${r1(to.x - 3)} y=${r1(to.y - n.fs - 1)} width=${r1(n.w + 6)} height=${r1(n.fs + 6)} rx="4" /></g>`);
  }
  return out;
}

function nodeEl(/** @type {SheetProps} */ o, /** @type {any} */ n, /** @type {string} */ cls, /** @type {any} */ st) {
  const d = Math.min(n.depth, 4);
  const top = n.y - n.fs * 0.95;
  const textState = !st ? "read" : !st.has_page ? "nopage" : st.unread ? "unread" : "read";
  const ns = nodeStrength(st, !!o.project);
  const u = n.depth === 0 || (o.project && n.depth === 1) ? "known" : ns.u; // project regions are containers, not claims
  const extra = (o.sel === n.id ? " sel" : "") + (o.hits.has(n.id) ? " hit" : "") + (o.dropTarget === n.id ? " drop" : "") + (n.chip ? " chip" : "") +
    (o.project && ns.refuted && n.depth >= 1 ? " refuted" : "");
  const x0 = n.x;
  let shape;
  if (n.chip) {
    const px = n.fs * 0.55, py = n.fs * 0.25;
    shape = html`<rect class="kbm-chip" x=${r1(x0 - px)} y=${r1(top - py)} width=${r1(n.w + 2 * px)} height=${r1(n.h + 2 * py)} rx=${r1(Math.min(n.h / 2 + py, 12))} />`;
  } else {
    const w = UNDERLINE[d];
    const uy = top + n.h + 2 + w / 2;
    shape = html`<line class="kbm-ul" x1=${r1(x0)} y1=${r1(uy)} x2=${r1(x0 + n.w)} y2=${r1(uy)} stroke-width=${w} />`;
  }
  const tx = x0 + n.numW;
  const sh = o.shared.get(n.id);
  const hitPad = 6;
  const cy = n.y - n.fs * 0.35;
  const step = o.project && n.num ? (st && st.status) || "todo" : "";
  return html`<g key=${n.id} class=${"kbm-node " + cls + extra} data-d=${d} data-u=${u} data-text=${textState} data-id=${n.id}>
    <title>${n.full}</title>
    <rect class="kbm-hit" x=${r1(x0 - hitPad)} y=${r1(top - hitPad)} width=${r1(n.w + 2 * hitPad)} height=${r1(n.h + 2 * hitPad + 3)} />
    ${o.sel === n.id && html`<rect class="kbm-halo-sel" x=${r1(x0 - 5)} y=${r1(top - 5)} width=${r1(n.w + 10)} height=${r1(n.h + 12)} rx="7" />`}
    ${shape}
    ${n.num ? html`<circle class=${"kbm-num-bg" + (step === "done" ? " done" : "")} cx=${r1(x0 + 6)} cy=${r1(cy)} r="6" />
      ${step === "doing" && html`<path class="kbm-num-half" d=${"M" + r1(x0 + 6) + " " + r1(cy - 6) + " A6 6 0 0 1 " + r1(x0 + 6) + " " + r1(cy + 6) + " Z"} />`}
      <text class="kbm-num" x=${r1(x0 + 6)} y=${r1(cy + 3)} text-anchor="middle" font-size="8.7">${step === "done" ? "✓" : n.num}</text>` : null}
    <text class="kbm-t" x=${r1(tx)} y=${r1(n.y)} font-size=${n.fs} font-weight=${n.weight}>${n.main}</text>
    ${n.sub && html`<text class="kbm-t sub" x=${r1(tx)} y=${r1(n.y + n.fs * 0.78 * 1.2)} font-size=${r1(n.fs * 0.78)}>${n.sub}</text>`}
    ${o.project && ns.refuted && n.depth >= 1 && html`<path class="kbm-refuted" d=${"M" + r1(x0 + n.w + 4) + " " + r1(cy - 3) + " l6 6 m0 -6 l-6 6"} />`}
    ${textState === "unread" && n.depth >= 1 && html`<circle class="kbm-unread" cx=${r1(x0 + n.w + (sh ? 13 : 5.5) + (n.chip ? n.fs * 0.55 : 0))} cy=${r1(n.y - n.fs * 0.3)} r="2.4" />`}
    ${sh && html`<g class=${"kbm-multi" + (sh.diff ? " diff kb-c " + hueClass(sh.hue) : "")} data-d="1" data-u="known">
      <rect x=${r1(x0 + n.w + 4.5 + (n.chip ? n.fs * 0.55 : 0))} y=${r1(top + 0.5)} width="4.2" height="4.2" rx="0.8" />
      <rect x=${r1(x0 + n.w + 2.5 + (n.chip ? n.fs * 0.55 : 0))} y=${r1(top + 2.5)} width="4.2" height="4.2" rx="0.8" /></g>`}
  </g>`;
}

function glyphFor(/** @type {any} */ g, /** @type {any} */ n, /** @type {any[]} */ ks, /** @type {string} */ grp, /** @type {string} */ alt, /** @type {any} */ pair) {
  const ulw = UNDERLINE[Math.min(n.depth, 4)];
  const underY = n.y - n.fs * 0.95 + n.h + 2 + ulw;
  const out = [];
  if (pair) {
    // The ⇄ on the pair's row at the axis; axis and shared trait on the parent's row.
    const l = g.nodes.get(pair.a);
    const lang = g.lang;
    const axis = lang === "en" ? n.p.axis_en || n.p.axis_ja : n.p.axis_ja || n.p.axis_en;
    const trait = lang === "en" ? n.p.trait_en || n.p.trait_ja : n.p.trait_ja || n.p.trait_en;
    out.push(html`<text key="sw" class="kbm-swap" x=${r1(pair.axisX)} y=${r1(l.y - 1)} text-anchor="middle">⇄</text>`);
    const rowTop = n.y - g.B;
    const lines = [trait && { t: trait, it: true }, axis && { t: axis, it: false }].filter(Boolean);
    const fs = lines.length > 1 ? 8 : 9.5;
    const wmax = Math.max(...lines.map((/** @type {any} */ x) => measure(x.t, fs)), 0);
    const cx = Math.min(Math.max(pair.axisX, n.x + n.w + 10 + wmax / 2), g.laneRight(n.p.col) - wmax / 2);
    lines.forEach((/** @type {any} */ x, /** @type {number} */ i) => {
      const y = lines.length > 1 ? rowTop + g.R * (i ? 0.86 : 0.44) : n.y - 1;
      out.push(html`<text key=${"ax" + i} class=${"kbm-gtext kbm-halo" + (x.it ? " it" : "")} x=${r1(cx)} y=${r1(y)} font-size=${fs} text-anchor="middle">${x.t}</text>`);
    });
    return out;
  }
  if (grp === "alternatives") {
    if (alt === "arc") {
      const pts = ks.map((k) => ({ x: k.x - 4, y: k.y - 4.5 }));
      const O = { x: n.x + 7, y: (pts[0].y + pts[pts.length - 1].y) / 2 };
      out.push(html`<path key="st" class="kbm-edge" d=${"M" + r1(O.x) + " " + r1(underY + 1) + " L" + r1(O.x) + " " + r1(O.y)} />`);
      pts.forEach((q, i) => out.push(html`<path key=${"e" + i} class="kbm-edge" d=${"M" + r1(O.x) + " " + r1(O.y) + " L" + r1(q.x) + " " + r1(q.y)} />`));
      out.push(html`<path key="arc" class="kbm-glyph alt" d=${altArc(O.x, O.y, pts, 11)} />`);
    } else {
      // dividers: a guide down the left of the alternatives and a "/" between each pair
      const gx = ks[0].x - 7;
      out.push(html`<path key="gd" class="kbm-guide" d=${"M" + r1(n.x + 5) + " " + r1(underY + 1) + " V" + r1(ks[0].y - 4) + " H" + r1(gx) + " V" + r1(ks[ks.length - 1].y - 4)} />`);
      for (let i = 1; i < ks.length; i++) {
        const my = (ks[i - 1].y + ks[i].y) / 2 - 5, h = 10;
        out.push(html`<path key=${"dv" + i} class="kbm-glyph alt div" d=${"M" + r1(gx - h * 0.32) + " " + r1(my + h / 2) + " L" + r1(gx + h * 0.32) + " " + r1(my - h / 2)} />`);
      }
    }
  } else if (grp === "sequence") {
    for (let i = 1; i < ks.length; i++) {
      const a = ks[i - 1], b = ks[i];
      const y1 = a.y - a.fs * 0.35 + 7.5, y2 = b.y - b.fs * 0.35 - 7.5;
      if (y2 - y1 > 3 && a.x === b.x) out.push(html`<path key=${"s" + i} class="kbm-glyph seq" d=${arrow(b.x + 6, y1, b.x + 6, y2)} />`);
    }
  } else if (grp === "parts") {
    const first = ks[0], last = ks[ks.length - 1];
    if (first.x === last.x) out.push(html`<path key="br" class="kbm-glyph parts" d=${brace(first.x - 7, first.y - first.fs * 0.95, last.y - last.fs * 0.95 + last.h, -1, 7)} />`);
  } else if (g.blocks && n.depth >= 2) {
    const gx = n.x + 5, top = n.y + 7;
    let d = "M" + r1(gx) + " " + r1(top) + " V" + r1(ks[ks.length - 1].y - 4);
    for (const k of ks) d += " M" + r1(gx) + " " + r1(k.y - 4) + " H" + r1(k.x - 3);
    out.push(html`<path key="pg" class="kbm-guide" d=${d} />`);
  }
  return out.length ? out : null;
}

/** A region's tally: a tiny bar of the three strengths and the counts, plus overflow. */
function tally(/** @type {string} */ id, /** @type {any} */ c, /** @type {number} */ x, /** @type {number} */ y, /** @type {boolean} */ left,
  /** @type {string} */ hc, /** @type {boolean} */ overflow, /** @type {any} */ r, /** @type {boolean} */ project) {
  const BW = 46, BH = 5;
  const parts = [];
  let txt = "";
  if (c && c.total) {
    const k = c.known / c.total * BW, v = c.vague / c.total * BW;
    const bx = left ? x - BW : x;
    parts.push(html`<g key="bar" class=${"kbm-tbar kb-c " + hc} data-d="1">
      <rect class="bg" x=${r1(bx)} y=${r1(y - 2)} width=${BW} height=${BH} rx="1.5" />
      <rect data-u="known" x=${r1(bx)} y=${r1(y - 2)} width=${r1(k)} height=${BH} />
      <rect data-u="vague" x=${r1(bx + k)} y=${r1(y - 2)} width=${r1(v)} height=${BH} /></g>`);
    txt = project ? t("map.tally.project", { done: c.known, doing: c.vague, other: c.other, refuted: c.refuted ? t("map.dot") + t("map.tally.refuted", { n: c.refuted }) : "" })
      : t("map.tally.subject", { known: c.known, vague: c.vague, other: c.other }) + (c.unread ? t("map.space") + t("map.tally.unread", { n: c.unread }) : "");
  }
  const tx = left ? x - BW - 5 : x + BW + 5;
  parts.push(html`<text key="t" class="kbm-tally" x=${r1(tx)} y=${r1(y + 3.5)} text-anchor=${left ? "end" : "start"}>${txt}</text>`);
  if (overflow) {
    const bw = 30, tw = measure(txt, 10.5);
    const bx = left ? tx - tw - 6 - bw : tx + tw + 6;
    parts.push(html`<g key="ov" class="kbm-badge"><title>${t("map.tally.overflow_title", { used: r.used_rows, reserved: r.reserved_rows })}</title>
      <rect x=${r1(bx)} y=${r1(y - 6)} width=${bw} height="14" rx="7" /><text x=${r1(bx + bw / 2)} y=${r1(y + 4.5)} text-anchor="middle">${t("map.tally.over")}</text></g>`);
  }
  return html`<g key=${"t" + id} class="kbm-region-label">${parts}</g>`;
}

/**
 * The whole sheet content inside one <g>; the caller owns the <svg> and the pan/zoom.
 * @param {SheetProps & {links: any[]}} o
 */
export function Sheet(o) {
  const s = sheetParts(o);
  return html`<g class="kbm-sheet">${s.defs}
    <g class="kbm-l-regions">${s.regions}</g>${s.warn}${s.hub}${s.mast}
    <g class="kbm-l-branches">${s.branches}</g>
    <g class="kbm-l-glyphs">${s.glyphs}</g>
    <g class="kbm-l-nodes">${s.nodes}</g>
    <g class="kbm-l-labels">${s.labels}</g>
    <g class="kbm-l-links">${s.links}</g>
    <g class="kbm-l-marks">${s.marks}</g>
  </g>`;
}
