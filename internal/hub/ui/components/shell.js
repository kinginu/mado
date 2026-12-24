// The left shell on every screen: an icon rail (Home, the Sessions and Pages panel switches,
// Inbox, Today, Approvals, the user menu) and one panel whose content switches. Below 900px rail and
// panel together are the drawer. The choice of panel and its collapsed state are kept per device.
import { html, useState, useEffect, useRef } from "../lib.js";
import { getCSRF } from "../api.js";
import { Sidebar } from "./sidebar.js";
import { ResizeHandle } from "./resize.js";
import { PagesTree } from "../kb/pages_panel.js";
import { IconChat, IconFolder, IconInbox, IconDay, IconCheck, IconWindow } from "./icons.js";
import { cx } from "../util.js";
import { t } from "../i18n.js";

const LS_PANEL = "mado.side.panel", LS_CLOSED = "mado.side.closed";

/** The stored panel ("sessions" or "pages") and whether it is collapsed; `dflt` when none is stored. */
export function readSide(/** @type {string} */ dflt) {
  try {
    const p = localStorage.getItem(LS_PANEL);
    return { panel: p === "pages" || p === "sessions" ? p : dflt, closed: localStorage.getItem(LS_CLOSED) === "1" };
  } catch (e) { return { panel: dflt, closed: false }; }
}

export function saveSide(/** @type {{panel: string, closed: boolean}} */ v) {
  try { localStorage.setItem(LS_PANEL, v.panel); localStorage.setItem(LS_CLOSED, v.closed ? "1" : "0"); } catch (e) { /* private mode */ }
}

/** The avatar at the rail's foot and its menu of settings and admin pages. */
function UserMenu({ me, path }) {
  const [menu, setMenu] = useState(false);
  const el = useRef(/** @type {HTMLDivElement|null} */ (null));
  useEffect(() => setMenu(false), [path]);
  // closes on a click outside it and on Escape (before the drawer does)
  useEffect(() => {
    if (!menu) return;
    const onDown = (/** @type {PointerEvent} */ e) => { if (el.current && !el.current.contains(/** @type {Node} */ (e.target))) setMenu(false); };
    const onKey = (/** @type {KeyboardEvent} */ e) => {
      if (e.key !== "Escape") return;
      e.preventDefault(); setMenu(false);
      const b = el.current && el.current.querySelector(".user-btn");
      if (b) /** @type {HTMLElement} */ (b).focus();
    };
    document.addEventListener("pointerdown", onDown, true);
    document.addEventListener("keydown", onKey, true);
    return () => { document.removeEventListener("pointerdown", onDown, true); document.removeEventListener("keydown", onKey, true); };
  }, [menu]);
  const link = (/** @type {string} */ href, /** @type {string} */ label, title = "") => html`<a class=${cx("nav", (path === href || path.startsWith(href + "/")) && "active")}
    href=${href} title=${title || undefined}>${label}</a>`;
  const name = me.name || me.email;
  return html`<div class="user" ref=${el}>
    <button type="button" class="user-btn rail-btn" aria-expanded=${menu} aria-label=${t("shell.account", { name })} title=${name} onClick=${() => setMenu(!menu)}>
      <span class="avatar">${(name || "?").slice(0, 1).toUpperCase()}</span>
    </button>
    ${menu && html`<div class="user-menu">
      <div class="u-who"><span class="u-name">${name}</span>${me.is_admin && html`<span class="badge">admin</span>`}</div>
      ${me.name && html`<div class="muted u-email">${me.email}</div>`}
      ${link("/settings", t("nav.settings"))}
      ${me.browser && link("/browser", t("nav.browser"), t("nav.browser_title"))}
      ${me.kb && link("/kb/access", t("nav.model_access"), t("nav.model_access_title"))}
      ${me.kb && link("/shares", t("nav.shares"), t("nav.shares_title"))}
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
  </div>`;
}

/**
 * The rail and the panel. `side` is {panel, closed}; `onSwitch(panel)` is a rail switch's press.
 * `pt` is the pages tree's state (kb/pages_panel.js).
 */
export function Shell({ me, sessions, current, path, approvals = 0, onNewInProject = null, onNewInFolder = null, side, onSwitch, pt }) {
  const pages = me.kb && side.panel === "pages";
  const sw = (/** @type {string} */ id, /** @type {any} */ Icon, /** @type {string} */ label) => {
    const on = side.panel === id;
    return html`<button type="button" class=${cx("rail-btn", "rail-sw", on && "on")} aria-pressed=${on && !side.closed ? "true" : "false"}
      aria-controls="side-panel" aria-label=${label} title=${on && !side.closed ? t("shell.hide", { name: label }) : label}
      onClick=${() => onSwitch(id)}><${Icon} /></button>`;
  };
  const go = (/** @type {string} */ href, /** @type {any} */ Icon, /** @type {string} */ label, /** @type {boolean} */ active, badge = 0) =>
    html`<a class=${cx("rail-btn", active && "active")} href=${href} aria-label=${badge ? label + " · " + t("nav.approvals_waiting", { n: badge }) : label}
      title=${label} aria-current=${active ? "page" : undefined}><${Icon} />${badge > 0 && html`<span class="count-badge" aria-hidden="true">${badge}</span>`}</a>`;
  return html`<div class="shell">
    <nav class="rail" aria-label=${t("nav.main")}>
      <a class="rail-btn rail-brand" href="/" aria-label=${t("nav.home")} title=${"mado · " + t("nav.home")} aria-current=${path === "/" ? "page" : undefined}><${IconWindow} /></a>
      <div class="rail-sep"></div>
      ${sw("sessions", IconChat, t("shell.sessions"))}
      ${me.kb && sw("pages", IconFolder, t("nav.pages"))}
      <div class="rail-sep"></div>
      ${me.inbox && go("/inbox", IconInbox, t("nav.inbox"), path === "/inbox" || (!!pt && pt.route.view === "inbox"))}
      ${me.records && go("/day", IconDay, t("nav.today"), path.startsWith("/day"))}
      ${go("/approvals", IconCheck, t("nav.approvals"), path === "/approvals", approvals)}
      <span class="spacer"></span>
      <${UserMenu} me=${me} path=${path} />
    </nav>
    <aside class="side" id="side-panel" aria-label=${pages ? t("nav.pages") : t("shell.sessions")}>
      ${pages ? html`<div class="side-body side-pages">
          <div class="side-head"><a class=${cx("side-title", path === "/kb" && "active")} href="/kb" title=${t("nav.pages_title")}>${t("nav.pages")}</a></div>
          <${PagesTree} pt=${pt} /></div>`
        : html`<div class="side-head"><span class="side-title">${t("shell.sessions")}</span></div><${Sidebar} me=${me} sessions=${sessions} current=${current} path=${path} onNewInProject=${onNewInProject} onNewInFolder=${onNewInFolder} />`}
    </aside>
    <${ResizeHandle} name="side" cssVar="--side-w" min=${200} max=${480} side="end" grow=${1} className="rz-side"
      target=${() => document.querySelector(".shell > .side")} label=${t("resize.side")} />
  </div>`;
}
