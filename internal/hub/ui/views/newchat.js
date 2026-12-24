// The new-chat form (DESIGN §35): the backend (Claude Code, the default when a chat
// worker is online, or the hub's lightweight runner), for Claude Code the profile and
// main model, for the lightweight runner the model and a system prompt, the knowledge
// scope, and an optional first message.
import { html, useState, useEffect, useRef } from "../lib.js";
import { api, get } from "../api.js";
import { toast } from "../components/toast.js";
import { ScopeFields } from "../components/scope.js";
import { submitOnSendKey } from "../util.js";
import { FolderField } from "../components/folderselect.js";
import { browserSettings, validPattern } from "../browser/api.js";

export function ChatForm({ app, home = "", setHome = (/** @type {string} */ v) => {} }) {
  const [cc, setCC] = useState(/** @type {any} */ (app.me.claude_chat || {}));
  const [backend, setBackend] = useState(cc.default_backend || "light");
  const [models, setModels] = useState(/** @type {any[]|null} */ (null));
  const [model, setModel] = useState("");
  const [profiles, setProfiles] = useState(/** @type {any[]} */ ([]));
  const [profile, setProfile] = useState(cc.default_profile || "subscription");
  const [main, setMain] = useState("");
  const [system, setSystem] = useState("");
  const [scope, setScope] = useState({ mode: "normal" });
  const [first, setFirst] = useState("");
  const [browser, setBrowser] = useState({ ready: false, on: false, allow: "" }); // DESIGN §36.13
  const [busy, setBusy] = useState(false);
  const backendTouched = useRef(false);
  useEffect(() => {
    get("/api/chat/models").then((r) => {
      setModels(r.models || []);
      const d = (r.models || []).find((m) => m.default) || (r.models || [])[0];
      if (d) setModel(d.name);
    }, (e) => toast(e.message));
    get("/api/profiles").then((r) => {
      const ps = r.profiles || [];
      setProfiles(ps);
      if (ps.length && !ps.some((p) => p.name === profile)) setProfile(ps[0].name);
    }, (e) => toast(e.message));
    browserSettings().then((r) => setBrowser((b) => ({ ...b, ready: !!(r.enabled && r.ready), on: !!(r.settings && r.settings.new_chats_on) })), () => {});
  }, []);
  // A form opened while workers reconnect must not keep a stale "no chat worker": recheck
  // while Claude Code is unavailable, and whenever the page becomes visible again.
  const stale = !cc.available || (!cc.subscription && profile === "subscription");
  useEffect(() => {
    const check = () => get("/api/me").then((m) => {
      const n = m.claude_chat || {};
      setCC((o) => (JSON.stringify(o) === JSON.stringify(n) ? o : n));
      if (n.available && !cc.available && !backendTouched.current) setBackend(n.default_backend || "claude");
    }, () => {});
    const vis = () => { if (document.visibilityState === "visible") check(); };
    document.addEventListener("visibilitychange", vis);
    const t = stale ? setInterval(check, 5000) : 0;
    return () => { document.removeEventListener("visibilitychange", vis); if (t) clearInterval(t); };
  }, [stale]);
  const p = profiles.find((x) => x.name === profile);
  const claude = backend === "claude";
  const submit = async (e) => {
    e.preventDefault();
    const allow = browser.allow.split(/[\s,]+/).map((x) => x.trim().toLowerCase()).filter(Boolean);
    if (browser.ready && browser.on && allow.some((x) => !validPattern(x))) { toast("Browser sites: domains like example.com or *.example.com"); return; }
    setBusy(true);
    try {
      /** @type {any} */
      const body = claude ? { kind: "chat", backend: "claude", profile, main_model: main, scope, home }
        : { kind: "chat", backend: "light", model, system, scope, home };
      if (browser.ready && browser.on && browserScope) body.browser = { on: true, allow };
      const r = await api("POST", "/api/sessions", body);
      if (first.trim()) {
        try { await api("POST", `/api/sessions/${r.id}/send`, { text: first }); } catch (err) { toast(err.message); }
      }
      app.refreshSessions();
      app.navigate("/s/" + r.id);
    } catch (err) {
      toast(err.message);
      setBusy(false);
    }
  };
  if (!models) return html`<div class="muted">Loading…</div>`;
  const m = models.find((x) => x.name === model);
  const subscriptionOff = claude && p && p.kind === "subscription" && !cc.subscription;
  const browserScope = scope.mode !== "none" && scope.mode !== "unrecorded"; // the browser counts as knowledge (§36.7)
  return html`<form class="stack" onSubmit=${submit} autocomplete="off">
    <div class="backend-choice" role="radiogroup" aria-label="Backend">
      <label class=${"backend-opt" + (claude ? " on" : "")}>
        <input type="radio" name="backend" value="claude" checked=${claude} disabled=${!cc.available} onChange=${() => { backendTouched.current = true; setBackend("claude"); }} />
        <span><strong>Claude Code</strong> <span class="muted">reads and writes your records through mado's tools; a subscription or a router profile</span></span></label>
      <label class=${"backend-opt" + (!claude ? " on" : "")}>
        <input type="radio" name="backend" value="light" checked=${!claude} disabled=${!models.length} onChange=${() => { backendTouched.current = true; setBackend("light"); }} />
        <span><strong>Light</strong> <span class="muted">the hub's own chat with a chat model; starts at once, takes a system prompt</span></span></label>
    </div>
    ${!cc.available && cc.reason && html`<p class="muted hint">${cc.reason}</p>`}
    ${claude ? html`
      <label>Profile
        <select value=${profile} onChange=${(e) => { setProfile(e.currentTarget.value); setMain(""); }}>
          ${profiles.map((x) => html`<option key=${x.name} value=${x.name}>${x.name}${x.kind === "router" ? " (router)" : ""}</option>`)}
        </select>
      </label>
      ${subscriptionOff && html`<p class="hint warn-text">No chat worker has a subscription login in its chat config dir; choose a router profile or log in on the worker.</p>`}
      <label>Main model
        <select value=${main} onChange=${(e) => setMain(e.currentTarget.value)}>
          <option value="">profile main (default)</option>
          ${p && p.choices.map((c) => html`<option key=${c} value=${c}>${c}${c === p.main ? " (main)" : ""}</option>`)}
        </select>
      </label>
      <p class="muted hint">Claude Code runs on a worker without files, shell or local tools; it uses mado's tools only.</p>`
    : html`
      ${!models.length ? html`<p class="muted">No chat models are configured on this hub.</p>` : html`<label>Model
        <select value=${model} onChange=${(e) => setModel(e.currentTarget.value)}>
          ${models.map((x) => html`<option key=${x.name} value=${x.name}>${x.label || x.name}${x.default ? " (default)" : ""}</option>`)}
        </select>
      </label>`}
      ${m && html`<p class="muted hint">${Math.round(m.context_window / 1000)}k context · ${m.vision ? "sees images" : "text only"}${m.documents ? " · native PDFs" : ""}</p>`}
      <label>System prompt (optional)
        <textarea rows="3" maxlength="4000" value=${system} onInput=${(e) => setSystem(e.currentTarget.value)}
          placeholder="e.g. Answer briefly."></textarea>
      </label>`}
    <${ScopeFields} scope=${scope} onChange=${setScope} records=${app.me.records} />
    <${FolderField} app=${app} value=${home} onChange=${setHome} />
    ${browser.ready && html`<div class="nc-browser">
      <label class="switch"><input type="checkbox" checked=${browser.on && browserScope} disabled=${!browserScope}
        onChange=${(e) => setBrowser({ ...browser, on: e.currentTarget.checked })} />
        <span>Browser: the assistant may use a web browser you watch and can take over</span></label>
      ${!browserScope ? html`<p class="muted hint">Not with this knowledge scope: the browser reaches your logged-in sites.</p>`
        : browser.on && html`<label class="nc-browser-allow">Only these sites (optional)
          <input type="text" value=${browser.allow} placeholder="example.com, *.example.org" autocapitalize="off" spellcheck="false"
            onInput=${(e) => setBrowser({ ...browser, allow: e.currentTarget.value })} /></label>`}
    </div>`}
    <label>First message (optional)
      <textarea rows="3" value=${first} onInput=${(e) => setFirst(e.currentTarget.value)} onKeyDown=${submitOnSendKey} enterkeyhint="enter"></textarea>
    </label>
    <div><button type="submit" disabled=${busy || (claude ? !cc.available || subscriptionOff : !model)}>Start chat</button></div>
  </form>`;
}
