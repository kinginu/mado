// The conversations panel of a project page (DESIGN §37.5): the project's sessions with
// kind, machine, last activity and the sections each changed; New chat and New code
// session; an open session shows its live transcript and composer here (the session view
// itself, docked) while the page stays in view. On narrow screens it is a full-screen sheet.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { get } from "../api.js";
import { toast } from "../components/toast.js";
import { ResizeHandle } from "../components/resize.js";
import { SessionView } from "./session.js";
import { getProject, putSettings, startProjectChat, startProjectCode } from "../kb/projects_api.js";
import { ArchiveBox } from "./project_archive.js";
import { t, fmtAgo } from "../i18n.js";
import { cx, baseState } from "../util.js";

const POLL_MS = 15000;
const kindOf = (/** @type {any} */ s) => (s.kind === "code" ? "code" : "chat");
const verb = (/** @type {string} */ k) => (k === "created" ? t("dock.ch_created") : k === "reviewed" ? t("dock.ch_reviewed") : t("dock.ch_edited"));

/** Marks the page's sections the open session changed (a data attribute Preact leaves alone). */
function markSections(/** @type {string[]} */ ids) {
  for (const el of document.querySelectorAll("[data-dock-changed]")) el.removeAttribute("data-dock-changed");
  for (const id of ids) { const el = document.getElementById("kbs-" + id); if (el) el.setAttribute("data-dock-changed", ""); }
}

function SessionRow({ s, on, onOpen }) {
  return html`<button type="button" class=${cx("srow", on && "on")} onClick=${() => onOpen(s.id)}>
    <span class="l1">${s.running ? html`<i class="nv-run" title=${t("dock.running")}></i>` : html`<i class="nv-idle"></i>`}
      <span class="st">${s.title || t("nav.untitled")}</span><span class=${"kind-chip k-" + kindOf(s)}>${kindOf(s) === "code" ? t("dock.code") : t("dock.chat")}</span></span>
    <span class="l2">${[s.machine, fmtAgo(s.last_at), s.running ? baseState(s.state) : ""].filter(Boolean).join(" · ")}</span>
    ${s.changes && s.changes.length > 0 && html`<span class="l3">${s.changes.slice(0, 6).map((c) => html`<a class="nv-chg" href=${"#" + c.section}
      onClick=${(/** @type {Event} */ e) => e.stopPropagation()}><b>${c.heading || c.section}</b> ${verb(c.kind)}</a>`)}</span>`}
  </button>`;
}

/** The new code session form, when the project has no default machine and directory. */
function CodeForm({ project, settings, onStarted, onCancel }) {
  const [machines, setMachines] = useState(/** @type {any[]} */ ([]));
  const [machine, setMachine] = useState(settings.machine || "");
  const [cwd, setCwd] = useState(settings.cwd || "");
  const [keep, setKeep] = useState(true);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    get("/api/machines").then((r) => {
      const ms = (r.machines || []).filter((/** @type {any} */ m) => m.online);
      setMachines(ms);
      if (!machine && ms.length) setMachine(ms[0].name);
    }, () => {});
  }, []);
  const m = machines.find((x) => x.name === machine);
  const go = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setBusy(true);
    try {
      if (keep) await putSettings(project, { ...settings, machine, cwd });
      onStarted(await startProjectCode(project, machine, cwd));
    } catch (err) { toast(/** @type {any} */ (err).message); } finally { setBusy(false); }
  };
  return html`<form class="dock-form" onSubmit=${go}>
    <label>${t("dock.machine")}<select value=${machine} onChange=${(/** @type {any} */ e) => setMachine(e.currentTarget.value)}>
      ${machines.map((x) => html`<option key=${x.name} value=${x.name}>${x.name}</option>`)}</select></label>
    <label>${t("dock.cwd")}<input list="dock-cwds" value=${cwd} placeholder="/home/…" onInput=${(/** @type {any} */ e) => setCwd(e.currentTarget.value)} required />
      <datalist id="dock-cwds">${((m && m.projects) || []).map((/** @type {string} */ p) => html`<option value=${p} />`)}</datalist></label>
    <label class="dock-keep"><input type="checkbox" checked=${keep} onChange=${(/** @type {any} */ e) => setKeep(e.currentTarget.checked)} /> ${t("dock.remember")}</label>
    <div class="buttons"><button type="submit" disabled=${busy || !machine || !cwd}>${t("dock.start")}</button>
      <button type="button" class="secondary" onClick=${onCancel}>${t("dock.cancel")}</button></div>
  </form>`;
}

/** The project's defaults for new sessions: machine and directory, chat backend, profile, model. */
function Defaults({ project, settings, onSaved }) {
  const [v, setV] = useState(settings);
  useEffect(() => setV(settings), [JSON.stringify(settings)]);
  const field = (/** @type {string} */ k, /** @type {string} */ label, ph = "") => html`<label>${label}
    <input value=${v[k] || ""} placeholder=${ph} onInput=${(/** @type {any} */ e) => setV({ ...v, [k]: e.currentTarget.value })} /></label>`;
  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    try { onSaved(await putSettings(project, v)); toast(t("dock.saved"), "info"); } catch (err) { toast(/** @type {any} */ (err).message); }
  };
  return html`<details class="dk-defaults"><summary>${t("dock.defaults")}</summary>
    <form class="dock-form" onSubmit=${save}>
      ${field("machine", t("dock.machine"))}${field("cwd", t("dock.cwd"), "/home/…")}
      <label>${t("dock.chat_backend")}<select value=${v.chat_backend || ""} onChange=${(/** @type {any} */ e) => setV({ ...v, chat_backend: e.currentTarget.value })}>
        <option value="">${t("dock.backend_auto")}</option><option value="claude">Claude Code</option><option value="light">Light</option></select></label>
      ${field("chat_profile", t("dock.chat_profile"))}${field("chat_model", t("dock.chat_model"))}
      <div class="buttons"><button type="submit" class="secondary">${t("dock.save")}</button></div>
    </form></details>`;
}

export function ProjectDock({ app, project, sid, onSid, open, onClose }) {
  const [d, setD] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  const [form, setForm] = useState(false);
  const [busy, setBusy] = useState(false);
  const load = useCallback(() => getProject(project).then((r) => { setD(r); setErr(""); }, (e) => setErr(e.message)), [project]);
  useEffect(() => {
    load();
    const tm = setInterval(() => { if (!document.hidden) load(); }, POLL_MS);
    return () => clearInterval(tm);
  }, [load]);
  useEffect(() => { if (sid) load(); }, [sid]);
  const sessions = (d && d.sessions) || [];
  const cur = sessions.find((/** @type {any} */ s) => s.id === sid);
  useEffect(() => {
    // the page may still be loading: mark again while it renders
    const ids = cur ? cur.changes.map((/** @type {any} */ c) => c.section) : [];
    markSections(ids);
    const tms = [300, 1000, 2500].map((ms) => setTimeout(() => markSections(ids), ms));
    return () => tms.forEach(clearTimeout);
  }, [cur && JSON.stringify(cur.changes)]);
  useEffect(() => () => markSections([]), []);

  const opened = (/** @type {string} */ id) => { app.refreshSessions(); onSid(id); load(); };
  const newChat = async () => {
    setBusy(true);
    try { opened(await startProjectChat(app.me, project, (d && d.settings) || {})); } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const newCode = async () => {
    const st = (d && d.settings) || {};
    if (!st.machine || !st.cwd) { setForm(true); return; }
    setBusy(true);
    try { opened(await startProjectCode(project, st.machine, st.cwd)); } catch (e) { toast(/** @type {any} */ (e).message); setForm(true); } finally { setBusy(false); }
  };
  const running = sessions.filter((/** @type {any} */ s) => s.running), earlier = sessions.filter((/** @type {any} */ s) => !s.running);

  return html`<aside class=${cx("pc-dock", open && "open")} aria-label=${t("dock.title")}>
    <${ResizeHandle} name="dock" cssVar="--dock-w" min=${300} max=${720} side="start" grow=${-1} label=${t("resize.dock")} />
    ${sid ? html`<${SessionView} key=${sid} id=${sid} app=${app}
        dock=${{ onOpen: (/** @type {string} */ id) => opened(id), onBack: () => { onSid(""); load(); }, full: (/** @type {MouseEvent} */ e) => { e.preventDefault(); app.navigate("/s/" + sid); } }} />`
      : html`<div class="dk-head"><b>${t("dock.title")}</b><span class="nv-n">${sessions.length}</span>
          <button type="button" class="icon-btn dk-close" aria-label=${t("dock.close")} onClick=${onClose}>×</button></div>
        <div class="dk-new"><button type="button" disabled=${busy} onClick=${newChat}>＋ ${t("nav.new_chat")}</button>
          <button type="button" class="secondary" disabled=${busy} onClick=${newCode}>＋ ${t("dock.new_code")}</button></div>
        ${form && html`<${CodeForm} project=${project} settings=${(d && d.settings) || {}} onStarted=${(/** @type {string} */ id) => { setForm(false); opened(id); }} onCancel=${() => setForm(false)} />`}
        <${Defaults} project=${project} settings=${(d && d.settings) || {}} onSaved=${(/** @type {any} */ st) => setD((x) => x && { ...x, settings: st })} />
        ${d && html`<${ArchiveBox} app=${app} project=${project} title=${(d.project && d.project.title) || project} />`}
        <div class="dk-list">
          ${err && html`<p class="kb-error">${err}</p>`}
          ${!d && !err && html`<p class="muted">${t("common.loading")}</p>`}
          ${d && !sessions.length && html`<p class="muted dk-sub">${t("dock.none")}</p>`}
          ${running.length > 0 && html`<div class="dk-sub">${t("dock.running")}</div>${running.map((/** @type {any} */ s) => html`<${SessionRow} key=${s.id} s=${s} on=${false} onOpen=${onSid} />`)}`}
          ${earlier.length > 0 && html`<div class="dk-sub">${t("dock.earlier")}</div>${earlier.map((/** @type {any} */ s) => html`<${SessionRow} key=${s.id} s=${s} on=${false} onOpen=${onSid} />`)}`}
        </div>`}
  </aside>`;
}
