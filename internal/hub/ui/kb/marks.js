// The marks client (DESIGN §33.7): read, understanding, reading positions, bookmarks.
// Writes go into a queue kept in localStorage with their client time and are flushed when
// the hub answers; the hub keeps the latest `at` per key, so an offline phone can catch up.
// A local copy of the marks (pulled with ?since=) serves reads and survives reloads.
// Both are stored per user id, so another login in the same browser never sees them,
// and are dropped on logout (offline_ui.js asks first while marks are unsent).
import { getMarks, postMarks } from "./api.js";
import { get } from "../api.js";
import { withTimeout, setReachable } from "./offline.js";
import { setLevelSource } from "./offline_fetch.js";
import { t } from "../i18n.js";

const PREFIX = "mado.kb.marks.";
let QKEY = "", CKEY = "";
const KINDS = /** @type {const} */ (["read", "understanding", "positions", "bookmarks"]);
const MAX_BATCH = 1000;

/** @typedef {"read"|"understanding"|"positions"|"bookmarks"} Kind */

/** The key of a mark within its kind (one row per key on the hub). */
function keyOf(/** @type {Kind} */ kind, /** @type {any} */ m) {
  if (kind === "understanding") return m.item_id;
  if (kind === "positions") return m.page_id;
  return m.page_id + "#" + m.section_id;
}

function load(/** @type {string} */ k, /** @type {any} */ dflt) {
  try { const v = JSON.parse(localStorage.getItem(k) || "null"); return v || dflt; } catch (e) { return dflt; }
}
function save(/** @type {string} */ k, /** @type {any} */ v) {
  if (!k) return; // the user is not known yet: memory only until bindUser
  try { localStorage.setItem(k, JSON.stringify(v)); } catch (e) { /* storage full or blocked: memory only */ }
}
const emptyQueue = () => ({ read: {}, understanding: {}, positions: {}, bookmarks: {} });
const emptyCache = () => ({ read: {}, understanding: {}, positions: {}, bookmarks: {}, cursor: 0 });

/** Pending writes per kind and key (only the latest per key is kept). */
let queue = emptyQueue();
/** The marks as last seen from the hub, overlaid by the queue on reads. */
let cache = emptyCache();
let user = "";

/** A short stable key for a user id (ids may hold characters unfit for a key name). */
function userKey(/** @type {string} */ sub) {
  let h = 2166136261;
  for (let i = 0; i < sub.length; i++) h = Math.imul(h ^ sub.charCodeAt(i), 16777619);
  return (h >>> 0).toString(36) + "." + sub.length;
}

/** Loads the stored marks of this user; writes made before are kept in its queue. */
export function bindUser(/** @type {string} */ sub) {
  if (!sub || sub === user) return;
  const early = queue;
  user = sub;
  QKEY = PREFIX + "queue." + userKey(sub);
  CKEY = PREFIX + "cache." + userKey(sub);
  queue = load(QKEY, emptyQueue());
  cache = load(CKEY, emptyCache());
  for (const k of KINDS) for (const [key, m] of Object.entries(early[k])) if (newer(m, queue[k][key])) queue[k][key] = m;
  if (KINDS.some((k) => Object.keys(early[k]).length)) save(QKEY, queue); // nothing written for a user that wrote nothing
  // Copies from before per-user keys (or another user) must not linger.
  try { for (const k of ["mado.kb.marks.queue", "mado.kb.marks.cache"]) localStorage.removeItem(k); } catch (e) { /* private */ }
  notify();
}

/** Drops every stored copy (logout). */
export function clearLocal() {
  try {
    for (let i = localStorage.length - 1; i >= 0; i--) {
      const k = localStorage.key(i);
      if (k && k.startsWith(PREFIX)) localStorage.removeItem(k);
    }
  } catch (e) { /* private */ }
  queue = emptyQueue(); cache = emptyCache(); user = ""; QKEY = CKEY = "";
}

/** @type {Promise<void>|null} */
let who = null;
/** Resolves the user from /api/me once (the views need not pass it). */
function ready() {
  if (user) return Promise.resolve(); // bound already (also by an offline start)
  if (!who) who = get("/api/me").then((m) => bindUser(m.sub), () => { who = null; });
  return who;
}
/** @type {Set<() => void>} */
const listeners = new Set();
let lastError = "";
let lastSync = 0;

function notify() { for (const f of [...listeners]) { try { f(); } catch (e) { console.error(e); } } }

/** Calls fn whenever marks change (local writes, a sync, another tab); returns the unsubscriber. */
export function subscribe(/** @type {() => void} */ fn) { listeners.add(fn); return () => listeners.delete(fn); }

/** Newer-or-equal wins, as on the hub. */
function newer(/** @type {any} */ a, /** @type {any} */ b) { return !b || (a.at || 0) >= (b.at || 0); }

function push(/** @type {Kind} */ kind, /** @type {any} */ mark) {
  const m = { ...mark, at: mark.at || Date.now() };
  queue[kind][keyOf(kind, m)] = m;
  save(QKEY, queue);
  notify();
  flush().catch(() => {}); // stays queued; retried by the timer, `online` and the next change
}

/** @param {string} pageID @param {string} sectionID @param {number} version @param {"read"|"unread"} [state] */
export const setRead = (pageID, sectionID, version, state = "read") =>
  push("read", { page_id: pageID, section_id: sectionID, version, state });
/** @param {string} itemID @param {"unrated"|"unknown"|"vague"|"known"} level */
export const setUnderstanding = (itemID, level) => push("understanding", { item_id: itemID, level });
/** @param {string} pageID @param {string} sectionID @param {number} offset fraction 0..1 of the section */
export const setPosition = (pageID, sectionID, offset) => push("positions", { page_id: pageID, section_id: sectionID, offset });
/** @param {string} pageID @param {string} sectionID @param {boolean} active */
export const setBookmark = (pageID, sectionID, active) => push("bookmarks", { page_id: pageID, section_id: sectionID, active });

/** Number of marks not yet accepted by the hub. */
export const pending = () => KINDS.reduce((n, k) => n + Object.keys(queue[k]).length, 0);
/** The last flush or pull error ("" when the hub answered). */
export const syncError = () => lastError;

/** @type {Promise<any>|null} */
let flushing = null;
/** Sends the queue in batches; marks stay queued until the hub accepted them. */
export function flush() {
  if (flushing) return flushing;
  if (pending() === 0) return Promise.resolve();
  flushing = (async () => {
    await ready();
    if (!user) throw new Error(t("kb.offline"));
    while (pending() > 0) {
      /** @type {any} */
      const batch = { read: [], understanding: [], positions: [], bookmarks: [] };
      let n = 0;
      for (const k of KINDS) for (const m of Object.values(queue[k])) if (n < MAX_BATCH) { batch[k].push(m); n++; }
      try {
        await withTimeout(postMarks(batch), 20000); // a hub behind a VPN that is off may never answer
        lastError = "";
      } catch (e) {
        lastError = /** @type {any} */ (e).message || t("kb.offline");
        if (/** @type {any} */ (e).status === 0) setReachable(false); // the hub is away: the views say so
        notify();
        throw e;
      }
      // Drop what was sent unless a newer write for the same key arrived meanwhile.
      for (const k of KINDS) {
        for (const m of batch[k]) {
          const key = keyOf(k, m);
          if (queue[k][key] && queue[k][key].at === m.at) {
            delete queue[k][key];
            if (newer(m, cache[k][key])) cache[k][key] = m;
          }
        }
      }
      save(QKEY, queue);
      save(CKEY, cache);
    }
    notify();
  })().finally(() => { flushing = null; });
  return flushing;
}

/** @type {Promise<void>|null} */
let pulling = null;
/** Flushes, then pulls every mark written since the last cursor. */
export function sync() {
  if (pulling) return pulling;
  pulling = (async () => {
    await ready();
    await flush().catch(() => {});
    try {
      const r = await withTimeout(getMarks(cache.cursor || 0), 20000);
      const m = r.marks || {};
      for (const k of KINDS) for (const row of m[k] || []) {
        const key = keyOf(k, row);
        if (newer(row, cache[k][key])) cache[k][key] = row;
      }
      cache.cursor = r.cursor || cache.cursor;
      lastSync = Date.now();
      if (!pending()) lastError = "";
      save(CKEY, cache);
    } catch (e) {
      lastError = /** @type {any} */ (e).message || t("kb.offline");
      if (/** @type {any} */ (e).status === 0) setReachable(false); // the hub is away: the views say so
    }
    notify();
  })().finally(() => { pulling = null; });
  return pulling;
}

/** Pulls only when the copy is older than maxAge ms. */
export function syncIfStale(maxAge = 30000) {
  return Date.now() - lastSync > maxAge ? sync() : Promise.resolve();
}

/** A mark as the person sees it: the queued write when there is one, else the hub's. */
function current(/** @type {Kind} */ kind, /** @type {string} */ key) {
  const q = queue[kind][key], c = cache[kind][key];
  return q && newer(q, c) ? q : c || null;
}

/** @returns {{version:number,state:string,at:number}|null} */
export const readMark = (/** @type {string} */ page, /** @type {string} */ sid) => current("read", page + "#" + sid);
/** @returns {{level:string,at:number}|null} */
export const understanding = (/** @type {string} */ item) => current("understanding", item);
/** @returns {{section_id:string,offset:number,at:number}|null} */
export const position = (/** @type {string} */ page) => current("positions", page);
export const bookmarked = (/** @type {string} */ page, /** @type {string} */ sid) => {
  const b = current("bookmarks", page + "#" + sid);
  return !!(b && b.active);
};
function all(/** @type {Kind} */ kind) {
  const keys = new Set([...Object.keys(cache[kind]), ...Object.keys(queue[kind])]);
  return [...keys].map((k) => current(kind, k)).filter(Boolean);
}
/** Active bookmarks, newest first. */
export const bookmarks = () => all("bookmarks").filter((b) => b.active).sort((a, b) => b.at - a.at);
/** Reading positions, newest first. */
export const positions = () => all("positions").sort((a, b) => b.at - a.at);

/**
 * The read state of a section at its current version: "read", "changed" (read at an
 * older version: 更新あり) or "unread" (no mark, or marked unread).
 */
export function readState(/** @type {string} */ page, /** @type {string} */ sid, /** @type {number} */ version) {
  const r = readMark(page, sid);
  if (!r || r.state !== "read") return "unread";
  return r.version >= version ? "read" : "changed";
}

// Keep in step with the hub and with other tabs.
if (typeof window !== "undefined") {
  window.addEventListener("online", () => { flush().catch(() => {}); });
  window.addEventListener("storage", (e) => {
    if (e.key === QKEY) queue = load(QKEY, emptyQueue());
    else if (e.key === CKEY) cache = load(CKEY, emptyCache());
    else return;
    notify();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") sync();
    else flush().catch(() => {});
  });
  setInterval(() => { if (pending()) flush().catch(() => {}); }, 15000);
  // The logout form is guarded by offline_ui.js, which calls clearLocal once the person agreed.
  setLevelSource((item) => { const q = queue.understanding[item]; return q ? q.level : ""; });
  ready();
}
