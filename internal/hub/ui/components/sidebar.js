// Left sidebar (DESIGN §17.5, §41.1): new chat / new code session, Today, then Home, Pages and
// Approvals (count badge), search, recents grouped by home folder with kind icon and live state
// dot, and a user menu with the settings and admin pages. Content lives in the tree, not here.
// Digest sessions (DESIGN §23.5) are hidden unless the filter is on; done sessions (§41.7)
// sit in one section at the bottom, closed unless opened.
import { html, useState } from "../lib.js";
import { getCSRF } from "../api.js";
import { IconChat, IconCode, IconDigest, IconInbox, IconPlan, IconPlus, IconSearch } from "./icons.js";
import { IconDay } from "./icons.js";
import { baseState, cx } from "../util.js";
import { OriginMark } from "./sessionrecord.js";
import { t } from "../i18n.js";

function StateDot({ s }) {
  const st = baseState(s.state);
  const cls = st === "waiting_approval" ? "wait" : s.running || st === "running" || st === "starting" ? "live" : st === "exited" || st === "detached" ? "off" : "";
  if (!cls) return null;
  return html`<span class=${"dot " + cls} title=${s.state}></span>`;
}

// Sessions recorded from terminals (DESIGN §34.11) are shown unless the filter is off.
function readExternalPref() {
  try { return localStorage.getItem("mado.external") !== "hidden"; } catch (e) { return true; }
}

function readDigestPref() {
  try { return localStorage.getItem("mado.digests") === "shown"; } catch (e) { return false; }
}

function readCollapsed() {
  try { return new Set(JSON.parse(localStorage.getItem("mado.side.collapsed") || "[]")); } catch (e) { return new Set(); }
}

/**
 * Recents grouped by home folder (DESIGN §41.2): projects first, then other folders, each in
 * the order of its newest session, "Unfiled" last; null when no session has a home.
 */
export function groupRecents(/** @type {any[]} */ list) {
  if (!list.some((s) => s.home)) return null;
  /** @type {Map<string, {id: string, project: string, title: string, sessions: any[]}>} */
  const by = new Map();
  for (const s of list) {
    const k = s.home || "";
    let g = by.get(k);
    if (!g) { g = { id: k, project: s.project || "", title: s.project ? s.project_title || s.project : k.split("/").pop() || "", sessions: [] }; by.set(k, g); }
    g.sessions.push(s);
  }
  const other = by.get("");
  by.delete("");
  const gs = [...by.values()];
  return [...gs.filter((g) => g.project), ...gs.filter((g) => !g.project), ...(other ? [other] : [])];
}

// The done section's key in the collapsed set; unlike a folder, present means open.
const DONE_OPEN = ":done:open";

export function Sidebar({ me, sessions, current, path, approvals = 0, onNewInProject = null, onNewInFolder = null }) {
  const [q, setQ] = useState("");
  const [menu, setMenu] = useState(false);
  const [digests, setDigests] = useState(readDigestPref);
  const [external, setExternal] = useState(readExternalPref);
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const toggleGroup = (/** @type {string} */ k) => setCollapsed((c) => {
    const n = new Set(c);
    if (n.has(k)) n.delete(k); else n.add(k);
    try { localStorage.setItem("mado.side.collapsed", JSON.stringify([...n])); } catch (e) { /* private mode */ }
    return n;
  });
  const needle = q.trim().toLowerCase();
  const hasDigests = sessions.some((s) => s.kind === "digest");
  const hasExternal = sessions.some((s) => s.origin === "external");
  const visible = sessions.filter((s) => s.id === current ||
    ((digests || s.kind !== "digest") && (external || s.origin !== "external")));
  const toggleExternal = (/** @type {boolean} */ v) => {
    setExternal(v);
    try { localStorage.setItem("mado.external", v ? "shown" : "hidden"); } catch (e) { /* private mode */ }
  };
  const shown = needle ? visible.filter((s) => (s.title || "").toLowerCase().includes(needle) ||
    (s.origin === "external" && (s.machine || "").toLowerCase().includes(needle))) : visible;
  const toggleDigests = (/** @type {boolean} */ v) => {
    setDigests(v);
    try { localStorage.setItem("mado.digests", v ? "shown" : "hidden"); } catch (e) { /* private mode */ }
  };
  const row = (/** @type {any} */ s) => html`<a key=${s.id} href=${"/s/" + s.id} class=${cx("recent", s.id === current && "active")}
      title=${(s.origin === "external" ? `${s.title} (terminal, ${s.machine})` : s.title) + (s.item ? ` · #${s.item}` : "")}>
      ${s.concierge ? html`<span class="kind-plan" title="concierge"><${IconPlan} /></span>` : s.kind === "digest" ? html`<span title="inbox digest"><${IconDigest} /></span>` : s.kind === "chat" || s.kind === "claude_chat" ? html`<${IconChat} />` : html`<${IconCode} />`}
      <span class="r-title">${s.title || t("nav.untitled")}</span>
      ${s.scope && s.scope.mode === "unrecorded" && html`<span class="r-unrec" title=${t("nav.off_record_title")}>${t("nav.off_record")}</span>`}
      ${s.origin === "external" ? html`<${OriginMark} s=${s} /><span class="r-machine muted">${s.machine}</span>` : html`<${StateDot} s=${s} />`}
    </a>`;
  const kbOwn = path === "/kb/reading" || path === "/kb/access"; // not Pages'
  const link = (href, label, title = "", extra = "") => html`<a class=${cx("nav", extra, (path === href || (path.startsWith(href + "/") && !(href === "/kb" && kbOwn))) && "active")}
    href=${href} title=${title || undefined}>${label}</a>`;
  return html`<aside class="sidebar" aria-label="sessions">
    <div class="side-head"><a class="brand" href="/">mado</a></div>
    <div class="side-new">
      ${me.chat_enabled && html`<a class="new-btn" href="/new?kind=chat"><${IconPlus} /> ${t("nav.new_chat")}</a>`}
      <a class=${cx("new-btn", me.chat_enabled && "secondary")} href="/new?kind=code"><${IconCode} /> ${t("nav.new_code")}</a>
      ${me.inbox && !me.kb && html`<a class=${cx("new-btn", "secondary", path === "/inbox" && "active")} href="/inbox"><${IconInbox} /> ${t("nav.inbox")}</a>`}
      ${me.records && html`<a class=${cx("new-btn", "secondary", path.startsWith("/day") && "active")} href="/day"><${IconDay} /> ${t("nav.today")}</a>`}
    </div>
    <nav class="side-links" aria-label=${t("nav.main")}>
      ${link("/", t("nav.home"))}
      ${me.kb && link("/kb", t("nav.pages"), t("nav.pages_title"))}
      ${link("/approvals", html`${t("nav.approvals")}${approvals > 0 && html`<span class="count-badge"
        aria-label=${t("nav.approvals_waiting", { n: approvals })}>${approvals}</span>`}`, "", approvals > 0 && "pending")}
      ${!me.kb && html`${link("/sessions", t("nav.all_sessions"))}${me.records && link("/records", t("nav.records"))}`}
    </nav>
    <label class="search"><${IconSearch} />
      <input type="search" placeholder=${t("nav.search")} value=${q} onInput=${(e) => setQ(e.currentTarget.value)} aria-label=${t("nav.search_sessions")} />
    </label>
    <div class="side-label side-label-row">${t("nav.recents")}
      ${hasDigests && html`<label class="digest-toggle" title=${t("nav.digests_title")}>
        <input type="checkbox" checked=${digests} onChange=${(e) => toggleDigests(e.currentTarget.checked)} /> ${t("nav.digests")}</label>`}
      ${hasExternal && html`<label class="digest-toggle" title=${t("nav.terminal_title")}>
        <input type="checkbox" checked=${external} onChange=${(e) => toggleExternal(e.currentTarget.checked)} /> ${t("nav.terminal")}</label>`}</div>
    <nav class="recents">
      ${shown.length === 0 && html`<div class="muted empty">${needle ? t("nav.no_match") : t("nav.no_sessions")}</div>`}
      ${(() => {
        const live = shown.filter((s) => !s.done);
        const groups = groupRecents(live);
        if (!groups) return live.map(row);
        return groups.map((g) => {
          const shut = collapsed.has(g.id || "-") && !g.sessions.some((s) => s.id === current);
          const href = g.project ? "/kb/pages/" + encodeURIComponent(g.project) : "/kb?folder=" + encodeURIComponent(g.id) + "&view=sessions";
          const here = path + location.search === href || path === href;
          const plus = g.project ? onNewInProject && (() => onNewInProject(g.project)) : onNewInFolder && (() => onNewInFolder(g.id));
          return html`<div key=${"g:" + g.id} class=${cx("r-group", here && "here")}>
            <div class="r-ghead">
              <button type="button" class="r-caret" aria-expanded=${shut ? "false" : "true"} title=${shut ? t("nav.expand") : t("nav.collapse")}
                onClick=${() => toggleGroup(g.id || "-")}>${shut ? "▸" : "▾"}</button>
              ${g.id ? html`<a class="r-gtitle" href=${href} title=${g.id}>${g.title}</a>`
                : html`<span class="r-gtitle muted">${t("nav.unfiled")}</span>`}
              ${g.id && plus && html`<button type="button" class="icon-btn r-plus" title=${t("nav.new_in_project", { name: g.title })}
                aria-label=${t("nav.new_in_project", { name: g.title })} onClick=${plus}><${IconPlus} /></button>`}
            </div>
            ${!shut && g.sessions.map(row)}</div>`;
        });
      })()}
      ${(() => {
        const done = shown.filter((s) => s.done);
        if (!done.length) return null;
        const shut = !collapsed.has(DONE_OPEN) && !needle && !done.some((s) => s.id === current);
        return html`<div key="g:done" class="r-group r-done">
          <div class="r-ghead">
            <button type="button" class="r-caret" aria-expanded=${shut ? "false" : "true"} title=${shut ? t("nav.expand") : t("nav.collapse")}
              onClick=${() => toggleGroup(DONE_OPEN)}>${shut ? "▸" : "▾"}</button>
            <span class="r-gtitle muted">${t("nav.done")} <span class="r-count">${done.length}</span></span>
          </div>
          ${!shut && done.map(row)}</div>`;
      })()}
    </nav>
    <div class="user">
      <button type="button" class="user-btn" aria-expanded=${menu} onClick=${() => setMenu(!menu)}>
        <span class="avatar">${(me.name || me.email || "?").slice(0, 1).toUpperCase()}</span>
        <span class="u-name">${me.name || me.email}</span>
        ${me.is_admin && html`<span class="badge">admin</span>`}
      </button>
      ${menu && html`<div class="user-menu">
        <div class="muted u-email">${me.email}</div>
        ${link("/settings", t("nav.settings"))}
        ${me.kb && link("/kb/access", t("nav.model_access"), t("nav.model_access_title"))}
        ${link("/usage", t("nav.usage"))}
        ${link("/audit", t("nav.audit"))}
        ${me.is_admin && html`<div class="u-sub muted">${t("nav.admin")}</div>
          ${link("/admin/users", t("nav.users"))}
          ${link("/profiles", t("nav.profiles"))}
          ${link("/history", t("nav.history"))}
          ${link("/admin/machines", t("nav.machines"))}`}
        <form method="post" action="/logout">
          <input type="hidden" name="csrf" value=${getCSRF()} />
          <button type="submit" class="link">${t("nav.logout")}</button>
        </form>
      </div>`}
    </div>
  </aside>`;
}
