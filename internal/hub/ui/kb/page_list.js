// Page lists (DESIGN §41.6): the sortable table of a folder listing and of a data-pages
// embed. Status and the other columns are the pages' header properties, as written.
import { html, useState } from "../lib.js";
import { t } from "../i18n.js";
import { TypeGlyph, folderHref } from "./nav_parts.js";
import { typeName, fmtDay } from "./page_util.js";
import { cellOf, sortRows } from "./tree_model.js";

const pageHref = (/** @type {string} */ id) => "/kb/pages/" + encodeURIComponent(id);

/** A column's heading. */
const colName = (/** @type {string} */ k) => ({ title: t("pages.col.title"), type: t("pages.col.type"), status: t("pages.col.status"),
  period: t("pages.col.period"), date: t("pages.col.date"), updated: t("pages.col.updated"), folder: t("pages.col.folder"),
  pages: t("pages.col.pages"), work: t("pages.col.work"), unread: t("pages.col.unread") })[k] || k;

/**
 * The table of listRows or embed `rows` by `cols`, sorted by {key, desc} (key "" keeps the order).
 * `fixed` (a share): titles as text, no sort buttons, no unread counts.
 */
export function PageTable({ rows, cols, sort, onSort, fixed = false }) {
  const shown = sort.key && cols.includes(sort.key) ? sortRows(rows, sort.key, sort.desc) : rows;
  const num = (/** @type {string} */ k) => k === "pages" || k === "work" || k === "unread";
  const cell = (/** @type {any} */ r, /** @type {string} */ k) => {
    switch (k) {
      case "title": if (fixed) return html`<span class="pl-title">${r.title}</span>${r.lead && html`<span class="pl-lead">${r.lead}</span>`}`;
        return r.kind === "f"
        ? html`<a href=${folderHref(r.path)} class="pl-title"><span class="pl-dir" aria-hidden="true">▸</span>${r.title}</a>`
        : html`<a href=${pageHref(r.id)} class="pl-title"><${TypeGlyph} type=${r.type} />${r.title}</a>${r.lead && html`<span class="pl-lead">${r.lead}</span>`}`;
      case "type": return r.type ? typeName(r.type) : "";
      case "updated": return fmtDay(r.updated_at);
      case "unread": return r.unread > 0 && !fixed ? html`<span class="nv-n nv-u" title=${t("explorer.unread_sections")}>${r.unread}</span>` : "";
    }
    return String(cellOf(r, k));
  };
  return html`<div class="pg-tablewrap"><table class="pl-table">
    <thead><tr>${cols.map((k) => html`<th scope="col" class=${num(k) ? "pg-num" : ""} aria-sort=${sort.key === k ? (sort.desc ? "descending" : "ascending") : undefined}>
      ${fixed ? colName(k) : html`<button type="button" class="pg-rq-sort" title=${t("kb.parts.rq_sort", { col: colName(k) })} onClick=${() => onSort(k)}>${colName(k)}${sort.key === k ? (sort.desc ? " ▼" : " ▲") : ""}</button>`}</th>`)}</tr></thead>
    <tbody>${shown.map((r) => html`<tr key=${r.kind === "f" ? "f:" + r.path : r.id}>${cols.map((k) => html`<td class=${num(k) ? "pg-num" : k === "title" ? "pl-tc" : ""}>${cell(r, k)}</td>`)}</tr>`)}</tbody>
  </table></div>`;
}

/** The sort state of a table: a click on the same column flips it; dates start newest first. */
export function useSort(initial = { key: "", desc: false }) {
  const [sort, setSort] = useState(initial);
  const onSort = (/** @type {string} */ k) => setSort(sort.key === k ? { key: k, desc: !sort.desc } : { key: k, desc: k === "updated" });
  return [sort, onSort];
}

/** A data-pages embed from GET …/records (`list` undefined while loading, null when absent); `fixed` as PageTable. */
export function PageListEmbed({ refv, list, fixed = false }) {
  const [sort, onSort] = useSort();
  if (list === undefined) return html`<div class="pg-recmeta muted">${t("pages.loading")}</div>`;
  if (!list) return html`<div class="pg-recmeta">${t("pages.missing", { ref: refv })}</div>`;
  if (list.error) return html`<div class="pg-recmeta">${t("pages.error", { ref: refv, error: list.error })}</div>`;
  const base = list.folder ? list.folder + "/" : "";
  const rows = (list.rows || []).map((/** @type {any} */ r) => ({ ...r, kind: "p",
    folder: r.path.slice(base.length).split("/").slice(0, -1).join("/") }));
  return html`<div class="pg-rq">
    ${rows.length ? html`<${PageTable} rows=${rows} cols=${list.keys || ["title"]} sort=${sort} onSort=${onSort} fixed=${fixed} />`
      : html`<p class="muted">${t("pages.none")}</p>`}
    <p class="pg-recmeta">${fixed ? t("share.pages_frozen", { folder: list.folder || "/", n: list.total || 0 }) : t("pages.live", { folder: list.folder || "/", n: list.total || 0 })}${list.more ? t("pages.more") : ""}</p></div>`;
}
