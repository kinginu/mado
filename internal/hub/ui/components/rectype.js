// A record type in readable form, and the proposal card the model's
// propose_record_type puts into a chat (DESIGN §29.5, §29.9).
import { html, useState } from "../lib.js";
import { api } from "../api.js";
import { toast } from "./toast.js";
import { cx } from "../util.js";
import { fieldLabel, fmtDuration } from "../recutil.js";

function bound(/** @type {any} */ f, /** @type {number} */ v) {
  return f.type === "duration" ? fmtDuration(v) : String(v);
}

/** "number, kg, 1–500, required" */
function fieldInfo(/** @type {any} */ f) {
  const kind = f.type === "list" ? (f.fields ? "list of entries" : `list of ${f.of}`) : f.type;
  const parts = [kind];
  if (f.unit) parts.push(f.unit);
  if (f.min !== undefined && f.max !== undefined) parts.push(`${bound(f, f.min)}–${bound(f, f.max)}`);
  else if (f.min !== undefined) parts.push(`≥ ${bound(f, f.min)}`);
  else if (f.max !== undefined) parts.push(`≤ ${bound(f, f.max)}`);
  if (f.values) parts.push(f.values.join(" / "));
  if (f.required) parts.push("required");
  return parts.join(", ");
}

/** The fields of a type as a nested list. */
export function FieldList({ fields }) {
  return html`<ul class="fl">${(fields || []).map((f) => html`<li key=${f.key}>
    <span class="fl-name">${fieldLabel(f)}</span>${f.label && f.label !== f.key && html` <code class="fl-key">${f.key}</code>`}
    <span class="muted"> · ${fieldInfo(f)}</span>
    ${f.description && html`<div class="fl-desc muted small">${f.description}</div>`}
    ${f.fields && html`<${FieldList} fields=${f.fields} />`}
  </li>`)}</ul>`;
}

const stateText = { proposed: "waiting for you", approved: "approved", rejected: "rejected" };

/**
 * A proposal P: the type, its fields, Approve / Reject while proposed.
 * @param {{p:any, onDecided:(p:any)=>void, session?:boolean}} props
 */
export function RecordTypeCard({ p, onDecided, session }) {
  const [busy, setBusy] = useState(false);
  if (!p) return null;
  const t = p.definition || {};
  const decide = async (/** @type {string} */ decision) => {
    setBusy(true);
    try {
      onDecided(await api("POST", `/api/record-types/proposals/${encodeURIComponent(p.id)}`, { decision }));
    } catch (e) {
      const ex = /** @type {any} */ (e);
      toast(ex.message);
      // 409: decided meanwhile, or the definition no longer validates (now rejected).
      if (ex.status === 409) api("GET", "/api/record-types/proposals?state=all").then((r) => {
        const np = (r.proposals || []).find((/** @type {any} */ x) => x.id === p.id);
        if (np) onDecided(np);
      }, () => {});
    } finally {
      setBusy(false);
    }
  };
  return html`<div class=${cx("blk", "plan-card", "rt-card", "p-" + p.state)}>
    <div class="plan-head"><span class="plan-title">${p.change ? "Change of a record type" : "New record type"}</span>
      <span class=${"state s-rt-" + p.state}>${stateText[p.state] || p.state}</span></div>
    <div class="rt-title"><span class="rec-icon">${t.icon || "•"}</span> ${t.title} <code class="fl-key">${t.name}</code></div>
    ${t.description && html`<div class="rt-desc">${t.description}</div>`}
    <${FieldList} fields=${t.fields} />
    ${t.views && t.views.chart && html`<div class="muted small">Chart: ${t.views.chart.fields.join(", ")} (${t.views.chart.agg} per day)</div>`}
    ${p.error && html`<div class="plan-error">${p.error}</div>`}
    ${p.state === "proposed" && html`<div class="buttons">
      <button type="button" disabled=${busy} onClick=${() => decide("approve")}>Approve</button>
      <button type="button" class="deny" disabled=${busy} onClick=${() => decide("reject")}>Reject</button>
      <span class="muted small">${p.change ? "Approving replaces the type's definition." : "Approving creates the type; the assistant can then record with it."}</span>
    </div>`}
    ${p.state === "approved" && html`<a class="step-link" href=${"/records/" + t.name}>open ${t.title} →</a>`}
    ${session && p.session_id && html`<a class="step-link" href=${"/s/" + p.session_id}>open the chat</a>`}
  </div>`;
}
