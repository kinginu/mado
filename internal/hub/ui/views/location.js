// /location: the location history's settings (DESIGN §30.12): phones that send their
// position, Google Timeline imports, places, and the data itself.
import { html, useState, useEffect, useCallback, useRef } from "../lib.js";
import { get, api, getCSRF } from "../api.js";
import { toast } from "../components/toast.js";
import { Page, Stat } from "./page.js";
import { cx, fmtBytes, fmtTime } from "../util.js";
import { loadLocStatus, placeKinds } from "../locutil.js";
import { todayIn, addDays } from "../recutil.js";

const when = (/** @type {number} */ ms) => (ms ? fmtTime(new Date(ms).toISOString()) : "never");
const num = (/** @type {number} */ n) => (n || 0).toLocaleString("en-US");
const msg = (/** @type {any} */ e) => toast(/** @type {any} */ (e).message);

/** A setup link as a QR code drawn by the hub (POST, so the token stays out of URLs). */
function QR({ text }) {
  const [src, setSrc] = useState("");
  useEffect(() => {
    let gone = false;
    fetchQR(text).then((s) => { if (!gone) setSrc(s); }, () => {});
    return () => { gone = true; };
  }, [text]);
  return src ? html`<img class="qr" src=${src} alt="QR code of the setup link" width="220" height="220" />` : html`<div class="qr qr-wait muted small">QR…</div>`;
}

async function fetchQR(/** @type {string} */ text) {
  const r = await fetch("/api/loc/qr", { method: "POST", credentials: "same-origin",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": getCSRF() }, body: JSON.stringify({ text }) });
  if (!r.ok) throw new Error("qr " + r.status);
  return "data:image/svg+xml;charset=utf-8," + encodeURIComponent(await r.text());
}

function Copy({ text, label }) {
  const copy = () => navigator.clipboard.writeText(text).then(() => toast("Copied", "info"), () => toast("Copy failed; select the text instead"));
  return html`<button type="button" class="secondary small-btn" onClick=${copy}>${label || "Copy"}</button>`;
}

/** Shown once after a device is created: the token, the endpoint, the setup link and its QR code. */
function DeviceSetup({ r, onDone }) {
  const ot = r.device.kind !== "overland";
  const link = ot ? r.owntracks_config_link : r.overland_setup_link;
  return html`<section class="card setup">
    <h3 class="section-h first">Set up ${r.device.name}</h3>
    <p class="notice warn small">The token is shown only now. If you lose it, delete the device and add it again.</p>
    <div class="setup-grid">
      <div class="setup-steps">
        <p><strong>On this phone:</strong> install ${ot ? "OwnTracks" : "Overland"}, then${" "}
          <a class="button" href=${link}>Open in ${ot ? "OwnTracks" : "Overland"}</a></p>
        <p class="small"><strong>From a computer:</strong> scan the code with the phone's camera.</p>
        ${ot ? html`<ul class="small setup-notes">
            <li>The link sets HTTP mode, this hub's URL and the token. Allow location access “Always”.</li>
            <li>For the battery, keep monitoring on <em>Significant changes</em>; use <em>Move</em> only while you want a detailed track.</li>
            <li>Leave payload encryption off (no encryption key): the hub cannot read encrypted messages.</li>
          </ul>`
          : html`<ul class="small setup-notes">
            <li>The link fills in the receiver URL and the token; tap Start in Overland.</li>
            <li>Allow location access “Always”. A batch size of 50–200 points is fine.</li>
          </ul>`}
      </div>
      <${QR} text=${link} />
    </div>
    <details class="more"><summary class="small">Manual setup</summary>
      <div class="kv"><span class="k">URL</span><span class="v"><code class="wrap">${ot ? r.owntracks_url : r.overland_url}</code> <${Copy} text=${ot ? r.owntracks_url : r.overland_url} /></span></div>
      <div class="kv"><span class="k">token</span><span class="v"><code class="wrap">${r.token}</code> <${Copy} text=${r.token} /></span></div>
      <p class="small muted">${ot ? "OwnTracks: Settings → Connection → Mode HTTP, Host the URL, Identification: authentication on, any username, the token as the password."
        : "Overland: Settings → Receiver Endpoint, the URL with ?token= and the token appended, or the token as the access token."}</p>
    </details>
    <div class="buttons"><button type="button" onClick=${onDone}>Done</button></div>
  </section>`;
}

function DeviceRow({ d, onChange }) {
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(d.name);
  const rename = async (/** @type {Event} */ e) => {
    e.preventDefault();
    try { await api("PATCH", `/api/loc/devices/${d.id}`, { name: name.trim() }); setEditing(false); onChange(); } catch (x) { msg(x); }
  };
  const revoke = async () => {
    if (!confirm(`Revoke ${d.name}? The phone can no longer send positions; its points stay.`)) return;
    try { await api("POST", `/api/loc/devices/${d.id}/revoke`); onChange(); } catch (x) { msg(x); }
  };
  const del = async () => {
    if (!confirm(`Delete ${d.name}? Its points stay in the history.`)) return;
    try { await api("DELETE", `/api/loc/devices/${d.id}`); onChange(); } catch (x) { msg(x); }
  };
  return html`<li class="dev">
    <div class="dev-line">
      ${editing ? html`<form class="inline-form" onSubmit=${rename}>
          <input class="rf-input" value=${name} aria-label="Device name" onInput=${(e) => setName(e.currentTarget.value)} />
          <button type="submit" disabled=${!name.trim()}>Save</button>
          <button type="button" class="secondary" onClick=${() => { setEditing(false); setName(d.name); }}>Cancel</button></form>`
        : html`<strong class="dev-name">${d.name}</strong>`}
      <span class="pill">${d.kind === "owntracks" ? "OwnTracks" : d.kind === "overland" ? "Overland" : d.kind}</span>
      ${d.revoked_at ? html`<span class="pill bad">revoked</span>` : ""}
    </div>
    <div class="small muted dev-meta">last seen ${when(d.last_seen_at)} · ${num(d.points)} points${d.last_point_ts ? ` · last point ${when(d.last_point_ts)}` : ""}</div>
    ${d.last_error && html`<div class="small dev-err">⚠ ${d.last_error} <span class="muted">(${when(d.last_error_at)}${d.error_count > 1 ? `, ${d.error_count} times` : ""})</span></div>`}
    ${!editing && html`<div class="dev-actions">
      <button type="button" class="link" onClick=${() => setEditing(true)}>rename</button>
      ${!d.revoked_at && html`<button type="button" class="link" onClick=${revoke}>revoke</button>`}
      <button type="button" class="link danger" onClick=${del}>delete</button></div>`}
  </li>`;
}

function Devices({ devices, onChange }) {
  const [name, setName] = useState("");
  const [kind, setKind] = useState("owntracks");
  const [made, setMade] = useState(/** @type {any} */ (null));
  const [busy, setBusy] = useState(false);
  const add = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setBusy(true);
    try { setMade(await api("POST", "/api/loc/devices", { name: name.trim(), kind })); setName(""); onChange(); } catch (x) { msg(x); } finally { setBusy(false); }
  };
  return html`<section class="card" id="devices">
    <h3 class="section-h first">Phones</h3>
    <p class="small muted">A phone sends its position to this hub with <a href="https://owntracks.org" target="_blank" rel="noopener">OwnTracks</a>${" "}
      (iPhone and Android) or <a href="https://overland.p3k.app" target="_blank" rel="noopener">Overland</a> (iPhone), each with a token of its own.</p>
    ${made && html`<${DeviceSetup} r=${made} onDone=${() => setMade(null)} />`}
    ${devices.length > 0 ? html`<ul class="list devs">${devices.map((d) => html`<${DeviceRow} key=${d.id} d=${d} onChange=${onChange} />`)}</ul>`
      : html`<p class="small">No phone yet.</p>`}
    <form class="inline-form add-dev" onSubmit=${add}>
      <input class="rf-input" placeholder="Name, e.g. iPhone" aria-label="New device name" value=${name} onInput=${(e) => setName(e.currentTarget.value)} />
      <select class="rf-input" aria-label="App" value=${kind} onChange=${(e) => setKind(e.currentTarget.value)}>
        <option value="owntracks">OwnTracks</option><option value="overland">Overland</option></select>
      <button type="submit" disabled=${busy || !name.trim()}>Add phone</button>
    </form>
  </section>`;
}

const live = (/** @type {any} */ m) => m.state === "queued" || m.state === "running";

function Imports({ onDone }) {
  const [list, setList] = useState(/** @type {any[]|null} */ (null));
  const [busy, setBusy] = useState(false);
  const input = useRef(/** @type {HTMLInputElement|null} */ (null));
  const load = useCallback(() => get("/api/loc/imports").then((r) => setList(r.imports || []), msg), []);
  useEffect(() => { load(); }, []);
  const running = (list || []).some(live);
  // Poll while something is queued or running; refresh the summary when it ends.
  useEffect(() => {
    if (!running) return;
    const t = setInterval(load, 1500);
    return () => { clearInterval(t); onDone(); };
  }, [running]);
  const upload = async (/** @type {any} */ e) => {
    const files = Array.from(/** @type {FileList} */ (e.currentTarget.files) || []);
    e.currentTarget.value = "";
    if (!files.length) return;
    const fd = new FormData();
    for (const f of files) fd.append("file", f, f.name);
    setBusy(true);
    try { await api("POST", "/api/loc/imports", fd); load(); } catch (x) { msg(x); } finally { setBusy(false); }
  };
  return html`<section class="card" id="import">
    <h3 class="section-h first">Import Google Timeline</h3>
    <p class="small"><strong>iPhone:</strong> Google Maps → your profile picture → Settings → Location & Privacy → Export Timeline data → Save to Files.
      <br /><strong>Android:</strong> Settings → Location → Location services → Timeline → Export Timeline data.
      <br /><span class="muted">A Takeout <code>Records.json</code> or Semantic Location History month files work too (upload the JSON files, not the ZIP).</span></p>
    <div class="buttons">
      <button type="button" disabled=${busy} onClick=${() => input.current && input.current.click()}>${busy ? "Uploading…" : "Choose files"}</button>
      <input ref=${input} class="hidden-input" type="file" multiple accept=".json,application/json" onChange=${upload} />
    </div>
    <p class="small muted">Uploading the same export again is safe: a file imported before is recognised, and overlapping exports add nothing twice.</p>
    ${list && list.length > 0 && html`<ul class="list imports">${list.slice(0, 20).map((m) => html`<li key=${m.id} class="imp">
      <div class="imp-line"><span class="imp-name">${m.file_name}</span>
        <span class=${cx("pill", m.state === "done" && "ok", m.state === "failed" && "bad", live(m) && "accent")}>${m.state}</span></div>
      ${live(m) && html`<progress class="imp-bar" max=${m.size || 1} value=${m.bytes_done || 0}></progress>`}
      <div class="small muted">${fmtBytes(m.size)}${m.format ? ` · ${m.format}` : ""} · ${num(m.points)} points${m.points_dropped ? ` (${num(m.points_dropped)} dropped)` : ""}${" "}
        · ${num(m.visits)} visits · ${num(m.activities)} trips${m.skipped ? ` · ${num(m.skipped)} skipped` : ""} · ${when(m.finished_at || m.created_at)}</div>
      ${m.error && html`<div class=${cx("small", m.state === "failed" ? "dev-err" : "muted")}>${m.error}</div>`}
    </li>`)}</ul>`}
  </section>`;
}

function PlaceRow({ p, onChange }) {
  const [edit, setEdit] = useState(/** @type {any} */ (null));
  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    const radius = Number(edit.radius_m);
    if (!isFinite(radius)) { toast("The radius is not a number"); return; }
    try {
      const r = await api("PATCH", `/api/loc/places/${p.id}`, { name: edit.name.trim(), kind: edit.kind, radius_m: radius });
      setEdit(null);
      if (r.relabelled) toast(`${r.relabelled} ${r.relabelled === 1 ? "record" : "records"} updated`, "info");
      onChange();
    } catch (x) { msg(x); }
  };
  const del = async () => {
    if (!confirm(`Delete the place ${p.name}? Stays there become unnamed.`)) return;
    try { await api("DELETE", `/api/loc/places/${p.id}`); onChange(); } catch (x) { msg(x); }
  };
  if (edit) {
    return html`<li class="place"><form class="inline-form place-form" onSubmit=${save}>
      <input class="rf-input" aria-label="Name" value=${edit.name} onInput=${(e) => setEdit({ ...edit, name: e.currentTarget.value })} />
      <select class="rf-input" aria-label="Kind" value=${edit.kind} onChange=${(e) => setEdit({ ...edit, kind: e.currentTarget.value })}>
        ${placeKinds.map((k) => html`<option key=${k} value=${k}>${k}</option>`)}</select>
      <span class="rf-num"><input class="rf-input" inputmode="numeric" aria-label="Radius" value=${edit.radius_m}
        onInput=${(e) => setEdit({ ...edit, radius_m: e.currentTarget.value })} /><span class="rf-unit">m</span></span>
      <button type="submit" disabled=${!edit.name.trim()}>Save</button>
      <button type="button" class="secondary" onClick=${() => setEdit(null)}>Cancel</button>
    </form></li>`;
  }
  return html`<li class="place">
    <div class="dev-line"><strong>${p.name}</strong><span class="pill">${p.kind}</span>
      <span class="small muted">${Math.round(p.radius_m)} m · ${p.lat.toFixed(5)}, ${p.lon.toFixed(5)}</span>
      <span class="spacer"></span>
      <button type="button" class="link" onClick=${() => setEdit({ name: p.name, kind: p.kind, radius_m: String(p.radius_m) })}>edit</button>
      <button type="button" class="link danger" onClick=${del}>delete</button></div>
  </li>`;
}

function Places({ places, onChange }) {
  return html`<section class="card" id="places">
    <h3 class="section-h first">Places</h3>
    <p class="small muted">Stays within a place's radius carry its name. Name a place from a stay on its day page; edit it here.</p>
    ${places.length ? html`<ul class="list places">${places.map((p) => html`<${PlaceRow} key=${p.id} p=${p} onChange=${onChange} />`)}</ul>`
      : html`<p class="small">No places yet.</p>`}
  </section>`;
}

function Data({ st, tz, onChange }) {
  const today = todayIn(tz);
  const [rb, setRb] = useState({ from: addDays(today, -6), to: today });
  const [del, setDel] = useState({ from: today, to: today });
  const [typed, setTyped] = useState("");
  const [out, setOut] = useState("");
  const [busy, setBusy] = useState(false);
  const run = async (/** @type {() => Promise<string>} */ f) => {
    setBusy(true);
    try { setOut(await f()); onChange(); } catch (x) { msg(x); } finally { setBusy(false); }
  };
  const rebuild = (/** @type {Event} */ e) => {
    e.preventDefault();
    run(async () => {
      const r = await api("POST", "/api/loc/rebuild", rb);
      const s = r.stats || {};
      return `Rebuilt ${r.from} – ${r.to}: ${s.created || 0} new, ${s.updated || 0} changed, ${s.deleted || 0} removed, ${s.protected || 0} kept as you edited them.`;
    });
  };
  const delRange = (/** @type {Event} */ e) => {
    e.preventDefault();
    if (!confirm(`Delete all points, stays and trips from ${del.from} to ${del.to} for good?`)) return;
    run(async () => {
      const r = await api("DELETE", `/api/loc/data?from=${del.from}&to=${del.to}`);
      return `Deleted ${num(r.points)} points and ${num(r.records)} stays and trips.`;
    });
  };
  const phrase = "delete everything";
  const delAll = (/** @type {Event} */ e) => {
    e.preventDefault();
    if (typed.trim().toLowerCase() !== phrase) return;
    run(async () => {
      const r = await api("DELETE", "/api/loc/data?all=1");
      setTyped("");
      return `Deleted ${num(r.points)} points, ${num(r.records)} stays and trips, the places and the import list. Phones stay set up.`;
    });
  };
  const range = (/** @type {any} */ v, /** @type {(v:any)=>void} */ set) => html`
    <label class="rf-field"><span class="rf-label">From</span><input class="rf-input" type="date" value=${v.from} onInput=${(e) => set({ ...v, from: e.currentTarget.value })} /></label>
    <label class="rf-field"><span class="rf-label">To</span><input class="rf-input" type="date" value=${v.to} onInput=${(e) => set({ ...v, to: e.currentTarget.value })} /></label>`;
  return html`<section class="card" id="data">
    <h3 class="section-h first">Data</h3>
    <div class="stats">
      <${Stat} label="Points" value=${num(st.points)} note=${st.first_ts ? `${when(st.first_ts).slice(0, 10)} – ${when(st.last_ts).slice(0, 10)}` : "none yet"} />
      <${Stat} label="Stays" value=${num(st.stays)} />
      <${Stat} label="Trips" value=${num(st.trips)} />
      <${Stat} label="Places" value=${num(st.places)} />
    </div>
    ${out && html`<p class="notice small">${out}</p>`}
    <h4 class="sub-h">Rebuild stays and trips</h4>
    <p class="small muted">Detects stays and trips again from the points, for example after changing the thresholds. Records you edited stay as they are.</p>
    <form class="loc-range" onSubmit=${rebuild}>${range(rb, setRb)}<button type="submit" class="secondary" disabled=${busy}>Rebuild</button></form>
    <h4 class="sub-h">Delete a date range</h4>
    <p class="small muted">Removes the points and every stay and trip of those days, with their history. This cannot be undone.</p>
    <form class="loc-range" onSubmit=${delRange}>${range(del, setDel)}<button type="submit" class="deny" disabled=${busy}>Delete range</button></form>
    <h4 class="sub-h">Delete everything</h4>
    <p class="small muted">All points, stays, trips, places and imports. Type <strong>${phrase}</strong> to confirm.</p>
    <form class="loc-range" onSubmit=${delAll}>
      <label class="rf-field grow"><span class="rf-label">Confirmation</span><input class="rf-input" value=${typed} autocomplete="off" aria-label="Type delete everything"
        onInput=${(e) => setTyped(e.currentTarget.value)} /></label>
      <button type="submit" class="deny" disabled=${busy || typed.trim().toLowerCase() !== phrase}>Delete everything</button></form>
  </section>`;
}

export function LocationView({ app }) {
  const tz = app.me.timezone || "";
  const [st, setSt] = useState(/** @type {any} */ (undefined));
  const [places, setPlaces] = useState(/** @type {any[]} */ ([]));
  const load = useCallback(() => {
    loadLocStatus(true).then((s) => {
      setSt(s);
      if (s) get("/api/loc/places").then((r) => setPlaces(r.places || []), msg);
    }, (e) => { msg(e); setSt(null); });
  }, []);
  useEffect(load, []);
  if (st === undefined) return html`<${Page} app=${app} title="Location"><div class="muted">Loading…</div><//>`;
  if (!st) return html`<${Page} app=${app} title="Location"><p class="notice">The location history is turned off on this hub.</p><//>`;
  return html`<${Page} app=${app} title="Location">
    <h2 class="page-h">Location history</h2>
    <p class="small muted">Your positions stay on this hub. The day pages show them as stays and trips on a map${st.map ? "" : " (the map is turned off on this hub)"}.${" "}
      <a href="/day">Today</a></p>
    <${Devices} devices=${st.devices || []} onChange=${load} />
    <${Imports} onDone=${load} />
    <${Places} places=${places} onChange=${load} />
    <${Data} st=${st} tz=${tz} onChange=${load} />
  <//>`;
}
