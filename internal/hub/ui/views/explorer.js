// The explorer (DESIGN §37.4, §41.3): a folder listing, a page or a view node in the centre,
// a page's rail as the right column (a bottom sheet below 800 px). The folder tree is the shell's
// Pages panel (kb/pages_panel.js, components/shell.js).
import { html, useState, useEffect, useMemo } from "../lib.js";
import { Page } from "./page.js";
import { listPages, listFolders, unreadCounts } from "../kb/pages_api.js";
import { startProjectChat, getProject, projectHref } from "../kb/projects_api.js";
import { NodeView, NodeChips, MountBlock } from "./tree_nodes.js";
import { toast } from "../components/toast.js";
import { buildTree, findFolder, projectFolders, listRows, shownCols } from "../kb/tree_model.js";
import { PageTable, useSort } from "../kb/page_list.js";
import { folderHref } from "../kb/nav_parts.js";
import { PinButton } from "../kb/offline_ui.js";
import { NewPageDialog } from "../kb/page_manage.js";
import { folderExtras } from "../components/folderselect.js";
import { FolderBasis } from "../kb/page_basis.js";
import { canEdit } from "../kb/page_util.js";
import { isOffline } from "../kb/offline.js";
import { t } from "../i18n.js";
import { cx } from "../util.js";

/**
 * The explorer's centre around a knowledge view. `pageID` or `folder` names what it shows; `tree`
 * is the shell's pages tree state, whose data the folder listings and view nodes share.
 */
export function Explorer({ app, tree, pageID = "", folder = "", view = "", viewID = "", children }) {
  const [sheet, setSheet] = useState(false);
  const { d, nodes, curKey } = tree;
  const cur = pageID ? (d.pages || []).find((/** @type {any} */ p) => p.id === pageID) : null;
  useEffect(() => { setSheet(false); }, [pageID, folder, view, viewID, !!cur]);
  useEffect(() => {
    const onDoc = (/** @type {KeyboardEvent} */ e) => { if (e.key === "Escape" && !e.defaultPrevented) setSheet(false); };
    document.addEventListener("keydown", onDoc);
    return () => document.removeEventListener("keydown", onDoc);
  }, []);

  const pf = useMemo(() => projectFolders(d.pages || []), [d.pages]);
  const projectOf = (/** @type {string} */ path) => Object.keys(pf).find((id) => pf[id] === path) || "";
  const inner = { ...app, nodes: nodes.views, mounts: nodes.mounts, work: nodes.work, projectOf };
  const kids = view ? html`<${NodeView} key=${curKey} app=${inner} folder=${folder} view=${view} id=${viewID} project=${projectOf(folder)} />`
    : typeof children === "function" ? children(inner) : children;

  return html`<div class=${cx("ex", sheet && "ex-sheet", pageID && "ex-onpage")}>
    <div class="ex-centre">${kids}</div>
    ${pageID && html`<button type="button" class="ex-sheetbtn" aria-expanded=${sheet ? "true" : "false"} onClick=${() => setSheet(!sheet)}>${t("explorer.outline")}</button>`}
    <div class="ex-scrim" onClick=${() => setSheet(false)}></div>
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
