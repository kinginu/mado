// The session panel's folder: the home a session belongs to (DESIGN §41.2), changeable at
// any time. A project's folder makes it the project's session. Shown only when the
// knowledge base answers.
import { html } from "../lib.js";
import { setSessionHome } from "../kb/projects_api.js";
import { FolderSelect, useFolderRows } from "./folderselect.js";
import { toast } from "./toast.js";
import { t } from "../i18n.js";

/** @param {{s: any, onSaved: (v: any) => void, extra?: string[]}} p extra: folders known only from sessions or mounts */
export function ProjectSection({ s, onSaved, extra = [] }) {
  const rows = useFolderRows(extra);
  if (!rows) return null;
  const pick = async (/** @type {string} */ v) => {
    try { const r = await setSessionHome(s.id, v); onSaved(r.session); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const href = s.project ? "/kb/pages/" + encodeURIComponent(s.project) : "/kb?folder=" + encodeURIComponent(s.home || "");
  return html`<section class="project-pick"><label class="kv"><span class="k">${t("dock.folder")}</span>
    <${FolderSelect} rows=${rows} value=${s.home || ""} onChange=${pick} none=${t("nav.unfiled")} /></label>
    ${s.home && html`<a class="small" href=${href}>${s.project ? s.project_title || s.project : s.home.split("/").pop()}</a>`}</section>`;
}
