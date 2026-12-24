// The action log and the downloads of a chat's browser (DESIGN §36.8 rules 5 and 6).
// Every value from the page or the worker is rendered as text.
import { html, useState } from "../lib.js";
import { cx, fmtBytes } from "../util.js";

const FILTERS = [
  { id: "all", label: "All" },
  { id: "agent", label: "AI" },
  { id: "human", label: "You" },
  { id: "flagged", label: "Asked or refused" },
];

const outcomeText = {
  ok: "done", pending: "waiting for you", approved: "approved", rejected: "rejected", needs_approval: "asked you",
  refused: "refused", secret_field: "refused (secret field)", owner_has_control: "you had control", paused: "paused",
  stale_ref: "element gone", navigated: "page changed", limit: "limit reached", timeout: "timed out", offline: "browser offline",
  not_running: "not running", not_implemented: "not available", internal: "failed", bad_request: "bad request", no_chooser: "no file chooser",
};

/** One log entry's verdict class: ok, ask, bad. */
export function verdict(/** @type {any} */ a) {
  const o = a.outcome || "";
  if (o === "ok" || o === "approved") return "ok";
  if (o === "pending" || o === "needs_approval") return "ask";
  return "bad";
}

/** Keeps entries unique by id, newest first. */
export function mergeLog(/** @type {any[]} */ xs, /** @type {any[]} */ add) {
  const m = new Map(xs.map((a) => [a.id, a]));
  for (const a of add) m.set(a.id, { ...(m.get(a.id) || {}), ...a });
  return [...m.values()].sort((a, b) => (b.at - a.at) || (b.id - a.id));
}

function clock(/** @type {number} */ ms) {
  const d = new Date(ms);
  const p = (/** @type {number} */ n) => String(n).padStart(2, "0");
  const today = new Date().toDateString() === d.toDateString();
  return (today ? "" : `${d.getMonth() + 1}/${d.getDate()} `) + `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

/**
 * @param {{log: any[], more: boolean, onMore: () => void}} p
 */
export function ActionLog({ log, more, onMore }) {
  const [f, setF] = useState("all");
  const shown = log.filter((a) => f === "all" || (f === "agent" && a.actor !== "human") || (f === "human" && a.actor === "human") ||
    (f === "flagged" && verdict(a) !== "ok"));
  return html`<div class="bp-log">
    <div class="bp-filters" role="radiogroup" aria-label="Show">
      ${FILTERS.map((x) => html`<button key=${x.id} type="button" role="radio" aria-checked=${f === x.id}
        class=${cx("bp-filter", f === x.id && "on")} onClick=${() => setF(x.id)}>${x.label}</button>`)}
    </div>
    ${shown.length === 0 ? html`<p class="muted small">Nothing yet.</p>` : html`<ol class="bp-log-list">
      ${shown.map((a) => html`<li key=${a.id} class=${"v-" + verdict(a)}>
        <time class="mono small muted" datetime=${new Date(a.at).toISOString()}>${clock(a.at)}</time>
        <span class="bp-log-tool">${a.actor === "human" ? "You" : (a.tool || "").replace(/^browser_/, "")}</span>
        <span class="bp-log-target">${a.target}</span>
        ${a.host && html`<span class="bp-log-host muted small">${a.host}</span>`}
        <span class=${"bp-verdict v-" + verdict(a)}>${outcomeText[a.outcome] || a.outcome}${a.class ? " · " + a.class : ""}</span>
      </li>`)}
    </ol>`}
    ${more && html`<button type="button" class="secondary small" onClick=${onMore}>Earlier</button>`}
  </div>`;
}

const dlState = { in_progress: "downloading", done: "ready", refused: "refused", failed: "failed", attached: "attached" };

/**
 * @param {{downloads: any[], onAttach: (d: any) => void, busy: string}} p
 */
export function Downloads({ downloads, onAttach, busy }) {
  if (!downloads.length) return html`<p class="muted small">No downloads in this chat. Files the page downloads wait here; nothing is opened or run.</p>`;
  return html`<ul class="bp-downloads">
    ${downloads.map((d) => html`<li key=${d.id}>
      <span class="bp-dl-name">${d.name}</span>
      <span class="muted small">${d.size ? fmtBytes(d.size) : ""}${d.host ? " · " + d.host : ""} · ${dlState[d.state] || d.state}</span>
      ${d.file_id ? html`<a class="small" href=${"/files/" + encodeURIComponent(d.file_id)} target="_blank" rel="noopener">Open attached file</a>`
        : d.state === "done" && html`<button type="button" class="secondary small" disabled=${busy === d.id} onClick=${() => onAttach(d)}>Attach to chat</button>`}
    </li>`)}
  </ul>`;
}
