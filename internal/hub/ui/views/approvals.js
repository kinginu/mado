// /approvals (DESIGN §31.10): what waits across the user's chats, linked to its card
// (decided there, next to the conversation), and recent decisions.
import { html, useState, useEffect } from "../lib.js";
import { get } from "../api.js";
import { Page } from "./page.js";
import { ToolApprovalCard, riskText, stateText } from "../components/toolapproval.js";
import { cx, fmtTime } from "../util.js";

export function ApprovalsView({ app, pending }) {
  const [recent, setRecent] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => { app.refreshApprovals(); get("/api/approvals?state=all").then((r) => setRecent(r.approvals || []), () => setRecent([])); }, []);
  const decided = (recent || []).filter((a) => a.state !== "pending").slice(0, 30);
  return html`<${Page} app=${app} title="Approvals">
    <p class="muted small">Actions the assistant asked to take in your chats. Open one to decide on its card.</p>
    <h3 class="section-h first">Waiting${pending.length ? ` (${pending.length})` : ""}</h3>
    ${pending.length === 0 && html`<div class="muted empty">Nothing waits for you.</div>`}
    <div class="ta-list">${pending.map((a) => a.kind === "plan"
      ? html`<div key=${a.id} class="blk ta-card risk-other ta-pending">
          <div class="ta-head"><span class="ta-risk r-other">Plan</span><span class="ta-title">${a.title}</span>
            <span class="state s-ta-pending">${stateText.pending}</span></div>
          <div class="ta-meta muted small">concierge · ${a.session_title || "a chat"}</div>
          <a class="button ta-open" href=${"/s/" + a.session_id + "?plan=" + a.id}>Open to decide</a></div>`
      : html`<${ToolApprovalCard} key=${a.id} a=${a} link=${true} onDecided=${() => app.refreshApprovals()} />`)}</div>
    <h3 class="section-h">Recent decisions</h3>
    ${recent === null ? html`<div class="muted">Loading…</div>` : decided.length === 0 ? html`<div class="muted empty">None yet.</div>`
      : html`<ul class="ta-recent">${decided.map((a) => html`<li key=${a.id}>
          <span class=${cx("ta-risk", "r-" + a.risk)}>${riskText[a.risk] || a.risk}</span>
          ${a.session_id ? html`<a href=${"/s/" + a.session_id + "?approval=" + a.id}>${a.title}</a>` : html`<span>${a.title}</span>`}
          <span class=${"state s-ta-" + a.state}>${stateText[a.state] || a.state}</span>
          <span class="muted small">${a.session_title ? a.session_title + " · " : ""}${fmtTime(new Date(a.decided_at || a.created_at).toISOString())}</span>
        </li>`)}</ul>`}
  <//>`;
}
