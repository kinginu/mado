// /kb/sessions/<id>: what one session created, edited, reviewed, read or discussed, with
// links to the pages and to the session's transcript when the hub has it. Owned by the
// page-ui track (DESIGN §33.18).
import { html, useState, useEffect } from "../lib.js";
import { Page } from "./page.js";
import { getSession, listSessions, sessionSummary, pageHref } from "../kb/pages_api.js";
import { eventName, eventSummary, fmtMin, fmtTime, goTo } from "../kb/page_util.js";
import { PinSession } from "../kb/offline_ui.js";
import { t } from "../i18n.js";

const sourceName = (/** @type {string} */ k) => ({ mado: "mado", "claude-code": "Claude Code", editor: t("kb.session.src_editor"), import: t("kb.home.imported") })[k] || k || "";

export function KBSessionView({ app, id }) {
  const [st, setSt] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  useEffect(() => {
    (async () => {
      // the hub's own record of the session when it has one (DESIGN §34.14), else the registry row
      const [r, all, sum] = await Promise.all([getSession(id), listSessions().catch(() => ({ sessions: [] })), sessionSummary(id)]);
      setSt({ ...r, all: (all.sessions || []).sort((/** @type {any} */ a, /** @type {any} */ b) => (a.started_at || 0) - (b.started_at || 0)),
        titles: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p.title])), sum });
    })().catch((e) => setErr(e.status === 404 ? t("kb.session.not_found") : e.message));
  }, [id]);
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!a || !href || !href.startsWith("/kb/") || e.button !== 0 || e.metaKey || e.ctrlKey) return;
    e.preventDefault();
    goTo(app, href);
  };
  if (err) return html`<${Page} app=${app} title=${t("kb.cite.session")}><div class="kb-error">${err}</div></${Page}>`;
  if (!st) return html`<${Page} app=${app} title=${t("kb.cite.session")}><div class="muted kb-loading">${t("kb.loading")}</div></${Page}>`;
  const s = st.session || {};
  const evs = [...(st.events || [])].sort((a, b) => a.at - b.at);
  const i = st.all.findIndex((/** @type {any} */ x) => x.session_id === id);
  const prev = i > 0 ? st.all[i - 1] : null, next = i >= 0 && i < st.all.length - 1 ? st.all[i + 1] : null;
  const sum = st.sum;
  const who = s.actor_kind === "person" ? t("kb.actor.person") : s.actor_kind === "import" ? t("kb.home.imported") : (sum && sum.model) || s.model || "AI";
  const pages = [...new Set(evs.filter((e) => e.page_id).map((e) => e.page_id))];
  const title = (sum && sum.title) || s.title || id;
  const ms = (/** @type {any} */ v) => (typeof v === "string" ? Date.parse(v) || 0 : v || 0);
  const start = sum ? ms(sum.started_at) : s.started_at, end = sum ? ms(sum.ended_at) : s.ended_at;
  return html`<${Page} app=${app} title=${title} wide=${true}>
    <div class="kbs" onClick=${onClick}>
      <nav class="kbs-nav"><a href="/kb">← ${t("kb.home.title")}</a>
        ${prev && html`<a href=${"/kb/sessions/" + encodeURIComponent(prev.session_id)}>← ${t("kb.session.prev")}</a>`}
        ${next && html`<a href=${"/kb/sessions/" + encodeURIComponent(next.session_id)}>${t("kb.session.next")} →</a>`}</nav>
      <h1>${title}</h1>
      <p class="muted kbs-meta">${id} · ${sum ? (sum.origin === "external" ? t("kb.session.external") : "mado") : sourceName(s.source)} · ${who}${s.provider ? " (" + s.provider + ")" : ""}
        ${sum && sum.machine ? " · " + sum.machine : ""}${sum && sum.cwd ? " · " + sum.cwd : ""}
        ${start ? " · " + fmtMin(start) : ""}${end ? "–" + fmtTime(end) : ""}</p>
      ${sum ? html`<p><a class="button secondary kbs-tr" href=${"/s/" + encodeURIComponent(sum.id || id)}>${t("kb.session.transcript")}</a><${PinSession} id=${sum.id || id} /></p>`
        : html`<p class="muted kbs-note">${s.source === "claude-code" ? t("kb.session.no_transcript_cc") : t("kb.session.no_transcript")}</p>`}
      <h2>${t("kb.session.touched")}</h2>
      ${!evs.length ? html`<p class="muted">${t("kb.session.no_events")}</p>` : html`<div class="pg-tablewrap"><table class="kbs-table">
        <thead><tr><th scope="col">${t("kb.session.col_kind")}</th><th scope="col">${t("kb.page.title")}</th><th scope="col">${t("kb.session.col_section")}</th><th scope="col">${t("kb.session.col_what")}</th><th scope="col">${t("kb.session.col_time")}</th></tr></thead>
        <tbody>${evs.map((e) => html`<tr class=${"kbs-" + e.kind}><th scope="row">${eventName(e.kind)}</th>
          <td>${e.page_id ? html`<a href=${pageHref(e.page_id, "")}>${st.titles[e.page_id] || e.page_id}</a>` : e.map_id ? html`<a href=${"/kb/maps/" + encodeURIComponent(e.map_id)}>${t("kb.session.map", { id: e.map_id })}</a>` : ""}</td>
          <td>${!e.sections || !e.sections.length || e.sections.includes("*") ? t("kb.session.whole")
            : e.kind === "created" ? t("kb.session.whole_n", { n: e.sections.length })
            : e.sections.map((sid) => html`<a href=${pageHref(e.page_id, sid)}>#${sid}</a> `)}</td>
          <td>${eventSummary(e.summary)}</td><td class="muted">${fmtMin(e.at)}</td></tr>`)}</tbody></table></div>`}
      ${pages.length > 1 && html`<p class="muted">${t("kb.session.n_pages", { n: pages.length })}</p>`}
    </div>
  </${Page}>`;
}
