// The session panel's project: the primary project a session is grouped under, changeable
// at any time (DESIGN §37.3). Shown only when the knowledge base answers.
import { html, useState, useEffect } from "../lib.js";
import { listProjects, setSessionProject } from "../kb/projects_api.js";
import { toast } from "./toast.js";
import { t } from "../i18n.js";

export function ProjectSection({ s, onSaved }) {
  const [projects, setProjects] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => { listProjects().then((r) => setProjects(r.projects || []), () => setProjects(null)); }, []);
  if (!projects || (!projects.length && !s.project)) return null;
  const pick = async (/** @type {string} */ v) => {
    try { const r = await setSessionProject(s.id, v); onSaved(r.session); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  return html`<section class="project-pick"><label class="kv"><span class="k">${t("dock.project")}</span>
    <select value=${s.project || ""} onChange=${(/** @type {any} */ e) => pick(e.currentTarget.value)}>
      <option value="">${t("dock.no_project")}</option>
      ${projects.map((p) => html`<option key=${p.id} value=${p.id}>${p.title}</option>`)}
    </select></label>
    ${s.project && html`<a class="small" href=${"/kb/pages/" + encodeURIComponent(s.project)}>${s.project_title || s.project}</a>`}</section>`;
}
