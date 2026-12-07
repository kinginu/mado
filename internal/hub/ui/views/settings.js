// /settings: the user's own account, role and this month's budget, and the time zone
// of their records (DESIGN §29.9); the role comes from the IdP group, the budget from an admin.
import { html, useState, useEffect } from "../lib.js";
import { get, api } from "../api.js";
import { browserZone } from "../recutil.js";
import { toast } from "../components/toast.js";
import { Page, Stat } from "./page.js";
import { PushSettings } from "../components/pushsettings.js";
import { fmtMoney, fmtTime, themePref, setThemePref } from "../util.js";
import { t, locale, setLocale, LOCALES } from "../i18n.js";

/** The UI language: stored with the user, mirrored on this device for an offline start. */
function Language({ app }) {
  const [cur, setCur] = useState(locale());
  const pick = async (/** @type {string} */ id) => {
    setCur(id);
    setLocale(id);
    try { await api("PATCH", "/api/me", { locale: id }); app.me.locale = id; } catch (e) { toast(/** @type {any} */ (e).message); }
    toast(t("settings.language_set", { name: (LOCALES.find((l) => l.id === id) || { name: id }).name }), "info");
  };
  return html`<section class="card">
    <h3 class="section-h first">${t("settings.language")}</h3>
    <p class="small muted">${t("settings.language_note")}</p>
    <div class="buttons lang-buttons" role="radiogroup" aria-label=${t("settings.language")}>
      ${LOCALES.map((l) => html`<button type="button" role="radio" aria-checked=${cur === l.id ? "true" : "false"}
        class=${cur === l.id ? "" : "secondary"} onClick=${() => pick(l.id)} lang=${l.id}>${l.name}</button>`)}
    </div>
  </section>`;
}

/** The colour theme (DESIGN §40): stored with the user, mirrored on this device for the first paint. */
function Theme({ app }) {
  const [cur, setCur] = useState(themePref());
  const pick = async (/** @type {string} */ id) => {
    setCur(id);
    setThemePref(id);
    try { await api("PATCH", "/api/me", { theme: id }); app.me.theme = id; } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  return html`<section class="card">
    <h3 class="section-h first">${t("settings.theme")}</h3>
    <p class="small muted">${t("settings.theme_note")}</p>
    <div class="buttons lang-buttons" role="radiogroup" aria-label=${t("settings.theme")}>
      ${[["system", t("settings.theme_system")], ["light", t("settings.theme_light")], ["dark", t("settings.theme_dark")]].map(([id, name]) => html`<button type="button" role="radio" aria-checked=${cur === id ? "true" : "false"}
        class=${cur === id ? "" : "secondary"} onClick=${() => pick(id)}>${name}</button>`)}
    </div>
  </section>`;
}

function Row({ k, children }) {
  return html`<div class="kv"><span class="k">${k}</span><span class="v">${children}</span></div>`;
}

/** The records' zone: the device's in one tap, any IANA name, or the hub default. */
function TimeZone({ me, onChange }) {
  const dev = browserZone();
  const [text, setText] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const zones = (() => { try { return /** @type {any} */ (Intl).supportedValuesOf("timeZone"); } catch (e) { return []; } })();
  const set = async (/** @type {string} */ tz) => {
    setBusy(true);
    try {
      onChange(await api("PATCH", "/api/me", { timezone: tz }));
      setErr(""); setText("");
      toast(tz ? `Time zone set to ${tz}` : "Time zone follows the hub default", "info");
    } catch (e) { setErr(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  return html`<section class="card">
    <h3 class="section-h first">Time zone</h3>
    <p class="small muted">Days of your records and the date the assistant is told use this zone.</p>
    <${Row} k="in use"><strong>${me.timezone}</strong>${me.timezone === me.timezone_default && html`<span class="muted small"> (the hub default)</span>`}<//>
    <${Row} k="this device">${dev || html`<span class="muted">unknown</span>`}<//>
    ${err && html`<div class="notice bad">${err}</div>`}
    <div class="buttons tz-buttons">
      ${dev && dev !== me.timezone && html`<button type="button" disabled=${busy} onClick=${() => set(dev)}>Use ${dev}</button>`}
      <form class="tz-form" onSubmit=${(e) => { e.preventDefault(); if (text.trim()) set(text.trim()); }}>
        <input list="tz-list" placeholder="Asia/Tokyo" aria-label="Time zone" value=${text} onInput=${(e) => setText(e.currentTarget.value)} />
        <datalist id="tz-list">${zones.map((z) => html`<option key=${z} value=${z} />`)}</datalist>
        <button type="submit" class="secondary" disabled=${busy || !text.trim()}>Set</button>
      </form>
      ${me.timezone !== me.timezone_default && html`<button type="button" class="link" disabled=${busy}
        onClick=${() => set("")}>Use the hub default (${me.timezone_default})</button>`}
    </div>
  </section>`;
}

const msTime = (/** @type {number} */ ms) => (ms ? fmtTime(new Date(ms).toISOString()) : "never");

/** Chat digests (DESIGN §29.10): GET /api/records/digest-status for the caller. */
function DigestStatus() {
  const [st, setSt] = useState(/** @type {any} */ (null));
  useEffect(() => { get("/api/records/digest-status").then(setSt, () => setSt(null)); }, []);
  if (!st) return null;
  return html`<section class="card">
    <h3 class="section-h first">Chat digests</h3>
    ${!st.enabled ? html`<p class="small muted">Off on this hub: <code>[records.digest] model</code> in hub.toml turns them on.</p>`
      : html`<p class="small muted">Each chat leaves a summary record per day of activity once it has been quiet for a while.</p>
        <${Row} k="model">${st.model}<//>
        <${Row} k="pending">${st.pending === 1 ? "1 session" : `${st.pending} sessions`}${st.running ? html`<span class="muted small"> · one is running now</span>` : ""}<//>
        <${Row} k="last run">${msTime(st.last_run)}<//>
        <${Row} k="last success">${msTime(st.last_ok)}<//>
        ${st.last_error && html`<${Row} k="last error"><span class="err-text">${st.last_error}</span>
          ${st.last_error_session && html` <a class="small" href=${"/s/" + st.last_error_session}>session</a>`}<//>`}`}
  </section>`;
}

export function SettingsView({ app }) {
  const [me, setMe] = useState(app.me);
  useEffect(() => { get("/api/me").then(setMe, (e) => toast(e.message)); }, []);
  const b = me.budget || {};
  const money = (/** @type {number} */ x) => fmtMoney(x, me.currency);
  const left = b.budget === null || b.budget === undefined ? null : Math.max(0, b.budget - b.month_cost);
  return html`<${Page} app=${app} title=${t("nav.settings")}>
    <${Language} app=${app} />
    <${Theme} app=${app} />
    <section class="card">
      <h3 class="section-h first">Account</h3>
      <${Row} k="name">${me.name || html`<span class="muted">not set</span>`}<//>
      <${Row} k="email">${me.email}<//>
      <${Row} k="role">${me.is_admin ? html`<span class="pill accent">admin</span>` : html`<span class="pill">user</span>`}
        <span class="muted small"> from the sign-in provider's group, updated at each login</span><//>
      <${Row} k="account id"><code>${me.sub}</code><//>
    </section>
    <${PushSettings} />
    ${me.records && html`<${TimeZone} me=${me} onChange=${(r) => { Object.assign(app.me, r); setMe({ ...me, ...r }); }} />`}
    ${me.records && html`<${DigestStatus} />`}
    ${me.records && html`<section class="card"><h3 class="section-h first">Location history</h3>
      <p class="small muted">Phones that send their position, Google Timeline imports, places and deleting the data.</p>
      <a class="button secondary" href="/location">Location settings</a></section>`}
    <h3 class="section-h">This month</h3>
    <div class="stats">
      <${Stat} label="Spent" value=${money(b.month_cost)} tone=${b.over_budget ? "bad" : ""}
        note=${b.over_budget ? "budget used up" : "UTC calendar month"} />
      <${Stat} label="Budget" value=${b.budget === null || b.budget === undefined ? "no limit" : money(b.budget)}
        note=${b.own_budget === null || b.own_budget === undefined ? "the hub's default" : "set for you by an admin"} />
      ${left !== null && html`<${Stat} label="Left" value=${money(left)} />`}
    </div>
    ${b.over_budget && html`<p class="notice bad">New chat messages and router code sessions are refused until the month
      ends. Subscription sessions still work. Ask an admin to raise the budget.</p>`}
    <p class="muted small">Costs are in ${me.currency}. Details by model are on the <a href="/usage">usage page</a>.</p>
  <//>`;
}
