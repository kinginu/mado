// Background sync of the offline store (DESIGN §33.22). iOS has no Background Sync, so it
// runs in the page while the app is open and the hub answers: at start, on reconnect,
// every 10 minutes while visible and on "Sync now". Only changed entries are fetched
// (versions from the pages and maps lists, `after` cursors for transcripts); every page
// stored is a finished step, so an interrupted run resumes where it stopped.
import { get } from "../api.js";
import * as off from "./offline.js";
import * as F from "./offline_fetch.js";
import * as marks from "./marks.js";
import { itemTargets } from "./page_body.js";
import { t } from "../i18n.js";

const enc = encodeURIComponent;
const EVERY_MS = 10 * 60 * 1000;
const RESUME_PAGES = 10;
export const ATTACH_MAX = 10 * 1024 * 1024; // one attachment
export const ATTACH_TOTAL = 100 * 1024 * 1024; // all attachments, within the budget

const st = { running: false, phase: "", done: 0, total: 0, error: "", last: 0, tried: 0, stop: false };
/** @type {Set<() => void>} */
const listeners = new Set();
function notify() { for (const f of [...listeners]) { try { f(); } catch (e) { console.error(e); } } }
export function subscribe(/** @type {() => void} */ fn) { listeners.add(fn); return () => { listeners.delete(fn); }; }
/** {running, phase, done, total, error, last} */
export const progress = () => ({ ...st });
/** A sync phase's name for people. */
export const phaseName = (/** @type {string} */ p) => ({ marks: t("kb.sync.marks"), lists: t("kb.sync.lists"), maps: t("kb.sync.maps"), pages: t("kb.sync.pages"),
  chats: t("kb.sync.chats"), attachments: t("kb.sync.attachments"), evict: t("kb.sync.evict") })[p] || p;

/** The item a page describes: the page's own, else its article's data-item. */
function pageItem(/** @type {any} */ d) {
  if (d.page.item) return d.page.item;
  const m = /<article\b[^>]*\bdata-item="([^"]+)"/.exec(d.page.html || "");
  return m ? m[1] : "";
}

/**
 * Fetches everything the page view reads for page `id` (as kb_page.js loads it), so the
 * page opens offline with its mini-maps, 関連, record tables and history.
 */
export async function prefetchPage(/** @type {string} */ id) {
  const d = await F.getPage(id);
  const item = pageItem(d);
  const html = d.page.html || "";
  const mapIDs = [...new Set((d.placements || []).filter((/** @type {any} */ p) => p.item_id === item).map((/** @type {any} */ p) => p.map_id))];
  const [views, , , prov] = await Promise.all([
    Promise.all(mapIDs.map((m) => F.getMap(m).catch(() => null))).then((vs) => vs.filter(Boolean)),
    item ? F.getItem(item).catch(() => null) : null,
    /data-(record|pages)=/.test(html) ? F.pageRecords(id).catch(() => null) : null,
    F.pageProvenance(id).catch(() => ({ events: [] })),
  ]);
  const refs = [...html.matchAll(/href="item:([a-z0-9][a-z0-9-]*)"/g)].map((m) => m[1]);
  const secItems = [...html.matchAll(/<section\b[^>]*\bdata-item="([^"]+)"/g)].flatMap((m) => m[1].split(/\s+/));
  await itemTargets(views, d.links, [...refs, ...secItems]).catch(() => null);
  const sids = [...new Set((prov.events || []).map((/** @type {any} */ e) => e.session_id).filter(Boolean))];
  await Promise.all(sids.map((s) => F.sessionSummary(s).catch(() => null)));
  return d;
}

/** Fetches the transcript of a pinned session: its detail and every block after the stored cursor. */
export async function syncTranscript(/** @type {string} */ id) {
  const e = await off.getEntry("transcript", id);
  const old = e ? e.data : { blocks: [], last: 0 };
  const det = await get("/api/sessions/" + enc(id));
  const blocks = old.blocks.slice();
  let last = old.last || 0;
  for (let i = 0; i < 200; i++) {
    const r = await get(`/api/sessions/${enc(id)}/blocks?after=${last}`);
    blocks.push(...(r.blocks || []));
    if (!r.last || r.last === last) break;
    last = r.last;
    if (!r.more) break;
  }
  if (!e || last !== old.last || JSON.stringify(det.session) !== JSON.stringify(old.session)) {
    await off.putEntry("transcript", id, { session: det.session, blocks, last }, { pin: true, ver: last });
    off.emitFresh("transcript");
  }
}

/** Runs fn over xs, n at a time, stopping early when the hub goes away. */
async function each(/** @type {any[]} */ xs, /** @type {number} */ n, /** @type {(x: any) => Promise<any>} */ fn) {
  let i = 0;
  await Promise.all(Array.from({ length: Math.min(n, xs.length) }, async () => {
    while (i < xs.length && !st.stop && !off.isOffline()) {
      const x = xs[i++];
      try { await fn(x); } catch (e) { if (/** @type {any} */ (e).status === 0) throw e; }
      st.done++; notify();
    }
  }));
}

const underPrefix = (/** @type {string} */ path, /** @type {string} */ pre) => path === pre || path.startsWith(pre.endsWith("/") ? pre : pre + "/");

/**
 * One sync run: marks, the lists, then the pages and maps that are pinned, opened before,
 * or on the continue-reading list and changed since they were stored; pinned transcripts and
 * attachments; then eviction to the budget.
 */
export async function runSync() {
  if (st.running || off.isOffline() || !off.currentUser()) return;
  off.setBackground(true);
  Object.assign(st, { tried: Date.now(), running: true, phase: "marks", done: 0, total: 0, error: "", stop: false });
  notify();
  try {
    await marks.sync();
    st.phase = "lists"; notify();
    const [pl, , ml] = await Promise.all([
      off.refresh("pages", "", () => get("/api/kb/pages")),
      off.refresh("folders", "", () => get("/api/kb/folders")),
      off.refresh("maps", "", () => get("/api/kb/maps")),
      off.refresh("unread", "|0", () => get("/api/kb/marks/unread")),
      off.refresh("unread", "|1", () => get("/api/kb/marks/unread?sections=1")),
      off.refresh("items", "", () => get("/api/kb/items")),
      off.refresh("shared", "2", () => get("/api/kb/aggregate/shared?min=2")).catch(() => null),
      off.refresh("ksessions", "", () => get("/api/kb/sessions")).catch(() => null),
    ]);
    const pages = /** @type {any[]} */ (pl.pages || []);
    for (const p of pages) off.notePath(p.id, p.path);
    const byID = new Map(pages.map((p) => [p.id, p]));
    const maps = /** @type {any[]} */ (ml.maps || []);
    const pin = await off.pins();
    const entries = await off.listEntries();
    const cachedPage = new Map(entries.filter((e) => e.kind === "page").map((e) => [e.key, e]));
    const cachedMaps = new Set(entries.filter((e) => e.kind === "map").map((e) => e.key));

    // pages gone from the hub leave the device
    const gone = entries.filter((e) => e.page && !byID.has(e.page)).map((e) => /** @type {[string, string]} */ ([e.kind, e.key]));
    if (gone.length) await off.delEntries(gone);

    st.phase = "maps"; notify();
    const mapIDs = maps.map((m) => m.id).filter((id) => pin.maps.includes(id) || cachedMaps.has(id));
    /** @type {Map<string, any>} */
    const views = new Map();
    await each(maps.map((m) => m.id), 3, async (id) => {
      await off.refresh("counts", id, () => get("/api/kb/aggregate/maps/" + enc(id)));
      if (mapIDs.includes(id)) views.set(id, await off.refresh("map", id, () => get("/api/kb/maps/" + enc(id)), { ver: maps.find((m) => m.id === id).updated_at }));
    });

    // which pages to keep
    const want = new Set();
    const pinnedPages = new Set(pin.pages);
    for (const id of pin.maps) {
      const v = views.get(id);
      for (const n of Object.values((v && v.nodes) || {})) if (/** @type {any} */ (n).page_id) pinnedPages.add(/** @type {any} */ (n).page_id);
    }
    for (const p of pages) if (pin.folders.some((f) => underPrefix(p.path, f))) pinnedPages.add(p.id);
    for (const id of pinnedPages) want.add(id);
    for (const p of marks.positions().slice(0, RESUME_PAGES)) want.add(p.page_id);
    for (const id of cachedPage.keys()) want.add(id);
    const todo = [...want].filter((id) => byID.has(id) && !off.excluded(id)).filter((id) => {
      const e = cachedPage.get(id), p = byID.get(id);
      return !e || !e.ver || e.ver.version !== p.version || e.ver.updated_at !== p.updated_at;
    });
    // pinned first, then the rest; most recently updated first within each
    todo.sort((a, b) => (pinnedPages.has(b) ? 1 : 0) - (pinnedPages.has(a) ? 1 : 0) || byID.get(b).updated_at - byID.get(a).updated_at);
    st.phase = "pages"; st.done = 0; st.total = todo.length; notify();
    await each(todo, 2, (id) => prefetchPage(id));
    if (!st.stop && !off.isOffline()) {
      // what the lists showed unchanged is as fresh as this run
      const same = new Set();
      for (const e of await off.listEntries()) {
        if ((e.page && want.has(e.page) && !todo.includes(e.page)) || e.kind === "item") same.add(e.k);
      }
      await off.markSynced(same);
    }

    st.phase = "chats"; st.done = 0; st.total = pin.sessions.length; notify();
    await each(pin.sessions, 1, (id) => syncTranscript(id));

    st.phase = "attachments"; notify();
    await syncAttachments([...pinnedPages]);

    // pinned entries are never evicted: the pinned pages with what they read, pinned maps
    const keep = new Set();
    const K = off.entryKey;
    for (const id of pinnedPages) for (const k of ["page", "records", "prov"]) keep.add(K(k, id));
    const all = await off.listEntries();
    for (const e of all) {
      if (e.page && pinnedPages.has(e.page)) keep.add(e.k);
      if (e.kind === "map" && (pin.maps.includes(e.key))) keep.add(e.k);
      if (e.kind === "transcript") keep.add(e.k);
    }
    await off.setPinned(keep);
    st.phase = "evict"; notify();
    await off.evict();
    if (!st.stop && !off.isOffline()) {
      st.last = Date.now();
      await off.setMeta("sync", { last: st.last, pages: [...want].length });
    }
  } catch (e) {
    st.error = /** @type {any} */ (e).message || String(e);
  } finally {
    off.setBackground(false);
    st.running = false; st.phase = ""; notify();
  }
}

/** Attachments of pinned pages, each up to ATTACH_MAX and all up to ATTACH_TOTAL; others are dropped. */
async function syncAttachments(/** @type {string[]} */ pinned) {
  const have = await off.listBlobs();
  const haveBy = new Map(have.map((b) => [b.k, b]));
  const keepKeys = new Set();
  let total = 0;
  const list = [];
  for (const id of pinned) {
    const e = await off.getEntry("page", id);
    for (const a of (e && e.data.attachments) || []) list.push({ page: id, ...a });
  }
  st.done = 0; st.total = list.length; notify();
  await each(list, 1, async (a) => {
    const k = a.page + "/" + a.name;
    if (a.size > ATTACH_MAX || total + a.size > ATTACH_TOTAL) return;
    total += a.size;
    keepKeys.add(k);
    const h = haveBy.get(k);
    if (h && h.created === a.created_at && h.size === a.size) return;
    const r = await fetch("/api/kb/pages/" + enc(a.page) + "/attachments/" + enc(a.name), { credentials: "same-origin" });
    if (!r.ok) return;
    await off.putBlob(a.page, a.name, await r.blob(), a.created_at);
  });
  if (!st.stop) await off.delBlobs(have.filter((b) => !keepKeys.has(b.k)).map((b) => b.k));
}

/** Pins one thing and syncs at once (a person's tap: also the moment to ask for persistent storage). */
export async function pinAndSync(/** @type {"maps"|"folders"|"pages"|"sessions"} */ what, /** @type {string} */ id, /** @type {boolean} */ on) {
  await off.setPin(what, id, on);
  if (on) off.persist();
  if (on) runSync();
}

/** After the user is known: the last sync time from the store, and a first run soon. */
export async function start() {
  const m = await off.getMeta("sync", null);
  st.last = (m && m.last) || 0;
  notify();
  if (!off.isOffline()) setTimeout(() => runSync(), 3000);
}

export function stopSync() { st.stop = true; notify(); }

if (typeof window !== "undefined") {
  let timer = 0;
  const later = (/** @type {number} */ ms) => { clearTimeout(timer); timer = setTimeout(() => { if (!document.hidden) runSync(); }, ms); };
  // a reconnect: send the queued marks, then refresh what changed
  off.subscribe(() => { if (!off.isOffline() && off.currentUser() && !st.running && Date.now() - st.tried > 60000) later(2000); });
  setInterval(() => { if (!document.hidden && !off.isOffline()) runSync(); }, EVERY_MS);
  document.addEventListener("visibilitychange", () => { if (!document.hidden && Date.now() - st.last > EVERY_MS) later(1500); });
}
