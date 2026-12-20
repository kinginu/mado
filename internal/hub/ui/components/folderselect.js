// The knowledge-base folder picker (DESIGN §41.2): every folder dropdown uses it. A native
// select (the phone's own picker) listing the folders in the explorer's tree order, each
// leaf name indented by its depth; a datalist of the same paths for free-text path fields.
import { html, useState, useEffect, useMemo } from "../lib.js";
import { listFolders } from "../kb/pages_api.js";
import { buildTree, folderOrder } from "../kb/tree_model.js";
import { t } from "../i18n.js";

/** Folders GET /api/kb/folders does not list: those holding only sessions or a mount. */
export function folderExtras(/** @type {any} */ app) {
  const sessions = (app && app.sessions) || [];
  const mounts = (app && app.me && app.me.mounts) || [];
  return [...sessions.map((/** @type {any} */ s) => s.home), ...mounts.map((/** @type {any} */ m) => m.path)].filter(Boolean);
}

/**
 * Every folder as [path, depth] in tree order: top-level folders in the Settings order,
 * children under their parent, and the parents a path implies.
 */
export function folderRows(/** @type {any[]} */ folders, /** @type {string[]} */ extra = [], order = folderOrder()) {
  const root = buildTree(folders, [], {}, extra, order);
  /** @type {[string, number][]} */
  const out = [];
  const walk = (/** @type {any} */ n, /** @type {number} */ d) => { for (const f of n.folders) { out.push([f.path, d]); walk(f, d + 1); } };
  walk(root, 0);
  return out;
}

/** The folder rows, null until the knowledge base answers (or when it does not). */
export function useFolderRows(/** @type {string[]} */ extra = []) {
  const [folders, setFolders] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => { listFolders().then((r) => setFolders(r.folders || []), () => setFolders(null)); }, []);
  const key = [...new Set(extra)].sort().join("\n");
  return useMemo(() => (folders ? folderRows(folders, extra) : null), [folders, key]);
}

/**
 * The select: `none` labels the empty value and comes first; a value not among the rows
 * is still listed (by its full path) so the current choice shows.
 * @param {{rows: [string, number][], value: string, onChange: (v: string) => void, none: string, label?: string, cls?: string}} p
 */
export function FolderSelect({ rows, value, onChange, none, label = "", cls = "" }) {
  const missing = !!value && !rows.some(([p]) => p === value);
  return html`<select class=${cls || undefined} aria-label=${label || undefined} title=${value || none} value=${value || ""}
      onChange=${(/** @type {any} */ e) => onChange(e.currentTarget.value)}>
    <option value="">${none}</option>
    ${missing && html`<option key=${":" + value} value=${value} title=${value}>${value}</option>`}
    ${rows.map(([p, d]) => html`<option key=${p} value=${p} title=${p}>${"\u00a0\u00a0\u00a0".repeat(d)}${p.split("/").pop()}</option>`)}
  </select>`;
}

/** Folder paths for a path input (list=id), each with a trailing slash for the page name. */
export function FolderDatalist({ id, rows }) {
  return html`<datalist id=${id}>${(rows || []).map(([p]) => html`<option key=${p} value=${p + "/"} />`)}</datalist>`;
}

/** A form's "Folder" field for a new session; hidden when the knowledge base does not answer and none is set. */
export function FolderField({ app, value, onChange }) {
  const rows = useFolderRows(folderExtras(app));
  if (!rows && !value) return null;
  return html`<label>${t("dock.folder")}
    <${FolderSelect} rows=${rows || []} value=${value} onChange=${onChange} none=${t("nav.unfiled")} /></label>`;
}
