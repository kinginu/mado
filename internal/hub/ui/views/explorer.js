// The explorer (DESIGN §37.4, §41.3): the folder tree with its view nodes stays on the left
// while a folder listing, a page or a view is shown in the centre; a page's rail is the right column.
// Below 800 px the tree is a drawer and the rail a bottom sheet. Everything it reads goes
// through the offline store, so the tree draws without the hub.
import { html, useState, useEffect, useRef, useMemo, useCallback } from "../lib.js";
import { Page } from "./page.js";
import * as marks from "../kb/marks.js";
import { listPages, listFolders, listMaps, unreadCounts } from "../kb/pages_api.js";
import { listProjects, startProjectChat, getProject, projectHref } from "../kb/projects_api.js";
import { NodeView, NodeChips, NodeGlyph, MountBlock, nodeHref, nodeLabel, nodeOffline } from "./tree_nodes.js";
import { toast } from "../components/toast.js";
import { onFresh } from "../kb/offline.js";
import { buildTree, visibleRows, keyMove, findFolder, ancestors, loadState, saveState, viewNodes, projectFolders, listRows, shownCols } from "../kb/tree_model.js";
import { PageTable, useSort } from "../kb/page_list.js";
import { TypeGlyph, folderHref } from "../kb/nav_parts.js";
import { IconMenu } from "../components/icons.js";
import { PinButton } from "../kb/offline_ui.js";
import { NewPageDialog } from "../kb/page_manage.js";
import { folderExtras } from "../components/folderselect.js";
import { FolderBasis } from "../kb/page_basis.js";
import { canEdit } from "../kb/page_util.js";
import { isOffline } from "../kb/offline.js";
import { t } from "../i18n.js";
import { cx } from "../util.js";

/** Views whose id names the node (a map, a project's work); for the others it is a state in the view. */
const nodeKeyed = (/** @type {string} */ v) => v === "map" || v === "work";
const pageHref = (/** @type {string} */ id) => "/kb/pages/" + encodeURIComponent(id);

/** The tree's data: pages, folders and unread counts, refreshed when fresh copies arrive. */
function useTreeData(/** @type {string} */ routeKey) {
  const [d, setD] = useState({ pages: /** @type {any[]|null} */ (null), folders: /** @type {any[]} */ ([]), unread: /** @type {Record<string, any>} */ ({}), err: "" });
  const load = useCallback(() => {
    Promise.all([listPages(), listFolders()]).then(([p, f]) => setD((x) => ({ ...x, pages: p.pages || [], folders: f.folders || [], err: "" })),
      (e) => setD((x) => ({ ...x, pages: x.pages || [], err: e.message })));
    unreadCounts().then((r) => setD((x) => ({ ...x, unread: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p])) })), () => {});
  }, []);
  useEffect(load, []);
  useEffect(() => onFresh(["pages", "folders", "unread"], load), []);
  // the hub's counts follow the marks a page sends
  useEffect(() => { const tm = setTimeout(() => unreadCounts().then((r) => setD((x) => ({ ...x,
    unread: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p])) })), () => {}), 600); return () => clearTimeout(tm); }, [routeKey]);
  return d;
}

/** The view nodes' data: sessions (the app's list), maps and projects' maps, the mounts; with
 * each project's open work for the folder listings. */
function useNodes(/** @type {any} */ app, /** @type {any[]} */ pages) {
  const [maps, setMaps] = useState(/** @type {any[]} */ ([]));
  const [pmaps, setPmaps] = useState(/** @type {Record<string, any>} */ ({}));
  useEffect(() => {
    listMaps().then((r) => setMaps(r.maps || []), () => {});
    listProjects().then((r) => setPmaps(Object.fromEntries((r.projects || []).map((/** @type {any} */ p) => [p.id, p]))), () => {});
  }, []);
  useEffect(() => onFresh(["maps"], () => listMaps().then((r) => setMaps(r.maps || []), () => {})), []);
  const me = app.me || {};
  return useMemo(() => ({ ...viewNodes({ pages, sessions: app.sessions || [], maps, mounts: me.mounts || [], projectMaps: pmaps,
    feats: { inbox: !!me.inbox, records: !!me.records } }), work: Object.fromEntries(Object.values(pmaps).map((p) => [p.id, p.open_work || 0])) }),
  [pages, app.sessions, maps, pmaps, me.mounts]);
}

/**
 * The explorer frame around a knowledge view. `pageID` or `folder` names what the centre
 * shows; the child gets an `app` whose drawer button opens the tree.
 */
export function Explorer({ app, pageID = "", folder = "", view = "", viewID = "", children }) {
  const st0 = useMemo(loadState, []);
  const [open, setOpen] = useState(() => new Set(st0.open));
  const [filter, setFilter] = useState("");
  const [cursor, setCursor] = useState("");
  const [drawer, setDrawer] = useState(false);
  const [sheet, setSheet] = useState(false);
  const [, setTick] = useState(0);
  const treeEl = useRef(/** @type {HTMLDivElement|null} */ (null));
  const filterEl = useRef(/** @type {HTMLInputElement|null} */ (null));
  const d = useTreeData(pageID + "|" + folder);
  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);
  const nodes = useNodes(app, d.pages || []);

  const persist = (/** @type {any} */ patch) => saveState({ open: [...open], ...patch });
  const tree = useMemo(() => buildTree(d.folders, d.pages || [], d.unread, [...nodes.views.keys(), ...nodes.mounts.keys()]), [d.folders, d.pages, d.unread, nodes]);
  const cur = pageID ? (d.pages || []).find((p) => p.id === pageID) : null;
  // the open page's folders are open, once per page
  useEffect(() => {
    const path = cur ? cur.path : folder ? folder + "/x" : "";
    const need = ancestors(path).filter((a) => !open.has(a));
    if (need.length) { const n = new Set([...open, ...need]); setOpen(n); persist({ open: [...n] }); }
    setCursor(pageID ? "p:" + pageID : view ? "v:" + folder + ":" + view + (nodeKeyed(view) && viewID ? ":" + viewID : "") : folder ? "f:" + folder : "");
    setDrawer(false); setSheet(false);
  }, [pageID, folder, view, viewID, !!cur]);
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
        e.preventDefault(); setDrawer(true); if (filterEl.current) filterEl.current.focus();
      } else if (e.key === "Escape") { setDrawer(false); setSheet(false); }
    };
    document.addEventListener("keydown", onDoc);
    return () => document.removeEventListener("keydown", onDoc);
  }, []);

  const curKey = view ? "v:" + folder + ":" + view + (nodeKeyed(view) && viewID ? ":" + viewID : "") : "";
  const pf = useMemo(() => projectFolders(d.pages || []), [d.pages]);
  const projectOf = (/** @type {string} */ path) => Object.keys(pf).find((id) => pf[id] === path) || "";
  const inner = { ...app, setDrawer: (/** @type {boolean} */ v) => setDrawer(v), nodes: nodes.views, mounts: nodes.mounts, work: nodes.work, projectOf };
  const kids = view ? html`<${NodeView} key=${curKey} app=${inner} folder=${folder} view=${view} id=${viewID} project=${projectOf(folder)} />`
    : typeof children === "function" ? children(inner) : children;

  return html`<div class=${cx("ex", drawer && "ex-drawer", sheet && "ex-sheet", pageID && "ex-onpage")}>
    <aside class="ex-tree" aria-label=${t("explorer.tree")}>
      <div class="ex-th">
        <button type="button" class="icon-btn ex-side" title=${t("nav.open_sidebar")} aria-label=${t("nav.open_sidebar")} onClick=${() => app.setDrawer(true)}><${IconMenu} /></button>
        <a class="ex-brand" href="/" title=${t("nav.home")}>mado</a>
        <span class="spacer"></span>
        <button type="button" class="icon-btn ex-close" aria-label=${t("explorer.close")} onClick=${() => setDrawer(false)}>×</button>
      </div>
      <input ref=${filterEl} class="ex-filter" type="search" placeholder=${t("explorer.filter")} aria-label=${t("explorer.filter")} value=${filter}
        onInput=${(/** @type {any} */ e) => { setFilter(e.currentTarget.value); setCursor(""); }}
        onKeyDown=${(/** @type {KeyboardEvent} */ e) => {
          if (e.key === "ArrowDown") { e.preventDefault(); if (treeEl.current) treeEl.current.focus(); const p = rows.find((r) => r.kind === "p") || rows[0]; if (p) setCursor(p.key); }
          else if (e.key === "Enter") { const p = rows.find((r) => r.kind === "p"); if (p) { e.preventDefault(); activate(p); } }
          else if (e.key === "Escape") { setFilter(""); if (treeEl.current) treeEl.current.focus(); }
        }} />
      <div class="ex-rows" ref=${treeEl} tabindex="0" role="tree" aria-label=${t("explorer.tree")} onKeyDown=${onKey}>
        ${d.pages === null ? html`<div class="ex-empty">${t("common.loading")}</div>`
          : !rows.length ? html`<div class="ex-empty">${filter ? t("explorer.no_match", { q: filter }) : t("explorer.empty")}</div>`
          : rows.map((r) => r.kind === "v"
            ? html`<a key=${r.key} href=${nodeHref(r.path, r.view || "", r.id)} class=${cx("tr", "tv", "d" + Math.min(r.depth, 6), curKey === r.key && "cur", cursor === r.key && "cursor",
                isOffline() && !nodeOffline(r.view || "") && "off")} data-kind="v" role="treeitem" aria-current=${curKey === r.key ? "page" : undefined}
                aria-disabled=${isOffline() && !nodeOffline(r.view || "") ? "true" : undefined}
                onClick=${(/** @type {MouseEvent} */ e) => { setCursor(r.key); e.preventDefault(); activate(r); }}>
                <span class="tw"></span><${NodeGlyph} view=${r.view} /><span class="tt">${nodeLabel(r)}</span></a>`
            : r.kind === "f"
            ? html`<div key=${r.key} class=${cx("tr", "d" + Math.min(r.depth, 6), r.open && "open", !view && folder === r.path && "cur", cursor === r.key && "cursor")}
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
      <div class="ex-keys">${t("explorer.keys")}</div>
    </aside>
    <div class="ex-centre">${kids}</div>
    ${pageID && html`<button type="button" class="ex-sheetbtn" aria-expanded=${sheet ? "true" : "false"} onClick=${() => setSheet(!sheet)}>${t("explorer.outline")}</button>`}
    <div class="ex-scrim" onClick=${() => { setDrawer(false); setSheet(false); }}></div>
  </div>`;
}

/** The centre for a folder (DESIGN §41.6): its sub-folders with their index page's status and
 * counts, then its own pages with their header properties; a header click sorts. */
export function FolderView({ app, path }) {
  const [d, setD] = useState({ pages: /** @type {any[]|null} */ (null), folders: /** @type {any[]} */ ([]), unread: /** @type {Record<string, any>} */ ({}) });
  const [newIn, setNewIn] = useState(false);
  useEffect(() => {
    Promise.all([listPages(), listFolders()]).then(([p, f]) => setD((x) => ({ ...x, pages: p.pages || [], folders: f.folders || [] })), () => setD((x) => ({ ...x, pages: [] })));
    unreadCounts().then((r) => setD((x) => ({ ...x, unread: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p])) })), () => {});
  }, [path]);
  const tree = d.pages ? buildTree(d.folders, d.pages, d.unread, [path]) : null;
  const f = tree ? findFolder(tree, path) : null;
  const mount = app.mounts ? app.mounts.get(path) : "";
  const project = app.projectOf ? app.projectOf(path) : "";
  const [busy, setBusy] = useState(false);
  const [sort, onSort] = useSort();
  // a chat that belongs to this folder (DESIGN §41.2)
  const chatHere = async () => {
    setBusy(true);
    try {
      const st = project ? (await getProject(project)).settings || {} : {};
      const sid = await startProjectChat(app.me, project, st, null, project ? "" : path);
      app.refreshSessions();
      app.navigate(project ? projectHref(project, sid) : "/s/" + sid);
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const name = path.split("/").pop() || t("nav.pages");
  useEffect(() => { document.title = name + " · mado"; }, [name]);
  const lr = f ? listRows(f, d.unread, app.work || {}) : null;
  const table = (/** @type {any[]} */ rows, /** @type {string[]} */ keys, /** @type {string[]} */ keep) =>
    html`<${PageTable} rows=${rows} cols=${shownCols(rows, keys, keep)} sort=${sort} onSort=${onSort} />`;
  const crumbs = path.split("/");
  return html`<${Page} app=${app} title=${name} wide=${true}>
    <div class="ex-folder">
      <nav class="ex-crumbs" aria-label=${t("explorer.path")}><a href="/kb">${t("nav.pages")}</a>
        ${crumbs.slice(0, -1).map((c, i) => html`<span class="sep">›</span><a href=${folderHref(crumbs.slice(0, i + 1).join("/"))}>${c}</a>`)}</nav>
      <div class="ex-fhead"><h1>${f ? f.title || f.name : name}</h1>
        <${PinButton} kind="folder" id=${path} />
        ${canEdit() && !isOffline() && html`<button type="button" class="secondary small" onClick=${() => setNewIn(true)}>${t("kb.home.new_page")}</button>`}
        ${!isOffline() && app.me && app.me.chat_enabled && html`<button type="button" class="secondary small" disabled=${busy} onClick=${chatHere}>${t("tree.chat_here")}</button>`}
        ${canEdit() && !isOffline() && html`<${FolderBasis} path=${path} />`}</div>
      ${newIn && html`<${NewPageDialog} folder=${path} extra=${folderExtras(app)} onClose=${() => setNewIn(false)}
        onCreated=${(/** @type {string} */ id) => app.navigate("/kb/pages/" + encodeURIComponent(id) + "?edit=1")} />`}
      <${NodeChips} path=${path} nodes=${app.nodes ? app.nodes.get(path) : null} />
      ${mount && html`<${MountBlock} app=${app} view=${mount} path=${path} />`}
      ${!tree ? html`<p class="muted">${t("common.loading")}</p>` : !f ? html`<p class="muted">${t("explorer.no_folder")}</p>` : html`
        <div class="meta muted">${t("explorer.folder_meta", { n: f.total, u: f.unread })}</div>
        ${lr && lr.folders.length > 0 && html`<h2>${t("pages.folders")}</h2>
          ${table(lr.folders, ["title", "status", "period", "pages", "work", "updated", "unread"], ["title", "pages", "updated"])}`}
        ${lr && lr.pages.length > 0 && html`${lr.folders.length > 0 && html`<h2>${t("explorer.here")}</h2>`}
          ${table(lr.pages, ["title", "status", "period", "date", "updated", "unread"], ["title", "updated"])}`}`}
    </div>
  </${Page}>`;
}
