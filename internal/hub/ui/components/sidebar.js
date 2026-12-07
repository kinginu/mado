// Left sidebar (DESIGN §17.5): new chat / new code session, the inbox, search, recents
// with kind icon (chat, code, concierge, digest) and live state dot, admin links, user
// menu with logout. Digest sessions (DESIGN §23.5) are hidden unless the filter is on.
import { html, useState } from "../lib.js";
import { getCSRF } from "../api.js";
import { IconChat, IconCode, IconDigest, IconInbox, IconPlan, IconPlus, IconSearch } from "./icons.js";
import { IconDay, IconCheck } from "./icons.js";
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
 * Recents grouped by primary project (DESIGN §37.5), groups in the order of their newest
 * session, "Other" last; null when no session has a project.
 */
export function groupRecents(/** @type {any[]} */ list) {
  if (!list.some((s) => s.project)) return null;
  /** @type {Map<string, {id: string, title: string, sessions: any[]}>} */
  const by = new Map();
  for (const s of list) {
    const k = s.project || "";
    let g = by.get(k);
    if (!g) { g = { id: k, title: s.project_title || s.project || "", sessions: [] }; by.set(k, g); }
    g.sessions.push(s);
  }
  const other = by.get("");
  by.delete("");
  return [...by.values(), ...(other ? [other] : [])];
}

export function Sidebar({ me, sessions, current, path, approvals = 0, onNewInProject = null }) {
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
      title=${s.origin === "external" ? `${s.title} (terminal, ${s.machine})` : s.title}>
      ${s.concierge ? html`<span class="kind-plan" title="concierge"><${IconPlan} /></span>` : s.kind === "digest" ? html`<span title="inbox digest"><${IconDigest} /></span>` : s.kind === "chat" || s.kind === "claude_chat" ? html`<${IconChat} />` : html`<${IconCode} />`}
      <span class="r-title">${s.title || t("nav.untitled")}</span>
      ${s.scope && s.scope.mode === "unrecorded" && html`<span class="r-unrec" title=${t("nav.off_record_title")}>${t("nav.off_record")}</span>`}
      ${s.origin === "external" ? html`<${OriginMark} s=${s} /><span class="r-machine muted">${s.machine}</span>` : html`<${StateDot} s=${s} />`}
    </a>`;
  const kbOwn = path === "/kb/reading" || path === "/kb/access"; // their own entries, not Pages'
  const link = (href, label, title = "") => html`<a class=${cx("nav", (path === href || (path.startsWith(href + "/") && !(href === "/kb" && kbOwn))) && "active")}
    href=${href} title=${title || undefined}>${label}</a>`;
  return html`<aside class="sidebar" aria-label="sessions">
    <div class="side-head"><a class="brand" href="/">mado</a></div>
    <div class="side-new">
      ${me.chat_enabled && html`<a class="new-btn" href="/new?kind=chat"><${IconPlus} /> ${t("nav.new_chat")}</a>`}
      <a class=${cx("new-btn", me.chat_enabled && "secondary")} href="/new?kind=code"><${IconCode} /> ${t("nav.new_code")}</a>
      ${me.inbox && html`<a class=${cx("new-btn", "secondary", path === "/inbox" && "active")} href="/inbox"><${IconInbox} /> ${t("nav.inbox")}</a>`}
      ${me.records && html`<a class=${cx("new-btn", "secondary", path.startsWith("/day") && "active")} href="/day"><${IconDay} /> ${t("nav.today")}</a>`}
      ${approvals > 0 && html`<a class=${cx("new-btn", "secondary", "approvals-btn", path === "/approvals" && "active")} href="/approvals">
        <${IconCheck} /> ${t("nav.approvals")} <span class="count-badge" aria-label=${t("nav.approvals_waiting", { n: approvals })}>${approvals}</span></a>`}
    </div>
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
        const groups = groupRecents(shown);
        if (!groups) return shown.map(row);
        return groups.map((g) => {
          const shut = collapsed.has(g.id || "-") && !g.sessions.some((s) => s.id === current);
          const here = path === "/kb/pages/" + encodeURIComponent(g.id);
          return html`<div key=${"g:" + g.id} class=${cx("r-group", here && "here")}>
            <div class="r-ghead">
              <button type="button" class="r-caret" aria-expanded=${shut ? "false" : "true"} title=${shut ? t("nav.expand") : t("nav.collapse")}
                onClick=${() => toggleGroup(g.id || "-")}>${shut ? "▸" : "▾"}</button>
              ${g.id ? html`<a class="r-gtitle" href=${"/kb/pages/" + encodeURIComponent(g.id)}>${g.title}</a>`
                : html`<span class="r-gtitle muted">${t("nav.other")}</span>`}
              ${g.id && onNewInProject && html`<button type="button" class="icon-btn r-plus" title=${t("nav.new_in_project", { name: g.title })}
                aria-label=${t("nav.new_in_project", { name: g.title })} onClick=${() => onNewInProject(g.id)}><${IconPlus} /></button>`}
            </div>
            ${!shut && g.sessions.map(row)}</div>`;
        });
      })()}
    </nav>
    <div class="side-links">
      ${link("/", t("nav.home"))}
      ${link("/approvals", t("nav.approvals"))}
      ${link("/sessions", t("nav.all_sessions"))}
      ${me.records && link("/records", t("nav.records"))}
      ${me.kb && link("/kb", t("nav.pages"), t("nav.pages_title"))}
      ${me.kb && link("/kb/reading", t("nav.reading"), t("nav.reading_title"))}
      ${me.kb && link("/kb/access", t("nav.model_access"), t("nav.model_access_title"))}
      ${link("/usage", t("nav.usage"))}
      ${me.is_admin && html`${link("/admin/users", t("nav.users"))}
        ${link("/profiles", t("nav.profiles"))}
        ${link("/history", t("nav.history"))}
        ${link("/admin/machines", t("nav.machines"))}`}
      ${link("/audit", t("nav.audit"))}
    </div>
    <div class="user">
      <button type="button" class="user-btn" aria-expanded=${menu} onClick=${() => setMenu(!menu)}>
        <span class="avatar">${(me.name || me.email || "?").slice(0, 1).toUpperCase()}</span>
        <span class="u-name">${me.name || me.email}</span>
        ${me.is_admin && html`<span class="badge">admin</span>`}
      </button>
      ${menu && html`<div class="user-menu">
        <div class="muted u-email">${me.email}</div>
        ${link("/settings", t("nav.settings"))}
        <form method="post" action="/logout">
          <input type="hidden" name="csrf" value=${getCSRF()} />
          <button type="submit" class="link">${t("nav.logout")}</button>
        </form>
      </div>`}
    </div>
  </aside>`;
}
