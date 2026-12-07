// Archive or delete a project (DESIGN §38.5): a dry run first (what moves, the bytes it
// frees, links and map nodes outside that will point at archived pages), then Archive;
// Delete for good needs the project's title typed. Owner-only; never a model tool.
import { html, useState } from "../lib.js";
import { toast } from "../components/toast.js";
import { archivePlan, archiveProject, deleteProject, forgetLists } from "../kb/projects_api.js";
import { t, fmtDate } from "../i18n.js";
import { fmtBytes } from "../util.js";

function PlanView({ pl }) {
  const span = pl.first_at ? `${fmtDate(pl.first_at)} – ${fmtDate(pl.last_at)}` : "";
  return html`<div class="ar-plan">
    <ul class="ar-counts">
      <li>${t("arch.n_chats", { n: pl.sessions.length })}</li>
      ${pl.scope === "all" && html`<li>${t("arch.n_pages", { n: pl.pages.length })}</li><li>${t("arch.n_records", { n: pl.records })}</li>`}
      <li>${t("arch.n_files", { n: pl.files })}</li>
    </ul>
    ${span && html`<p class="muted">${span}</p>`}
    <p>${t("arch.frees", { size: fmtBytes(pl.bytes), db: fmtBytes(pl.db_bytes) })}</p>
    ${pl.busy.length > 0 && html`<p class="kb-error">${t("arch.busy", { n: pl.busy.length })}</p>`}
    ${pl.outside.length > 0 && html`<div class="ar-out"><p>${t("arch.outside")}</p><ul>${pl.outside.map((/** @type {any} */ o) =>
      html`<li>${o.kind === "map" ? t("arch.out_map", { from: o.title || o.from, to: o.to }) : t("arch.out_link", { from: o.title || o.from, to: o.to })}</li>`)}</ul></div>`}
  </div>`;
}

export function ArchiveBox({ app, project, title }) {
  const [scope, setScope] = useState("all");
  const [pl, setPl] = useState(/** @type {any} */ (null));
  const [busy, setBusy] = useState(false);
  const [typed, setTyped] = useState("");
  const [bundle, setBundle] = useState(true);
  const check = async (/** @type {string} */ sc) => {
    setScope(sc);
    setBusy(true);
    try { setPl(await archivePlan(project, sc)); } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const done = async (/** @type {any} */ r, /** @type {string} */ msg) => {
    toast(msg, "info");
    await forgetLists(scope === "all" && pl ? pl.pages.map((/** @type {any} */ p) => p.id) : []);
    app.refreshSessions();
    app.navigate(r.state === "archived" && scope === "sessions" ? "/kb/pages/" + encodeURIComponent(project) : "/");
  };
  const archive = async () => {
    setBusy(true);
    try {
      const r = await archiveProject(project, scope);
      done(r, t("arch.archived", { size: fmtBytes(r.freed) }));
    } catch (e) { toast(/** @type {any} */ (e).message); setBusy(false); }
  };
  const del = async () => {
    setBusy(true);
    try {
      const r = await deleteProject(project, typed, bundle);
      done(r, t("arch.deleted", { size: fmtBytes(r.freed) }));
    } catch (e) { toast(/** @type {any} */ (e).message); setBusy(false); }
  };
  return html`<details class="dk-defaults ar-box" onToggle=${(/** @type {any} */ e) => { if (e.currentTarget.open && !pl) check(scope); }}>
    <summary>${t("arch.title")}</summary>
    <div class="dock-form">
      <fieldset class="ar-scope"><legend>${t("arch.what")}</legend>
        <label><input type="radio" name="ar-scope" checked=${scope === "all"} onChange=${() => check("all")} /> ${t("arch.scope_all")}</label>
        <label><input type="radio" name="ar-scope" checked=${scope === "sessions"} onChange=${() => check("sessions")} /> ${t("arch.scope_sessions")}</label>
      </fieldset>
      ${!pl ? html`<p class="muted">${t("common.loading")}</p>` : html`<${PlanView} pl=${pl} />`}
      <div class="buttons"><button type="button" disabled=${busy || !pl || pl.busy.length > 0} title=${t("arch.archive_title")} onClick=${archive}>${t("arch.archive")}</button></div>
      <hr />
      <label>${t("arch.type_title", { title })}<input value=${typed} autocomplete="off" onInput=${(/** @type {any} */ e) => setTyped(e.currentTarget.value)} /></label>
      <label class="dock-keep"><input type="checkbox" checked=${bundle} onChange=${(/** @type {any} */ e) => setBundle(e.currentTarget.checked)} /> ${t("arch.keep_bundle")}</label>
      <div class="buttons"><button type="button" class="danger" disabled=${busy || typed.trim() !== title || (pl && pl.busy.length > 0)} onClick=${del}>${t("arch.delete")}</button></div>
    </div>
  </details>`;
}
