// Fetch wrappers for the maps routes (DESIGN §33.11, §33.17). Every function answers the
// shapes the hub returns; errors carry the hub's message (a refused change says why).
import { get, api } from "../api.js";
import * as off from "./offline_fetch.js"; // reads through the offline store (DESIGN §33.22)

const enc = encodeURIComponent;
const M = (/** @type {string} */ id) => "/api/kb/maps/" + enc(id);

/** {maps: [Map + kind]} */
export const listMaps = off.listMaps;
/**
 * Creates a draft map, built from an outline in one call when given; answers the MapView.
 * @param {{id: string, title_ja: string, title_en?: string, arrangement: string, kind?: string, root?: string, outline?: any}} m
 */
export const createMap = (m) => api("POST", "/api/kb/maps", m);
/** @param {string} id MapView {map, kind, placements, links, regions, items, nodes, grid, diagnostics, warnings, proposed_editions} */
export const getMap = off.getMap;
/** @param {string} id @param {{title_ja?: string, title_en?: string, kind?: string}} patch */
export const patchMap = (id, patch) => api("PATCH", M(id), patch);
/** @param {string} id answers the MapView */
/** The folder a map belongs to (DESIGN §41.3); "" returns to the folder of its pages. */
export const setMapFolder = (/** @type {string} */ id, /** @type {string} */ folder) => api("PUT", M(id) + "/folder", { folder });

export const freezeMap = (id) => api("POST", M(id) + "/freeze", {});
/** @param {string} id the person confirmed: every change lays the draft out afresh */
export const unfreezeMap = (id) => api("POST", M(id) + "/unfreeze", { confirm: true });

/**
 * Change answers: {placement?, positions, overflow, metrics: Stab, events}.
 * @param {string} id @param {any} spec {item_id, parent, at, new?, group?, axis_*?, trait_*?, expect?}
 */
export const insertPlacement = (id, spec) => api("POST", M(id) + "/placements", spec);
/** @param {string} id @param {string} item @param {any} patch {parent?, at?, group?, …} */
export const patchPlacement = (id, item, patch) => api("PATCH", M(id) + "/placements/" + enc(item), patch);
/** @param {string} id @param {string} item @param {boolean} subtree */
export const removePlacement = (id, item, subtree) =>
  api("DELETE", M(id) + "/placements/" + enc(item) + (subtree ? "?subtree=1" : ""));
/** @param {string} id @param {string} parent @param {string[]} order */
export const reorderChildren = (id, parent, order) => api("PUT", M(id) + "/children/" + enc(parent), { order });

/** @param {string} id @param {{from: string, to: string, ja: string, en?: string}} link */
export const addLink = (id, link) => api("POST", M(id) + "/links", link);
/** @param {string} id @param {string} from @param {string} to */
export const removeLink = (id, from, to) => api("DELETE", M(id) + "/links?from=" + enc(from) + "&to=" + enc(to));

/** StructureResult {tree, layout, before, metrics, positions, overflow, created_items}; nothing stored. */
/** Applies structure changes as the person (at most 200 per call). */
export const applyStructure = (/** @type {string} */ id, /** @type {any[]} */ changes, summary = "") => api("POST", M(id) + "/structure", { changes, summary });
export const previewStructure = (/** @type {string} */ id, /** @type {any[]} */ changes) => api("POST", M(id) + "/structure", { changes, preview: true });

/** @param {string} id drafts only; 409 when frozen */
export const relayout = (id) => api("POST", M(id) + "/layout");
/** @param {string} id {editions: [EditionView]} newest first */
export const listEditions = (id) => get(M(id) + "/editions");
/** @param {string} id @param {number} n EditionView with current */
export const getEdition = (id, n) => get(M(id) + "/editions/" + n);
/** @param {string} id @param {{arrangement: string, kind: "conservative"|"grow-only"}} req answers the EditionView with current */
export const proposeEdition = (id, req) => api("POST", M(id) + "/editions", req);
/** @param {string} id @param {number} n @param {"adopt"|"discard"} decision */
export const decideEdition = (id, n, decision) => api("POST", M(id) + "/editions/" + n, { decision });
/** @param {string} id {hues, report: [HueReportRow]} */
export const getHues = (id) => get(M(id) + "/hues");
/** @param {string} id */
export const recolour = (id) => api("POST", M(id) + "/hues", { recolour: true });

/** Project maps: set a node's status ("" clears it). */
export const setStatus = (/** @type {string} */ id, /** @type {string} */ item, /** @type {string} */ status, note = "") =>
  api("PUT", M(id) + "/status/" + enc(item), { status, note });
/** {status, history: [Event]} */
export const getStatus = (/** @type {string} */ id, /** @type {string} */ item) => get(M(id) + "/status/" + enc(item));

/** Pending model proposals for this map with their operations: {proposals: [{approval_id, title, changes, …}]}. */
export async function mapProposals(/** @type {string} */ id) {
  return (await get(M(id) + "/proposals")).proposals || [];
}
/** @param {string} approvalID @param {"approve"|"reject"} decision */
export const decideProposal = (approvalID, decision) => api("POST", "/api/approvals/" + enc(approvalID), { decision });
