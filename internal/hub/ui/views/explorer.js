// The explorer (DESIGN §37.4): the folder tree (or the maps) stays on the left while a
// folder listing or a page is read in the centre; the page's own rail is the right column.
// Below 800 px the tree is a drawer and the rail a bottom sheet. Everything it reads goes
// through the offline store, so the tree draws without the hub.
import { html, useState, useEffect, useRef, useMemo, useCallback } from "../lib.js";
import { Page } from "./page.js";
import * as marks from "../kb/marks.js";
import { listPages, listFolders, listMaps, getMap, unreadCounts } from "../kb/pages_api.js";
import { onFresh } from "../kb/offline.js";
import { buildTree, visibleRows, keyMove, findFolder, ancestors, loadState, saveState } from "../kb/tree_model.js";
import { TypeGlyph, folderHref } from "../kb/nav_parts.js";
import { IconMenu } from "../components/icons.js";
import { PinButton } from "../kb/offline_ui.js";
import { NewPageDialog } from "../kb/page_manage.js";
import { FolderBasis } from "../kb/page_basis.js";
import { canEdit } from "../kb/page_util.js";
import { isOffline } from "../kb/offline.js";
import { t } from "../i18n.js";
import { cx } from "../util.js";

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

/** The maps mode: each map with the pages on it in placement order (loaded when opened). */
function MapRows({ maps, open, toggle, current, titles, onGo }) {
  const [pagesOf, setPagesOf] = useState(/** @type {Record<string, string[]>} */ ({}));
  useEffect(() => {
    for (const m of maps) {
      if (!open.has(m.id) || pagesOf[m.id]) continue;
      getMap(m.id).then((v) => {
        const ids = [];
        for (const p of v.placements || []) {
          const n = (v.nodes || {})[p.item_id];
          if (n && n.page_id && !ids.includes(n.page_id)) ids.push(n.page_id);
        }
        setPagesOf((x) => ({ ...x, [m.id]: ids }));
      }, () => setPagesOf((x) => ({ ...x, [m.id]: [] })));
    }
  }, [maps, open]);
  return maps.map((m) => html`<div key=${m.id}>
    <div class=${cx("tr", open.has(m.id) && "open")} data-kind="m" role="treeitem" aria-expanded=${open.has(m.id) ? "true" : "false"} onClick=${() => toggle(m.id)}>
      <span class="tw" aria-hidden="true">▶</span><span class="tt">${m.title_ja || m.title_en || m.id}</span>
      <a class="tmap" href=${"/kb/maps/" + encodeURIComponent(m.id)} title=${t("explorer.open_map")} onClick=${(/** @type {Event} */ e) => e.stopPropagation()}>↗</a></div>
    ${open.has(m.id) && (pagesOf[m.id] || []).map((id) => html`<a key=${id} href=${pageHref(id)} class=${cx("tr", "d1", current === id && "cur")} data-kind="p"
      role="treeitem" onClick=${(/** @type {MouseEvent} */ e) => onGo(e, pageHref(id))}><span class="tw"></span>
      <${TypeGlyph} type=${(titles[id] || {}).type} /><span class="tt">${(titles[id] || {}).title || id}</span></a>`)}
    ${open.has(m.id) && pagesOf[m.id] && !pagesOf[m.id].length && html`<div class="ex-empty d1">${t("explorer.map_no_pages")}</div>`}
  </div>`);
}

/**
 * The explorer frame around a knowledge view. `pageID` or `folder` names what the centre
 * shows; the child gets an `app` whose drawer button opens the tree.
 */
export function Explorer({ app, pageID = "", folder = "", children }) {
  const st0 = useMemo(loadState, []);
  const [open, setOpen] = useState(() => new Set(st0.open));
  const [mapOpen, setMapOpen] = useState(() => new Set(st0.maps));
  const [mode, setMode] = useState(st0.mode === "maps" ? "maps" : "folders");
  const [filter, setFilter] = useState("");
  const [cursor, setCursor] = useState("");
  const [drawer, setDrawer] = useState(false);
  const [sheet, setSheet] = useState(false);
  const [maps, setMaps] = useState(/** @type {any[]} */ ([]));
  const [, setTick] = useState(0);
  const treeEl = useRef(/** @type {HTMLDivElement|null} */ (null));
  const filterEl = useRef(/** @type {HTMLInputElement|null} */ (null));
  const d = useTreeData(pageID + "|" + folder);
  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);
  useEffect(() => { if (mode === "maps" && !maps.length) listMaps().then((r) => setMaps(r.maps || []), () => {}); }, [mode]);

  const persist = (/** @type {any} */ patch) => saveState({ open: [...open], maps: [...mapOpen], mode, ...patch });
  const tree = useMemo(() => buildTree(d.folders, d.pages || [], d.unread), [d.folders, d.pages, d.unread]);
  const cur = pageID ? (d.pages || []).find((p) => p.id === pageID) : null;
  // the open page's folders are open, once per page
  useEffect(() => {
    const path = cur ? cur.path : folder ? folder + "/x" : "";
    const need = ancestors(path).filter((a) => !open.has(a));
    if (need.length) { const n = new Set([...open, ...need]); setOpen(n); persist({ open: [...n] }); }
    setCursor(pageID ? "p:" + pageID : folder ? "f:" + folder : "");
    setDrawer(false); setSheet(false);
  }, [pageID, folder, !!cur]);
  const rows = useMemo(() => visibleRows(tree, open, filter, d.unread), [tree, open, filter, d.unread]);
  useEffect(() => {
    const el = treeEl.current && treeEl.current.querySelector(".tr.cursor");
    if (el) el.scrollIntoView({ block: "nearest" });
  }, [cursor, rows.length]);

  const setFolderOpen = (/** @type {string} */ path, /** @type {boolean} */ on) => {
    const n = new Set(open);
    if (on) n.add(path); else n.delete(path);
    setOpen(n); persist({ open: [...n] });
  };
  const toggleMap = (/** @type {string} */ id) => {
    const n = new Set(mapOpen);
    if (n.has(id)) n.delete(id); else n.add(id);
    setMapOpen(n); persist({ maps: [...n] });
  };
  const go = (/** @type {MouseEvent|null} */ e, /** @type {string} */ href) => {
    if (e && (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey)) return;
    if (e) e.preventDefault();
    app.navigate(href);
  };
  const activate = (/** @type {any} */ r) => {
    if (r.kind === "p") { go(null, pageHref(r.id)); return; }
    // a folder opens its listing; a second activation on the shown folder closes it
    if (folder === r.path && open.has(r.path)) setFolderOpen(r.path, false);
    else { if (!open.has(r.path)) setFolderOpen(r.path, true); go(null, folderHref(r.path)); }
  };
  const onKey = (/** @type {KeyboardEvent} */ e) => {
    if (!["ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight", "Enter"].includes(e.key) || mode !== "folders") return;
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

  const titles = useMemo(() => Object.fromEntries((d.pages || []).map((p) => [p.id, p])), [d.pages]);
  const inner = { ...app, setDrawer: (/** @type {boolean} */ v) => setDrawer(v) };
  const kids = typeof children === "function" ? children(inner) : children;

  return html`<div class=${cx("ex", drawer && "ex-drawer", sheet && "ex-sheet", pageID && "ex-onpage")}>
    <aside class="ex-tree" aria-label=${t("explorer.tree")}>
      <div class="ex-th">
        <button type="button" class="icon-btn ex-side" title=${t("nav.open_sidebar")} aria-label=${t("nav.open_sidebar")} onClick=${() => app.setDrawer(true)}><${IconMenu} /></button>
        <a class="ex-brand" href="/" title=${t("nav.home")}>mado</a>
        <span class="spacer"></span>
        <div class="nv-seg" role="group" aria-label=${t("explorer.mode")}>
          ${["folders", "maps"].map((m) => html`<button type="button" aria-pressed=${mode === m ? "true" : "false"}
            onClick=${() => { setMode(m); persist({ mode: m }); }}>${m === "folders" ? t("explorer.folders") : t("nav.maps")}</button>`)}
        </div>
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
          : mode === "maps" ? html`<${MapRows} maps=${maps} open=${mapOpen} toggle=${toggleMap} current=${pageID} titles=${titles} onGo=${go} />`
          : !rows.length ? html`<div class="ex-empty">${filter ? t("explorer.no_match", { q: filter }) : t("explorer.empty")}</div>`
          : rows.map((r) => r.kind === "f"
            ? html`<div key=${r.key} class=${cx("tr", "d" + Math.min(r.depth, 6), r.open && "open", folder === r.path && "cur", cursor === r.key && "cursor")}
                data-kind="f" role="treeitem" aria-expanded=${r.open ? "true" : "false"}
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

/** The centre for a folder: its subfolders with their pages, then its own pages. */
export function FolderView({ app, path }) {
  const [d, setD] = useState({ pages: /** @type {any[]|null} */ (null), folders: /** @type {any[]} */ ([]), unread: /** @type {Record<string, any>} */ ({}) });
  const [newIn, setNewIn] = useState(false);
  useEffect(() => {
    Promise.all([listPages(), listFolders()]).then(([p, f]) => setD((x) => ({ ...x, pages: p.pages || [], folders: f.folders || [] })), () => setD((x) => ({ ...x, pages: [] })));
    unreadCounts().then((r) => setD((x) => ({ ...x, unread: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p])) })), () => {});
  }, [path]);
  const tree = d.pages ? buildTree(d.folders, d.pages, d.unread) : null;
  const f = tree ? findFolder(tree, path) : null;
  const name = path.split("/").pop() || t("nav.pages");
  useEffect(() => { document.title = name + " · mado"; }, [name]);
  const list = (/** @type {any[]} */ ps) => html`<ul class="ex-fl">${ps.map((p) => html`<li key=${p.id}><a href=${pageHref(p.id)}>
    <${TypeGlyph} type=${p.type} /><span class="ft">${p.title}</span>
    ${(d.unread[p.id] || {}).unread > 0 ? html`<span class="nv-dot" title=${t("explorer.unread_sections")}></span>` : html`<span></span>`}
    ${p.lead && html`<span class="fs">${p.lead}</span>`}</a></li>`)}</ul>`;
  const crumbs = path.split("/");
  return html`<${Page} app=${app} title=${name} wide=${true}>
    <div class="ex-folder">
      <nav class="ex-crumbs" aria-label=${t("explorer.path")}><a href="/kb">${t("nav.pages")}</a>
        ${crumbs.slice(0, -1).map((c, i) => html`<span class="sep">›</span><a href=${folderHref(crumbs.slice(0, i + 1).join("/"))}>${c}</a>`)}</nav>
      <div class="ex-fhead"><h1>${f ? f.title || f.name : name}</h1>
        <${PinButton} kind="folder" id=${path} />
        ${canEdit() && !isOffline() && html`<button type="button" class="secondary small" onClick=${() => setNewIn(true)}>${t("kb.home.new_page")}</button>`}
        ${canEdit() && !isOffline() && html`<${FolderBasis} path=${path} />`}</div>
      ${newIn && html`<${NewPageDialog} folder=${path} onClose=${() => setNewIn(false)}
        onCreated=${(/** @type {string} */ id) => app.navigate("/kb/pages/" + encodeURIComponent(id) + "?edit=1")} />`}
      ${!tree ? html`<p class="muted">${t("common.loading")}</p>` : !f ? html`<p class="muted">${t("explorer.no_folder")}</p>` : html`
        <div class="meta muted">${t("explorer.folder_meta", { n: f.total, u: f.unread })}</div>
        ${f.folders.map((c) => html`<h2 key=${c.path}><a href=${folderHref(c.path)}>${c.title || c.name}</a> <span class="nv-n">${c.total}</span></h2>
          ${c.pages.length ? list(c.pages) : html`<p class="muted small">${t("explorer.subfolders_only", { n: c.folders.length })}</p>`}`)}
        ${f.pages.length > 0 && html`${f.folders.length > 0 && html`<h2>${t("explorer.here")}</h2>`}${list(f.pages)}`}`}
    </div>
  </${Page}>`;
}
