// Provenance of a page (DESIGN §33.8): the collapsed 履歴 block with its timeline, and the
// per-section 更新 markers (sections changed by the latest edit).
import { html } from "../lib.js";
import { EVENT_JA, eventSummary, fmtDay, fmtMin } from "./page_util.js";
import { PinSession } from "./offline_ui.js";

/** Who acted: 本人 for the person, 取り込み with the source file for an import, else the model. */
export function actor(/** @type {any} */ e) {
  const k = e.actor_kind || e.author_kind;
  if (k === "person") return "本人";
  if (k === "import") {
    const file = (e.summary || "").startsWith("import: ") ? e.summary.slice(8) : "";
    return file ? "取り込み（" + file + "）" : "取り込み";
  }
  return e.model || "AI";
}

/** Sections changed by the latest `edited` event (none when it changed the whole page). */
export function updatedSections(/** @type {any[]} */ events) {
  const edits = events.filter((e) => e.kind === "edited").sort((a, b) => a.at - b.at);
  const last = edits[edits.length - 1];
  if (!last || !last.sections || last.sections.includes("*")) return { last: null, ids: new Set() };
  return { last, ids: new Set(last.sections) };
}

/** The first `created` event (for the header's 作成 line). */
export function createdEvent(/** @type {any[]} */ events) {
  return events.filter((e) => e.kind === "created").sort((a, b) => a.at - b.at)[0] || null;
}

/**
 * `sessions`: the registry rows of the provenance route; `summaries`: the hub's session
 * summaries (null when the hub has no such session for this user, DESIGN §34.14).
 */
export function History({ events, sessions, summaries, headings }) {
  if (!events || !events.length) return null;
  const evs = [...events].sort((a, b) => a.at - b.at);
  const created = createdEvent(evs);
  const edits = evs.filter((e) => e.kind === "edited");
  const last = edits[edits.length - 1];
  const sess = (/** @type {any} */ e) => {
    if (!e.session_id) return null;
    const s = sessions[e.session_id] || {}, sum = (summaries || {})[e.session_id];
    return html`<a href=${"/kb/sessions/" + encodeURIComponent(e.session_id)}>${(sum && sum.title) || s.title || e.session_id}</a>${sum
      ? html` <a class="pg-ev-tr" href=${"/s/" + encodeURIComponent(sum.id || e.session_id)} title="このセッションのやり取りを開く">やり取り</a> <${PinSession} id=${sum.id || e.session_id} />` : ""}`;
  };
  return html`<details class="pg-history">
    <summary><b>履歴</b>${created && html`　作成 ${fmtDay(created.at)}${((t) => t ? "「" + t + "」" : "")((sessions[created.session_id] || {}).title || created.summary || "")}`} · 編集 ${edits.length} 回${last && html` · 最終編集 ${fmtDay(last.at)} ${actor(last)}`}</summary>
    <ol class="pg-timeline">
      ${evs.map((e) => html`<li class=${"pg-ev pg-ev-" + e.kind}>
        <span class="pg-ev-time">${fmtMin(e.at)}</span><span class="pg-ev-kind">${EVENT_JA[e.kind] || e.kind}</span>
        <span class="pg-ev-actor">${actor(e)}</span>${sess(e)}
        ${e.summary && html`<span class="pg-ev-sum">${eventSummary(e.summary)}</span>`}
        <span class="pg-ev-secs">${!e.sections || !e.sections.length || e.sections.includes("*") || e.kind === "created" ? "全体"
          : e.sections.map((id) => html`<a href=${"#" + id}>${headings[id] || "#" + id}</a> `)}</span>
      </li>`)}
    </ol>
  </details>`;
}
