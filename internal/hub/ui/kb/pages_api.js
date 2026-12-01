// Fetch wrappers for the pages routes (DESIGN §33.11, §33.18) and the map and session
// routes the page views read.
import { get, api } from "../api.js";
import * as off from "./offline_fetch.js"; // reads through the offline store (DESIGN §33.22)

const enc = encodeURIComponent;
const P = (/** @type {string} */ id) => "/api/kb/pages/" + enc(id);
const qs = (/** @type {Record<string, any>} */ o) => {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== null && v !== "") q.set(k, String(v));
  const s = q.toString();
  return s ? "?" + s : "";
};

// --- pages
/** @param {string} [prefix] */
export const listPages = off.listPages;
export const listFolders = off.listFolders;
/** @param {{id: string, path: string, type?: string, title?: string, html?: string, item?: string, label?: string, summary?: string}} p */
export const createPage = (p) => api("POST", "/api/kb/pages", p);
/** @param {string} id */
export const getPage = off.getPage;
/** @param {string} id */
export const pageHead = (id) => get(P(id) + "/head");
/** @param {string} id @param {{path?: string, label?: string}} meta */
export const pageMeta = (id, meta) => api("PATCH", P(id) + "/meta", meta);
/** @param {string} id */
export const deletePage = (id) => api("DELETE", P(id));
/** @param {string} id @param {string} sid */
export const getSection = (id, sid) => get(P(id) + "/sections/" + enc(sid));
/** @param {string} id @param {any[]} patches @param {string} summary */
export const patchPage = (id, patches, summary) => api("PATCH", P(id), { patches, summary });
/** In-place correction: `old` must occur once in one text node of the section. */
export const correctText = (/** @type {string} */ id, /** @type {string} */ sid, /** @type {number} */ version,
  /** @type {string} */ old, /** @type {string} */ neu, summary = "") =>
  api("POST", P(id) + "/sections/" + enc(sid) + "/text", { version, old, new: neu, summary });
/** One part of the reader view; `next_cursor` is "" or 0 on the last part. */
export const readerView = (/** @type {string} */ id, section = "", cursor = 0, max = 0) =>
  get(P(id) + "/reader" + qs({ section, cursor: cursor || "", max: max || "" }));
/** @param {string} id */
export const pageVersions = (id) => get(P(id) + "/versions");
/** @param {string} id @param {number} v */
export const pageVersion = (id, v) => get(P(id) + "/versions/" + v);
/** Per-section diff between two versions (`to` defaults to the current one). */
export const pageDiff = (/** @type {string} */ id, /** @type {number} */ from, /** @type {number} */ to = 0) =>
  get(P(id) + "/diff" + qs({ from, to: to || "" }));
/** @param {string} id */
export const pageRecords = off.pageRecords;
/** @param {string} id @param {string} [section] */
export const pageProvenance = off.pageProvenance;
/** @param {string} id @param {File} file @param {string} [name] */
export function uploadAttachment(id, file, name = "") {
  const fd = new FormData();
  fd.append("file", file);
  if (name) fd.append("name", name);
  return api("POST", P(id) + "/attachments", fd);
}
/** @param {string} id @param {string} name */
export const deleteAttachment = (id, name) => api("DELETE", P(id) + "/attachments/" + enc(name));
/** @param {string} id @param {string} name */
export const attachmentURL = (id, name) => P(id) + "/attachments/" + enc(name);
/** The hub's checker without saving: {ok, problems, …}. */
export const checkPage = (/** @type {string} */ html, /** @type {string} */ page, type = "") => api("POST", "/api/kb/check", { html, page, type });
export const pageTypes = () => get("/api/kb/page-types");
/** @param {string} q @param {string} [prefix] @param {number} [limit] */
export const search = off.search;
/** Section counts by read state per page; `sections` adds each section's state. */
export const unreadCounts = off.unreadCounts;

// --- knowledge sessions and the hub's session record (DESIGN §34.14)
/** @param {string} [prefix] */
export const listSessions = off.listSessions;
/** @param {string} id */
export const getSession = off.getSession;
/** @type {Map<string, Promise<any>>} */
const summaries = new Map();
/** The hub's summary of a session, or null when the hub has none for this user (cached per load). */
export function sessionSummary(/** @type {string} */ id) {
  let p = summaries.get(id);
  if (!p) {
    p = off.sessionSummary(id).catch((e) => { if (e.status !== 404) summaries.delete(id); return null; });
    summaries.set(id, p);
  }
  return p;
}

// --- maps
export const listMaps = off.listMaps;
/** @param {string} id */
export const getMap = off.getMap;

// --- K0 routes
/** @type {Promise<Map<string, any>>|null} */
let itemsCache = null;
/** All items by id, for labels (cached until a load fails). */
export function itemIndex() {
  if (!itemsCache) {
    itemsCache = off.listItems().then((r) => new Map((r.items || []).map((/** @type {any} */ it) => [it.id, it])),
      (e) => { itemsCache = null; throw e; });
  }
  return itemsCache;
}
/** @param {string} id */
export const getItem = off.getItem;
/** @param {string} mapID */
export const mapCounts = off.mapCounts;

/** The SPA path of the map view focused on an item (the map view reads ?focus=). */
export function mapHref(/** @type {string} */ mapID, /** @type {string} */ item) {
  return "/kb/maps/" + enc(mapID) + (item ? "?focus=" + enc(item) : "");
}
/** The SPA path of a page, optionally at a section. */
export function pageHref(/** @type {string} */ id, /** @type {string} */ section) {
  return "/kb/pages/" + enc(id) + (section ? "#" + section : "");
}
