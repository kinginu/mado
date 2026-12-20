// Right panel (DESIGN §17.5). On top what identifies and steers the session: title, state,
// done mark, machine, cwd, folder, permissions, and pending approvals when there are any.
// The rest sits in collapsible sections whose summary line is a digest of their content;
// which ones are open is remembered per section. Session actions at the bottom.
import { html, useState } from "../lib.js";
import { fmtTokens, fmtMoney, fmtBytes, shortModel, baseState, modeOptionLabel, fmtClock } from "../util.js";
import { ApprovalCard, questionsOf } from "./transcript.js";
import { ExternalPanel, isExternal } from "./sessionrecord.js";
import { ScopeSection, scopeText } from "./scope.js";
import { ProjectSection } from "./projectpick.js";
import { t } from "../i18n.js";
import { TitleRow } from "./titlefield.js";

/** The owner's done mark (DESIGN §41.7) and its switch. */
function DoneRow({ s, setDone }) {
  return html`<${Row} k=${t("nav.done")}>${s.done ? "✓ " : ""}<button type="button" class="secondary small-btn"
    onClick=${() => setDone(!s.done)}>${s.done ? t("session.reopen") : t("session.mark_done")}</button><//>`;
}

function Row({ k, children }) {
  return html`<div class="kv"><span class="k">${k}</span><span class="v">${children}</span></div>`;
}

// Which sections are open, by section id, in one localStorage entry.
const FOLD_KEY = "mado.panel.sections";

function readFolds() {
  try { return JSON.parse(localStorage.getItem(FOLD_KEY) || "{}") || {}; } catch (e) { return {}; }
}

/** A collapsible section: the title and a one-line digest stay visible when closed. */
function Fold({ id, title, summary, open = false, cls = "", children }) {
  const [isOpen, setOpen] = useState(() => {
    const v = readFolds()[id];
    return typeof v === "boolean" ? v : open;
  });
  const onToggle = (/** @type {any} */ e) => {
    const v = e.currentTarget.open;
    if (v === isOpen) return;
    setOpen(v);
    try { localStorage.setItem(FOLD_KEY, JSON.stringify({ ...readFolds(), [id]: v })); } catch (err) { /* private mode */ }
  };
  return html`<section class=${"fold " + cls}><details open=${isOpen} onToggle=${onToggle}>
    <summary><span class="fold-title">${title}</span>${summary ? html`<span class="fold-sum">${summary}</span>` : null}</summary>
    <div class="fold-body">${children}</div>
  </details></section>`;
}

const machineText = (/** @type {any} */ s) => s.machine + (s.online ? "" : " " + t("panel.offline"));

/** The one-line model summary of usage.Stats: "model ×N (sub), … · Agent ×M". */
function modelsSummary(/** @type {any} */ stats) {
  const rows = (stats && stats.Rows) || [];
  const calls = (stats && stats.AgentCalls) || 0;
  const short = rows.map((r) => `${shortModel(r.Model)} ×${r.Events}${r.Subagent ? " " + t("panel.models_sub") : ""}`).join(", ");
  return (short || t("panel.none_yet")) + (calls ? ` · Agent ×${calls}` : "");
}

/** The Models panel (DESIGN §15): usage.Stats as JSON (Rows, AgentCalls, Tokens). */
export function ModelsPanel({ stats }) {
  const rows = (stats && stats.Rows) || [];
  const tokens = (stats && stats.Tokens) || [];
  const calls = (stats && stats.AgentCalls) || 0;
  return html`<${Fold} id="models" cls="models" title=${t("panel.models")} summary=${modelsSummary(stats)}>
    ${rows.length > 0 && html`<div class="table-wrap"><table>
      <caption>${t("panel.models_roles_caption")}</caption>
      <thead><tr><th>${t("panel.col_role")}</th><th>${t("panel.col_model")}</th><th class="num">${t("panel.col_turns")}</th>
        <th class="num" title=${t("panel.col_resp_title")}>${t("panel.col_resp")}</th><th class="num">${t("panel.col_in")}</th><th class="num">${t("panel.col_out")}</th></tr></thead>
      <tbody>${rows.map((r) => html`<tr>
        <td>${r.Subagent ? t("panel.role_sub") : t("panel.role_main")}</td><td>${shortModel(r.Model)}</td>
        <td class="num">${r.Events}</td><td class="num">${r.Responses}</td>
        <td class="num">${fmtTokens(r.Input)}</td><td class="num">${fmtTokens(r.Output)}</td></tr>`)}</tbody>
    </table></div>`}
    <div class="muted">${t("panel.agent_calls", { n: calls })}</div>
    ${tokens.length > 0 && html`<div class="table-wrap"><table>
      <caption>${t("panel.models_tokens_caption")}</caption>
      <thead><tr><th>${t("panel.col_name")}</th><th class="num">${t("panel.col_in")}</th><th class="num">${t("panel.col_cache_r")}</th>
        <th class="num">${t("panel.col_cache_w")}</th><th class="num">${t("panel.col_out")}</th></tr></thead>
      <tbody>${tokens.map((x) => html`<tr><td>${x.Name}</td><td class="num">${fmtTokens(x.Input)}</td>
        <td class="num">${fmtTokens(x.CacheRead)}</td><td class="num">${fmtTokens(x.CacheWrite)}</td><td class="num">${fmtTokens(x.Out)}</td></tr>`)}</tbody>
    </table></div>`}
  <//>`;
}

/**
 * "Auto decisions: N allowed, M denied, K asked" and the policy switch (DESIGN §18.3).
 * A router session in default or acceptEdits has the switch too, off; turning it on
 * makes it a mado auto session from now on (§18.6).
 */
function AutoPanel({ auto, setAuto, madoAuto }) {
  const counts = t("panel.auto_counts", { allowed: auto.allowed, denied: auto.denied, asked: auto.asked });
  return html`<${Fold} id="auto" cls="auto-panel" title=${t("panel.auto")} open=${!!auto.enabled}
      summary=${(auto.enabled ? t("panel.auto_on") : t("panel.auto_off")) + " · " + counts}>
    <div class="auto-counts"><span class="ok">${t("panel.auto_allowed", { n: auto.allowed })}</span>, <span class="err">${t("panel.auto_denied", { n: auto.denied })}</span>, <span class="warn">${t("panel.auto_asked", { n: auto.asked })}</span></div>
    <label class="switch">
      <input type="checkbox" role="switch" checked=${auto.enabled} onChange=${(e) => setAuto(e.currentTarget.checked)} />
      <span>${auto.enabled ? t("panel.auto_decides") : t("panel.auto_asks")}</span>
    </label>
    ${!madoAuto && html`<div class="muted small">${t("panel.auto_turn_on")}</div>`}
    <div class="muted small">${auto.classifier ? t("panel.auto_classifier", { name: auto.classifier }) : t("panel.auto_rules_only")}</div>
  <//>`;
}

/**
 * A pending question in the panel (DESIGN §21.2): a button that closes the sheet and
 * brings the question card in the transcript into view, its first choice focused.
 */
function QuestionLink({ a, qs, onClose }) {
  const open = () => {
    onClose();
    const el = document.getElementById("q-" + a.request_id);
    if (!el) return;
    el.scrollIntoView({ behavior: "smooth", block: "start" });
    el.classList.add("flash");
    setTimeout(() => el.classList.remove("flash"), 1200);
    const first = el.querySelector("input");
    if (first) first.focus({ preventScroll: true });
  };
  const q = qs[0] || {};
  return html`<button type="button" class="q-link" onClick=${open}>
    <span class="q-link-head">${q.header ? html`<span class="q-chip">${q.header}</span>` : null}${t("panel.question")}${qs.length > 1 ? ` (${qs.length})` : ""}</span>
    <span class="q-link-text">${q.question}</span>
  </button>`;
}

/**
 * The permission mode of a code session, changeable while it runs (DESIGN §25.4):
 * auto is mado's on a router profile and claude's own on a subscription one.
 */
function ModeSelect({ s, setMode }) {
  const modes = ["default", "acceptEdits", "auto"];
  const cur = modes.includes(s.permission_mode) ? s.permission_mode : "default";
  return html`<select class="mode-select" aria-label=${t("panel.permission_mode")} value=${cur}
    onChange=${(e) => setMode(e.currentTarget.value)}>
    ${modes.map((m) => html`<option key=${m} value=${m}>${modeOptionLabel(m, s.profile_kind === "router")}</option>`)}
  </select>`;
}

/** The usage windows of a rate_limit_event, most used first: [key, label, utilisation, resetsAt, withDate]. */
function limitWindows(/** @type {any} */ info) {
  const w = info.unifiedWindows || {};
  return [["five_hour", t("panel.limit_5h"), false], ["seven_day", t("panel.limit_7d"), true]]
    .filter(([k]) => w[k])
    .map(([k, label, date]) => [k, label, w[k].utilization, w[k].resetsAt, date]);
}

const limitLine = (/** @type {any[]} */ [, label, u, at, date]) =>
  `${label}: ${typeof u === "number" ? `${Math.round(u * 100)} %` : "?"}${at ? " · " + t("panel.resets", { at: fmtClock(at, date) }) : ""}`;

/**
 * The subscription's usage windows from the latest rate_limit_event (DESIGN §26.3):
 * "5 h: 26 % · resets 11:30", "7 d: 53 % · resets Nov 3 09:00", and the auto-resume
 * switch. The summary is the most used window.
 */
function LimitsPanel({ s, setAutoResume }) {
  const info = s.rate_limit || {};
  const ws = limitWindows(info);
  const lines = ws.map(limitLine);
  if (!lines.length && info.resetsAt) {
    lines.push(`${info.status || t("panel.limit")} · ${t("panel.resets", { at: fmtClock(info.resetsAt, true) })}`);
  }
  const top = ws.slice().sort((a, b) => (typeof b[2] === "number" ? b[2] : -1) - (typeof a[2] === "number" ? a[2] : -1))[0];
  return html`<${Fold} id="limits" cls="limits-panel" title=${t("panel.limits")} summary=${top ? limitLine(top) : lines[0] || ""}>
    ${lines.map((x, i) => html`<div key=${i}>${x}</div>`)}
    <label class="switch small"><input type="checkbox" checked=${!!s.auto_resume}
      onChange=${(e) => setAutoResume(e.currentTarget.checked)} /> <span>${t("panel.auto_resume")}</span></label>
  <//>`;
}

function usageIn(u) {
  return (u.input || 0) + (u.cache_read || 0) + (u.cache_write || 0);
}

/** The session's chat digests (DESIGN §29.10): their days, the state and "Summarise now". */
function DigestPanel({ d, onDigest }) {
  const st = d.state || {};
  const days = (d.digests || []).map((/** @type {any} */ v) => v.date);
  const state = !st.eligible ? st.reason : st.running ? t("panel.digest_running") : st.pending ? t("panel.digest_pending") : t("panel.digest_current");
  return html`<${Fold} id="digest" title=${t("panel.digest")} summary=${state}>
    <${Row} k=${t("panel.digest_days")}>${days.length === 0 ? html`<span class="muted">${t("panel.none_yet")}</span>`
      : days.map((x, i) => html`${i > 0 ? ", " : ""}<a key=${x} href=${"/day/" + x}>${x}</a>`)}<//>
    <${Row} k=${t("panel.state")}>${state}<//>
    ${st.last_error && html`<${Row} k=${t("panel.last_error")}><span class="err-text">${st.last_error}</span><//>`}
    ${st.eligible && html`<button type="button" class="secondary" disabled=${st.running} onClick=${onDigest}
      title=${t("panel.digest_now_title")}>${t("panel.digest_now")}</button>`}
  <//>`;
}

/** Calls that run without a card in this chat (DESIGN §31.10), each revocable. */
function GrantsPanel({ grants, onRevoke }) {
  return html`<${Fold} id="grants" cls="grants-panel" title=${t("panel.grants")}
      summary=${grants.length ? t("panel.grants_n", { n: grants.length }) : t("panel.grants_none")}>
    ${grants.length === 0 ? html`<div class="muted">${t("panel.grants_none_long")}</div>`
      : html`<ul class="grants">${grants.map((g) => html`<li key=${g.id}>
          <div class="g-title">${g.title}</div>
          <div class="muted small">${g.tool} · <code>${g.grant_key}</code></div>
          <div class="muted small">${g.expires_at ? t("panel.grant_until", { at: fmtClock(Math.floor(g.expires_at / 1000), false) }) : t("panel.grant_chat")}</div>
          <button type="button" class="secondary small-btn" onClick=${() => onRevoke(g.id)}>${t("panel.revoke")}</button>
        </li>`)}</ul>`}
  <//>`;
}

/** Pending approvals: cards and question links. */
function Pending({ s, pending, onDecided, onClose }) {
  return html`<section class="pending-panel">
    <h3>${t("panel.pending")} (${pending.length})</h3>
    ${pending.map((a) => {
      const qs = questionsOf(a);
      return qs ? html`<${QuestionLink} key=${a.request_id} a=${a} qs=${qs} onClose=${onClose} />`
        : html`<${ApprovalCard} key=${a.request_id} a=${a} sessionID=${s.id} onDecided=${onDecided} />`;
    })}
  </section>`;
}

/**
 * @param {{s:any, detail:any, digest:any, models:any, pending:any[], actions:any, onDecided:(a:any)=>void, onClose:()=>void,
 *   noise:any, currency:string, restart:boolean, grants:any[], onRevoke:(id:string)=>void, records:any, onScope:(v:any)=>void,
 *   folderExtra?:string[]}} p
 */
export function Panel({ s, detail, digest, models, pending, actions, onDecided, onClose, noise, currency, restart, grants, onRevoke, records, onScope, folderExtra = [] }) {
  if (!s) return html`<aside class="panel"></aside>`;
  if (isExternal(s)) { // recorded from a terminal (DESIGN §34.11)
    return html`<${ExternalPanel} s=${s} detail=${detail} digest=${digest} DigestPanel=${DigestPanel} DoneRow=${DoneRow} TitleRow=${TitleRow} actions=${actions} onClose=${onClose} noise=${noise} />`;
  }
  const st = baseState(s.state);
  const ended = st === "exited" || st === "detached";
  const u = (detail && detail.usage) || {};
  const mu = (detail && detail.month_usage) || {};
  const files = (detail && detail.files) || [];
  const hubRun = s.kind === "chat" || (s.kind === "digest" && !s.machine_id); // run by the hub's chat runner
  const canDelete = hubRun || ended;
  const cc = s.kind === "claude_chat"; // a Claude Code chat (DESIGN §35)
  const chatLike = (s.kind === "chat" && !s.concierge) || cc;
  const jobDigest = s.kind === "digest" && !!s.machine_id;
  const tools = (detail && detail.tools && detail.tools.length) ? detail.tools.join(", ") : t("panel.none");
  const continued = s.resumed_from && html`<div class="muted small">${t("panel.continued_from")} <a href=${"/s/" + s.resumed_from}>${t("panel.earlier_session")}</a></div>`;
  const resume = (/** @type {string} */ title) => s.resumable && html`<button type="button" onClick=${actions.resume} title=${title}>${t("panel.resume")}</button>`;
  const newHere = `/new?kind=code&machine=${encodeURIComponent(s.machine_id)}&cwd=${encodeURIComponent(s.cwd)}` +
    (s.home ? "&home=" + encodeURIComponent(s.home) : "");
  // The Session section's summary: what runs it, and that it can be resumed.
  const sessionSum = [
    jobDigest ? t("panel.executor_job") : cc ? "Claude Code" : null,
    s.kind === "code" || cc ? s.profile : null,
    shortModel(s.kind === "code" || cc || jobDigest ? s.main_model : s.model),
    s.resumable ? t("panel.resumable") : null,
  ].filter(Boolean).join(" · ");
  const endable = (s.kind === "code" || cc) && !ended;
  return html`<aside class="panel" aria-label=${t("panel.aria")}>
    <div class="panel-head"><strong>${t("panel.details")}</strong>
      <button type="button" class="icon-btn" aria-label=${t("panel.close")} onClick=${onClose}>×</button></div>
    <section>
      <${TitleRow} s=${s} canSuggest=${!!(detail && detail.can_suggest_title)} onSave=${actions.retitle} />
      <${Row} k=${t("panel.state")}>${s.state}${s.last_error ? `: ${s.last_error}` : ""}<//>
      ${s.item > 0 && html`<${Row} k=${t("panel.work_item")}>#${s.item}<//>`}
      <${DoneRow} s=${s} setDone=${actions.setDone} />
      ${s.machine_id && html`<${Row} k=${t("panel.machine")}>${machineText(s)}<//>`}
      ${s.kind === "code" && html`<${Row} k=${t("panel.cwd")}><code>${s.cwd}</code><//>
        <${Row} k=${t("panel.permissions")}><${ModeSelect} s=${s} setMode=${actions.setMode} /><//>
        ${restart && html`<button type="button" onClick=${actions.restart} title=${t("panel.restart_title")}>${t("panel.restart")}</button>`}`}
    </section>
    ${!s.concierge && s.kind !== "digest" && html`<${ProjectSection} s=${s} extra=${folderExtra} onSaved=${(/** @type {any} */ v) => onScope && onScope(v)} />`}
    ${s.kind === "code" && pending.length > 0 && html`<${Pending} s=${s} pending=${pending} onDecided=${onDecided} onClose=${onClose} />`}
    ${s.concierge && html`<section>
      <h3>${t("panel.started_sessions")}</h3>
      ${!(detail && detail.spawned && detail.spawned.length) ? html`<div class="muted">${t("panel.none_yet")}</div>`
        : html`<ul class="files">${detail.spawned.map((x) => html`<li key=${x.id}>
            <a href=${"/s/" + x.id}>${x.title || x.id}</a><span class="muted"> ${x.machine} · ${x.state}</span></li>`)}</ul>`}
    </section>`}
    <${Fold} id="session" title=${t("panel.session")} summary=${sessionSum}>
      ${jobDigest
        ? html`<${Row} k=${t("panel.executor")}>claude ${t("panel.job_session")}<//>
            <${Row} k=${t("panel.main_model")}>${s.main_model}<//>
            <${Row} k=${t("panel.tools")}>${tools}<//>`
        : cc
        ? html`<${Row} k=${t("panel.backend")}>Claude Code<//>
            <${Row} k=${t("panel.profile")}>${s.profile}<//>
            <${Row} k=${t("panel.main_model")}>${s.main_model}<//>
            <${Row} k=${t("panel.hub_tools")}>${tools}<//>
            ${continued}
            ${resume(t("panel.resume_chat_title"))}`
        : s.kind === "code"
        ? html`<${Row} k=${t("panel.profile")}>${s.profile}<//>
            <${Row} k=${t("panel.main_model")}>${s.main_model}<//>
            ${continued}
            <a class="nav-inline" href=${newHere} title=${t("panel.new_here_title")}>${t("panel.new_here")}</a>
            ${resume(t("panel.resume_title"))}`
        : html`${s.backend && html`<${Row} k=${t("panel.backend")}>${t("panel.backend_light")}<//>`}
            <${Row} k=${t("panel.model")}>${s.model}<//>
            <${Row} k=${t("panel.tools")}>${tools}<//>
            ${s.system && html`<details class="more"><summary>${t("panel.system_prompt")}</summary><pre>${s.system}</pre></details>`}`}
    <//>
    ${s.kind === "code" && detail && detail.auto && html`<${AutoPanel} auto=${detail.auto} setAuto=${actions.setAuto} madoAuto=${!!s.mado_auto} />`}
    ${chatLike && html`<${Fold} id="scope" title=${t("scope.title")} summary=${scopeText(s.scope)}>
      <${ScopeSection} s=${s} records=${records} onSaved=${onScope} /><//>`}
    ${(s.kind === "code" || cc) && s.profile_kind === "subscription" && s.rate_limit &&
      html`<${LimitsPanel} s=${s} setAutoResume=${actions.setAutoResume} />`}
    ${!hubRun && html`<${ModelsPanel} stats=${models} />`}
    ${(hubRun || cc) && html`<${Fold} id="usage" title=${t("panel.usage")}
        summary=${`${fmtTokens(usageIn(u))} ${t("panel.in")} · ${fmtTokens(u.output)} ${t("panel.out")} · ${fmtMoney(u.cost, currency)}`}>
      <${Row} k=${t("panel.this_session")}>${fmtTokens(usageIn(u))} ${t("panel.in")} · ${fmtTokens(u.output)} ${t("panel.out")}<//>
      <${Row} k=${t("panel.cost")}>${fmtMoney(u.cost, currency)}<//>
      <${Row} k=${t("panel.this_month")}>${fmtTokens(usageIn(mu))} ${t("panel.in")} · ${fmtTokens(mu.output)} ${t("panel.out")} · ${fmtMoney(mu.cost, currency)}<//>
    <//>
    <${Fold} id="attachments" title=${t("panel.attachments")} summary=${files.length ? String(files.length) : t("panel.none")}>
      ${files.length === 0 ? html`<div class="muted">${t("panel.none")}</div>`
        : html`<ul class="files">${files.map((f) => html`<li key=${f.id}>
            <a href=${f.url} target="_blank" rel="noopener noreferrer">${f.name}</a>
            <span class="muted"> ${fmtBytes(f.size)}</span></li>`)}</ul>`}
    <//>`}
    ${(s.kind === "chat" || cc) && html`<${GrantsPanel} grants=${grants || []} onRevoke=${onRevoke} />`}
    ${digest && digest.enabled && html`<${DigestPanel} d=${digest} onDigest=${actions.digest} />`}
    ${s.kind === "code" && pending.length === 0 && html`<section class="quiet-line muted">${t("panel.pending")}: ${t("panel.none")}</section>`}
    <section class="noise-panel">${noise}</section>
    <section class="actions">
      <button type="button" class="secondary" onClick=${actions.rename}>${t("panel.rename")}</button>
      ${s.running && html`<button type="button" class="secondary" onClick=${actions.interrupt} title=${t("panel.stop_title")}>${t("panel.stop")}</button>`}
      ${endable && html`<button type="button" class="secondary" onClick=${actions.stop} title=${t("panel.end_title")}>${t("panel.end")}</button>`}
      <button type="button" class="deny" disabled=${!canDelete} onClick=${actions.remove}
        title=${canDelete ? t("panel.delete_title") : t("panel.delete_end_first")}>${t("panel.delete")}</button>
    </section>
  </aside>`;
}
