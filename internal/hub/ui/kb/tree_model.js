// The explorer's folder tree as data (DESIGN §37.4): the tree from the folder and page
// lists, the visible rows for the open folders and a filter, and keyboard moves. No DOM.

const dirOf = (/** @type {string} */ path) => path.split("/").slice(0, -1).join("/");

/**
 * @typedef {{path: string, name: string, num?: string, title?: string, folders: TNode[], pages: any[], total: number, unread: number}} TNode
 * @typedef {{key: string, kind: "f"|"p", depth: number, path: string, id: string, title: string, open: boolean, unread: number, count: number, type: string}} Row
 */

/**
 * The tree: every folder of `folders` (GET /api/kb/folders), every page under its folder,
 * unread section counts summed upwards from `unread` ({page_id: {unread}}).
 * @returns {TNode}
 */
export function buildTree(/** @type {any[]} */ folders, /** @type {any[]} */ pages, /** @type {Record<string, any>} */ unread = {}) {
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
  return /** @type {TNode} */ (by.get(""));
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
export function visibleRows(/** @type {TNode} */ root, /** @type {Set<string>} */ open, filter = "", /** @type {Record<string, any>} */ unread = {}) {
  const q = filter.trim().toLowerCase();
  /** @type {Row[]} */
  const rows = [];
  /** @returns {boolean} */
  const has = (/** @type {TNode} */ n) => !q || hit(n.name, q) || n.pages.some((p) => hit(p.title, q)) || n.folders.some(has);
  const walk = (/** @type {TNode} */ n, /** @type {number} */ depth, /** @type {boolean} */ whole) => {
    for (const f of n.folders) {
      if (!whole && !has(f)) continue;
      const isOpen = q ? true : open.has(f.path);
      rows.push({ key: "f:" + f.path, kind: "f", depth, path: f.path, id: "", title: f.title || f.name, open: isOpen, unread: f.unread, count: f.total, type: "" });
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
