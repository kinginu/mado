// Small helpers shared by the knowledge page views.
import { hueClass as mapHueClass } from "./colors.js";
import { t, fmtDate } from "../i18n.js";

/** Page type names (the hub's type ids). */
export const typeName = (/** @type {string} */ k) => ({ concept: t("kb.type.concept"), comparison: t("kb.type.comparison"), procedure: t("kb.type.procedure"),
  project: t("kb.type.project"), note: t("kb.type.note"), meeting: t("kb.type.meeting") })[k] || k;
/** Model-access label names. */
export const labelName = (/** @type {string} */ k) => ({ normal: t("kb.label.normal"), ask: t("kb.label.ask"), never: t("kb.label.never") })[k] || k;
/** Sibling group kinds. */
export const groupName = (/** @type {string} */ k) => ({ plain: t("kb.group.plain"), alternatives: t("kb.group.alternatives"), sequence: t("kb.group.sequence"),
  tradeoff: t("kb.group.tradeoff"), parts: t("kb.group.parts") })[k] || k;
/** Understanding levels. */
export const levelName = (/** @type {string} */ k) => ({ known: t("kb.level.known"), vague: t("kb.level.vague"), unknown: t("kb.level.unknown"),
  unrated: t("kb.level.unrated") })[k] || k;
/** Page event kinds. */
export const eventName = (/** @type {string} */ k) => ({ created: t("kb.event.created"), edited: t("kb.event.edited"), reviewed: t("kb.event.reviewed"),
  read: t("kb.event.read"), discussed: t("kb.event.discussed"), item_edited: t("kb.event.item_edited") })[k] || k;
/** Built-in record types have English titles in their definitions; the knowledge views show these. */
export const recordTypeName = (/** @type {string} */ k) => ({ chat_digest: t("kb.rtype.chat_digest"), meal: t("kb.rtype.meal"), stay: t("kb.rtype.stay"),
  trip: t("kb.rtype.trip"), weight: t("kb.rtype.weight"), workout: t("kb.rtype.workout") })[k] || "";
/** An event summary for people: the hub's fixed read summaries (English, for the audit) in the UI's words, others as written.
 * The kb_* keys are the ones stored before the hub tools were consolidated. */
export const eventSummary = (/** @type {string} */ s) => (s && ({ "search: lead and snippets": t("kb.readsum.search"), "read": t("kb.readsum.read"),
  "read: more": t("kb.readsum.more"), "page_write: stale": t("kb.readsum.patch_stale"),
  "kb_search: lead and snippets": t("kb.readsum.search"), "kb_read": t("kb.readsum.read"),
  "kb_more": t("kb.readsum.more"), "kb_patch: stale": t("kb.readsum.patch_stale") })[s]) || s || "";

/** The page's hue classes: kb-hue (page.css tokens) and colors.js's kbh-N for the hue itself. */
export function hueClass(/** @type {number|null|undefined} */ hue) {
  if (hue == null || !isFinite(hue)) return "kb-hue-none";
  return "kb-hue " + mapHueClass(hue);
}

/** "Step 2" for a sequence, else the group kind's name. */
export function kindLabel(/** @type {string} */ group, /** @type {number} */ index) {
  return group === "sequence" ? t("kb.ctx.step", { n: index + 1 }) : groupName(group) || "";
}

/** An ItemContext's place among its siblings: root, "Step 2", "Alternatives: 2 of 3". */
export function contextLabel(/** @type {any} */ c) {
  if (!c || !c.index) return t("kb.ctx.root");
  if (c.group === "sequence") return t("kb.ctx.step", { n: c.index });
  return t("kb.ctx.nth", { group: groupName(c.group), i: c.index, n: c.siblings });
}

/** Unix ms as a date in the locale's style. */
export function fmtDay(/** @type {number} */ ms) {
  return ms ? fmtDate(ms, { dateStyle: "medium" }) : "";
}
/** Unix ms as a date and time. */
export function fmtMin(/** @type {number} */ ms) {
  return ms ? fmtDate(ms, { dateStyle: "medium", timeStyle: "short" }) : "";
}
/** Unix ms as a time of day. */
export function fmtTime(/** @type {number} */ ms) {
  return ms ? fmtDate(ms, { timeStyle: "short" }) : "";
}
/** Unix ms as a short month and day. */
export function fmtMD(/** @type {number} */ ms) {
  return ms ? fmtDate(ms, { month: "numeric", day: "numeric" }) : "";
}

/** An item's label (ja, else en), else the id. */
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
