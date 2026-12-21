// Left sidebar (DESIGN §17.5, §41.1): new chat / new code session, Today, then Home, Pages and
// Approvals (count badge), search, recents grouped by home folder with kind icon and live state
// dot, and a user menu with the settings and admin pages. Content lives in the tree, not here.
// Digest sessions (DESIGN §23.5) are hidden unless the filter is on; done sessions (§41.7)
// sit in a closed "done" sub-section at the end of their group. A session another one started
// sits under it when both are in the same list; the starter shows done/all of its children.
import { html, useState, useWindowFocus } from "../lib.js";
import { getCSRF } from "../api.js";
import { IconChat, IconChevron, IconCode, IconDigest, IconInbox, IconPlan, IconPlus, IconSearch } from "./icons.js";
import { IconDay } from "./icons.js";
import { baseState, cx } from "../util.js";
import { OriginMark } from "./sessionrecord.js";
import { t } from "../i18n.js";

function StateDot({ s, unread = false }) {
  const st = baseState(s.state);
  const cls = st === "waiting_approval" ? "wait" : s.running || st === "running" || st === "starting" ? "live" :
    unread ? "unread" : st === "exited" || st === "detached" ? "off" : "";
  if (!cls) return null;
  return html`<span class=${"dot " + cls} title=${cls === "unread" ? t("nav.unread") : s.state}></span>`;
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

/** A session's last activity in Unix ms: its newest event, else its creation. */
export const activityOf = (/** @type {any} */ s) => s.last_activity || Date.parse(s.created_at) || 0;

/** The sessions most recently active first (a stable sort, so ties keep the list's order). */
export const byActivity = (/** @type {any[]} */ list) => list.slice().sort((a, b) => activityOf(b) - activityOf(a));

/**
 * Recents grouped by home folder (DESIGN §41.2): projects first, then other folders, each in
 * the order of its most recently active session, "Unfiled" last; null when no session has a home.
 */
export function groupRecents(/** @type {any[]} */ all) {
  if (!all.some((s) => s.home)) return null;
  const list = byActivity(all);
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

/**
 * Rows with each session that list holds the starter of (started_from) placed under it,
 * recursively; depth is the nesting level, at most 2 for the indent. Siblings go most recently
 * active first, a starter counting its started sessions' activity, so a busy child lifts its chat.
 */
export function nestRows(/** @type {any[]} */ list) {
  const ids = new Set(list.map((s) => s.id));
  /** @type {Map<string, any[]>} */
  const kids = new Map();
  for (const s of list) {
    if (s.started_from && ids.has(s.started_from) && s.started_from !== s.id) {
      if (!kids.has(s.started_from)) kids.set(s.started_from, []);
      kids.get(s.started_from).push(s);
    }
  }
  /** @type {Map<string, number>} */
  const act = new Map();
  const treeActivity = (/** @type {any} */ s) => {
    if (act.has(s.id)) return act.get(s.id);
    act.set(s.id, activityOf(s)); // a cycle of starters stops here
    let a = activityOf(s);
    for (const c of kids.get(s.id) || []) a = Math.max(a, treeActivity(c));
    act.set(s.id, a);
    return a;
  };
  const order = (/** @type {any[]} */ xs) => xs.slice().sort((a, b) => treeActivity(b) - treeActivity(a));
  for (const [k, v] of kids) kids.set(k, order(v));
  /** @type {{s: any, depth: number}[]} */
  const out = [];
  const seen = new Set();
  const put = (/** @type {any} */ s, /** @type {number} */ depth) => {
    if (seen.has(s.id)) return;
    seen.add(s.id);
    out.push({ s, depth: Math.min(depth, 2) });
    for (const c of kids.get(s.id) || []) put(c, depth + 1);
  };
  for (const s of order(list.filter((s) => !(s.started_from && ids.has(s.started_from))))) put(s, 0);
  for (const s of list) put(s, 0); // a cycle of starters: its rows stay at the top level
  return out;
}

// A done sub-section's key in the collapsed set: ":done:" + group key, or ":done:" alone for
// the flat list; unlike a group, present means open.
const doneKey = (/** @type {string} */ g) => ":done:" + g;

export function Sidebar({ me, sessions, current, path, approvals = 0, onNewInProject = null, onNewInFolder = null }) {
  const [q, setQ] = useState("");
  const [menu, setMenu] = useState(false);
  const [digests, setDigests] = useState(readDigestPref);
  const [external, setExternal] = useState(readExternalPref);
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const focusedWin = useWindowFocus();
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
  // started sessions per starter, over the whole list: [done, all]
  /** @type {Map<string, number[]>} */
  const kids = new Map();
  const byId = new Map(sessions.map((s) => [s.id, s]));
  for (const s of sessions) {
    if (!s.started_from || !byId.has(s.started_from)) continue;
    const c = kids.get(s.started_from) || [0, 0];
    c[0] += s.done ? 1 : 0;
    c[1]++;
    kids.set(s.started_from, c);
  }
  const row = (/** @type {any} */ s, depth = 0) => {
    const from = !depth && s.started_from && byId.get(s.started_from);
    const tip = (s.origin === "external" ? `${s.title} (terminal, ${s.machine})` : s.title) + (s.item ? ` · #${s.item}` : "") +
      (from ? ` · ${t("nav.started_from", { title: from.title || t("nav.untitled") })}` : "");
    const k = kids.get(s.id);
    const unread = !!s.unread && !(s.id === current && focusedWin); // the open session is being marked seen
    return html`<a key=${s.id} href=${"/s/" + s.id} class=${cx("recent", s.id === current && "active", depth && "nest-" + depth, unread && "unread")} title=${tip}>
      ${s.concierge ? html`<span class="kind-plan" title="concierge"><${IconPlan} /></span>` : s.kind === "digest" ? html`<span title="inbox digest"><${IconDigest} /></span>` : s.kind === "chat" || s.kind === "claude_chat" ? html`<${IconChat} />` : html`<${IconCode} />`}
      <span class="r-title">${s.title || t("nav.untitled")}</span>
      ${s.scope && s.scope.mode === "unrecorded" && html`<span class="r-unrec" title=${t("nav.off_record_title")}>${t("nav.off_record")}</span>`}
      ${k && html`<span class=${cx("r-kids", k[0] === k[1] && "all")} title=${t("nav.started_count", { d: k[0], n: k[1] })}>${k[0]}/${k[1]}</span>`}
      ${s.origin === "external" ? html`<${OriginMark} s=${s} /><span class="r-machine muted">${s.machine}</span>` : html`<${StateDot} s=${s} unread=${unread} />`}
    </a>`;
  };
  // nested by starter; a search shows its matches flat so none is hidden
  const rows = (/** @type {any[]} */ list) => needle ? list.map((s) => row(s)) : nestRows(list).map((r) => row(r.s, r.depth));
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
        const doneSection = (/** @type {string} */ key, /** @type {any[]} */ done, /** @type {string} */ cls) => {
          if (!done.length) return null;
          const shut = !collapsed.has(key) && !needle && !done.some((s) => s.id === current);
          return html`<div key=${key} class=${cx("r-done", cls)}>
            <div class="r-dhead">
              <button type="button" class="r-caret" aria-expanded=${shut ? "false" : "true"} title=${shut ? t("nav.expand") : t("nav.collapse")}
                onClick=${() => toggleGroup(key)}><${IconChevron} /></button>
              <span class="r-dtitle muted">${t("nav.done")} <span class="r-count">${done.length}</span></span>
            </div>
            ${!shut && rows(done)}</div>`;
        };
        // groups are ordered over all sessions, done ones included, as before the mark
        const groups = groupRecents(shown);
        if (!groups) {
          const all = byActivity(shown);
          return html`${rows(all.filter((s) => !s.done))}${doneSection(doneKey(""), all.filter((s) => s.done), "r-done-flat")}`;
        }
        return groups.map((g) => {
          const shut = collapsed.has(g.id || "-") && !g.sessions.some((s) => s.id === current);
          const href = g.project ? "/kb/pages/" + encodeURIComponent(g.project) : "/kb?folder=" + encodeURIComponent(g.id) + "&view=sessions";
          const here = path + location.search === href || path === href;
          const plus = g.project ? onNewInProject && (() => onNewInProject(g.project)) : onNewInFolder && (() => onNewInFolder(g.id));
          return html`<div key=${"g:" + g.id} class=${cx("r-group", here && "here")}>
            <div class="r-ghead">
              <button type="button" class="r-caret" aria-expanded=${shut ? "false" : "true"} title=${shut ? t("nav.expand") : t("nav.collapse")}
                onClick=${() => toggleGroup(g.id || "-")}><${IconChevron} /></button>
              ${g.id ? html`<a class="r-gtitle" href=${href} title=${g.id}>${g.title}</a>`
                : html`<span class="r-gtitle muted">${t("nav.unfiled")}</span>`}
              ${g.id && plus && html`<button type="button" class="icon-btn r-plus" title=${t("nav.new_in_project", { name: g.title })}
                aria-label=${t("nav.new_in_project", { name: g.title })} onClick=${plus}><${IconPlus} /></button>`}
            </div>
            ${!shut && rows(g.sessions.filter((s) => !s.done))}
            ${!shut && doneSection(doneKey(g.id || "-"), g.sessions.filter((s) => s.done), "")}</div>`;
        });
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
        ${link("/events", t("nav.schedules"))}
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
