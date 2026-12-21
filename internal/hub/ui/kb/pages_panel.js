// The pages panel (DESIGN §37.4, §41.3): the folder tree with its view nodes, its filter and
// keyboard movement, and the folders kept open. usePagesTree holds the state and loads through
// the offline store once it is first active; PagesTree draws it inside the caller's column.
import { html, useState, useEffect, useRef, useMemo, useCallback } from "../lib.js";
import * as marks from "./marks.js";
import { listPages, listFolders, listMaps, unreadCounts } from "./pages_api.js";
import { listProjects } from "./projects_api.js";
import { onFresh, isOffline } from "./offline.js";
import { buildTree, visibleRows, keyMove, ancestors, loadState, saveState, viewNodes } from "./tree_model.js";
import { TypeGlyph, folderHref, NodeGlyph, nodeHref, nodeLabel, nodeOffline } from "./nav_parts.js";
import { t } from "../i18n.js";
import { cx } from "../util.js";

/** Views whose id names the node (a map, a project's work); for the others it is a state in the view. */
const nodeKeyed = (/** @type {string} */ v) => v === "map" || v === "work";
const pageHref = (/** @type {string} */ id) => "/kb/pages/" + encodeURIComponent(id);

/** The tree's data: pages, folders and unread counts, refreshed when fresh copies arrive. */
function useTreeData(/** @type {string} */ routeKey, /** @type {boolean} */ live) {
  const [d, setD] = useState({ pages: /** @type {any[]|null} */ (null), folders: /** @type {any[]} */ ([]), unread: /** @type {Record<string, any>} */ ({}), err: "" });
  const load = useCallback(() => {
    Promise.all([listPages(), listFolders()]).then(([p, f]) => setD((x) => ({ ...x, pages: p.pages || [], folders: f.folders || [], err: "" })),
      (e) => setD((x) => ({ ...x, pages: x.pages || [], err: e.message })));
    unreadCounts().then((r) => setD((x) => ({ ...x, unread: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p])) })), () => {});
  }, []);
  useEffect(() => { if (live) load(); }, [live]);
  useEffect(() => (live ? onFresh(["pages", "folders", "unread"], load) : undefined), [live]);
  // the hub's counts follow the marks a page sends
  useEffect(() => { if (!live) return; const tm = setTimeout(() => unreadCounts().then((r) => setD((x) => ({ ...x,
    unread: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p])) })), () => {}), 600); return () => clearTimeout(tm); }, [routeKey, live]);
  return d;
}

/** The view nodes' data: sessions (the app's list), maps and projects' maps, the mounts; with
 * each project's open work for the folder listings. */
function useNodes(/** @type {any} */ app, /** @type {any[]} */ pages, /** @type {boolean} */ live) {
  const [maps, setMaps] = useState(/** @type {any[]} */ ([]));
  const [pmaps, setPmaps] = useState(/** @type {Record<string, any>} */ ({}));
  useEffect(() => {
    if (!live) return;
    listMaps().then((r) => setMaps(r.maps || []), () => {});
    listProjects().then((r) => setPmaps(Object.fromEntries((r.projects || []).map((/** @type {any} */ p) => [p.id, p]))), () => {});
  }, [live]);
  useEffect(() => (live ? onFresh(["maps"], () => listMaps().then((r) => setMaps(r.maps || []), () => {})) : undefined), [live]);
  const me = app.me || {};
  return useMemo(() => ({ ...viewNodes({ pages, sessions: app.sessions || [], maps, mounts: me.mounts || [], projectMaps: pmaps,
    feats: { inbox: !!me.inbox, records: !!me.records } }), work: Object.fromEntries(Object.values(pmaps).map((p) => [p.id, p.open_work || 0])) }),
  [pages, app.sessions, maps, pmaps, me.mounts]);
}

/**
 * The tree's state for the shown route: `pageID`, `folder`, `view` and `viewID` name what the
 * centre shows; `here` is the open session's folder, opened and marked. `onSlash` runs when "/"
 * asks for the filter (it shows the panel, or returns false to leave the key alone); nothing
 * loads until `active` is first true.
 * @param {any} app
 * @param {{pageID?: string, folder?: string, view?: string, viewID?: string, here?: string, onSlash?: () => any, active?: boolean}} route
 */
export function usePagesTree(app, { pageID = "", folder = "", view = "", viewID = "", here = "", onSlash = () => {}, active = true }) {
  const st0 = useMemo(loadState, []);
  const [open, setOpen] = useState(() => new Set(st0.open));
  const [filter, setFilter] = useState("");
  const [cursor, setCursor] = useState("");
  const [, setTick] = useState(0);
  const treeEl = useRef(/** @type {HTMLDivElement|null} */ (null));
  const filterEl = useRef(/** @type {HTMLInputElement|null} */ (null));
  const slash = useRef(onSlash);
  slash.current = onSlash;
  const [live, setLive] = useState(active);
  useEffect(() => { if (active && !live) setLive(true); }, [active]);
  const d = useTreeData(pageID + "|" + folder, live);
  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);
  const nodes = useNodes(app, d.pages || [], live);

  const persist = (/** @type {any} */ patch) => saveState({ open: [...open], ...patch });
  const tree = useMemo(() => buildTree(d.folders, d.pages || [], d.unread, [...nodes.views.keys(), ...nodes.mounts.keys()]), [d.folders, d.pages, d.unread, nodes]);
  const cur = pageID ? (d.pages || []).find((p) => p.id === pageID) : null;
  // the open page's folders (or the open session's folder) are open, once per page
  useEffect(() => {
    const path = cur ? cur.path : folder ? folder + "/x" : here ? here + "/x" : "";
    const need = ancestors(path).filter((a) => !open.has(a));
    if (need.length) { const n = new Set([...open, ...need]); setOpen(n); persist({ open: [...n] }); }
    setCursor(pageID ? "p:" + pageID : view ? "v:" + folder + ":" + view + (nodeKeyed(view) && viewID ? ":" + viewID : "") : folder ? "f:" + folder : here ? "f:" + here : "");
  }, [pageID, folder, view, viewID, here, !!cur]);
  const rows = useMemo(() => visibleRows(tree, open, filter, d.unread, nodes.views, nodes.mounts), [tree, open, filter, d.unread, nodes]);
  useEffect(() => {
    const el = treeEl.current && treeEl.current.querySelector(".tr.cursor");
    if (el) el.scrollIntoView({ block: "nearest" });
  }, [cursor, rows.length]);

  const setFolderOpen = (/** @type {string} */ path, /** @type {boolean} */ on) => {
    const n = new Set(open);
    if (on) n.add(path); else n.delete(path);
    setOpen(n); persist({ open: [...n] });
  };
  const go = (/** @type {MouseEvent|null} */ e, /** @type {string} */ href) => {
    if (e && (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey)) return;
    if (e) e.preventDefault();
    app.navigate(href);
  };
  const activate = (/** @type {any} */ r) => {
    if (r.kind === "p") { go(null, pageHref(r.id)); return; }
    if (r.kind === "v") { if (!isOffline() || nodeOffline(r.view || "")) go(null, nodeHref(r.path, r.view || "", r.id)); return; }
    // a folder opens its listing; a second activation on the shown folder closes it
    if (folder === r.path && open.has(r.path)) setFolderOpen(r.path, false);
    else { if (!open.has(r.path)) setFolderOpen(r.path, true); go(null, folderHref(r.path)); }
  };
  const onKey = (/** @type {KeyboardEvent} */ e) => {
    if (!["ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight", "Enter"].includes(e.key)) return;
    e.preventDefault();
    const m = keyMove(rows, cursor || (rows[0] && rows[0].key) || "", e.key);
    if (m.top && e.key === "ArrowUp" && filterEl.current) { filterEl.current.focus(); return; }
    if (m.open) setFolderOpen(m.open, true);
    if (m.close) setFolderOpen(m.close, false);
    if (m.activate) activate(m.activate);
    setCursor(m.cursor);
  };
  // "/" focuses the filter from anywhere outside a field
  useEffect(() => {
    const onDoc = (/** @type {KeyboardEvent} */ e) => {
      const tag = (/** @type {HTMLElement} */ (document.activeElement) || { tagName: "" }).tagName;
      if (e.key === "/" && !/INPUT|TEXTAREA|SELECT/.test(tag) && !(/** @type {HTMLElement} */ (document.activeElement)).isContentEditable) {
        if (slash.current() === false) return;
        e.preventDefault();
        requestAnimationFrame(() => { if (filterEl.current) filterEl.current.focus(); }); // the panel may only now be drawn
      }
    };
    document.addEventListener("keydown", onDoc);
    return () => document.removeEventListener("keydown", onDoc);
  }, []);

  const curKey = view ? "v:" + folder + ":" + view + (nodeKeyed(view) && viewID ? ":" + viewID : "") : "";
  return { d, nodes, rows, filter, setFilter, cursor, setCursor, curKey, treeEl, filterEl, setFolderOpen, go, activate, onKey,
    route: { pageID, folder, view, here } };
}

/** The tree's filter, rows and key hint, drawn from usePagesTree's state. */
export function PagesTree({ pt }) {
  const { d, rows, filter, setFilter, cursor, setCursor, curKey, treeEl, filterEl, setFolderOpen, go, activate, onKey } = pt;
  const { pageID, folder, view, here } = pt.route;
  return html`<input ref=${filterEl} class="ex-filter" type="search" placeholder=${t("explorer.filter")} aria-label=${t("explorer.filter")} value=${filter}
      onInput=${(/** @type {any} */ e) => { setFilter(e.currentTarget.value); setCursor(""); }}
      onKeyDown=${(/** @type {KeyboardEvent} */ e) => {
        if (e.key === "ArrowDown") { e.preventDefault(); if (treeEl.current) treeEl.current.focus(); const p = rows.find((/** @type {any} */ r) => r.kind === "p") || rows[0]; if (p) setCursor(p.key); }
        else if (e.key === "Enter") { const p = rows.find((/** @type {any} */ r) => r.kind === "p"); if (p) { e.preventDefault(); activate(p); } }
        else if (e.key === "Escape") { setFilter(""); if (treeEl.current) treeEl.current.focus(); }
      }} />
    <div class="ex-rows" ref=${treeEl} tabindex="0" role="tree" aria-label=${t("explorer.tree")} onKeyDown=${onKey}>
      ${d.pages === null ? html`<div class="ex-empty">${t("common.loading")}</div>`
        : !rows.length ? html`<div class="ex-empty">${filter ? t("explorer.no_match", { q: filter }) : t("explorer.empty")}</div>`
        : rows.map((/** @type {any} */ r) => r.kind === "v"
          ? html`<a key=${r.key} href=${nodeHref(r.path, r.view || "", r.id)} class=${cx("tr", "tv", "d" + Math.min(r.depth, 6), curKey === r.key && "cur", cursor === r.key && "cursor",
              isOffline() && !nodeOffline(r.view || "") && "off")} data-kind="v" role="treeitem" aria-current=${curKey === r.key ? "page" : undefined}
              aria-disabled=${isOffline() && !nodeOffline(r.view || "") ? "true" : undefined}
              onClick=${(/** @type {MouseEvent} */ e) => { setCursor(r.key); e.preventDefault(); activate(r); }}>
              <span class="tw"></span><${NodeGlyph} view=${r.view} /><span class="tt">${nodeLabel(r)}</span></a>`
          : r.kind === "f"
          ? html`<div key=${r.key} class=${cx("tr", "d" + Math.min(r.depth, 6), r.open && "open", ((!view && folder === r.path) || here === r.path) && "cur", cursor === r.key && "cursor")}
              data-kind="f" data-mount=${r.mount || undefined} role="treeitem" aria-expanded=${r.open ? "true" : "false"}
              onClick=${(/** @type {MouseEvent} */ e) => { setCursor(r.key); if (/** @type {HTMLElement} */ (e.target).classList.contains("tw")) setFolderOpen(r.path, !r.open); else activate(r); }}>
              <span class="tw" aria-hidden="true">▶</span><span class="tt">${r.title}</span>
              ${r.unread > 0 ? html`<span class="nv-n nv-u" title=${t("explorer.unread_sections")}>${r.unread}</span>` : html`<span class="nv-n">${r.count}</span>`}</div>`
          : html`<a key=${r.key} href=${pageHref(r.id)} class=${cx("tr", "d" + Math.min(r.depth, 6), r.unread > 0 && "unread", pageID === r.id && "cur", cursor === r.key && "cursor")}
              data-kind="p" role="treeitem" aria-current=${pageID === r.id ? "page" : undefined}
              onClick=${(/** @type {MouseEvent} */ e) => { setCursor(r.key); go(e, pageHref(r.id)); }}>
              <span class="tw"></span><${TypeGlyph} type=${r.type} /><span class="tt">${r.title}</span>
              ${r.unread > 0 && html`<span class="nv-dot" title=${t("explorer.unread_sections")}></span>`}</a>`)}
    </div>
    <div class="ex-keys">${t("explorer.keys")}</div>`;
}
