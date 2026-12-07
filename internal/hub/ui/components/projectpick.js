// The session panel's folder: the home a session belongs to (DESIGN §41.2), changeable at
// any time. A project's folder makes it the project's session. Shown only when the
// knowledge base answers.
import { html, useState, useEffect } from "../lib.js";
import { setSessionHome } from "../kb/projects_api.js";
import { listFolders } from "../kb/pages_api.js";
import { orderTop, folderOrder } from "../kb/tree_model.js";
import { toast } from "./toast.js";
import { t } from "../i18n.js";

export function ProjectSection({ s, onSaved }) {
  const [folders, setFolders] = useState(/** @type {string[]|null} */ (null));
  useEffect(() => { listFolders().then((r) => setFolders(orderTop((r.folders || []).map((/** @type {any} */ f) => f.path), folderOrder(), (p) => p)), () => setFolders(null)); }, []);
  if (!folders) return null;
  const pick = async (/** @type {string} */ v) => {
    try { const r = await setSessionHome(s.id, v); onSaved(r.session); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const all = s.home && !folders.includes(s.home) ? [s.home, ...folders] : folders;
  const href = s.project ? "/kb/pages/" + encodeURIComponent(s.project) : "/kb?folder=" + encodeURIComponent(s.home || "");
  return html`<section class="project-pick"><label class="kv"><span class="k">${t("dock.folder")}</span>
    <select value=${s.home || ""} onChange=${(/** @type {any} */ e) => pick(e.currentTarget.value)}>
      <option value="">${t("nav.unfiled")}</option>
      ${all.map((p) => html`<option key=${p} value=${p}>${p}</option>`)}
    </select></label>
    ${s.home && html`<a class="small" href=${href}>${s.project ? s.project_title || s.project : s.home.split("/").pop()}</a>`}</section>`;
}
