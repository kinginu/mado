// The approval card of a chat tool (DESIGN §31.10), one for every request; the detail
// is text, never HTML.
import { html, useState, useEffect } from "../lib.js";
import { api } from "../api.js";
import { toast } from "./toast.js";
import { cx, fmtTime } from "../util.js";
import { t } from "../i18n.js";
import { SessionStart, Propose } from "../toolnames.js";

export const riskText = {
  payment: "Payment",
  credential: "Credential",
  irreversible: "Irreversible",
  other: "Action",
};
const riskNote = {
  payment: "Spends money. Approve each payment on its own.",
  credential: "Releases a stored secret. Approve each use on its own.",
  irreversible: "Cannot be undone.",
};
export const stateText = {
  pending: "waiting for you", running: "running", done: "done", failed: "failed", rejected: "rejected", expired: "expired",
};

const rank = { pending: 0, running: 1, done: 2, failed: 2, rejected: 2, expired: 2 };

/** Merges a request's view into a map by id; a state never moves back (the decision's
 * answer can arrive after the SSE event that finished the request). */
export function mergeApproval(/** @type {Record<string,any>} */ m, /** @type {any} */ a) {
  const old = m[a.id];
  if (old && (rank[old.state] || 0) > (rank[a.state] || 0)) return m;
  return { ...m, [a.id]: a };
}

/** "in 52 min", "in 3 h" */
function until(/** @type {number} */ ms) {
  const m = Math.round((ms - Date.now()) / 60000);
  if (m <= 0) return "now";
  return m < 90 ? `in ${m} min` : `in ${Math.round(m / 60)} h`;
}

/** The scope a decision covers, in words. */
export function scopeText(/** @type {any} */ a, /** @type {string} */ s) {
  if (s === "session") return "for this chat";
  if (s === "timed") return `for ${a.timed_minutes >= 120 ? `${Math.round(a.timed_minutes / 60)} hours` : `${a.timed_minutes} minutes`}`;
  return "once";
}

/** A detail field's value by its key ("" when absent). */
const fieldOf = (/** @type {any} */ a, /** @type {string} */ k) => (((a.detail && a.detail.fields) || []).find((/** @type {any} */ f) => f.key === k) || {}).value || "";

/** A URL on a card: the scheme and host apart from the rest, so a long query cannot
 * hide where it goes (text nodes only). */
function urlValue(/** @type {string} */ v) {
  const m = /^([a-z][a-z0-9+.-]*:\/\/[^/?#]*)(.*)$/is.exec(String(v));
  if (!m) return html`<dd class="ta-url">${v}</dd>`;
  return html`<dd class="ta-url"><strong class="ta-url-host">${m[1]}</strong>${m[2] && html`<span class="ta-url-rest">${m[2]}</span>`}</dd>`;
}

/** The approve button: short and imperative; a payment names its amount. */
export function approveText(/** @type {any} */ a, /** @type {string} */ scope) {
  if (typeof a.grant_key === "string" && a.grant_key.startsWith("browser:nav:")) return "Allow this site for this chat";
  if (a.risk === "payment") {
    const amount = ((a.detail && a.detail.fields) || []).find((/** @type {any} */ f) => f.key === "Amount");
    return amount ? `Pay ${amount.value}` : "Pay";
  }
  return scope === "once" ? "Approve" : "Approve " + scopeText(a, scope);
}

/**
 * @param {{a:any, onDecided:(a:any)=>void, link?:boolean}} props
 */
export function ToolApprovalCard({ a, onDecided, link: linkProp }) {
  const [busy, setBusy] = useState(false);
  const [scope, setScope] = useState("once");
  const [rejecting, setRejecting] = useState(false);
  const [reason, setReason] = useState("");
  const [edit, setEdit] = useState(/** @type {any} */ (null)); // session_start: the owner's edit (DESIGN §39.4)
  const [marked, setMarked] = useState(false); // the calling chat was marked done from this card (§41.7)
  const [, tick] = useState(0);
  useEffect(() => {
    if (!a || a.state !== "pending" || !a.expires_at) return;
    const t = setInterval(() => tick((n) => n + 1), 30000);
    return () => clearInterval(t);
  }, [a && a.state]);
  if (!a) return null;
  const link = linkProp && !!a.session_id; // a card no session raised (an event job) is decided where it is listed
  // Payments and credentials are approved one at a time whatever the request says (§31.4).
  const scopes = a.risk === "payment" || a.risk === "credential" ? ["once"] : a.scopes || ["once"];
  const pending = a.state === "pending" && !(a.expires_at && a.expires_at <= Date.now());
  const decide = async (/** @type {any} */ body) => {
    setBusy(true);
    try {
      onDecided(await api("POST", `/api/approvals/${encodeURIComponent(a.id)}`, body));
      setRejecting(false);
    } catch (e) {
      const ex = /** @type {any} */ (e);
      toast(ex.message);
      if (ex.status === 409 && ex.data && ex.data.approval) onDecided(ex.data.approval);
    } finally {
      setBusy(false);
    }
  };
  const markDone = async () => {
    setBusy(true);
    try {
      await api("PATCH", `/api/sessions/${encodeURIComponent(a.session_id)}`, { done: true });
      setMarked(true);
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const fields = (a.detail && a.detail.fields) || [];
  return html`<div id=${"approval-" + a.id} class=${cx("blk", "ta-card", "risk-" + a.risk, "ta-" + a.state)}>
    <div class="ta-head">
      <span class=${"ta-risk r-" + a.risk}>${riskText[a.risk] || a.risk}</span>
      <span class="ta-title">${a.title}</span>
      <span class=${"state s-ta-" + a.state}>${stateText[a.state] || a.state}</span>
    </div>
    ${riskNote[a.risk] && pending && html`<div class="ta-risk-note">${riskNote[a.risk]}</div>`}
    ${a.detail && typeof a.detail.image === "string" && /^[A-Za-z0-9_-]{1,64}$/.test(a.detail.image) && html`<figure class="ta-image">
      <a href=${"/files/" + a.detail.image} target="_blank" rel="noopener"><img src=${"/files/" + a.detail.image}
        alt="The page element this action targets, as the browser shows it" loading="lazy" /></a></figure>`}
    ${fields.length > 0 && html`<dl class="ta-fields">${fields.map((f, i) => html`<div key=${i} class="ta-field">
      <dt>${f.key}</dt>${f.key === "Full address" ? urlValue(f.value) : html`<dd>${f.value}</dd>`}</div>`)}</dl>`}
    ${a.detail && a.detail.text && html`<div class="ta-text">${a.detail.text}</div>`}
    <div class="ta-meta muted small">${a.tool}${link && a.session_title ? html` · <a href=${"/s/" + a.session_id + "?approval=" + a.id}>${a.session_title}</a>` : ""}
      ${pending && a.expires_at ? ` · expires ${until(a.expires_at)}` : ""}
      ${!pending && a.decided_at ? ` · ${fmtTime(new Date(a.decided_at).toISOString())}` : ""}</div>
    ${pending && !link && html`<div class="ta-actions">
      ${scopes.length > 1 && !rejecting && html`<fieldset class="ta-scopes"><legend class="small muted">Approve</legend>
        ${scopes.map((s) => html`<label key=${s} class=${cx("ta-scope", scope === s && "on")}>
          <input type="radio" name=${"scope-" + a.id} value=${s} checked=${scope === s} onChange=${() => setScope(s)} />
          ${scopeText(a, s)}</label>`)}
        ${scope !== "once" && html`<div class="small muted ta-covers">Later calls of ${a.tool} for <code>${a.grant_key}</code> run without asking ${scopeText(a, scope)}.</div>`}
      </fieldset>`}
      ${rejecting ? html`<form class="ta-reject" onSubmit=${(e) => { e.preventDefault(); decide({ decision: "reject", reason }); }}>
          <textarea rows="2" maxlength="500" placeholder="Reason (optional, the assistant reads it)" value=${reason}
            onInput=${(e) => setReason(e.currentTarget.value)}></textarea>
          <div class="buttons">
            <button type="submit" class="deny" disabled=${busy}>Reject</button>
            <button type="button" class="secondary" disabled=${busy} onClick=${() => setRejecting(false)}>Back</button>
          </div></form>`
        : edit ? html`<form class="ta-edit" onSubmit=${(/** @type {Event} */ e) => { e.preventDefault(); decide({ decision: "approve", edit }); }}>
          ${fieldOf(a, "Machine") && html`<label>${t("work.machine")}<input value=${edit.machine} onInput=${(/** @type {any} */ e) => setEdit({ ...edit, machine: e.currentTarget.value })} /></label>
          <label>${t("work.directory")}<input value=${edit.cwd} onInput=${(/** @type {any} */ e) => setEdit({ ...edit, cwd: e.currentTarget.value })} /></label>`}
          <label>${t("work.brief")}<textarea rows="10" value=${edit.brief} onInput=${(/** @type {any} */ e) => setEdit({ ...edit, brief: e.currentTarget.value })}></textarea></label>
          <div class="buttons"><button type="submit" disabled=${busy}>${t("work.approve_edited")}</button>
            <button type="button" class="secondary" disabled=${busy} onClick=${() => setEdit(null)}>${t("work.cancel")}</button></div></form>`
        : html`<div class="buttons">
          <button type="button" disabled=${busy} onClick=${() => decide({ decision: "approve", scope })}>${approveText(a, scope)}</button>
          ${isStart(a) && html`<button type="button" class="secondary" title=${t("work.edit_card_title")} disabled=${busy}
            onClick=${() => setEdit({ brief: (a.detail && a.detail.text) || "", machine: fieldOf(a, "Machine"), cwd: fieldOf(a, "Directory") })}>${t("work.edit_card")}</button>`}
          <button type="button" class="deny" disabled=${busy} onClick=${() => setRejecting(true)}>Reject…</button>
        </div>`}
    </div>`}
    ${pending && link && html`<a class="button ta-open" href=${"/s/" + a.session_id + "?approval=" + a.id}>Open to decide</a>`}
    ${a.state === "pending" && !pending && html`<div class="muted small">The time to decide has passed.</div>`}
    ${a.state !== "pending" && a.scope && a.scope !== "once" && html`<div class="small muted">Approved ${scopeText(a, a.scope)}.</div>`}
    ${a.state === "rejected" && a.reason && html`<div class="ta-reason">${a.reason}</div>`}
    ${(a.state === "done" || a.state === "failed") && a.outcome && html`<div class=${cx("ta-outcome", a.state === "failed" && "err-text")}>${a.outcome}</div>`}
    ${isStart(a) && a.state === "done" && /session_id: (\S+)/.test(a.outcome || "") && html`<a class="ta-session-chip"
      href=${"/s/" + /session_id: (\S+)/.exec(a.outcome)[1]}>${t("work.session_started")} →</a>`}
    ${isStart(a) && a.state === "done" && a.session_id && (marked || a.session_done ? html`<div class="ta-marked muted small">✓ ${t("nav.done")}</div>`
      : html`<button type="button" class="secondary small-btn ta-mark-done" disabled=${busy} onClick=${markDone}>${t("work.mark_chat_done")}</button>`)}
  </div>`;
}

/** A request to start a session: propose kind=session, or session_start stored before it. */
const isStart = (/** @type {any} */ a) => a.tool === SessionStart || (a.tool === Propose && a.propose_kind === "session");
