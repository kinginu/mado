// Region hues (DESIGN §33.6, §33.15): a map stores one hue (degrees) per region; the
// UIs turn it into the OKLCH tokens of map.css. The CSP forbids style attributes, so a
// hue is applied as a class (kbh-0 .. kbh-359 set --kb-hue) and depth and display
// strength as data attributes; hueVars stays for callers that set CSSOM properties.
import { t } from "../i18n.js";

/** Hues used when a map has none stored yet (the mock-ups' kit order). */
export const DEFAULT_HUES = [255, 65, 165, 345, 110, 290, 200, 25];

/**
 * CSS custom properties for one region's hue (CSSOM only; see hueClass).
 * @param {number} hue degrees 0..359
 * @returns {Record<string, string>}
 */
export function hueVars(hue) {
  return { "--kb-hue": String(hue) };
}

/** @param {Record<string, number>} hues region item id -> hue, as stored with the map */
export function regionHue(hues, region) {
  return hues && region in hues ? hues[region] : null;
}

/**
 * The class that sets --kb-hue for an element and its children; "" for no hue (neutral).
 * @param {number|null|undefined} hue
 */
export function hueClass(hue) {
  if (hue == null || !isFinite(hue)) return "kb-nohue";
  return "kbh-" + (((Math.round(hue) % 360) + 360) % 360);
}

/**
 * The three strengths drawn on maps and chips: known, vague, everything else.
 * @param {string|undefined} level unrated | unknown | vague | known
 * @returns {"known"|"vague"|"other"}
 */
export function strength(level) {
  return level === "known" ? "known" : level === "vague" ? "vague" : "other";
}

/** Project node statuses (DESIGN §33.17): verification, and progress for sequence steps. */
export const statusName = (/** @type {string} */ k) => ({ unverified: t("kb.status.unverified"), verified: t("kb.status.verified"), refuted: t("kb.status.refuted"),
  todo: t("kb.status.todo"), doing: t("kb.status.doing"), done: t("kb.status.done") })[k] || "";
/** The same names as an object of getters, translated when read (kept for the map views). */
export const STATUS_JA = Object.defineProperties({}, Object.fromEntries(["unverified", "verified", "refuted", "todo", "doing", "done"]
  .map((k) => [k, { get: () => statusName(k), enumerable: true }])));

/**
 * A node's display strength: understanding on subject maps; on project maps the status
 * (verified and done strong, doing middle, the rest faint; refuted flagged apart).
 * @param {any} st MapView node {level, status} @param {boolean} project
 * @returns {{u: "known"|"vague"|"other", refuted: boolean}}
 */
export function nodeStrength(st, project) {
  if (!project) return { u: strength(st && st.level), refuted: false };
  const s = (st && st.status) || "";
  return { u: s === "verified" || s === "done" ? "known" : s === "doing" ? "vague" : "other", refuted: s === "refuted" };
}

/**
 * The hue of an item's region on one map: hues from Map.hues, placements from MapTree.
 * @param {{map: {hues: Record<string, number>}, placements: any[]}} tree
 * @param {string} itemID
 */
export function itemHue(tree, itemID) {
  const p = (tree.placements || []).find((x) => x.item_id === itemID);
  if (!p) return null;
  return regionHue(tree.map.hues, p.depth === 1 ? p.item_id : p.region);
}

/**
 * Hues for every region of a tree: the stored ones, with DEFAULT_HUES filling regions
 * that have none (a fresh draft before the server assigns them).
 * @param {{map: {hues: Record<string, number>}, placements: any[]}} tree
 * @returns {Record<string, number>}
 */
export function treeHues(tree) {
  const out = { ...((tree.map && tree.map.hues) || {}) };
  let i = 0;
  for (const p of tree.placements || []) {
    if (p.depth === 1 && out[p.item_id] == null) out[p.item_id] = DEFAULT_HUES[i++ % DEFAULT_HUES.length];
  }
  return out;
}
