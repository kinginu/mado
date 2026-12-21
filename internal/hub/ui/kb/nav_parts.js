// Small parts the home, the explorer and the project panel share (DESIGN §37).
import { html } from "../lib.js";
import { t } from "../i18n.js";
import { startProjectChat } from "./projects_api.js";
import { typeName } from "./page_util.js";

/** The explorer's address for a folder ("" = the root). */
export function folderHref(/** @type {string} */ path) {
  return path ? "/kb?folder=" + encodeURIComponent(path) : "/kb";
}

/** The short glyph of a page type, in the UI's language; the type's name is its title. */
export function glyphOf(/** @type {string} */ type) {
  switch (type) {
    case "concept": return t("glyph.concept");
    case "comparison": return t("glyph.comparison");
    case "procedure": return t("glyph.procedure");
    case "project": return t("glyph.project");
    case "note": return t("glyph.note");
    case "meeting": return t("glyph.meeting");
  }
  return "·";
}

/** The name of a page type, in the UI's language. */
export const typeLabel = (/** @type {string} */ type) => typeName(type);

export function TypeGlyph({ type }) {
  return html`<span class="nv-g" data-t=${type || ""} title=${typeLabel(type)} aria-hidden="true">${glyphOf(type)}</span>`;
}

/** The explorer's address of a view node. */
export function nodeHref(/** @type {string} */ path, /** @type {string} */ view, id = "") {
  const q = new URLSearchParams();
  if (path) q.set("folder", path);
  q.set("view", view);
  if (id) q.set("id", id);
  return "/kb?" + q.toString();
}

/** A view node's label and glyph. */
export function nodeLabel(/** @type {any} */ r) {
  switch (r.view) {
    case "sessions": return r.path ? t("tree.sessions") : t("tree.all_sessions");
    case "work": return r.id ? t("tree.work") : t("tree.inbox_work");
    case "map": return r.title || t("tree.map");
    case "today": return t("nav.today");
    case "records": return t("nav.records");
    case "location": return t("tree.location");
    case "inbox": return t("tree.inbox_items");
    case "unfiled": return t("tree.unfiled");
  }
  return r.view;
}
const glyphs = /** @type {Record<string, string>} */ ({ sessions: "◔", unfiled: "◌", work: "☰", map: "◇", today: "◷", records: "▦", location: "⌖", inbox: "✉" });
export function NodeGlyph({ view }) {
  return html`<span class="nv-g nv-v" aria-hidden="true">${glyphs[view] || "·"}</span>`;
}
/** Map nodes draw from the offline store; the rest need the hub. */
export const nodeOffline = (/** @type {string} */ view) => view === "map";

/** A chat outside any project with the hub's defaults. */
export function startPlainChat(/** @type {any} */ me) {
  return startProjectChat(me, "", {});
}
