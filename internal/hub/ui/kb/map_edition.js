// A proposed edition beside the current layout (DESIGN §33.6, §33.15, §33.17): side by side
// on landscape screens, stacked on portrait ones, with ghost lines for moved nodes and the
// server's measured cost stated in plain words before adoption; adopt or discard.
import { html, useEffect, useMemo, useRef, useState } from "../lib.js";
import { toast } from "../components/toast.js";
import { decideEdition } from "./maps_api.js";
import { geometry } from "./map_geom.js";
import { Sheet } from "./map_svg.js";
import { panZoom } from "./map_panzoom.js";
import { ARR_JA } from "./map_edit.js";

const EMPTY = new Set();
const NONE = new Map();
const KIND_JA = { conservative: "控えめに整理", "grow-only": "広げるだけ", "": "" };

/** Places a layout's positions and regions on a tree (the drawable form of a snapshot). */
export function withLayout(/** @type {any} */ tree, /** @type {any} */ layout, /** @type {any} */ extra = {}) {
  const at = new Map((layout.positions || []).map((/** @type {any} */ x) => [x.item_id, x]));
  return {
    ...tree, ...extra,
    placements: tree.placements.map((/** @type {any} */ x) => ({ ...x, ...(at.get(x.item_id) || { row: null }) })),
    regions: layout.regions || tree.regions,
  };
}

/** @param {{tree: any, items: any, states?: any, edition: any, lang: string, alt: string, hues: any, phone: boolean, project?: boolean, onClose: () => void, onDecided: (d: string) => void}} p */
export function EditionCompare(p) {
  const svgRef = useRef(/** @type {SVGSVGElement|null} */ (null));
  const gRef = useRef(/** @type {SVGGElement|null} */ (null));
  const [busy, setBusy] = useState(false);
  const e = p.edition;
  const tall = innerHeight > innerWidth;
  const other = e.arrangement !== p.tree.map.arrangement;

  const { a, b, ghosts, off, box } = useMemo(() => {
    const cur = e.current ? withLayout(p.tree, e.current) : p.tree;
    const a = geometry(cur, p.items, { lang: p.lang });
    const b = geometry(withLayout(p.tree, e.snapshot, { map: { ...p.tree.map, arrangement: e.arrangement }, grid: e.grid }), p.items, { lang: p.lang });
    const gap = 140, head = 80;
    const off = tall ? { x: a.bounds.x - b.bounds.x, y: a.bounds.y + a.bounds.h + gap + head - b.bounds.y }
      : { x: a.bounds.x + a.bounds.w + gap - b.bounds.x, y: a.bounds.y - b.bounds.y };
    // ghosts on the new sheet: where each moved node was, in the new sheet's frame
    const ghosts = new Map();
    const moved = new Set((e.detail && e.detail.moved_items) || []);
    if (!other) {
      for (const id of moved) {
        const n = a.nodes.get(id);
        if (n) ghosts.set(id, { x: n.x, y: n.y }); // same pixel frame: drawn inside the new sheet
      }
    }
    const box = {
      x: a.bounds.x, y: a.bounds.y - head,
      w: tall ? Math.max(a.bounds.w, b.bounds.w) : a.bounds.w + gap + b.bounds.w,
      h: tall ? a.bounds.h + b.bounds.h + gap + 2 * head : Math.max(a.bounds.h, b.bounds.h) + head,
    };
    return { a, b, ghosts, off, box };
  }, [p.tree, e, p.lang, tall]);

  useEffect(() => {
    if (!svgRef.current || !gRef.current) return;
    const z = panZoom(svgRef.current, gRef.current, {});
    z.fit(box);
    return () => z.destroy();
  }, [box]);

  const m = { ...(e.metrics || {}), ...(e.detail || {}) };
  const share = m.common ? m.moved / m.common : 0;
  const heavy = other || share > 0.3;
  const decide = async (/** @type {"adopt"|"discard"} */ d) => {
    const q = heavy ? m.common + " 項目のうち " + m.moved + " 項目が動きます．覚えた位置の多くが変わります．それでも採用しますか？" : "新しい版を採用しますか？";
    if (d === "adopt" && !confirm(q)) return;
    setBusy(true);
    try { await decideEdition(p.tree.map.id, e.edition, d); p.onDecided(d); } catch (err) { toast(/** @type {any} */ (err).message); setBusy(false); }
  };
  const common = { hues: p.hues, states: p.states || NONE, tallies: {}, project: p.project, shared: NONE, sel: "", alt: p.alt, newIds: EMPTY, hits: EMPTY, dropTarget: "", linkOn: "", links: p.tree.links };
  const label = (/** @type {string} */ id) => ((p.items[id] || {}).ja || id);
  return html`<div class="kbm-compare" role="dialog" aria-label="新しい版との比較">
    <div class="kbm-compare-head">
      <div><b>版 ${p.tree.map.edition} → 版 ${e.edition}</b>（${ARR_JA[/** @type {"hybrid"} */ (p.tree.map.arrangement)]}${other ? " → " + ARR_JA[/** @type {"hybrid"} */ (e.arrangement)] : ""}${e.kind && !other ? "・" + (KIND_JA[/** @type {"conservative"} */ (e.kind)] || e.kind) : ""}）</div>
      <div class=${"kbm-cost" + (heavy ? " heavy" : "")}>
        ${heavy ? html`<b>${m.common} 項目のうち ${m.moved} 項目が動きます．</b>${other ? "配置を変えるので，覚えた場所はほぼすべて変わります．" : "覚えた位置の多くが変わります．"}`
          : m.moved ? html`<b>${m.common} 項目のうち ${m.moved} 項目が動きます</b>（最大 ${m.max_rows ?? Math.round(m.max_displacement || 0)} 行${m.max_lanes ? "・" + m.max_lanes + " 列" : ""}）．`
            : html`<b>項目は 1 つも動きません．</b>`}
        <span class="kbm-metrics">順序の逆転 <b class=${m.order_violations ? "bad" : ""}>${m.order_violations || 0}</b>（左右 ${m.x_flips || 0}・上下 ${m.y_flips || 0}）・平均 ${(+m.mean_rows || +m.mean_displacement || 0).toFixed(2)} 行${m.max_item ? "・最も動く：" + label(m.max_item) : ""}</span>
      </div>
      <span class="spacer"></span>
      <button type="button" class="kbm-btn" disabled=${busy} onClick=${() => decide("adopt")}>採用する</button>
      <button type="button" class="kbm-btn danger" disabled=${busy} onClick=${() => decide("discard")}>破棄する</button>
      <button type="button" class="kbm-btn secondary" onClick=${p.onClose}>閉じる</button>
    </div>
    <svg ref=${svgRef} class="kbm-svg kbm-near">
      <g ref=${gRef}>
        <text class="kbm-cmp-title" x=${a.bounds.x + 36} y=${a.bounds.y - 30}>今の版（${p.tree.map.edition}）</text>
        <${Sheet} g=${a} ...${common} ghosts=${null} idp="o" />
        <g transform=${"translate(" + off.x + " " + off.y + ")"}>
          <text class="kbm-cmp-title" x=${b.bounds.x + 36} y=${b.bounds.y - 30}>新しい版（${e.edition}）${ghosts.size ? "：薄い丸と線が今の位置" : ""}</text>
          <${Sheet} g=${b} ...${common} ghosts=${ghosts} idp="n" />
        </g>
      </g>
    </svg>
  </div>`;
}
