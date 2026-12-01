// The knowledge GETs the views read offline, through the offline store (DESIGN §33.22).
// pages_api.js, maps_api.js and api.js export these, so every view reads the same way.
import { get } from "../api.js";
import { cachedGet, notePath, isOffline } from "./offline.js";
import { docOf, localSearch } from "./offline_search.js";

const enc = encodeURIComponent;
const P = (/** @type {string} */ id) => "/api/kb/pages/" + enc(id);
const qs = (/** @type {Record<string, any>} */ o) => {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== null && v !== "") q.set(k, String(v));
  const s = q.toString();
  return s ? "?" + s : "";
};

/** @type {(item: string) => string} the level of a queued understanding mark ("" when none), set by marks.js */
let queuedLevel = () => "";
export function setLevelSource(/** @type {(item: string) => string} */ f) { queuedLevel = f; }

/** Map nodes show understanding marks the hub has not received yet. */
function withLevels(/** @type {any} */ v) {
  if (v && v.nodes) for (const [it, n] of Object.entries(v.nodes)) { const l = queuedLevel(it); if (l) /** @type {any} */ (n).level = l; }
  return v;
}
function notePaths(/** @type {any} */ r) {
  for (const p of (r && r.pages) || []) notePath(p.id || p.page_id, p.path);
  return r;
}

export const listPages = (prefix = "") => cachedGet("pages", prefix, () => get("/api/kb/pages" + qs({ prefix })), { swr: true }).then(notePaths);
export const listFolders = () => cachedGet("folders", "", () => get("/api/kb/folders"), { swr: true });
export const getPage = (/** @type {string} */ id) => cachedGet("page", id, () => get(P(id)), {
  ver: (d) => ({ version: d.page.version, updated_at: d.page.updated_at }),
  page: (d) => ({ id: d.page.id, path: d.page.path }),
  extra: docOf,
});
export const pageRecords = (/** @type {string} */ id) => cachedGet("records", id, () => get(P(id) + "/records"), { pageID: id });
export const pageProvenance = (/** @type {string} */ id, section = "") =>
  section ? get(P(id) + "/provenance" + qs({ section })) : cachedGet("prov", id, () => get(P(id) + "/provenance"), { pageID: id });
export const unreadCounts = (prefix = "", sections = false) =>
  cachedGet("unread", prefix + "|" + (sections ? 1 : 0), () => get("/api/kb/marks/unread" + qs({ prefix, sections: sections ? 1 : "" })), { swr: true }).then(notePaths);
export const listSessions = (prefix = "") => cachedGet("ksessions", prefix, () => get("/api/kb/sessions" + qs({ prefix })), { swr: true });
export const getSession = (/** @type {string} */ id) => cachedGet("ksession", id, () => get("/api/kb/sessions/" + enc(id)));
export const sessionSummary = (/** @type {string} */ id) => cachedGet("sum", id, () => get("/api/sessions/" + enc(id) + "/summary"));
export const listMaps = () => cachedGet("maps", "", () => get("/api/kb/maps"), { swr: true });
export const getMap = (/** @type {string} */ id) => cachedGet("map", id, () => get("/api/kb/maps/" + enc(id)), { swr: true, ver: (v) => v.map && v.map.updated_at }).then(withLevels);
export const mapCounts = (/** @type {string} */ id) => cachedGet("counts", id, () => get("/api/kb/aggregate/maps/" + enc(id)), { swr: true });
export const getItem = (/** @type {string} */ id) => cachedGet("item", id, () => get("/api/kb/items/" + enc(id)));
export const listItems = (q = "") => q ? get("/api/kb/items?q=" + enc(q)) : cachedGet("items", "", () => get("/api/kb/items"), { swr: true });
export const sharedItems = (min = 2) => cachedGet("shared", String(min), () => get("/api/kb/aggregate/shared?min=" + min), { swr: true });

/** The hub's search; offline (or when the hub fails) the local index over stored pages. */
export async function search(/** @type {string} */ q, prefix = "", limit = 30) {
  if (isOffline()) return localSearch(q, prefix, limit);
  try { return await get("/api/kb/search" + qs({ q, prefix, limit })); } catch (e) {
    if (/** @type {any} */ (e).status === 0) return localSearch(q, prefix, limit);
    throw e;
  }
}
