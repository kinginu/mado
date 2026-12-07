// The basis of statements on a page (DESIGN §39.7): a label per section, the facts of an
// observation, re-verifications, the Corrected strip with its history, the "basis
// changed" flag of a citing section, and the Corrections and Review lists of a project.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { get, api } from "../api.js";
import { toast } from "../components/toast.js";
import { t } from "../i18n.js";
import { cx } from "../util.js";

export const basisName = (/** @type {string} */ b) => ({ settled: t("basis.settled"), observed: t("basis.observed"), hypothesis: t("basis.hypothesis") })[b] || b;

export const getBasis = (/** @type {string} */ id) => get("/api/kb/pages/" + encodeURIComponent(id) + "/basis");
const S = (/** @type {string} */ page, /** @type {string} */ sid) => "/api/kb/pages/" + encodeURIComponent(page) + "/sections/" + encodeURIComponent(sid);

/** The label chip and, when a cited section was corrected, the flag; beside a heading. */
export function BasisChips({ s }) {
  if (!s) return null;
  const open = (s.flags || []).filter((/** @type {any} */ f) => f.state === "open");
  return html`${s.label && html`<span class=${"bs-chip b-" + s.label}>${basisName(s.label)}</span>`}
    ${open.length > 0 && html`<span class="bs-chip b-changed" title=${t("basis.changed_title", { x: cited(open[0]), d: open[0].correction.date })}>⚑ ${t("basis.changed")}</span>`}`;
}

const cited = (/** @type {any} */ f) => (f.correction.page_title || f.correction.page_id) + " › " + (f.correction.heading || f.correction.section_id);
const sessionHref = (/** @type {string} */ id) => "/s/" + encodeURIComponent(id);

/** Under the heading: the facts line, the Corrected strip and the review flags. */
export function BasisUnder({ page, sid, s, editable, onChanged, onAsk }) {
  const [form, setForm] = useState("");
  if (!s) return null;
  const own = s.own || {};
  const verified = s.verified || [];
  const last = verified[verified.length - 1];
  const corr = s.corrections || [];
  const flags = (s.flags || []).filter((/** @type {any} */ f) => f.state === "open");
  const facts = s.label === "observed" ? [
    s.observed && t("basis.observed_on", { d: s.observed }),
    own.commit && html`${t("basis.commit")} <code>${own.commit}</code>`,
    own.env,
    s.session && html`<a href=${sessionHref(s.session)}>${t("basis.session")} →</a>`,
    last && html`${t("basis.reverified", { d: last.date, n: verified.length })}${last.session_id ? html` <a href=${sessionHref(last.session_id)}>→</a>` : ""}`,
    (own.depends || []).length > 0 && html`${t("basis.depends")} ${own.depends.map((/** @type {string} */ d) => html`<code>${d}</code> `)}`,
  ].filter(Boolean) : [];
  const review = async (/** @type {any} */ f, /** @type {string} */ state) => {
    try { await api("POST", "/api/kb/review", { page, section: sid, correction: f.correction.id, state }); onChanged(); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  return html`<div class="bs-under">
    ${(facts.length > 0 || editable) && html`<div class="bs-facts">${facts.map((f, i) => html`${i > 0 ? " · " : ""}${f}`)}
      ${editable && s.label === "observed" && html`<button type="button" class="link bs-act" title=${t("basis.verify_title")} onClick=${() => setForm(form === "verify" ? "" : "verify")}>${t("basis.verify")}</button>`}
      ${editable && html`<button type="button" class="link bs-act" title=${t("basis.correct_title")} onClick=${() => setForm(form === "correct" ? "" : "correct")}>${t("basis.correct")}</button>`}</div>`}
    ${form && html`<${BasisForm} kind=${form} page=${page} sid=${sid} onDone=${(/** @type {boolean} */ ok) => { setForm(""); if (ok) onChanged(); }} />`}
    ${corr.length > 0 && html`<${Corrected} list=${corr} />`}
    ${flags.map((/** @type {any} */ f) => html`<div class="bs-flag">
      <span>${t("basis.cites", { x: cited(f), d: f.correction.date })} <a href=${"/kb/pages/" + encodeURIComponent(f.correction.page_id) + "#" + f.correction.section_id}>${t("basis.open")}</a></span>
      <s class="muted">${f.correction.was}</s>
      ${editable && html`<span class="bs-flag-act"><button type="button" class="secondary" onClick=${() => review(f, "holds")}>${t("basis.holds")}</button>
        ${onAsk && html`<button type="button" class="secondary" onClick=${() => onAsk(sid)}>${t("basis.ask_fix")}</button>`}</span>`}</div>`)}
  </div>`;
}

/** The Corrected strip: the latest correction, the earlier ones behind History. */
function Corrected({ list }) {
  const c = list[list.length - 1];
  const row = (/** @type {any} */ x) => html`<div class="bs-corr-row">
    <div><span class="bs-k">${t("basis.was")}</span> <s>${x.was}</s></div>
    <div><span class="bs-k">${t("basis.now")}</span> <b>${x.now}</b></div>
    ${x.evidence && html`<div class="bs-ev"><span class="bs-k">${t("basis.why")}</span> ${x.evidence}</div>`}</div>`;
  return html`<div class="bs-corr"><div class="bs-corr-head"><b>${t("basis.corrected").toUpperCase()}</b> <span class="muted">${c.date}</span>
      ${c.session_id && html` · <a href=${sessionHref(c.session_id)}>${t("basis.sessions")} →</a>`}</div>
    ${row(c)}
    ${list.length > 1 && html`<details><summary>${t("basis.history", { n: list.length })}</summary>
      ${list.slice(0, -1).reverse().map((/** @type {any} */ x) => html`<div class="bs-hist"><span class="muted">${x.date}</span>${row(x)}</div>`)}</details>`}</div>`;
}

function BasisForm({ kind, page, sid, onDone }) {
  const [v, setV] = useState({ was: "", now: "", evidence: "" });
  const field = (/** @type {string} */ k, /** @type {string} */ label) => html`<label>${label}<textarea rows="2" value=${/** @type {any} */ (v)[k]}
    onInput=${(/** @type {any} */ e) => setV({ ...v, [k]: e.currentTarget.value })}></textarea></label>`;
  const go = async (/** @type {Event} */ e) => {
    e.preventDefault();
    try {
      if (kind === "verify") await api("POST", S(page, sid) + "/verify", { evidence: v.evidence });
      else await api("POST", S(page, sid) + "/corrections", v);
      onDone(true);
    } catch (err) { toast(/** @type {any} */ (err).message); }
  };
  return html`<form class="bs-form" onSubmit=${go}>
    ${kind === "correct" && html`${field("was", t("basis.was"))}${field("now", t("basis.now"))}`}
    ${field("evidence", kind === "verify" ? t("basis.verify_evidence") : t("basis.why"))}
    <div class="buttons"><button type="submit">${kind === "verify" ? t("basis.verify") : t("basis.correct")}</button>
      <button type="button" class="secondary" onClick=${() => onDone(false)}>${t("work.cancel")}</button></div></form>`;
}

/** The rail card: the project's corrections, and the sections to review. */
export function BasisRail({ project, refresh }) {
  const [tab, setTab] = useState("corrections");
  const [corr, setCorr] = useState(/** @type {any[]|null} */ (null));
  const [flags, setFlags] = useState(/** @type {any[]|null} */ (null));
  const load = useCallback(() => {
    if (project) get("/api/kb/projects/" + encodeURIComponent(project) + "/corrections").then((r) => setCorr(r.corrections || []), () => setCorr([]));
    get("/api/kb/review" + (project ? "?project=" + encodeURIComponent(project) : "")).then((r) => setFlags(r.flags || []), () => setFlags([]));
  }, [project]);
  useEffect(() => { load(); }, [load, refresh]);
  const decide = async (/** @type {any} */ f, /** @type {string} */ state) => {
    try { await api("POST", "/api/kb/review", { page: f.page_id, section: f.section_id, correction: f.correction.id, state }); load(); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const nFlags = (flags || []).length;
  return html`<div class="pg-card bs-rail">
    <div class="wk-seg bs-tabs">${project && html`<button type="button" aria-pressed=${tab === "corrections" ? "true" : "false"} onClick=${() => setTab("corrections")}>${t("basis.corrections")}</button>`}
      <button type="button" aria-pressed=${tab === "review" || !project ? "true" : "false"} onClick=${() => setTab("review")}>${t("basis.review")}${nFlags ? " " + nFlags : ""}</button></div>
    ${tab === "corrections" && project ? (corr && corr.length ? corr.map((c) => html`<div class="bs-item">
        <div class="bs-item-head"><b>${c.date}</b> <a href=${"/kb/pages/" + encodeURIComponent(c.page_id) + "#" + c.section_id}>${c.page_title} › ${c.heading || c.section_id}</a></div>
        <div><span class="bs-k">${t("basis.was")}</span> <s>${c.was}</s></div>
        <div><span class="bs-k">${t("basis.now")}</span> ${c.now}</div>
        ${c.evidence && html`<div><span class="bs-k">${t("basis.why")}</span> ${c.evidence}</div>`}
        ${c.session_id && html`<div><span class="bs-k">${t("basis.sessions")}</span> <a href=${sessionHref(c.session_id)}>${c.session_id.slice(0, 8)}</a></div>`}</div>`)
        : html`<p class="muted small">${t("basis.no_corrections")}</p>`)
      : html`<p class="muted small">${t("basis.review_sub")}</p>
        ${flags && flags.length ? flags.map((f) => html`<div class="bs-item">
          <div class="bs-item-head"><b>${f.page_title} › ${f.heading || f.section_id}</b></div>
          <div class="small">${t("basis.cites", { x: cited(f), d: f.correction.date })}</div>
          <s class="muted small">${f.correction.was}</s>
          <div class="buttons"><a class="button secondary" href=${"/kb/pages/" + encodeURIComponent(f.page_id) + "#" + f.section_id}>${t("basis.open")}</a>
            <button type="button" class="secondary" onClick=${() => decide(f, "holds")}>${t("basis.holds")}</button></div></div>`)
          : html`<p class="muted small">${t("basis.no_review")}</p>`}`}
  </div>`;
}

/** The folder listing's default label (DESIGN §39.7). */
export function FolderBasis({ path }) {
  const [v, setV] = useState(/** @type {string|null} */ (null));
  useEffect(() => { get("/api/kb/folders/basis").then((r) => setV((r.folders || {})[path] || ""), () => setV(null)); }, [path]);
  if (v === null || !path) return null;
  const set = async (/** @type {string} */ b) => {
    try { await api("PUT", "/api/kb/folders/basis", { path, basis: b }); setV(b); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  return html`<label class=${cx("bs-folder", v && "b-" + v)} title=${t("basis.folder_default_title")}>${t("basis.folder_default")}
    <select value=${v} onChange=${(/** @type {any} */ e) => set(e.currentTarget.value)}>
      <option value="">${t("basis.default_none")}</option>
      ${["settled", "observed", "hypothesis"].map((b) => html`<option value=${b}>${basisName(b)}</option>`)}</select></label>`;
}
