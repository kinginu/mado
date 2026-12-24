// /browser (DESIGN §36.13, §36.23): the user's browser instance (status, stop, clear the
// profile), the domain lists, recent destinations from the proxy, downloads, the
// limits and where things are kept. Every value from the worker is rendered as text.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import { fmtBytes } from "../util.js";
import * as B from "../browser/api.js";

const stateText = { running: "running", starting: "starting", stopping: "stopping", stopped: "stopped", error: "error" };
const outcomeText = { ok: "allowed", allowed: "allowed" };

function when(/** @type {any} */ t) {
  const d = typeof t === "number" ? new Date(t) : new Date(String(t));
  return isNaN(d.getTime()) ? "" : d.toLocaleString();
}

/** A list entry as a pattern string (the API may send strings or rows). */
const patternOf = (/** @type {any} */ p) => (typeof p === "string" ? p : p && p.pattern) || "";

export function BrowserSettingsView({ app }) {
  const [b, setB] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  const [dest, setDest] = useState(/** @type {any[]|null} */ (null));
  const [dl, setDl] = useState(/** @type {any[]|null} */ (null));
  const [busy, setBusy] = useState("");
  const load = useCallback(() => {
    B.browserSettings().then((r) => { setB(r); setErr(""); }, (e) => setErr(e.status === 501 ? "This hub does not run the browser yet." : e.message));
    B.destinations().then((r) => setDest(r.destinations || []), () => setDest([]));
    B.downloads().then((r) => setDl(r.downloads || []), () => setDl([]));
  }, []);
  useEffect(load, []);
  const run = async (/** @type {string} */ what, /** @type {() => Promise<any>} */ f, /** @type {string} */ ok) => {
    setBusy(what);
    try { await f(); if (ok) toast(ok, "info"); load(); return true; } catch (e) { toast(/** @type {any} */ (e).message); return false; } finally { setBusy(""); }
  };
  const s = (b && b.settings) || {};
  return html`<${Page} app=${app} title="Browser">
    <p class="muted small">The browser the assistant uses for you in chats with the browser on. You watch it live in the chat and can take over at any time.</p>
    ${err && html`<p class="notice">${err}</p>`}
    ${b && html`<section class="bs-section" aria-labelledby="bs-inst">
      <h2 id="bs-inst">Instance</h2>
      <dl class="bs-kv">
        <dt>available</dt><dd>${!b.enabled ? "off on this hub" : b.ready ? "yes" : "no browser machine is online for you"}</dd>
        ${b.machine && html`<dt>machine</dt><dd>${b.machine}</dd>`}
        <dt>state</dt><dd>${stateText[b.state] || b.state || "stopped"}</dd>
        ${b.error && html`<dt>problem</dt><dd class="err-text">${b.error}</dd>`}
        ${b.image && html`<dt>image</dt><dd><code>${b.image}</code></dd>`}
        ${b.session && html`<dt>in use by</dt><dd><a href=${"/s/" + b.session.session_id}>a chat</a>${b.session.host ? html` · ${b.session.host}` : ""}</dd>`}
      </dl>
      <div class="bs-status">
        <button type="button" class="secondary" disabled=${busy === "stop" || !(b.state === "running" || b.state === "starting")}
          onClick=${() => run("stop", B.stopInstance, "Browser stopped")}>Stop the browser</button>
        <span class="small muted">It also stops by itself when nobody used it for a while; the next use starts it again with your logins.</span>
      </div>
    </section>`}
    ${b && html`<section class="bs-section" aria-labelledby="bs-new">
      <h2 id="bs-new">Chats</h2>
      <label class="switch"><input type="checkbox" checked=${!!s.new_chats_on} disabled=${busy === "settings"}
        onChange=${(e) => run("settings", () => B.putSettings({ ...s, new_chats_on: e.currentTarget.checked }), "")} />
        <span>Turn the browser on in new chats</span></label>
      <label class="small bs-inline">Live view quality
        <select value=${String(s.quality || 0)} disabled=${busy === "settings"}
          onChange=${(e) => run("settings", () => B.putSettings({ ...s, quality: Number(e.currentTarget.value) }), "")}>
          <option value="0">the hub's default</option>
          ${[30, 45, 60, 75, 90].map((q) => html`<option key=${q} value=${String(q)}>${q}</option>`)}
        </select></label>
    </section>`}
    ${b && html`<section class="bs-section" aria-labelledby="bs-nav">
      <h2 id="bs-nav">New sites</h2>
      <label class="switch"><input type="checkbox" checked=${!s.any_site} disabled=${busy === "settings"}
        onChange=${(e) => run("settings", () => B.putSettings({ ...s, any_site: !e.currentTarget.checked }), "")} />
        <span>Ask me before the assistant opens a site I have not named in the chat</span></label>
      <p class="small muted">A site you name in your message, open yourself while you have control, or allow on a card is allowed for that chat. Sites below are allowed in every chat.</p>
      <ul class="bs-trusted">${(s.trusted_sites || []).map((site) => html`<li key=${site}><code>${site}</code>
        <button type="button" class="secondary small" disabled=${busy === "settings"}
          onClick=${() => run("settings", () => B.putSettings({ ...s, trusted_sites: (s.trusted_sites || []).filter((x) => x !== site) }), "")}>Remove</button></li>`)}</ul>
      <div class="bs-suggest small">${["google.com", "duckduckgo.com", "bing.com", "wikipedia.org"].filter((x) => !(s.trusted_sites || []).includes(x)).map((site) =>
        html`<button key=${site} type="button" class="secondary small" disabled=${busy === "settings"}
          onClick=${() => run("settings", () => B.putSettings({ ...s, trusted_sites: [...(s.trusted_sites || []), site] }), "")}>+ ${site}</button>`)}</div>
    </section>`}
    ${b && html`<section class="bs-section" aria-labelledby="bs-sites">
      <h2 id="bs-sites">Sites</h2>
      <p class="small muted">A pattern like <code>example.com</code> covers the site and its subdomains; <code>*.example.com</code> only the subdomains. Blocked sites are never opened; when the allowed list is not empty, only those are.</p>
      <div class="bs-lists">
        <${DomainList} title="Allowed" list="allow" items=${(b.allow || []).map(patternOf)} busy=${busy} run=${run} />
        <${DomainList} title="Blocked" list="deny" items=${(b.deny || []).map(patternOf)} busy=${busy} run=${run} />
      </div>
    </section>`}
    <section class="bs-section" aria-labelledby="bs-dest">
      <h2 id="bs-dest">Recent destinations</h2>
      <p class="small muted">Every host the browser connected to, from the browser machine's proxy log (hosts only, never addresses within a site).</p>
      ${dest === null ? html`<p class="muted small">Loading…</p>` : dest.length === 0 ? html`<p class="muted small">None.</p>` : html`<div class="table-wrap"><table class="bs-table">
        <thead><tr><th>time</th><th>host</th><th>verdict</th><th>bytes</th></tr></thead>
        <tbody>${dest.slice(0, 200).map((d, i) => html`<tr key=${i}>
          <td class="small">${when(d.time)}</td><td>${d.host}${d.port && d.port !== 443 ? ":" + d.port : ""}</td>
          <td class=${d.outcome === "ok" || d.outcome === "allowed" ? "" : "bs-err"}>${outcomeText[d.outcome] || String(d.outcome || "").replace(/_/g, " ")}</td>
          <td class="num small">${d.bytes ? fmtBytes(d.bytes) : ""}</td></tr>`)}</tbody></table></div>`}
      <button type="button" class="secondary small" onClick=${load}>Refresh</button>
    </section>
    <section class="bs-section" aria-labelledby="bs-dl">
      <h2 id="bs-dl">Downloads</h2>
      <p class="small muted">Files a page downloaded wait on the browser machine and are never opened there. Attach one to its chat to read it.</p>
      ${dl === null ? html`<p class="muted small">Loading…</p>` : dl.length === 0 ? html`<p class="muted small">None.</p>` : html`<div class="table-wrap"><table class="bs-table">
        <thead><tr><th>name</th><th>size</th><th>from</th><th>state</th><th></th></tr></thead>
        <tbody>${dl.map((d) => html`<tr key=${d.id}>
          <td>${d.name}</td><td class="num small">${d.size ? fmtBytes(d.size) : ""}</td><td class="small">${d.host}</td>
          <td class="small">${d.state}</td>
          <td>${d.file_id ? html`<a class="small" href=${"/s/" + d.session_id}>in the chat</a>`
            : d.state === "done" && d.session_id && html`<button type="button" class="secondary small" disabled=${busy === d.id}
              onClick=${() => run(d.id, () => B.attachDownload(d.id, d.session_id), "Attached to its chat")}>Attach to its chat</button>`}</td>
        </tr>`)}</tbody></table></div>`}
    </section>
    ${b && b.limits && html`<section class="bs-section" aria-labelledby="bs-lim">
      <h2 id="bs-lim">Limits</h2>
      <dl class="bs-kv">
        ${Object.entries(b.limits).map(([k, v]) => html`<dt key=${"k" + k}>${k.replace(/_/g, " ")}</dt><dd key=${"v" + k}>${String(v)}</dd>`)}
      </dl>
      <p class="small muted">Set by the hub's administrator.</p>
    </section>`}
    <section class="bs-section" aria-labelledby="bs-priv">
      <h2 id="bs-priv">Where things are kept</h2>
      <ul class="small">
        <li>Your logins, cookies and the browser's history: in the browser profile on the browser machine${b && b.machine ? " (" + b.machine + ")" : ""}, never on the hub.</li>
        <li>Passwords: in your password manager; the browser machine types them, the AI never sees them.</li>
        <li>On the hub: what the AI did (the activity log), the hosts it connected to, downloads you attached, and the pictures on approval cards.</li>
      </ul>
    </section>
    ${b && html`<${ClearProfile} busy=${busy} run=${run} />`}
  <//>`;
}

function DomainList({ title, list, items, busy, run }) {
  const [text, setText] = useState("");
  const [bad, setBad] = useState("");
  const add = (/** @type {Event} */ e) => {
    e.preventDefault();
    const p = text.trim().toLowerCase();
    if (!B.validPattern(p)) { setBad("A domain like example.com or *.example.com"); return; }
    if (items.includes(p)) { setBad("Already in the list"); return; }
    setBad("");
    run("dom-" + list, () => B.addDomain(list, p), "").then((ok) => ok && setText(""));
  };
  return html`<div>
    <h3 class="small">${title}</h3>
    ${items.length === 0 ? html`<p class="small muted">${list === "allow" ? "Empty: every site that is not blocked." : "Empty."}</p>`
      : html`<ul class="bp-domains">${items.map((p) => html`<li key=${p}><code>${p}</code>
        <button type="button" class="link small" disabled=${busy === "rm-" + p} aria-label=${"Remove " + p}
          onClick=${() => run("rm-" + p, () => B.removeDomain(list, p), "")}>remove</button></li>`)}</ul>`}
    <form class="bp-text-row" onSubmit=${add}>
      <input type="text" value=${text} placeholder="example.com" aria-label=${title + ": add a domain"} autocapitalize="off" spellcheck="false"
        onInput=${(e) => { setText(e.currentTarget.value); setBad(""); }} />
      <button type="submit" class="secondary" disabled=${!text.trim() || busy === "dom-" + list}>Add</button>
    </form>
    ${bad && html`<div class="bs-err" role="alert">${bad}</div>`}
  </div>`;
}

function ClearProfile({ busy, run }) {
  const [open, setOpen] = useState(false);
  const [word, setWord] = useState("");
  return html`<section class="bs-section bs-danger" aria-labelledby="bs-clear">
    <h2 id="bs-clear">Clear the profile</h2>
    <p class="small">Stops the browser and deletes its profile on the browser machine: every login, cookie and the history. Sites will ask you to sign in again. This cannot be undone.</p>
    ${!open ? html`<button type="button" class="deny" onClick=${() => setOpen(true)}>Clear the profile…</button>`
      : html`<form class="bs-confirm" onSubmit=${(e) => {
          e.preventDefault();
          if (word !== "clear") return;
          run("clear", B.clearProfile, "Profile cleared").then((ok) => { if (ok) { setOpen(false); setWord(""); } });
        }}>
        <label class="small">Type <code>clear</code> to confirm
          <input type="text" value=${word} autocapitalize="off" autocomplete="off" spellcheck="false" onInput=${(e) => setWord(e.currentTarget.value)} /></label>
        <button type="submit" class="deny" disabled=${word !== "clear" || busy === "clear"}>Delete logins and history</button>
        <button type="button" class="secondary" onClick=${() => { setOpen(false); setWord(""); }}>Cancel</button>
      </form>`}
  </section>`;
}
