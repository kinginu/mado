// Pieces the records pages share (DESIGN §29.9): the editor of one record with delete
// and history, the history (revisions with who made them), the deleted row with undo.
import { html, useState, useEffect } from "../lib.js";
import { api, get } from "../api.js";
import { toast } from "./toast.js";
import { RecordForm } from "./recform.js";
import { LinkedPages } from "../kb/linked_pages.js";
import { cx, fmtTime } from "../util.js";
import { editorText, fieldLabel, fmtDay, fmtValue, recClock } from "../recutil.js";

const opText = { create: "created", update: "changed", delete: "deleted", restore: "restored" };

function whenText(/** @type {any} */ r) {
  return `${fmtDay(r.date, false)} ${recClock(r.time)}`;
}

/** The revisions of a record, newest first, each with what changed and who changed it. */
export function RecordHistory({ id, t }) {
  const [revs, setRevs] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => {
    get(`/api/records/${id}/revisions`).then((r) => setRevs(r.revisions || []), (e) => { toast(e.message); setRevs([]); });
  }, [id]);
  if (!revs) return html`<div class="muted small rh">Loading history…</div>`;
  const fields = (t && t.fields) || [];
  const rows = revs.map((r, i) => {
    const prev = i > 0 ? revs[i - 1] : null;
    const changes = [];
    if (r.op === "create" || r.op === "update") {
      const a = (prev && prev.data) || {}, b = r.data || {};
      for (const f of fields) {
        const x = JSON.stringify(a[f.key] ?? null), y = JSON.stringify(b[f.key] ?? null);
        if (x === y) continue;
        const from = fmtValue(f, a[f.key], true), to = fmtValue(f, b[f.key], true);
        changes.push(html`<li key=${f.key}><span class="muted">${fieldLabel(f)}:</span> ${prev ? html`${from || "–"} → ` : ""}${to || "–"}</li>`);
      }
      if (prev && prev.ts !== r.ts) changes.push(html`<li key="ts"><span class="muted">time:</span> ${whenText(prev)} → ${whenText(r)}</li>`);
    }
    return { r, changes };
  }).reverse();
  return html`<ol class="rh">${rows.map(({ r, changes }) => html`<li key=${r.rev}>
    <div class="rh-head"><span class=${cx("pill", r.editor_kind === "assistant" ? "accent" : r.editor_kind === "user" ? "ok" : "")}>${editorText[r.editor_kind] || r.editor_kind}</span>
      <span>${opText[r.op] || r.op}</span><span class="muted small">${fmtTime(new Date(r.at).toISOString())}</span></div>
    ${changes.length > 0 && html`<ul class="rh-changes">${changes}</ul>`}
  </li>`)}</ol>`;
}

/**
 * One record open for editing: the form plus History and Delete.
 * @param {{t:any, v:any, tz:string, onChange:(v:any)=>void, onClose:()=>void}} props
 */
export function RecordEditor({ t, v, tz, onChange, onClose }) {
  const [history, setHistory] = useState(false);
  const del = async () => {
    try {
      onChange(await api("DELETE", `/api/records/${v.id}`));
      onClose();
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  if (!t) return html`<div class="notice bad">The type ${v.type} no longer exists; the record cannot be edited.</div>`;
  return html`<div class="rec-edit">
    <${RecordForm} key=${v.id + ":" + v.rev} t=${t} record=${v} tz=${tz} onSaved=${(nv) => { onChange(nv); onClose(); }} onCancel=${onClose}>
      <button type="button" class="secondary" aria-expanded=${history} onClick=${() => setHistory(!history)}>History</button>
      <button type="button" class="deny" onClick=${del}>Delete</button>
    <//>
    ${history && html`<${RecordHistory} id=${v.id} t=${t} />`}
    <${LinkedPages} id=${v.id} />
    <div class="muted small rec-src">${v.source_session_id
      ? html`From <a href=${"/s/" + v.source_session_id}>${v.source_kind === "chat" ? "a chat" : "its session"}</a>` : `From ${v.source_kind || "ui"}`} · last change by ${editorText[v.editor_kind] || v.editor_kind}</div>
  </div>`;
}

/** A deleted record's line with Undo (POST …/restore). */
export function DeletedLine({ v, t, onChange }) {
  const undo = async () => {
    try { onChange(await api("POST", `/api/records/${v.id}/restore`)); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  return html`<div class="rec-deleted"><span class="muted">${t ? t.title : v.type} deleted</span>
    <button type="button" class="link" onClick=${undo}>Undo</button></div>`;
}
