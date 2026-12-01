// /sessions (DESIGN §34.11): every session of the user, those mado started and those
// recorded from Claude Code transcripts, filtered by origin, machine, project, time and
// text through GET /api/sessions/find; the storage they use from GET /api/me/storage.
import { html, useState, useEffect } from "../lib.js";
import { get } from "../api.js";
import { toast } from "../components/toast.js";
import { Page, Stat } from "./page.js";
import { IconTerminal, storedLabel } from "../components/sessionrecord.js";
import { fmtBytes, fmtTime } from "../util.js";

const fields = ["origin", "machine", "cwd", "under", "q", "since", "until"];

export function SessionsView({ app, search }) {
  const params = new URLSearchParams(search);
  const init = Object.fromEntries(fields.map((k) => [k, params.get(k) || ""]));
  if (init.cwd && !params.has("under")) init.under = "1";
  const [f, setF] = useState(init);
  const [rows, setRows] = useState(/** @type {any[]|null} */ (null));
  const [next, setNext] = useState("");
  const [machines, setMachines] = useState(/** @type {any[]} */ ([]));
  const [storage, setStorage] = useState(/** @type {any} */ (null));
  const query = (/** @type {Record<string,string>} */ v, before = "") => {
    const q = new URLSearchParams();
    fields.forEach((k) => { if (v[k]) q.set(k, v[k]); });
    if (before) q.set("before", before);
    q.set("limit", "100");
    return q.toString();
  };
  const load = async (/** @type {Record<string,string>} */ v, more = false) => {
    try {
      const r = await get("/api/sessions/find?" + query(v, more ? next : ""));
      setRows((xs) => (more && xs ? xs.concat(r.sessions) : r.sessions));
      setNext(r.more ? r.next : "");
    } catch (e) { toast(e.message); }
  };
  useEffect(() => {
    const v = Object.fromEntries(fields.map((k) => [k, params.get(k) || ""]));
    if (v.cwd && !params.has("under")) v.under = "1";
    setF(v);
    load(v);
  }, [search]);
  useEffect(() => {
    get("/api/machines").then((r) => setMachines(r.machines || []), () => {});
    get("/api/me/storage").then(setStorage, () => {});
  }, []);
  const set = (/** @type {string} */ k) => (/** @type {any} */ e) => setF({ ...f, [k]: e.currentTarget.value });
  const submit = (/** @type {Event} */ e) => {
    e.preventDefault();
    const q = query(f).replace(/(^|&)limit=100/, "");
    app.navigate("/sessions" + (q ? "?" + q : ""), true);
  };
  return html`<${Page} app=${app} title="All sessions" wide>
    <p class="muted">Sessions mado started and sessions recorded from Claude Code transcripts on your machines
      (<span class="origin-mark inline"><${IconTerminal} /></span> terminal). Recorded sessions are read-only.</p>
    ${storage && html`<div class="stats">
      <${Stat} label="Sessions" value=${storage.sessions} note=${storage.external + " recorded from terminals"} />
      <${Stat} label="Stored on the hub" value=${storedLabel(storage)} note="events and compressed bodies" />
    </div>`}
    <form class="toolbar" onSubmit=${submit} role="search">
      <label>Origin
        <select value=${f.origin} onChange=${set("origin")}>
          <option value="">all</option><option value="mado">mado</option><option value="external">terminal</option>
        </select></label>
      <label>Machine
        <select value=${f.machine} onChange=${set("machine")}>
          <option value="">all</option>
          ${machines.map((m) => html`<option key=${m.id} value=${m.name}>${m.name}</option>`)}
        </select></label>
      <label class="grow">Project directory
        <input value=${f.cwd} placeholder="/home/me/work/app" onInput=${set("cwd")} /></label>
      <label>From <input type="date" value=${f.since} onInput=${set("since")} /></label>
      <label>To <input type="date" value=${f.until} onInput=${set("until")} /></label>
      <label class="grow">Search
        <input type="search" value=${f.q} maxlength="200" placeholder="Title, directory, machine, conversation id" onInput=${set("q")} /></label>
      <button type="submit">Filter</button>
    </form>
    ${!rows ? html`<div class="muted">Loading…</div>` : rows.length === 0 ? html`<p class="muted">No sessions match.</p>`
      : html`<div class="table-wrap"><table class="data sessions-table">
        <thead><tr><th>session</th><th>origin</th><th>machine</th><th>project</th><th>started</th><th>last activity</th><th>model</th><th>stored</th></tr></thead>
        <tbody>${rows.map((s) => html`<tr key=${s.id}>
          <td class="u-main"><a href=${s.link}><strong>${s.title || "Untitled"}</strong></a>
            ${s.resumed_by && html` <span class="muted small">(continued)</span>`}</td>
          <td data-label="origin">${s.origin === "external" ? html`<span class="pill accent">terminal</span>`
            : html`<span class="pill">mado ${s.kind}</span>`}</td>
          <td data-label="machine">${s.machine ? html`<a href=${"/machines/" + encodeURIComponent(s.machine)}>${s.machine}</a>` : html`<span class="muted">hub</span>`}</td>
          <td data-label="project"><code class="small">${s.cwd || ""}</code></td>
          <td data-label="started">${fmtTime(s.started_at)}</td>
          <td data-label="last activity">${s.ended_at ? fmtTime(s.ended_at) : html`<span class="muted">-</span>`}</td>
          <td data-label="model" class="small">${s.model || ""}</td>
          <td data-label="stored">${fmtBytes(s.bytes || 0)}</td>
        </tr>`)}</tbody></table></div>
        ${next && html`<div class="load-earlier"><button type="button" class="secondary" onClick=${() => load(f, true)}>Load more</button></div>`}`}
  <//>`;
}
