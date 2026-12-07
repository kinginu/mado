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

/** A chat outside any project with the hub's defaults. */
export function startPlainChat(/** @type {any} */ me) {
  return startProjectChat(me, "", {});
}
