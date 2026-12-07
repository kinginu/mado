// Provenance of a page (DESIGN §33.8): the collapsed history block with its timeline, and the
// per-section "updated" markers (sections changed by the latest edit).
import { html } from "../lib.js";
import { eventName, eventSummary, fmtDay, fmtMin } from "./page_util.js";
import { t } from "../i18n.js";
import { PinSession } from "./offline_ui.js";

/** Who acted: the person, an import with its source file, else the model. */
export function actor(/** @type {any} */ e) {
  const k = e.actor_kind || e.author_kind;
  if (k === "person") return t("kb.actor.person");
  if (k === "import") {
    const file = (e.summary || "").startsWith("import: ") ? e.summary.slice(8) : "";
    return file ? t("kb.home.imported") + t("kb.paren", { x: file }) : t("kb.home.imported");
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

/** An item's label and gloss edits as timeline events: what changed, old → new. */
export function itemEditEvents(/** @type {string} */ item, /** @type {any[]} */ edits) {
  return (edits || []).map((/** @type {any} */ e) => ({
    kind: "item_edited", at: e.at, actor_kind: e.actor_kind, model: e.model, session_id: e.session_id, item,
    summary: ["ja", "en", "gloss_ja", "gloss_en"].filter((k) => (e.old || {})[k] !== (e.new || {})[k])
      .map((k) => `${k}: ${(e.old || {})[k] || "∅"} → ${(e.new || {})[k] || "∅"}`).join("; "),
  }));
}

/** The first `created` event (for the header's "created" line). */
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
      ? html` <a class="pg-ev-tr" href=${"/s/" + encodeURIComponent(sum.id || e.session_id)} title=${t("kb.history.transcript_title")}>${t("kb.history.transcript")}</a> <${PinSession} id=${sum.id || e.session_id} />` : ""}`;
  };
  return html`<details class="pg-history">
    <summary><b>${t("kb.history.title")}</b>${created && html`　${t("kb.history.created", { at: fmtDay(created.at) })}${((x) => x ? t("kb.history.quoted", { x }) : "")((sessions[created.session_id] || {}).title || created.summary || "")}`} · ${t("kb.history.edits", { n: edits.length })}${last && html` · ${t("kb.history.last", { at: fmtDay(last.at), who: actor(last) })}`}</summary>
    <ol class="pg-timeline">
      ${evs.map((e) => html`<li class=${"pg-ev pg-ev-" + e.kind}>
        <span class="pg-ev-time">${fmtMin(e.at)}</span><span class="pg-ev-kind">${eventName(e.kind)}</span>
        <span class="pg-ev-actor">${actor(e)}</span>${sess(e)}
        ${e.summary && html`<span class="pg-ev-sum">${eventSummary(e.summary)}</span>`}
        <span class="pg-ev-secs">${e.kind === "item_edited" ? e.item : !e.sections || !e.sections.length || e.sections.includes("*") || e.kind === "created" ? t("kb.session.whole")
          : e.sections.map((id) => html`<a href=${"#" + id}>${headings[id] || "#" + id}</a> `)}</span>
      </li>`)}
    </ol>
  </details>`;
}
