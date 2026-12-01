// mado SPA entry (DESIGN §17.5): the layout, client-side routing by pushState, the
// session list for the sidebar. Plain ES modules, no build step.
import { html, render, useState, useEffect, useCallback, useRef } from "./lib.js";
import { get, setCSRF } from "./api.js";
import { Sidebar } from "./components/sidebar.js";
import { Toasts, toast } from "./components/toast.js";
import { SessionView } from "./views/session.js";
import { NewView } from "./views/new.js";
import { UsageView } from "./views/usage.js";
import { SettingsView } from "./views/settings.js";
import { AdminUsersView } from "./views/admin_users.js";
import { ProfilesView } from "./views/profiles.js";
import { HistoryListView, HistoryFileView } from "./views/history.js";
import { AuditView } from "./views/audit.js";
import { EnrollView } from "./views/enroll.js";
import { MachinesView } from "./views/machines.js";
import { InboxView } from "./views/inbox.js";
import { DayView } from "./views/day.js";
import { TypeView, TypesIndexView } from "./views/records.js";
import { LocationView } from "./views/location.js";
import { ApprovalsView } from "./views/approvals.js";
import { KBHomeView } from "./views/kb_home.js";
import { KBPageView } from "./views/kb_page.js";
import { KBMapView } from "./views/kb_map.js";
import { KBReadingView } from "./views/kb_reading.js";
import { KBLinksView } from "./views/kb_links.js";
import { KBSessionView } from "./views/kb_session.js";
import { KBAccessView } from "./views/kb_access.js";
import { SessionsView } from "./views/sessions.js";
import { KBOfflineView, KBOfflineTranscript, OfflineElsewhere } from "./views/kb_offline.js";
import * as offline from "./kb/offline.js";
import { start as startSync } from "./kb/offline_sync.js";
import { OfflineBar, finishPendingLogout } from "./kb/offline_ui.js";
import { bindUser as bindMarks } from "./kb/marks.js";
import { MachineView } from "./views/machine.js";
import { cx } from "./util.js";

/** Paths the SPA handles (ui.go serves the shell for the same list). */
const spaPaths = new Set(["/", "/new", "/usage", "/settings", "/admin/users", "/profiles", "/history", "/audit", "/admin/enroll", "/admin/machines", "/inbox", "/approvals"]);
function spaRoute(/** @type {string} */ path) {
  return spaPaths.has(path) || /^\/(s|history)\/[^/]+$/.test(path) ||
    /^\/(day|records)(\/[^/]+)?$/.test(path) || // the records pages (DESIGN §29.9)
    path === "/location" || // the location settings (DESIGN §30.12)
    path === "/sessions" || /^\/machines\/[^/]+$/.test(path) || // the session record (DESIGN §34.11)
    /^\/kb(\/(reading|links|access|offline)|\/(pages|maps|sessions)\/[^/]+)?$/.test(path); // the knowledge base (DESIGN §33.12)
}

/** The knowledge views (DESIGN §33.12); each lives in its own module. */
function kbView(/** @type {string} */ kind, /** @type {string} */ id, /** @type {any} */ app) {
  if (kind === "pages" && id) return html`<${KBPageView} key=${id} app=${app} id=${id} />`;
  if (kind === "maps" && id) return html`<${KBMapView} key=${id} app=${app} id=${id} />`;
  if (kind === "sessions" && id) return html`<${KBSessionView} key=${id} app=${app} id=${id} />`;
  if (kind === "reading") return html`<${KBReadingView} app=${app} />`;
  if (kind === "links") return html`<${KBLinksView} app=${app} />`;
  if (kind === "access") return html`<${KBAccessView} app=${app} />`;
  if (kind === "offline") return html`<${KBOfflineView} app=${app} />`; // DESIGN §33.22
  return html`<${KBHomeView} app=${app} />`;
}

function readPanelPref() {
  try { return localStorage.getItem("mado.panel") !== "closed"; } catch (e) { return true; }
}

function App() {
  const [me, setMe] = useState(null);
  const [bootErr, setBootErr] = useState("");
  const [, setNet] = useState(0); // re-render when the hub comes and goes (DESIGN §33.22)
  const [loc, setLoc] = useState({ path: location.pathname, search: location.search });
  const [sessions, setSessions] = useState([]);
  const [approvals, setApprovals] = useState(/** @type {any[]} */ ([])); // pending, across sessions (DESIGN §31.10)
  const [drawer, setDrawer] = useState(false);
  const [sheet, setSheet] = useState(false);
  const [panel, setPanel] = useState(readPanelPref);
  const refreshTimer = useRef(0);
  const approvalTimer = useRef(0);

  const refreshApprovals = useCallback(() => {
    clearTimeout(approvalTimer.current);
    approvalTimer.current = setTimeout(() => {
      get("/api/approvals").then((r) => setApprovals(r.approvals || []), () => {});
    }, 150);
  }, []);
  const refreshSessions = useCallback(() => {
    clearTimeout(refreshTimer.current);
    refreshTimer.current = setTimeout(() => {
      get("/api/sessions").then((r) => setSessions(r.sessions || []), () => {});
    }, 150);
    refreshApprovals();
  }, []);

  const navigate = useCallback((/** @type {string} */ to, replace = false) => {
    const u = new URL(to, location.origin);
    const onlyHash = u.hash && u.pathname === location.pathname && u.search === location.search;
    if (replace) history.replaceState(null, "", u.pathname + u.search + u.hash);
    else history.pushState(null, "", u.pathname + u.search + u.hash);
    // a section anchor (/kb/pages/x#sec) survives; the open view follows a changed hash
    if (onlyHash) window.dispatchEvent(new HashChangeEvent("hashchange"));
    else offline.beginView();
    setLoc({ path: u.pathname, search: u.search });
    setDrawer(false);
    setSheet(false);
  }, []);

  useEffect(() => {
    // An unreachable hub is not a logout: start from the last known identity and the offline store.
    const boot = () => offline.whoAmI().then(({ me: m, offline: off }) => {
      if (!off && finishPendingLogout(m.csrf)) return;
      if (!off) setCSRF(m.csrf);
      bindMarks(m.sub);
      setMe(m);
      startSync();
      if ((off || offline.isOffline()) && m.kb && location.pathname === "/") navigate("/kb", true);
    }, (e) => setBootErr(e.status === 0 || e.status >= 500 ? "ハブに接続できない（オフラインか，VPN が切れている）" : e.message));
    boot();
    let was = offline.isOffline();
    const offNet = offline.subscribe(() => {
      const now = offline.isOffline();
      if (now === was) return;
      was = now;
      setNet((n) => n + 1);
      if (!now) { get("/api/me").then((m) => { setCSRF(m.csrf); setMe(m); }, () => {}); refreshSessions(); }
    });
    refreshSessions();
    const t = setInterval(refreshSessions, 15000);
    const onPop = () => { offline.beginView(); setLoc({ path: location.pathname, search: location.search }); };
    window.addEventListener("popstate", onPop);
    // Same-origin links to SPA routes navigate in place.
    const onClick = (/** @type {MouseEvent} */ e) => {
      if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      const a = /** @type {HTMLElement} */ (e.target).closest("a");
      if (!a || a.target || a.hasAttribute("download")) return;
      const u = new URL(a.href, location.href);
      if (u.origin !== location.origin || !spaRoute(u.pathname)) return;
      e.preventDefault();
      navigate(u.pathname + u.search + u.hash);
    };
    document.addEventListener("click", onClick);
    // A tapped notification asks an open window to show its page (sw.js).
    const onSW = (/** @type {MessageEvent} */ e) => {
      const d = e.data || {};
      if (d.type === "open" && typeof d.url === "string" && d.url.startsWith("/") && !d.url.startsWith("//")) navigate(d.url);
    };
    if ("serviceWorker" in navigator) navigator.serviceWorker.addEventListener("message", onSW);
    return () => {
      clearInterval(t); offNet(); window.removeEventListener("popstate", onPop); document.removeEventListener("click", onClick);
      if ("serviceWorker" in navigator) navigator.serviceWorker.removeEventListener("message", onSW);
    };
  }, []);

  useEffect(() => {
    const t = loc.path.startsWith("/s/") ? (sessions.find((s) => "/s/" + s.id === loc.path) || {}).title : null;
    document.title = t ? `${t} · mado` : "mado";
  }, [loc, sessions]);

  if (!me && bootErr) return html`<div class="boot boot-err"><p>${bootErr}</p><button type="button" onClick=${() => location.reload()}>もう一度</button></div>`;
  if (!me) return html`<div class="boot">mado</div>`;

  const togglePanel = () => {
    const v = !panel;
    setPanel(v);
    try { localStorage.setItem("mado.panel", v ? "open" : "closed"); } catch (e) { /* private mode */ }
  };
  // Opens the right panel (the sheet on phones) without changing the saved preference.
  const showPanel = () => { setPanel(true); setSheet(true); };
  const app = { me, navigate, refreshSessions, refreshApprovals, setDrawer, setSheet, togglePanel, showPanel };
  const m = /^\/s\/([^/]+)$/.exec(loc.path);
  const hm = /^\/history\/([^/]+)$/.exec(loc.path);
  const params = new URLSearchParams(loc.search);
  const day = /^\/day(?:\/([^/]+))?$/.exec(loc.path);
  const rec = /^\/records(?:\/([^/]+))?$/.exec(loc.path);
  const kb = /^\/kb(?:\/(pages|maps|sessions|reading|links|access|offline)(?:\/([^/]+))?)?$/.exec(loc.path);
  const isOff = offline.isOffline();
  let view;
  if (m && isOff) view = html`<${KBOfflineTranscript} key=${m[1]} app=${app} id=${decodeURIComponent(m[1])} />`;
  else if (isOff && !(kb && me.kb)) view = html`<${OfflineElsewhere} app=${app} />`;
  else if (m) view = html`<${SessionView} key=${m[1]} id=${decodeURIComponent(m[1])} app=${app} />`;
  else if (loc.path === "/admin/users") view = html`<${AdminUsersView} app=${app} />`;
  else if (loc.path === "/profiles") view = html`<${ProfilesView} app=${app} search=${loc.search} />`;
  else if (loc.path === "/history") view = html`<${HistoryListView} app=${app} search=${loc.search} />`;
  else if (hm) view = html`<${HistoryFileView} key=${hm[1]} app=${app} id=${decodeURIComponent(hm[1])} />`;
  else if (loc.path === "/audit") view = html`<${AuditView} app=${app} search=${loc.search} />`;
  else if (loc.path === "/admin/enroll") view = html`<${EnrollView} app=${app} />`;
  else if (loc.path === "/admin/machines") view = html`<${MachinesView} app=${app} />`;
  else if (loc.path === "/inbox" && me.inbox) view = html`<${InboxView} app=${app} search=${loc.search} />`;
  else if (day && me.records) view = html`<${DayView} app=${app} date=${day[1] || ""} />`;
  else if (rec && me.records) view = rec[1] ? html`<${TypeView} key=${rec[1]} app=${app} name=${decodeURIComponent(rec[1])} />` : html`<${TypesIndexView} app=${app} />`;
  else if (loc.path === "/location" && me.records) view = html`<${LocationView} app=${app} />`;
  else if (kb && me.kb) view = kbView(kb[1] || "", decodeURIComponent(kb[2] || ""), app);
  else if (loc.path === "/sessions") view = html`<${SessionsView} app=${app} search=${loc.search} />`;
  else if (/^\/machines\/[^/]+$/.test(loc.path)) {
    const name = decodeURIComponent(loc.path.slice("/machines/".length));
    view = html`<${MachineView} key=${name} app=${app} name=${name} />`;
  }
  else if (loc.path === "/approvals") view = html`<${ApprovalsView} app=${app} pending=${approvals} />`;
  else if (loc.path === "/usage") view = html`<${UsageView} app=${app} search=${loc.search} />`;
  else if (loc.path === "/settings") view = html`<${SettingsView} app=${app} />`;
  else view = html`<${NewView} app=${app} kind=${params.get("kind") || ""}
    preset=${{ machine: params.get("machine") || "", cwd: params.get("cwd") || "" }} />`;

  return html`<div class=${cx("app", m && !isOff ? "has-panel" : "no-panel", m && !isOff && !panel && "panel-closed", drawer && "drawer-open", sheet && "sheet-open")}>
    <${Sidebar} me=${me} sessions=${sessions} current=${m ? m[1] : ""} path=${loc.path} approvals=${approvals.length} />
    ${view}
    ${((kb && me.kb) || isOff) && html`<${OfflineBar} />`}
    <div class="scrim" onClick=${() => { setDrawer(false); setSheet(false); }}></div>
    <${Toasts} />
  </div>`;
}

// The service worker makes the app installable, keeps the static shell (DESIGN §29.9)
// and shows Web Push notifications (DESIGN §31.9).
if ("serviceWorker" in navigator) navigator.serviceWorker.register("/sw.js").catch(() => {});

render(html`<${App} />`, /** @type {HTMLElement} */ (document.getElementById("app")));
