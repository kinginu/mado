// The explorer's folder tree as data (DESIGN §37.4): the tree from the folder and page
// lists, the visible rows for the open folders and a filter, and keyboard moves. No DOM.

const dirOf = (/** @type {string} */ path) => path.split("/").slice(0, -1).join("/");

/**
 * @typedef {{path: string, name: string, num?: string, title?: string, folders: TNode[], pages: any[], total: number, unread: number}} TNode
 * @typedef {{key: string, kind: "f"|"p"|"v", depth: number, path: string, id: string, title: string, open: boolean, unread: number, count: number, type: string, view?: string, mount?: string}} Row
 * @typedef {{view: string, id?: string, title?: string}} VNode
 */

const LS_ORDER = "mado.folder_order";
/** The user's order of top-level folders (GET /api/me folder_order), mirrored on this device for offline use. */
export function folderOrder() {
  try { const v = JSON.parse(localStorage.getItem(LS_ORDER) || "[]"); return Array.isArray(v) ? v : []; } catch (e) { return []; }
}
export function setFolderOrder(/** @type {string[]|undefined} */ order) {
  if (!Array.isArray(order)) return;
  try { localStorage.setItem(LS_ORDER, JSON.stringify(order)); } catch (e) { /* private mode */ }
}

/**
 * Items ordered by their top-level folder (DESIGN §41.3): those in `order` first in that
 * order, the rest after in their given order. Stable, so sub-folders keep theirs.
 */
export function orderTop(/** @type {any[]} */ items, /** @type {string[]} */ order, key = (/** @type {any} */ x) => x.path) {
  const rank = new Map(order.map((n, i) => [n, i]));
  const r = (/** @type {any} */ x) => { const v = rank.get(String(key(x)).split("/")[0]); return v === undefined ? order.length : v; };
  return items.map((x, i) => [r(x), i, x]).sort((a, b) => a[0] - b[0] || a[1] - b[1]).map((e) => e[2]);
}

/**
 * The tree: every folder of `folders` (GET /api/kb/folders), every page under its folder,
 * unread section counts summed upwards from `unread` ({page_id: {unread}}); top-level folders
 * in the user's order.
 * @returns {TNode}
 */
export function buildTree(/** @type {any[]} */ folders, /** @type {any[]} */ pages, /** @type {Record<string, any>} */ unread = {}, /** @type {string[]} */ extra = [],
  /** @type {string[]} */ order = folderOrder()) {
  /** @type {Map<string, TNode>} */
  const by = new Map([["", { path: "", name: "", folders: [], pages: [], total: 0, unread: 0 }]]);
  const ensure = (/** @type {string} */ path) => {
    let n = by.get(path);
    if (n) return n;
    n = { path, name: path.split("/").pop() || path, folders: [], pages: [], total: 0, unread: 0 };
    by.set(path, n);
    ensure(dirOf(path)).folders.push(n);
    return n;
  };
  for (const f of folders) {
    const n = ensure(f.path);
    if (f.num) { n.num = f.num; n.title = f.title; }
  }
  // folders that hold only sessions or a mount, in name order among the others
  const known = new Set(by.keys());
  const resort = new Set();
  for (const p of extra) if (p && !known.has(p)) { ensure(p); for (let d = dirOf(p); ; d = dirOf(d)) { resort.add(d); if (!d) break; } }
  for (const d of resort) { const n = by.get(d); if (n) n.folders.sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true })); }
  for (const p of pages) {
    const dir = dirOf(p.path || "");
    ensure(dir).pages.push(p);
    const u = (unread[p.id] || {}).unread || 0;
    for (let d = dir; ; d = dirOf(d)) {
      const n = /** @type {TNode} */ (by.get(d));
      n.total++; n.unread += u;
      if (!d) break;
    }
  }
  const root = /** @type {TNode} */ (by.get(""));
  root.folders = orderTop(root.folders, order);
  return root;
}

/** The folder node at path, or null. */
export function findFolder(/** @type {TNode} */ root, /** @type {string} */ path) {
  if (!path) return root;
  let n = root;
  for (const seg of path.split("/")) {
    const next = n.folders.find((f) => f.name === seg);
    if (!next) return null;
    n = next;
  }
  return n;
}

/** Every page under a folder, depth first. */
export function pagesUnder(/** @type {TNode} */ n) {
  /** @type {any[]} */
  const out = [];
  const walk = (/** @type {TNode} */ x) => { out.push(...x.pages); x.folders.forEach(walk); };
  walk(n);
  return out;
}

/** The folders a path lies in, outermost first ("a/b/c" → a, a/b). */
export function ancestors(/** @type {string} */ path) {
  const parts = path.split("/");
  return parts.slice(0, -1).map((_, i) => parts.slice(0, i + 1).join("/"));
}

const hit = (/** @type {string} */ s, /** @type {string} */ q) => (s || "").toLowerCase().includes(q);

/**
 * The rows to show: folders in `open` are expanded; a filter (lower-case substring of
 * page titles and folder names) expands every folder that has a match and shows a
 * matching folder's pages whole.
 * @returns {Row[]}
 */
export function visibleRows(/** @type {TNode} */ root, /** @type {Set<string>} */ open, filter = "", /** @type {Record<string, any>} */ unread = {},
  /** @type {Map<string, VNode[]>} */ views = new Map(), /** @type {Map<string, string>} */ mounts = new Map()) {
  const q = filter.trim().toLowerCase();
  /** @type {Row[]} */
  const rows = [];
  /** @returns {boolean} */
  const has = (/** @type {TNode} */ n) => !q || hit(n.name, q) || n.pages.some((p) => hit(p.title, q)) || n.folders.some(has);
  const walk = (/** @type {TNode} */ n, /** @type {number} */ depth, /** @type {boolean} */ whole) => {
    if (!q) { // view nodes: not pages, not searched
      for (const v of views.get(n.path) || []) {
        rows.push({ key: "v:" + n.path + ":" + v.view + (v.id ? ":" + v.id : ""), kind: "v", depth, path: n.path, id: v.id || "", title: v.title || "",
          open: false, unread: 0, count: 0, type: "", view: v.view });
      }
    }
    for (const f of n.folders) {
      if (!whole && !has(f)) continue;
      const isOpen = q ? true : open.has(f.path);
      rows.push({ key: "f:" + f.path, kind: "f", depth, path: f.path, id: "", title: f.title || f.name, open: isOpen, unread: f.unread, count: f.total, type: "",
        mount: mounts.get(f.path) });
      if (isOpen) walk(f, depth + 1, whole || (!!q && hit(f.name, q)));
    }
    for (const p of n.pages) {
      if (q && !whole && !hit(p.title, q)) continue;
      rows.push({ key: "p:" + p.id, kind: "p", depth, path: p.path, id: p.id, title: p.title || (p.path || "").split("/").pop(),
        open: false, unread: (unread[p.id] || {}).unread || 0, count: 0, type: p.type || "" });
    }
  };
  walk(root, 0, false);
  return rows;
}

/**
 * The next cursor and what to do for a key: {cursor, toggle?: path, open?: path, activate?: row}.
 * Up and Down move; Right opens a folder or steps into it; Left closes it or goes to the parent;
 * Enter activates.
 */
export function keyMove(/** @type {Row[]} */ rows, /** @type {string} */ cursor, /** @type {string} */ key) {
  const i = Math.max(0, rows.findIndex((r) => r.key === cursor));
  const r = rows[i];
  if (!r) return { cursor };
  switch (key) {
    case "ArrowDown": return { cursor: rows[Math.min(rows.length - 1, i + 1)].key };
    case "ArrowUp": return { cursor: rows[Math.max(0, i - 1)].key, top: i === 0 };
    case "ArrowRight":
      if (r.kind !== "f") return { cursor };
      if (!r.open) return { cursor, open: r.path };
      return { cursor: rows[i + 1] && rows[i + 1].depth > r.depth ? rows[i + 1].key : cursor };
    case "ArrowLeft":
      if (r.kind === "f" && r.open) return { cursor, close: r.path };
      for (let k = i - 1; k >= 0; k--) if (rows[k].depth < r.depth) return { cursor: rows[k].key };
      return { cursor };
    case "Enter": return { cursor, activate: r };
  }
  return { cursor };
}

/** Each project page's folder (DESIGN §38.1, the hub's projectFolders). */
export function projectFolders(/** @type {any[]} */ pages) {
  /** @type {Record<string, number>} */
  const byDir = {};
  for (const p of pages) if (p.type === "project") byDir[dirOf(p.path)] = (byDir[dirOf(p.path)] || 0) + 1;
  /** @type {Record<string, string>} */
  const out = {};
  for (const p of pages) {
    if (p.type !== "project") continue;
    const dir = dirOf(p.path);
    out[p.id] = !dir || byDir[dir] > 1 ? p.path : dir;
  }
  return out;
}

/**
 * The view nodes of every folder (DESIGN §41.3): Sessions where sessions live, a project's
 * Work, Sessions and map, maps in their folders, a mount's own views, and the root's
 * All sessions. Returns folder path → nodes, and the mounted folders.
 */
export function viewNodes(/** @type {{pages: any[], sessions: any[], maps: any[], mounts: any[], projectMaps?: Record<string, any>, feats?: Record<string, boolean>}} */ d) {
  /** @type {Map<string, VNode[]>} */
  const out = new Map();
  const add = (/** @type {string} */ path, /** @type {VNode} */ v) => {
    const l = out.get(path) || [];
    if (!l.some((x) => x.view === v.view && (x.id || "") === (v.id || ""))) l.push(v);
    out.set(path, l);
  };
  const feats = d.feats || {};
  /** @type {Map<string, string>} */
  const mounts = new Map((d.mounts || []).map((m) => [m.path, m.view]));
  const mapsMount = (d.mounts || []).find((m) => m.view === "maps");
  add("", { view: "sessions" });
  const pf = projectFolders(d.pages);
  for (const [pid, dir] of Object.entries(pf)) {
    add(dir, { view: "work", id: pid });
    add(dir, { view: "sessions" });
    const pm = (d.projectMaps || {})[pid];
    if (pm && pm.map_id) add(dir, { view: "map", id: pm.map_id, title: pm.map_title });
  }
  for (const s of d.sessions) if (s.home) add(s.home, { view: "sessions" });
  // a map shows in its folder; one without a folder under the Maps mount
  for (const m of d.maps) {
    const at = m.folder || (mapsMount ? mapsMount.path : "");
    if (at) add(at, { view: "map", id: m.id, title: m.title_ja || m.title_en || m.id });
  }
  for (const m of d.mounts || []) {
    if (m.view === "life") { add(m.path, { view: "today" }); add(m.path, { view: "records" }); add(m.path, { view: "location" }); }
    if (m.view === "inbox") {
      if (feats.inbox) add(m.path, { view: "inbox" });
      if (feats.records) add(m.path, { view: "work" });
      add(m.path, { view: "unfiled" });
    }
  }
  return { views: out, mounts };
}

const LS = "mado.explorer";
/** The explorer's saved state: open folders, the tree mode, the right column. */
export function loadState() {
  /** @type {{open: string[], mode: string, right: boolean, maps: string[]}} */
  let s = { open: [], mode: "folders", right: true, maps: [] };
  try { s = { ...s, ...JSON.parse(localStorage.getItem(LS) || "{}") }; } catch (e) { /* private mode */ }
  return s;
}
export function saveState(/** @type {any} */ s) {
  try { localStorage.setItem(LS, JSON.stringify(s)); } catch (e) { /* private mode */ }
}
