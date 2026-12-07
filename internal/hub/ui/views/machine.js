// /machines/{name} (DESIGN §34.11): a machine's transcript ingestion (the worker's last
// status: files tracked, backlog, last sync, errors; the hub's counts of what it stored)
// and the storage its sessions use. Admins also set the machine's owner here; the
// hub-wide storage summary (StorageSummary) sits on /admin/machines.
import { html, useState, useEffect } from "../lib.js";
import { api, get } from "../api.js";
import { toast } from "../components/toast.js";
import { Page, Stat } from "./page.js";
import { storedLabel } from "../components/sessionrecord.js";
import { fmtBytes, fmtTime } from "../util.js";

function ago(/** @type {string} */ iso) {
  if (!iso || iso.startsWith("0001-")) return "never";
  return fmtTime(iso);
}

// eta is a rough duration: "about 3 h 20 min".
function eta(/** @type {number} */ sec) {
  if (!sec || sec <= 0) return "";
  if (sec < 90) return "under 2 min";
  const m = Math.round(sec / 60);
  return m < 60 ? `about ${m} min` : `about ${Math.floor(m / 60)} h ${m % 60} min`;
}

// Progress of the worker's current or last scan (workers before it send none).
function Progress({ st }) {
  if (!st.bytes_total) return null;
  const pct = Math.min(100, Math.floor((100 * (st.bytes_acked || 0)) / st.bytes_total));
  const left = st.backlog > 0 ? [fmtBytes(st.backlog) + " left", st.rate ? fmtBytes(st.rate) + "/s" : "", eta(st.eta_sec)].filter(Boolean).join(" · ") : "done";
  return html`<div class="ingest-progress">
    <progress class="imp-bar" max="100" value=${pct} aria-label="ingestion progress"></progress>
    <div class="muted small">${pct}% of ${fmtBytes(st.bytes_total)} · ${st.files_done || 0} of ${st.files} files · ${left}
      ${st.chunk_kb ? html` · batches of ${st.chunk_kb} KB` : ""}${st.scanning ? " · scanning" : ""}</div>
  </div>`;
}

export function MachineView({ app, name }) {
  const [d, setD] = useState(/** @type {any} */ (null));
  const [owner, setOwner] = useState("");
  const load = () => get(`/api/machines/${encodeURIComponent(name)}/ingest`).then((r) => { setD(r); setOwner(r.owner_set ? r.owner : ""); },
    (e) => { toast(e.message); if (e.status === 404) setD({ missing: true }); });
  useEffect(() => { setD(null); load(); }, [name]);
  // While the worker catches up, the page follows its progress.
  const busy = d && d.status && (d.status.scanning || d.status.backlog > 0);
  useEffect(() => {
    if (!busy) return;
    const t = setInterval(load, 10000);
    return () => clearInterval(t);
  }, [name, busy]);
  if (!d) return html`<${Page} app=${app} title=${name}><div class="muted">Loading…</div><//>`;
  if (d.missing) return html`<${Page} app=${app} title=${name}><p class="muted">No such machine.</p><//>`;
  const st = d.status;
  const files = d.files || {};
  const rescan = async () => {
    try { await api("POST", `/api/machines/${encodeURIComponent(name)}/ingest/rescan`); toast("rescan requested", "info"); } catch (e) { toast(e.message); }
  };
  const saveOwner = async (/** @type {Event} */ e) => {
    e.preventDefault();
    try {
      await api("PUT", `/api/admin/machines/${encodeURIComponent(name)}/owner`, { user: owner.trim() });
      toast(owner.trim() ? "owner set" : "owner cleared", "info");
      load();
    } catch (err) { toast(err.message); }
  };
  const state = !d.enabled ? html`<span class="pill">off on this hub</span>`
    : !st ? html`<span class="pill">no status yet</span>`
    : st.backoff ? html`<span class="pill warn">waiting ${st.backoff}</span>`
    : st.pending > 0 || st.scanning || st.backlog > 0 ? html`<span class="pill accent">catching up</span>` : html`<span class="pill ok">up to date</span>`;
  return html`<${Page} app=${app} title=${"Machine " + d.machine} wide>
    <p>${d.online ? html`<span class="pill ok">online</span>` : html`<span class="pill">offline</span>`}
      ${" "}Transcript ingestion ${state}
      ${d.owner ? html` · sessions belong to <strong>${d.owner}</strong>` : d.privileged ? html` · <span class="pill bad">no owner</span>` : ""}</p>
    <section>
      <h3 class="section-h">Storage of its sessions${d.privileged ? "" : " (yours)"}</h3>
      <div class="stats">
        <${Stat} label="Sessions" value=${d.storage.sessions} note=${d.storage.external + " recorded from terminals"} />
        <${Stat} label="Stored" value=${storedLabel(d.storage)} note=${"events " + fmtBytes(d.storage.inline) + " · bodies " + fmtBytes(d.storage.blob)} />
      </div>
    </section>
    ${d.privileged && html`<section>
      <div class="section-row"><h3 class="section-h">Ingestion</h3>
        ${d.online && html`<button type="button" class="secondary" onClick=${rescan}>Scan now</button>`}</div>
      ${!st ? html`<p class="muted">${d.capable === false ? "This worker does not ingest transcripts ([ingest] enabled = false, or an older version)."
        : "The worker has not reported yet."}</p>`
        : html`<${Progress} st=${st} />
        <div class="stats">
          ${st.scanning ? html`<${Stat} label="Files done" value=${st.files_done || 0} note=${`of ${st.files} found · scanning`} />`
            : html`<${Stat} label="Files tracked" value=${st.tracked + st.pending} note=${`${st.files} found · ${st.pending} pending`} />`}
          <${Stat} label="Backlog" value=${fmtBytes(st.backlog || 0)} note=${st.deferred ? st.deferred + " live mado sessions held back" : "not yet acknowledged"} />
          <${Stat} label="Last sync" value=${ago(st.last_ack)} note=${"scanned " + ago(st.last_scan)} />
          <${Stat} label="Skipped" value=${(st.skipped || 0) + (st.excluded || 0)} note=${`${st.excluded || 0} excluded · ${st.skipped || 0} before the backfill horizon`} />
        </div>
        <p class="muted small">Directories: ${(st.dirs || []).map((x, i) => html`${i ? ", " : ""}<code>${x}</code>`)}
          ${d.status_at && html` · reported ${fmtTime(d.status_at)}`}</p>
        <p class="muted small">On the hub: ${files.files || 0} files, ${files.sessions || 0} sessions, ${files.stored || 0} lines stored,${" "}
          ${files.duplicate || 0} duplicates, ${files.covered || 0} already in mado sessions, ${fmtBytes(files.bytes || 0)} received.</p>
        ${st.unreadable > 0 && html`<p class="muted small">${st.unreadable} file${st.unreadable > 1 ? "s" : ""} unreadable (permissions): not counted
          in the backlog, tried again hourly.</p>`}
        ${st.error_kinds && Object.keys(st.error_kinds).some((k) => !k.startsWith("unreadable")) && html`<p class="muted small">Errors by kind:
          ${Object.entries(st.error_kinds).filter(([k]) => !k.startsWith("unreadable")).map(([k, n]) => `${k} ${n}`).join(" · ")}</p>`}
        ${st.errors && st.errors.length > 0 && html`<h4>Errors</h4><ul class="list">${st.errors.map((x) => html`<li key=${x.path}>
          <code class="small">${x.path}</code><div class="muted small">${x.error} · ${fmtTime(x.at)}</div></li>`)}</ul>`}`}
    </section>`}
    ${app.me.is_admin && html`<section>
      <h3 class="section-h">Owner</h3>
      <p class="muted small">Transcripts on a machine belong to one person (a worker runs as one OS user). Without an owner here the hub
        uses <code>[ingest] owners</code>, else its only user; otherwise the machine's transcripts wait.</p>
      <form class="toolbar" onSubmit=${saveOwner}>
        <label class="grow">User e-mail <input value=${owner} placeholder=${d.owner || "user@example.org"} onInput=${(e) => setOwner(e.currentTarget.value)} /></label>
        <button type="submit">Save</button>
      </form>
    </section>`}
  <//>`;
}

/** The hub-wide storage summary for admins (GET /api/admin/storage). */
export function StorageSummary() {
  const [d, setD] = useState(/** @type {any} */ (null));
  useEffect(() => { get("/api/admin/storage").then(setD, () => {}); }, []);
  if (!d) return null;
  const t = d.total;
  return html`<section>
    <h3 class="section-h">Storage</h3>
    <div class="stats">
      <${Stat} label="Database" value=${fmtBytes(d.db_bytes)} note="including the write-ahead log" />
      <${Stat} label="Sessions" value=${t.sessions} note=${t.external + " recorded from terminals"} />
      <${Stat} label="Events" value=${fmtBytes(t.inline)} note=${"originally " + fmtBytes(t.raw)} />
      <${Stat} label="Bodies" value=${fmtBytes(d.blobs.stored)} note=${`${d.blobs.count} shared blobs, ${fmtBytes(d.blobs.size)} uncompressed`} />
    </div>
    ${d.storage_pass_pending > 0 && html`<p class="muted small">${d.storage_pass_pending} older sessions still wait for the storage pass.</p>`}
    ${d.storage_pass_skipped > 0 && html`<p class="muted small">The storage pass left ${d.storage_pass_skipped} rows it could not convert as they were (see the hub log).</p>`}
    ${d.legacy_history.files > 0 && html`<p class="muted small">The old history import holds ${d.legacy_history.files} files (${fmtBytes(d.legacy_history.bytes)}).</p>`}
    <div class="table-wrap"><table class="data">
      <thead><tr><th>user</th><th>sessions</th><th>terminal</th><th>stored</th></tr></thead>
      <tbody>${d.by_user.map((u) => html`<tr key=${u.key}><td>${u.name || u.key || html`<span class="muted">none</span>`}</td>
        <td>${u.sessions}</td><td>${u.external}</td><td>${storedLabel(u)}</td></tr>`)}</tbody>
    </table></div>
  </section>`;
}
