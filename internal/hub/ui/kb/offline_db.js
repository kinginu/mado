// A small promise wrapper over IndexedDB for the offline store (DESIGN §33.22): one
// database per user, three object stores, nothing else. No library.
import { t } from "../i18n.js";

/** @param {IDBRequest} r @returns {Promise<any>} */
export function req(r) {
  return new Promise((ok, bad) => { r.onsuccess = () => ok(r.result); r.onerror = () => bad(r.error); });
}

/** Resolves when the transaction commits (or rejects when it aborts). */
function done(/** @type {IDBTransaction} */ t) {
  return new Promise((ok, bad) => { t.oncomplete = () => ok(undefined); t.onerror = () => bad(t.error); t.onabort = () => bad(t.error || new Error("aborted")); });
}

export const STORES = /** @type {const} */ (["entries", "blobs", "meta"]);

/** Opens (creating when new) the database `name`. */
export function open(/** @type {string} */ name) {
  return new Promise((ok, bad) => {
    let r;
    try { r = indexedDB.open(name, 1); } catch (e) { bad(e); return; }
    r.onupgradeneeded = () => {
      const db = r.result;
      if (!db.objectStoreNames.contains("entries")) db.createObjectStore("entries", { keyPath: "k" }).createIndex("kind", "kind");
      if (!db.objectStoreNames.contains("blobs")) db.createObjectStore("blobs", { keyPath: "k" }).createIndex("page", "page");
      if (!db.objectStoreNames.contains("meta")) db.createObjectStore("meta", { keyPath: "k" });
    };
    r.onsuccess = () => ok(new DB(r.result));
    r.onerror = () => bad(r.error);
    r.onblocked = () => bad(new Error(t("kb.offline.db_blocked")));
  });
}

export class DB {
  constructor(/** @type {IDBDatabase} */ db) {
    this.db = db;
    // another tab deleting the database (a logout) closes ours
    db.onversionchange = () => { db.close(); this.closed = true; };
    this.closed = false;
  }
  /** @param {string} store @param {any} key */
  get(store, key) { return req(this.db.transaction(store).objectStore(store).get(key)); }
  /** @param {string} store */
  all(store) { return req(this.db.transaction(store).objectStore(store).getAll()); }
  /** @param {string} store @param {string} index @param {any} value */
  byIndex(store, index, value) { return req(this.db.transaction(store).objectStore(store).index(index).getAll(value)); }
  /** @param {string} store */
  count(store) { return req(this.db.transaction(store).objectStore(store).count()); }
  /** @param {string} store @param {any[]} values */
  async put(store, ...values) {
    const t = this.db.transaction(store, "readwrite");
    const s = t.objectStore(store);
    for (const v of values) s.put(v);
    await done(t);
  }
  /** @param {string} store @param {any[]} keys */
  async del(store, ...keys) {
    const t = this.db.transaction(store, "readwrite");
    const s = t.objectStore(store);
    for (const k of keys) s.delete(k);
    await done(t);
  }
  /** Reads every record's small fields (the whole record: IndexedDB has no projection). */
  async each(/** @type {string} */ store, /** @type {(v: any) => void} */ fn) {
    const t = this.db.transaction(store);
    const r = t.objectStore(store).openCursor();
    await new Promise((ok, bad) => {
      r.onsuccess = () => { const c = r.result; if (!c) { ok(undefined); return; } fn(c.value); c.continue(); };
      r.onerror = () => bad(r.error);
    });
  }
  close() { this.db.close(); this.closed = true; }
}

/** Deletes a database; resolves even when blocked (it is then deleted once the other tab closes it). */
export function drop(/** @type {string} */ name) {
  return new Promise((ok) => {
    let r;
    try { r = indexedDB.deleteDatabase(name); } catch (e) { ok(false); return; }
    r.onsuccess = () => ok(true);
    r.onerror = () => ok(false);
    r.onblocked = () => ok(false);
  });
}

/** Names of the databases of this origin, or null where the browser cannot list them. */
export async function names() {
  try {
    if (!indexedDB.databases) return null;
    return (await indexedDB.databases()).map((d) => d.name || "").filter(Boolean);
  } catch (e) { return null; }
}
