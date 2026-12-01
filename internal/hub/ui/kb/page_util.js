// Small helpers shared by the knowledge page views.
import { hueClass as mapHueClass } from "./colors.js";

export const TYPE_JA = /** @type {Record<string,string>} */ ({ concept: "概念", comparison: "比較", procedure: "手順", project: "計画", note: "メモ" });
export const LABEL_JA = /** @type {Record<string,string>} */ ({ normal: "通常", ask: "要承認", never: "AI 不可" });
export const GROUP_JA = /** @type {Record<string,string>} */ ({ plain: "並列", alternatives: "択一", sequence: "手順", tradeoff: "対立", parts: "構成要素" });
export const LEVEL_JA = /** @type {Record<string,string>} */ ({ known: "知っている", vague: "曖昧", unknown: "知らない", unrated: "未評価" });
export const EVENT_JA = /** @type {Record<string,string>} */ ({ created: "作成", edited: "編集", reviewed: "確認", read: "参照", discussed: "議論" });
/** Built-in record types have English titles in their definitions; the knowledge views show these. */
export const RECORD_TYPE_JA = /** @type {Record<string,string>} */ ({ chat_digest: "会話の要約", meal: "食事", stay: "滞在", trip: "移動", weight: "体重", workout: "運動" });
/** The fixed summaries of models' read events (the hub writes them in English for the audit). */
const READ_SUM_JA = /** @type {Record<string,string>} */ ({ "kb_search: lead and snippets": "kb_search：概要と抜粋", "kb_read": "kb_read：本文",
  "kb_more": "kb_more：続き", "kb_patch: stale": "kb_patch：古い版への修正で今の節を返した" });
/** An event summary for people: the fixed tool summaries in Japanese, others as written. */
export const eventSummary = (/** @type {string} */ s) => (s && READ_SUM_JA[s]) || s || "";

/** The page's hue classes: kb-hue (page.css tokens) and colors.js's kbh-N for the hue itself. */
export function hueClass(/** @type {number|null|undefined} */ hue) {
  if (hue == null || !isFinite(hue)) return "kb-hue-none";
  return "kb-hue " + mapHueClass(hue);
}

/** "手順 2 番目" for a sequence, else the group kind's name. */
export function kindLabel(/** @type {string} */ group, /** @type {number} */ index) {
  return group === "sequence" ? `手順 ${index + 1} 番目` : GROUP_JA[group] || group || "";
}

/** An ItemContext's place among its siblings: 根, "手順 2 番目", "択一の 2 番目（3 項目）". */
export function contextLabel(/** @type {any} */ c) {
  if (!c || !c.index) return "根";
  if (c.group === "sequence") return `手順 ${c.index} 番目`;
  return `${GROUP_JA[c.group] || c.group}の ${c.index} 番目（${c.siblings} 項目）`;
}

const p2 =(/** @type {number} */ n) => String(n).padStart(2, "0");
/** Unix ms as "2026-11-02". */
export function fmtDay(/** @type {number} */ ms) {
  if (!ms) return "";
  const d = new Date(ms);
  return `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())}`;
}
/** Unix ms as "2026-11-02 09:30". */
export function fmtMin(/** @type {number} */ ms) {
  if (!ms) return "";
  const d = new Date(ms);
  return `${fmtDay(ms)} ${p2(d.getHours())}:${p2(d.getMinutes())}`;
}
/** Unix ms as "11/02". */
export function fmtMD(/** @type {number} */ ms) {
  if (!ms) return "";
  const d = new Date(ms);
  return `${p2(d.getMonth() + 1)}/${p2(d.getDate())}`;
}

/** The Japanese label of an item id, else the id. */
export function itemLabel(/** @type {Map<string, any>|null} */ items, /** @type {string} */ id) {
  const it = items && items.get(id);
  return (it && (it.ja || it.en)) || id;
}

/** Whether editing is offered: a wide screen without a touch-first pointer (desktops). */
export function canEdit() {
  try { return matchMedia("(min-width: 900px)").matches && !matchMedia("(pointer: coarse)").matches; } catch (e) { return false; }
}

/** Placement helpers over a MapTree (DESIGN §33.11). */
export function treeIndex(/** @type {any} */ tree) {
  /** @type {Map<string, any>} */
  const by = new Map();
  /** @type {Map<string, any[]>} */
  const kids = new Map();
  for (const p of tree.placements || []) {
    by.set(p.item_id, p);
    if (!kids.has(p.parent)) kids.set(p.parent, []);
    /** @type {any[]} */ (kids.get(p.parent)).push(p);
  }
  for (const list of kids.values()) list.sort((a, b) => a.ord - b.ord);
  const children = (/** @type {string} */ id) => (kids.get(id) || []).map((p) => p.item_id);
  const chain = (/** @type {string} */ id) => {
    const out = [];
    let p = by.get(id);
    while (p) { out.unshift(p.item_id); p = p.parent ? by.get(p.parent) : null; }
    return out;
  };
  const root = (kids.get("") || [])[0];
  /** Items in reading order: regions in order, then depth-first by sibling order. */
  const order = () => {
    const out = [];
    const walk = (/** @type {string} */ id) => { out.push(id); for (const c of children(id)) walk(c); };
    if (root) walk(root.item_id);
    return out;
  };
  return { by, children, chain, order, root: root ? root.item_id : "", hues: (tree.map && tree.map.hues) || {} };
}

/** Navigates within the SPA keeping a #section (app.navigate keeps only path and query). */
export function goTo(/** @type {any} */ app, /** @type {string} */ href) {
  const u = new URL(href, location.origin);
  app.navigate(u.pathname + u.search);
  if (u.hash) history.replaceState(null, "", u.pathname + u.search + u.hash);
}
