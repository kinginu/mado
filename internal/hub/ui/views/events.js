// /events: the owner's event jobs (docs/events.md). Adding one shows the brief as a fire
// would read it; pressing add approves that text. Editing fills the form again.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { get, api } from "../api.js";
import { toast } from "../components/toast.js";
import { Page } from "./page.js";
import { FolderSelect, useFolderRows, folderExtras } from "../components/folderselect.js";
import { listPages, getPage } from "../kb/pages_api.js";
import { fmtTime } from "../util.js";
import { t } from "../i18n.js";

const hourEvent = /^timer\.hour\.(\d\d)$/;
const HOURS = Array.from({ length: 24 }, (_, i) => String(i).padStart(2, "0"));
const msTime = (/** @type {number} */ ms) => (ms ? fmtTime(new Date(ms).toISOString()) : "");
const fail = (/** @type {any} */ e) => toast(e.message);

/** An event name as the list shows it: the hourly timer's events as a time of day. */
function whenText(/** @type {string} */ ev) {
  const m = hourEvent.exec(ev);
  return m ? t("ev.daily_at", { hh: m[1] }) : ev;
}

function stateText(/** @type {string} */ s) {
  return ({ approved: t("ev.state.approved"), changed: t("ev.state.changed"), unapproved: t("ev.state.unapproved"),
    error: t("ev.state.error") })[s] || s;
}
const stateTone = { approved: "ok", changed: "warn", unapproved: "warn", error: "bad" };

function outcomeText(/** @type {string} */ o) {
  return ({ started: t("ev.outcome.started"), starting: t("ev.outcome.starting"), awaiting_approval: t("ev.outcome.awaiting"),
    skipped: t("ev.outcome.skipped"), failed: t("ev.outcome.failed"), rejected: t("ev.outcome.rejected"),
    expired: t("ev.outcome.expired"), superseded: t("ev.outcome.superseded") })[o] || o;
}
const outcomeTone = { started: "ok", awaiting_approval: "warn", expired: "warn", failed: "bad", rejected: "bad" };

/** A log row's outcome, detail, time and where it led (the session or the Approvals page). */
function Outcome({ r }) {
  return html`<span class=${"pill " + (outcomeTone[r.outcome] || "")}>${outcomeText(r.outcome)}</span>
    ${r.detail && html` <span>${r.detail}</span>`}
    <span class="muted"> · ${msTime(r.updated_at || r.created_at)}</span>
    ${r.session_id && html` · <a href=${"/s/" + encodeURIComponent(r.session_id)}>${t("ev.session")}</a>`}
    ${!r.session_id && r.outcome === "awaiting_approval" && html` · <a href="/approvals">${t("ev.approvals")}</a>`}`;
}

function JobRow({ j, onEdit, onChange }) {
  const del = async () => {
    if (!confirm(t("ev.remove_confirm", { name: j.name }))) return;
    try { await api("DELETE", "/api/events/jobs/" + encodeURIComponent(j.name)); onChange(); } catch (e) { fail(e); }
  };
  const src = "/kb/pages/" + encodeURIComponent(j.page) + "#" + encodeURIComponent(j.section);
  return html`<li>
    <div class="dev-line"><strong>${j.name}</strong><span class="pill">${whenText(j.event)}</span>
      <span class=${"pill " + (stateTone[j.state] || "")}>${stateText(j.state)}</span>
      <span class="spacer"></span>
      <button type="button" class="link" onClick=${() => onEdit(j)}>${t("ev.edit")}</button>
      <button type="button" class="link danger" onClick=${del}>${t("ev.remove")}</button></div>
    <div class="small muted">${t("ev.brief_from")} <a href=${src}>${j.page}#${j.section}</a>${j.version ? ` (v=${j.version})` : ""}${" · "}
      ${j.kind === "code" ? t("ev.kind_code") : t("ev.kind_chat")}${" · "}
      <a href=${"/records/id/" + j.item}>#${j.item}${j.item_title ? " " + j.item_title : ""}</a>
      ${j.profile && ` · ${t("ev.profile")} ${j.profile}`}${j.folder && ` · ${t("ev.folder")} ${j.folder}`}</div>
    ${j.state === "changed" && html`<div class="small warn-text">${t("ev.changed_help", { a: j.approved_version, v: j.version })}</div>`}
    ${j.state === "unapproved" && html`<div class="small warn-text">${t("ev.unapproved_help")}</div>`}
    ${j.error && html`<div class="small dev-err">${j.error}</div>`}
    <div class="small">${t("ev.last")}: ${j.last ? html`<${Outcome} r=${j.last} />` : html`<span class="muted">${t("ev.never")}</span>`}</div>
  </li>`;
}

const blank = { name: "", hour: "03", other: false, event: "", page: "", section: "", kind: "chat", item: "", profile: "", folder: "" };

/** The form's fields for an existing job. */
function formOf(/** @type {any} */ j) {
  const m = hourEvent.exec(j.event);
  return { name: j.name, hour: m ? m[1] : "03", other: !m, event: m ? "" : j.event, page: j.page, section: j.section,
    kind: j.kind, item: String(j.item), profile: j.profile || "", folder: j.folder || "" };
}

function AddForm({ app, init, onDone }) {
  const [f, setF] = useState(/** @type {any} */ (init || blank));
  const [pv, setPv] = useState(/** @type {any} */ (null));
  const [busy, setBusy] = useState(false);
  const [pages, setPages] = useState(/** @type {any[]} */ ([]));
  const [sections, setSections] = useState(/** @type {any[]} */ ([]));
  const [profiles, setProfiles] = useState(/** @type {string[]} */ ([]));
  const rows = useFolderRows(folderExtras(app));
  useEffect(() => { setF(init || blank); setPv(null); }, [init]);
  useEffect(() => {
    if (app.me.kb) listPages().then((r) => setPages(r.pages || []), () => {});
    get("/api/profiles").then((r) => setProfiles((r.profiles || []).map((/** @type {any} */ p) => p.name)), () => {});
  }, []);
  const page = f.page.trim(), section = f.section.trim();
  useEffect(() => {
    setSections([]);
    if (!page || !app.me.kb || !pages.some((p) => p.id === page)) return;
    getPage(page).then((r) => setSections(r.sections || []), () => {});
  }, [page, pages.length]);
  const set = (/** @type {string} */ k) => (/** @type {any} */ e) => setF({ ...f, [k]: e.currentTarget.value });
  // a preview belongs to the page and section it was read from
  const shown = pv && pv.page === page && pv.section === section ? pv : null;
  const preview = async () => {
    setBusy(true);
    try {
      const r = await get("/api/events/preview?page=" + encodeURIComponent(page) + "&section=" + encodeURIComponent(section));
      setPv({ ...r, page, section });
    } catch (e) { setPv(null); fail(e); } finally { setBusy(false); }
  };
  const submit = async (/** @type {Event} */ e) => {
    e.preventDefault();
    if (!shown) return;
    setBusy(true);
    try {
      const body = { name: f.name.trim(), event: f.other ? f.event.trim() : "timer.hour." + f.hour, page, section, kind: f.kind,
        item: Number(f.item), profile: f.profile.trim(), folder: f.folder, version: shown.version, hash: shown.hash };
      await api("POST", "/api/events/jobs", body);
      toast(t("ev.added", { name: body.name }), "info");
      setF(blank);
      setPv(null);
      onDone();
    } catch (x) {
      fail(x);
      if (/** @type {any} */ (x).status === 409 && /** @type {any} */ (x).data && /** @type {any} */ (x).data.version) setPv(null);
    } finally { setBusy(false); }
  };
  const ready = f.name.trim() && page && section && Number(f.item) > 0 && (!f.other || f.event.trim());
  return html`<form class="ev-form" onSubmit=${submit}>
    <label class="wk-row"><span class="wk-lab">${t("ev.name")}</span><input value=${f.name} required maxlength="100" autocomplete="off"
      readonly=${!!init} onInput=${set("name")} /></label>
    <div class="wk-row"><span class="wk-lab">${t("ev.when")}</span><span class="dev-line">
      <select aria-label=${t("ev.when")} value=${f.other ? "" : f.hour} onChange=${(/** @type {any} */ e) => {
        const v = e.currentTarget.value;
        setF(v ? { ...f, hour: v, other: false } : { ...f, other: true });
      }}>${HOURS.map((h) => html`<option key=${h} value=${h}>${t("ev.daily_at", { hh: h })}</option>`)}
        <option value="">${t("ev.other_event")}</option></select>
      ${f.other && html`<input aria-label=${t("ev.event_name")} placeholder=${t("ev.event_name")} value=${f.event} onInput=${set("event")} />`}</span></div>
    <p class="muted small wk-hint">${t("ev.tz_help")}</p>
    <label class="wk-row"><span class="wk-lab">${t("ev.page")}</span><input list="ev-pages" value=${f.page} required autocomplete="off"
      onInput=${set("page")} /></label>
    <datalist id="ev-pages">${pages.map((p) => html`<option key=${p.id} value=${p.id}>${p.title || p.path}</option>`)}</datalist>
    <label class="wk-row"><span class="wk-lab">${t("ev.section")}</span><input list="ev-sections" value=${f.section} required autocomplete="off"
      onInput=${set("section")} /></label>
    <datalist id="ev-sections">${sections.map((s) => html`<option key=${s.id} value=${s.id}>${s.heading}</option>`)}</datalist>
    <div class="wk-row"><span class="wk-lab">${t("ev.kind")}</span><span class="wk-seg">${["chat", "code"].map((k) => html`<button type="button" key=${k}
      aria-pressed=${f.kind === k ? "true" : "false"} onClick=${() => setF({ ...f, kind: k })}>${k === "chat" ? t("ev.kind_chat") : t("ev.kind_code")}</button>`)}</span></div>
    <label class="wk-row"><span class="wk-lab">${t("ev.item")}</span><input inputmode="numeric" value=${f.item} required placeholder="42"
      onInput=${set("item")} /></label>
    <label class="wk-row"><span class="wk-lab">${t("ev.profile")}</span><input list="ev-profiles" value=${f.profile} autocomplete="off"
      placeholder=${t("ev.optional")} onInput=${set("profile")} /></label>
    <datalist id="ev-profiles">${profiles.map((p) => html`<option key=${p} value=${p} />`)}</datalist>
    <label class="wk-row"><span class="wk-lab">${t("ev.folder")}</span>
      <${FolderSelect} rows=${rows || []} value=${f.folder} onChange=${(/** @type {string} */ v) => setF({ ...f, folder: v })} none=${t("ev.folder_none")} /></label>
    ${shown && html`<div class="ev-preview">
      <div class="small muted">${t("ev.preview_head", { page, section, v: shown.version, n: shown.bytes, limit: shown.limit })}</div>
      <pre class="ev-brief">${shown.text}</pre></div>`}
    <p class="muted small">${t("ev.approve_help")}</p>
    <div class="buttons">
      <button type="button" class="secondary" disabled=${busy || !page || !section} onClick=${preview}>${t("ev.preview")}</button>
      <button type="submit" disabled=${busy || !shown || !ready}>${t("ev.add")}</button>
      ${init && html`<button type="button" class="secondary" onClick=${() => onDone(true)}>${t("ev.cancel")}</button>`}</div>
  </form>`;
}

export function EventsView({ app }) {
  const [d, setD] = useState(/** @type {any} */ (null));
  const [log, setLog] = useState(/** @type {any[]} */ ([]));
  const [edit, setEdit] = useState(/** @type {any} */ (null));
  const load = useCallback(() => {
    get("/api/events/jobs").then(setD, fail);
    get("/api/events/log?limit=20").then((r) => setLog(r.rows || []), fail);
  }, []);
  useEffect(load, []);
  const startEdit = (/** @type {any} */ j) => {
    setEdit(formOf(j));
    requestAnimationFrame(() => { const el = document.getElementById("ev-add"); if (el) el.scrollIntoView({ behavior: "smooth" }); });
  };
  return html`<${Page} app=${app} title=${t("ev.title")}>
    <p class="small muted">${t("ev.intro")}</p>
    ${d && !d.events_on && html`<p class="notice warn">${t("ev.off")}</p>`}
    <section class="card">
      <h3 class="section-h first">${t("ev.jobs")}</h3>
      ${!d ? html`<div class="muted">${t("ev.loading")}</div>` : d.jobs.length === 0 ? html`<p class="small">${t("ev.none")}</p>`
        : html`<ul class="list">${d.jobs.map((/** @type {any} */ j) => html`<${JobRow} key=${j.name} j=${j} onEdit=${startEdit} onChange=${load} />`)}</ul>`}
    </section>
    <section class="card" id="ev-add">
      <h3 class="section-h first">${edit ? t("ev.edit_head", { name: edit.name }) : t("ev.add_head")}</h3>
      <${AddForm} app=${app} init=${edit} onDone=${(/** @type {boolean} */ cancelled) => { setEdit(null); if (!cancelled) load(); }} />
    </section>
    <section class="card">
      <h3 class="section-h first">${t("ev.log")}</h3>
      ${log.length === 0 ? html`<p class="small muted">${t("ev.log_none")}</p>`
        : html`<ul class="list">${log.map((r, i) => html`<li key=${i} class="small">
          <strong>${r.job}</strong> <span class="muted">${whenText(r.event)} · ${fmtTime(r.at)}</span>
          <div><${Outcome} r=${r} /></div></li>`)}</ul>`}
    </section>
  <//>`;
}
