// The complete session record in the UI (DESIGN §34.11): the marker of a session
// recorded from a Claude Code transcript, its read-only notice and details panel, and
// "Show full" for an event whose large bodies the hub stores apart, and paging of a body
// longer than the transcript's cap.
import { html, useState, useContext, createContext } from "../lib.js";
import { get } from "../api.js";
import { fmtBytes, fmtTime } from "../util.js";
import { toast } from "./toast.js";

const svg = (path) => html`<svg class="icon" viewBox="0 0 24 24" width="18" height="18" fill="none"
  stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${path}</svg>`;

/** A terminal window: a session started outside mado. */
export const IconTerminal = () => svg(html`<rect x="3" y="4" width="18" height="16" rx="2" /><path d="M7 9l3 3-3 3M12 15h5" />`);

export const isExternal = (/** @type {any} */ s) => !!s && s.origin === "external";

/** The small marker next to a session's title. */
export function OriginMark({ s }) {
  if (!isExternal(s)) return null;
  return html`<span class="origin-mark" title=${"Recorded from a Claude Code session in a terminal on " + (s.machine || "a machine")}>
    <${IconTerminal} /></span>`;
}

/** Loads one event's full body; provided by the session view. */
export const ExpandContext = createContext(/** @type {((seq: number) => Promise<void>) | null} */ (null));

/** The button under a block whose bodies are previews. */
export function FullBody({ seq }) {
  const expand = useContext(ExpandContext);
  const [busy, setBusy] = useState(false);
  if (!expand) return null;
  const go = async () => {
    setBusy(true);
    try { await expand(seq); } finally { setBusy(false); }
  };
  return html`<button type="button" class="link full-body" disabled=${busy} onClick=${go}
    title="This part is stored compressed on the hub; load it">${busy ? "Loading…" : "Show full"}</button>`;
}

/** The session whose cut bodies can be paged; provided by the session view. */
export const BodyContext = createContext(/** @type {string | null} */ (null));

/**
 * A detail the hub cut to its cap (b.full): "Show more" appends the next page of the
 * whole body, "Download full text" saves all of it.
 */
export function CutDetails({ summary, text, b }) {
  const sid = useContext(BodyContext);
  const full = b.full;
  const [extra, setExtra] = useState("");
  const [next, setNext] = useState(/** @type {number | null} */ (full.shown));
  const [busy, setBusy] = useState(false);
  if (!sid) return html`<details class="more"><summary>${summary}</summary><pre>${text}</pre></details>`;
  const base = `/api/sessions/${encodeURIComponent(sid)}/events/${b.seq}/body?part=${full.part}`;
  const loaded = next !== full.shown;
  const more = async () => {
    setBusy(true);
    try {
      const r = await get(`${base}&offset=${next}`);
      setExtra((x) => x + r.text);
      setNext(r.more ? r.next : null);
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const shownChars = next === null ? full.chars : next;
  return html`<details class="more"><summary>${summary}</summary>
    <pre>${loaded ? text.replace(/…$/, "") + extra : text}</pre>
    <div class="cut-more muted small">
      <span>${shownChars.toLocaleString()} of ${full.chars.toLocaleString()} characters</span>
      ${next !== null && html`<button type="button" class="link" disabled=${busy} onClick=${more}>${busy ? "Loading…" : "Show more"}</button>`}
      <a href=${base + "&download=1"} download>Download full text</a>
    </div></details>`;
}

/** Replaces the blocks of one seq with the full ones. */
export function replaceSeq(/** @type {any[]} */ xs, /** @type {number} */ seq, /** @type {any[]} */ full) {
  const i = xs.findIndex((b) => b.seq === seq);
  if (i < 0) return xs;
  let j = i;
  while (j + 1 < xs.length && xs[j + 1].seq === seq) j++;
  return xs.slice(0, i).concat(full, xs.slice(j + 1));
}

/** Instead of the composer: what this session is and why nothing can be sent. */
export function ExternalNotice({ s }) {
  return html`<div class="notice external-note">
    <span><${IconTerminal} /> Recorded from Claude Code in a terminal on <strong>${s.machine || "a machine"}</strong>.
      Read-only: mado did not start this session and cannot send to it.</span>
    ${s.ended_at && html`<span class="muted small">Last activity ${fmtTime(s.ended_at)}</span>`}
  </div>`;
}

function Row({ k, children }) {
  return html`<div class="kv"><span class="k">${k}</span><span class="v">${children}</span></div>`;
}

/** The details panel of an external session. */
export function ExternalPanel({ s, detail, digest, DigestPanel, DoneRow, TitleRow, actions, onClose, noise }) {
  const sum = (detail && detail.summary) || {};
  return html`<aside class="panel" aria-label="session details">
    <div class="panel-head"><strong>Details</strong>
      <button type="button" class="icon-btn" aria-label="close details" onClick=${onClose}>×</button></div>
    <section>
      ${TitleRow && html`<${TitleRow} s=${s} canSuggest=${!!(detail && detail.can_suggest_title)} onSave=${actions.retitle} />`}
      <${Row} k="origin"><span class="pill accent">terminal</span> Claude Code<//>
      <${Row} k="machine"><a href=${"/machines/" + encodeURIComponent(s.machine || "")}>${s.machine}</a>${s.online ? "" : " (offline)"}<//>
      <${Row} k="cwd"><code>${s.cwd}</code><//>
      ${s.main_model && html`<${Row} k="model">${s.main_model}<//>`}
      <${Row} k="started">${fmtTime(s.created_at)}<//>
      ${s.ended_at && html`<${Row} k="last activity">${fmtTime(s.ended_at)}<//>`}
      ${sum.claude_session_id && html`<${Row} k="conversation"><code class="small">${sum.claude_session_id}</code><//>`}
      ${sum.events !== undefined && html`<${Row} k="events">${sum.events}<//>`}
      <${Row} k="stored">${fmtBytes(s.bytes || 0)}<//>
      ${DoneRow && html`<${DoneRow} s=${s} setDone=${actions.setDone} />`}
      ${s.resumed_from && html`<div class="muted small">Continues <a href=${"/s/" + s.resumed_from}>an earlier session</a></div>`}
      <a class="nav-inline" href=${`/sessions?machine=${encodeURIComponent(s.machine || "")}&cwd=${encodeURIComponent(s.cwd || "")}`}>
        Other sessions in this project</a>
    </section>
    ${digest && digest.enabled && DigestPanel && html`<${DigestPanel} d=${digest} onDigest=${actions.digest} />`}
    <section class="noise-panel">${noise}</section>
    <section class="actions">
      <button type="button" class="secondary" onClick=${actions.rename}>Rename</button>
      <button type="button" class="deny" onClick=${actions.remove}
        title="Delete the hub's copy; the transcript on the machine stays, and only later lines come back">Delete</button>
    </section>
  </aside>`;
}

/** Bytes as stored, with the original size when it differs much. */
export function storedLabel(/** @type {{inline:number, blob:number, raw:number}} */ f) {
  const stored = (f.inline || 0) + (f.blob || 0);
  return f.raw && f.raw > stored * 1.2 ? `${fmtBytes(stored)} (from ${fmtBytes(f.raw)})` : fmtBytes(stored);
}
