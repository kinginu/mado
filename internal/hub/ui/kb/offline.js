// The offline store of the knowledge views (DESIGN §33.22): what the hub answered, kept in
// IndexedDB per user, read through by the data-access modules (network first with a short
// timeout, or the stored copy first where instant display matters), with pins, exclusions,
// a budget with LRU eviction, the hub's reachability and the last known identity.
import { get } from "../api.js";
import * as idb from "./offline_db.js";
import { t } from "../i18n.js";

const LS_ME = "mado.offline.me";
const LS_STORE = "mado.offline.store";
const LS_LOGOUT = "mado.offline.logout";
const PREFIX = "mado-offline-";
export const TIMEOUT_MS = 5000;
/** The notice for something this device does not keep (in the current locale). */
export const notHereText = () => t("kb.offline.not_here");
/** Small lists the home, the reading list and the map need; never evicted. */
const INFRA = new Set(["pages", "folders", "maps", "unread", "items", "counts", "shared"]);
export const DEFAULT_BUDGET = 100 * 1024 * 1024;

/** A short stable key for a user id (as marks.js, so both name the same person alike). */
export function userKey(/** @type {string} */ sub) {
  let h = 2166136261;
  for (let i = 0; i < sub.length; i++) h = Math.imul(h ^ sub.charCodeAt(i), 16777619);
  return (h >>> 0).toString(36) + "." + sub.length;
}

let user = "";
/** @type {Promise<idb.DB|null>|null} */
let dbp = null;
const st = { reachable: true, probing: false, since: 0 };
/** k -> sync time of the entries the current view was given from the store */
const served = new Map();
/** @type {Set<() => void>} */
const listeners = new Set();
/** @type {Set<{kinds: Set<string>, fn: () => void, t: number}>} */
const freshers = new Set();
/** page id -> path, from every pages list and page document that passed */
const pathOf = new Map();
let excl = { pages: /** @type {string[]} */ ([]), prefixes: /** @type {string[]} */ ([]) };

function notify() { for (const f of [...listeners]) { try { f(); } catch (e) { console.error(e); } } }
/** Calls fn on any change of reachability, served entries, pins or the store. */
export function subscribe(/** @type {() => void} */ fn) { listeners.add(fn); return () => { listeners.delete(fn); }; }

/** Calls fn (debounced) when fresh data of one of `kinds` ("*" for all) arrived after a stored copy was shown. */
export function onFresh(/** @type {string[]} */ kinds, /** @type {() => void} */ fn) {
  const o = { kinds: new Set(kinds), fn, t: 0 };
  freshers.add(o);
  return () => { clearTimeout(o.t); freshers.delete(o); };
}
export function emitFresh(/** @type {string} */ kind) {
  for (const o of freshers) {
    if (kind !== "*" && !o.kinds.has(kind) && !o.kinds.has("*")) continue;
    clearTimeout(o.t);
    o.t = setTimeout(() => { try { o.fn(); } catch (e) { console.error(e); } }, 150);
  }
}

// --- identity

/** The last identity the hub confirmed, for an offline start (null when none or logged out). */
export function storedMe() {
  try { const m = JSON.parse(localStorage.getItem(LS_ME) || "null"); return m && m.sub ? m : null; } catch (e) { return null; }
}
function rememberMe(/** @type {any} */ m) {
  const { csrf, ...rest } = m || {};
  try { localStorage.setItem(LS_ME, JSON.stringify(rest)); } catch (e) { /* private */ }
}

/**
 * Who is logged in: /api/me when the hub answers in time; the stored identity when the
 * hub is unreachable (not when it says logged out: api.js then goes to /login).
 * @returns {Promise<{me: any, offline: boolean}>}
 */
export async function whoAmI() {
  const known = storedMe();
  const p = get("/api/me");
  try {
    const m = await (known ? withTimeout(p, TIMEOUT_MS) : p);
    if (logoutPending()) return { me: m, offline: false }; // the caller ends the hub's session; nothing is stored
    rememberMe(m);
    await bindUser(m.sub, true);
    setReachable(true);
    return { me: m, offline: false };
  } catch (e) {
    const err = /** @type {any} */ (e);
    if (known && (err.status === 0 || err.status >= 500)) {
      await bindUser(known.sub, false);
      setReachable(false);
      // a late answer still brings the app online
      p.then((m) => { rememberMe(m); setReachable(true); }, () => {});
      return { me: known, offline: true };
    }
    throw e;
  }
}

/** Opens this user's store; with `confirmed` (the hub said who) drops every other user's. */
export async function bindUser(/** @type {string} */ sub, confirmed = false) {
  if (!sub) return;
  let was = null;
  try { was = localStorage.getItem(LS_STORE); } catch (e) { /* private */ }
  if (sub !== user) {
    if (dbp) { const old = await dbp; if (old) old.close(); }
    user = sub;
    dbp = idb.open(PREFIX + userKey(sub)).then(async (db) => {
      const owner = await db.get("meta", "owner");
      if (owner && owner.sub !== sub) {
        // a hash collision with another user's store: start empty
        db.close();
        await idb.drop(PREFIX + userKey(sub));
        db = await idb.open(PREFIX + userKey(sub));
      }
      if (!owner || owner.sub !== sub) {
        // the store had been made before and is gone: the system evicted it (resync follows)
        try { lost = !owner && localStorage.getItem(LS_STORE) === userKey(sub); localStorage.setItem(LS_STORE, userKey(sub)); } catch (e) { /* private */ }
        await db.put("meta", { k: "owner", sub, created: Date.now() });
      }
      const x = await db.get("meta", "excl");
      if (x) excl = { pages: x.pages || [], prefixes: x.prefixes || [] };
      return db;
    }).catch((e) => { console.warn("offline store unavailable", e); return null; });
  }
  if (confirmed) {
    const mine = PREFIX + userKey(sub);
    const all = await idb.names();
    if (all) for (const n of all) if (n.startsWith(PREFIX) && n !== mine) idb.drop(n);
    // another user's marks copies and the views' unscoped per-device state (they name items and folders)
    try {
      for (let i = localStorage.length - 1; i >= 0; i--) {
        const k = localStorage.key(i) || "";
        if ((k.startsWith("mado.kb.marks.") && !k.endsWith("." + userKey(sub))) || (was && was !== userKey(sub) && k.startsWith("mado.kb."))) localStorage.removeItem(k);
      }
    } catch (e) { /* private */ }
  }
  notify();
}

export const currentUser = () => user;
let lost = false;
/** Whether this start found the store emptied by the system (not by a logout). */
export const storeWasLost = () => lost;
/** @returns {Promise<idb.DB|null>} */
async function db() {
  if (!dbp) return null;
  const d = await dbp;
  if (d && d.closed) { const s = user; user = ""; dbp = null; await bindUser(s); return dbp ? await dbp : null; }
  return d;
}

/** Logout and "Delete this device's data": every offline database of this origin, the identity, the per-user caches. */
export async function wipe() {
  const d = dbp ? await dbp.catch(() => null) : null;
  if (d) d.close();
  const mine = user ? PREFIX + userKey(user) : "";
  user = ""; dbp = null; served.clear(); pathOf.clear(); excl = { pages: [], prefixes: [] };
  try {
    localStorage.removeItem(LS_ME); localStorage.removeItem(LS_STORE);
    // the knowledge views' per-device state names items, folders and pages: it goes too
    for (let i = localStorage.length - 1; i >= 0; i--) { const k = localStorage.key(i); if (k && k.startsWith("mado.kb.")) localStorage.removeItem(k); }
  } catch (e) { /* private */ }
  const all = (await idb.names()) || [];
  if (mine && !all.includes(mine)) all.push(mine);
  await Promise.all(all.filter((n) => n.startsWith(PREFIX)).map((n) => idb.drop(n)));
  try {
    // no per-user Cache Storage is written (attachments live in IndexedDB); drop any that a later version might add
    if (typeof caches !== "undefined") for (const k of await caches.keys()) if (k.startsWith("mado-user-")) await caches.delete(k);
  } catch (e) { /* no Cache Storage */ }
  notify();
}

/** A logout made offline: the device data is gone; the hub's session ends at the next start online. */
export function setLogoutPending(/** @type {boolean} */ on) {
  try { if (on) localStorage.setItem(LS_LOGOUT, "1"); else localStorage.removeItem(LS_LOGOUT); } catch (e) { /* private */ }
}
export function logoutPending() { try { return localStorage.getItem(LS_LOGOUT) === "1"; } catch (e) { return false; } }

// --- reachability

export function withTimeout(/** @type {Promise<any>} */ p, /** @type {number} */ ms) {
  return new Promise((ok, bad) => {
    const tm = setTimeout(() => bad(Object.assign(new Error(t("kb.offline.timeout")), { status: 0, timeout: true })), ms);
    p.then((v) => { clearTimeout(tm); ok(v); }, (e) => { clearTimeout(tm); bad(e); });
  });
}

/** True when the browser is offline or the hub stopped answering. */
export const isOffline = () => (typeof navigator !== "undefined" && navigator.onLine === false) || !st.reachable;
export const offlineSince = () => st.since;

export function setReachable(/** @type {boolean} */ ok) {
  if (ok === st.reachable) return;
  st.reachable = ok;
  st.since = ok ? 0 : Date.now();
  if (typeof document !== "undefined") document.documentElement.classList.toggle("mado-offline", isOffline());
  if (ok) { served.clear(); emitFresh("*"); }
  else probe();
  notify();
}

/** While unreachable, asks the hub every 15 s (and on `online` / visibility) until it answers. */
function probe() {
  if (st.probing) return;
  st.probing = true;
  const step = () => {
    if (st.reachable) { st.probing = false; return; }
    if (navigator.onLine === false || document.hidden) { setTimeout(step, 15000); return; }
    withTimeout(get("/api/me"), TIMEOUT_MS).then((m) => { rememberMe(m); st.probing = false; setReachable(true); }, () => setTimeout(step, 15000));
  };
  setTimeout(step, 3000);
}
/** Asks the hub now (the "Reconnect" button, `online`); resolves to whether it answered. */
export async function retryNow() {
  try { const m = await withTimeout(get("/api/me"), TIMEOUT_MS); rememberMe(m); setReachable(true); return true; } catch (e) { setReachable(false); return false; }
}

// --- entries

const K = (/** @type {string} */ kind, /** @type {string} */ key) => kind + "\u0000" + key;
const byteSize = (/** @type {string} */ s) => { try { return new Blob([s]).size; } catch (e) { return s.length * 2; } };

/** The stored entry (with `data` parsed) or null. */
export async function getEntry(/** @type {string} */ kind, /** @type {string} */ key) {
  const d = await db().catch(() => null);
  if (!d) return null;
  const e = await d.get("entries", K(kind, key)).catch(() => null);
  if (!e) return null;
  if (!background && Date.now() - (e.used || 0) > 60000) { e.used = Date.now(); d.put("entries", e).catch(() => {}); }
  return { ...e, data: JSON.parse(e.j) };
}

/**
 * Stores what the hub answered. `o.ver` is the server version or updated time, `o.page`
 * the page id the entry belongs to (for exclusions and eviction), `o.extra` more fields.
 */
export async function putEntry(/** @type {string} */ kind, /** @type {string} */ key, /** @type {any} */ data,
  /** @type {{ver?: any, page?: string, path?: string, extra?: any, pin?: boolean}} */ o = {}) {
  const d = await db().catch(() => null);
  if (!d) return false;
  if (o.page && o.path) pathOf.set(o.page, o.path);
  if (o.page && excluded(o.page)) return false;
  const j = JSON.stringify(data);
  const k = K(kind, key);
  const old = await d.get("entries", k).catch(() => null);
  const e = { k, kind, key, j, ver: o.ver ?? null, page: o.page || "", synced: Date.now(), used: background && old ? old.used : Date.now(),
    size: byteSize(j) + (o.extra ? byteSize(JSON.stringify(o.extra)) : 0),
    pin: o.pin ?? (old ? !!old.pin : false), ...(o.extra || {}) };
  try { await d.put("entries", e); } catch (err) {
    // QuotaExceededError: make room once and retry
    await evict(0.8).catch(() => {});
    try { await d.put("entries", e); } catch (err2) { return false; }
  }
  invalidate();
  return true;
}

export async function delEntries(/** @type {[string, string][]} */ pairs) {
  const d = await db();
  if (d && pairs.length) await d.del("entries", ...pairs.map(([a, b]) => K(a, b)));
  invalidate();
}

/** Every entry without its JSON body: {k, kind, key, ver, page, synced, used, size, pin, …}. */
export async function listEntries() {
  const d = await db().catch(() => null);
  if (!d) return [];
  const out = /** @type {any[]} */ ([]);
  await d.each("entries", (e) => { const { j, ...rest } = e; out.push(rest); });
  return out;
}

let gen = 0;
let background = false;
/** While the background sync runs, its writes do not count as use (eviction goes by the person's use). */
export function setBackground(/** @type {boolean} */ on) { background = on; }
function invalidate() { gen++; notify(); }
/** Bumps whenever the store changes (for the local search index). */
export const generation = () => gen;

/** The full entries of one kind with data (for the search index). */
export async function entriesOf(/** @type {string} */ kind) {
  const d = await db().catch(() => null);
  if (!d) return [];
  return d.byIndex("entries", "kind", kind).catch(() => []);
}

// --- reading through

/** An error for something the views cannot have while offline. */
export function notHere() { return Object.assign(new Error(notHereText()), { status: 0, notHere: true }); }

/**
 * GET through the store. Online: the network with TIMEOUT_MS when a stored copy exists
 * (the copy otherwise), storing the answer; `swr`: the stored copy at once, the network
 * behind it, and onFresh listeners called when the answer differs. Offline: the copy.
 * @param {string} kind @param {string} key @param {() => Promise<any>} fetcher
 * @param {{swr?: boolean, store?: boolean, ver?: (d: any) => any, page?: (d: any) => ({id: string, path?: string}|null), extra?: (d: any) => any, pageID?: string}} [o]
 */
export async function cachedGet(kind, key, fetcher, o = {}) {
  if (!user) return fetcher();
  const save = (/** @type {any} */ data) => {
    if (o.store === false) return Promise.resolve(false);
    const pg = o.page ? o.page(data) : o.pageID ? { id: o.pageID } : null;
    return putEntry(kind, key, data, { ver: o.ver ? o.ver(data) : null, page: pg ? pg.id : "", path: pg ? pg.path : "", extra: o.extra ? o.extra(data) : undefined });
  };
  const fromStore = async () => {
    const e = await getEntry(kind, key);
    if (e) { served.set(K(kind, key), e.synced); notify(); }
    return e;
  };
  const network = () => fetcher().then((data) => { setReachable(true); return data; }, (e) => {
    if (e && (e.status === 0 || e.timeout)) setReachable(false);
    throw e;
  });

  if (isOffline()) {
    const e = await fromStore();
    if (e) return e.data;
    if (navigator.onLine === false) throw notHere();
    // unreachable a while ago: one try, short
    try { const data = await withTimeout(network(), TIMEOUT_MS); save(data); return data; } catch (err) { throw /** @type {any} */ (err).status ? err : notHere(); }
  }
  const cached = await getEntry(kind, key);
  if (cached && o.swr) {
    if (Date.now() - cached.synced > 3000) {
      network().then(async (data) => {
        const j = JSON.stringify(data);
        await save(data);
        served.delete(K(kind, key));
        if (j !== cached.j) emitFresh(kind);
        notify();
      }, (e) => {
        if (e && e.status === 404) delEntries([[kind, key]]);
        else { served.set(K(kind, key), cached.synced); notify(); }
      });
    }
    return cached.data;
  }
  const p = network();
  try {
    const data = await (cached ? withTimeout(p, TIMEOUT_MS) : p);
    await save(data);
    served.delete(K(kind, key));
    return data;
  } catch (e) {
    const err = /** @type {any} */ (e);
    if (err.status === 404 || err.status === 403) { delEntries([[kind, key]]); throw e; }
    if (cached && (err.status === 0 || err.timeout || err.status >= 500)) {
      served.set(K(kind, key), cached.synced); notify();
      if (err.timeout) p.then((data) => save(data), () => {});
      return cached.data;
    }
    if (err.status === 0 && !cached) throw notHere();
    throw e;
  }
}

/** The background sync's GET: the network only, stored, and onFresh listeners told when it changed. */
export async function refresh(/** @type {string} */ kind, /** @type {string} */ key, /** @type {() => Promise<any>} */ fetcher, /** @type {any} */ o = {}) {
  const old = await getEntry(kind, key);
  const data = await withTimeout(fetcher(), 30000);
  const j = JSON.stringify(data);
  await putEntry(kind, key, data, o);
  served.delete(K(kind, key));
  if (!old || old.j !== j) emitFresh(kind);
  return data;
}

/** Forgets which stored copies the current view was given (on every navigation). */
export function beginView() { served.clear(); notify(); }
/** The oldest sync time among the stored copies this view shows (0 when none). */
export function servedSince() {
  let t = 0;
  for (const v of served.values()) if (!t || v < t) t = v;
  return t;
}

// --- meta: pins, exclusions, settings, sync state

export async function getMeta(/** @type {string} */ k, /** @type {any} */ dflt) {
  const d = await db().catch(() => null);
  const v = d ? await d.get("meta", k).catch(() => null) : null;
  return v ? v.v : dflt;
}
export async function setMeta(/** @type {string} */ k, /** @type {any} */ v) {
  const d = await db();
  if (!d) return;
  await d.put("meta", { k, v });
  notify();
}

/** @typedef {{maps: string[], folders: string[], pages: string[], sessions: string[]}} Pins */
/** @returns {Promise<Pins>} */
export async function pins() {
  const p = await getMeta("pins", null);
  return { maps: [], folders: [], pages: [], sessions: [], ...(p || {}) };
}
/** Pins or unpins one map, folder (path prefix), page or session. */
export async function setPin(/** @type {"maps"|"folders"|"pages"|"sessions"} */ what, /** @type {string} */ id, /** @type {boolean} */ on) {
  const p = await pins();
  const set = new Set(p[what]);
  if (on) set.add(id); else set.delete(id);
  p[what] = [...set];
  await setMeta("pins", p);
  if (!on && what === "sessions") await delEntries([["transcript", id]]);
}

export const exclusions = () => ({ pages: [...excl.pages], prefixes: [...excl.prefixes] });
/** Whether page `id` must not be kept on this device (by its id or a folder prefix). */
export function excluded(/** @type {string} */ id) {
  if (excl.pages.includes(id)) return true;
  const p = pathOf.get(id);
  return !!p && excl.prefixes.some((x) => p === x || p.startsWith(x.endsWith("/") ? x : x + "/"));
}
export function notePath(/** @type {string} */ id, /** @type {string} */ path) { if (id && path) pathOf.set(id, path); }
/** Adds or removes an exclusion and deletes what it now covers. */
export async function setExcluded(/** @type {"pages"|"prefixes"} */ what, /** @type {string} */ v, /** @type {boolean} */ on) {
  const set = new Set(excl[what]);
  if (on) set.add(v); else set.delete(v);
  excl = { ...excl, [what]: [...set] };
  const d = await db();
  if (d) await d.put("meta", { k: "excl", ...excl });
  if (on) await purgeExcluded();
  notify();
}
async function purgeExcluded() {
  const d = await db();
  if (!d) return;
  const gone = (await listEntries()).filter((e) => e.page && excluded(e.page)).map((e) => e.k);
  if (gone.length) await d.del("entries", ...gone);
  const blobs = /** @type {any[]} */ (await d.all("blobs").catch(() => []));
  const bg = blobs.filter((b) => excluded(b.page)).map((b) => b.k);
  if (bg.length) await d.del("blobs", ...bg);
  invalidate();
}

export async function budget() { return getMeta("budget", DEFAULT_BUDGET); }

// --- attachments (blobs, pinned pages only)

export async function putBlob(/** @type {string} */ page, /** @type {string} */ name, /** @type {Blob} */ blob, /** @type {number} */ created) {
  const d = await db();
  if (!d || excluded(page)) return;
  await d.put("blobs", { k: page + "/" + name, page, name, type: blob.type, size: blob.size, blob, created, synced: Date.now() });
  invalidate();
}
export async function getBlob(/** @type {string} */ page, /** @type {string} */ name) {
  const d = await db().catch(() => null);
  return d ? d.get("blobs", page + "/" + name).catch(() => null) : null;
}
/** Blob records without the bytes. */
export async function listBlobs() {
  const d = await db().catch(() => null);
  if (!d) return [];
  const out = /** @type {any[]} */ ([]);
  await d.each("blobs", (b) => { const { blob, ...rest } = b; out.push(rest); });
  return out;
}
export async function delBlobs(/** @type {string[]} */ keys) {
  const d = await db();
  if (d && keys.length) await d.del("blobs", ...keys);
  invalidate();
}

// --- usage and eviction

/** Bytes in the store by kind, plus the browser's estimate for the origin. */
export async function usage() {
  const es = await listEntries(), bs = await listBlobs();
  /** @type {Record<string, {n: number, bytes: number}>} */
  const by = {};
  let total = 0;
  for (const e of es) { const b = by[e.kind] || (by[e.kind] = { n: 0, bytes: 0 }); b.n++; b.bytes += e.size || 0; total += e.size || 0; }
  for (const x of bs) { const b = by.attachment || (by.attachment = { n: 0, bytes: 0 }); b.n++; b.bytes += x.size || 0; total += x.size || 0; }
  /** @type {any} */
  let est = null;
  try { if (navigator.storage && navigator.storage.estimate) est = await navigator.storage.estimate(); } catch (e) { est = null; }
  return { total, by, budget: await budget(), estimate: est };
}

/**
 * Removes least recently used entries that are not pinned until the store is under
 * `fraction` of the budget; a page's records and history go with it. Answers what went.
 */
export async function evict(fraction = 1) {
  const d = await db();
  if (!d) return 0;
  const limit = (await budget()) * fraction;
  const es = await listEntries(), bs = await listBlobs();
  let total = es.reduce((n, e) => n + (e.size || 0), 0) + bs.reduce((n, b) => n + (b.size || 0), 0);
  if (total <= limit) return 0;
  const cands = es.filter((e) => !e.pin && !INFRA.has(e.kind)).sort((a, b) => (a.used || 0) - (b.used || 0));
  const drop = /** @type {string[]} */ ([]);
  const dropBlobs = /** @type {string[]} */ ([]);
  for (const e of cands) {
    if (total <= limit) break;
    if (drop.includes(e.k)) continue;
    const group = e.page && e.kind === "page" ? es.filter((x) => x.page === e.page && !x.pin) : [e];
    for (const g of group) if (!drop.includes(g.k)) { drop.push(g.k); total -= g.size || 0; }
    if (e.kind === "page") for (const b of bs) if (b.page === e.page) { dropBlobs.push(b.k); total -= b.size || 0; }
  }
  if (drop.length) await d.del("entries", ...drop);
  if (dropBlobs.length) await d.del("blobs", ...dropBlobs);
  invalidate();
  return drop.length;
}

/** Sets the pin flag of exactly these entry keys (kind, key) and clears it elsewhere. */
export async function setPinned(/** @type {Set<string>} */ keys) {
  const d = await db();
  if (!d) return;
  const t = /** @type {any[]} */ ([]);
  await d.each("entries", (e) => {
    const want = keys.has(e.k);
    if (!!e.pin !== want) t.push({ ...e, pin: want });
  });
  if (t.length) await d.put("entries", ...t);
}
export const entryKey = K;

/** A sync found these entries unchanged on the hub: they count as synced now. */
export async function markSynced(/** @type {Set<string>} */ keys) {
  const d = await db();
  if (!d || !keys.size) return;
  const t = /** @type {any[]} */ ([]);
  const now = Date.now();
  await d.each("entries", (e) => { if (keys.has(e.k)) t.push({ ...e, synced: now }); });
  if (t.length) await d.put("entries", ...t);
}

// --- persistence

/** Asks the browser to keep the store under storage pressure; answers what it granted (null: no API). */
export async function persist() {
  try {
    if (!navigator.storage || !navigator.storage.persist) return null;
    if (await navigator.storage.persisted()) return true;
    const ok = await navigator.storage.persist();
    await setMeta("persist", { asked: Date.now(), granted: ok });
    return ok;
  } catch (e) { return null; }
}
export async function persisted() {
  try { return navigator.storage && navigator.storage.persisted ? await navigator.storage.persisted() : null; } catch (e) { return null; }
}

if (typeof window !== "undefined") {
  const upd = () => { document.documentElement.classList.toggle("mado-offline", isOffline()); notify(); };
  window.addEventListener("online", () => { upd(); retryNow(); });
  window.addEventListener("offline", () => { upd(); probe(); });
  document.addEventListener("visibilitychange", () => { if (!document.hidden && !st.reachable) retryNow(); });
}
