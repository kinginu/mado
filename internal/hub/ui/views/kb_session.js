// /kb/sessions/<id>: what one session created, edited, reviewed, read or discussed, with
// links to the pages and to the session's transcript when the hub has it. Owned by the
// page-ui track (DESIGN §33.18).
import { html, useState, useEffect } from "../lib.js";
import { Page } from "./page.js";
import { getSession, listSessions, sessionSummary, pageHref } from "../kb/pages_api.js";
import { EVENT_JA, eventSummary, fmtMin, goTo } from "../kb/page_util.js";
import { PinSession } from "../kb/offline_ui.js";

const SOURCE_JA = /** @type {Record<string,string>} */ ({ mado: "mado", "claude-code": "Claude Code", editor: "エディタ", import: "取り込み" });

export function KBSessionView({ app, id }) {
  const [st, setSt] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  useEffect(() => {
    (async () => {
      // the hub's own record of the session when it has one (DESIGN §34.14), else the registry row
      const [r, all, sum] = await Promise.all([getSession(id), listSessions().catch(() => ({ sessions: [] })), sessionSummary(id)]);
      setSt({ ...r, all: (all.sessions || []).sort((/** @type {any} */ a, /** @type {any} */ b) => (a.started_at || 0) - (b.started_at || 0)),
        titles: Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p.title])), sum });
    })().catch((e) => setErr(e.status === 404 ? "このセッションの記録はない" : e.message));
  }, [id]);
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!a || !href || !href.startsWith("/kb/") || e.button !== 0 || e.metaKey || e.ctrlKey) return;
    e.preventDefault();
    goTo(app, href);
  };
  if (err) return html`<${Page} app=${app} title="セッション"><div class="kb-error">${err}</div></${Page}>`;
  if (!st) return html`<${Page} app=${app} title="セッション"><div class="muted kb-loading">読み込み中…</div></${Page}>`;
  const s = st.session || {};
  const evs = [...(st.events || [])].sort((a, b) => a.at - b.at);
  const i = st.all.findIndex((/** @type {any} */ x) => x.session_id === id);
  const prev = i > 0 ? st.all[i - 1] : null, next = i >= 0 && i < st.all.length - 1 ? st.all[i + 1] : null;
  const sum = st.sum;
  const who = s.actor_kind === "person" ? "本人" : s.actor_kind === "import" ? "取り込み" : (sum && sum.model) || s.model || "AI";
  const pages = [...new Set(evs.filter((e) => e.page_id).map((e) => e.page_id))];
  const title = (sum && sum.title) || s.title || id;
  const ms = (/** @type {any} */ t) => (typeof t === "string" ? Date.parse(t) || 0 : t || 0);
  const start = sum ? ms(sum.started_at) : s.started_at, end = sum ? ms(sum.ended_at) : s.ended_at;
  return html`<${Page} app=${app} title=${title} wide=${true}>
    <div class="kbs" onClick=${onClick}>
      <nav class="kbs-nav"><a href="/kb">← 知識</a>
        ${prev && html`<a href=${"/kb/sessions/" + encodeURIComponent(prev.session_id)}>← 前のセッション</a>`}
        ${next && html`<a href=${"/kb/sessions/" + encodeURIComponent(next.session_id)}>次のセッション →</a>`}</nav>
      <h1>${title}</h1>
      <p class="muted kbs-meta">${id} · ${sum ? (sum.origin === "external" ? "端末で記録" : "mado") : SOURCE_JA[s.source] || s.source || ""} · ${who}${s.provider ? " (" + s.provider + ")" : ""}
        ${sum && sum.machine ? " · " + sum.machine : ""}${sum && sum.cwd ? " · " + sum.cwd : ""}
        ${start ? " · " + fmtMin(start) : ""}${end ? "〜" + fmtMin(end).slice(11) : ""}</p>
      ${sum ? html`<p><a class="button secondary kbs-tr" href=${"/s/" + encodeURIComponent(sum.id || id)}>やり取りを開く</a><${PinSession} id=${sum.id || id} /></p>`
        : html`<p class="muted kbs-note">このセッションのやり取りはこのハブにない${s.source === "claude-code" ? "（Claude Code のセッション）" : ""}．</p>`}
      <h2>このセッションが触れたページと節</h2>
      ${!evs.length ? html`<p class="muted">記録がない</p>` : html`<div class="pg-tablewrap"><table class="kbs-table">
        <thead><tr><th scope="col">種類</th><th scope="col">ページ</th><th scope="col">節</th><th scope="col">内容</th><th scope="col">時刻</th></tr></thead>
        <tbody>${evs.map((e) => html`<tr class=${"kbs-" + e.kind}><th scope="row">${EVENT_JA[e.kind] || e.kind}</th>
          <td>${e.page_id ? html`<a href=${pageHref(e.page_id, "")}>${st.titles[e.page_id] || e.page_id}</a>` : e.map_id ? html`<a href=${"/kb/maps/" + encodeURIComponent(e.map_id)}>地図 ${e.map_id}</a>` : ""}</td>
          <td>${!e.sections || !e.sections.length || e.sections.includes("*") ? "全体"
            : e.kind === "created" ? `全体（${e.sections.length} 節）`
            : e.sections.map((sid) => html`<a href=${pageHref(e.page_id, sid)}>#${sid}</a> `)}</td>
          <td>${eventSummary(e.summary)}</td><td class="muted">${fmtMin(e.at)}</td></tr>`)}</tbody></table></div>`}
      ${pages.length > 1 && html`<p class="muted">${pages.length} ページに触れた．</p>`}
    </div>
  </${Page}>`;
}
