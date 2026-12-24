// mado SPA entry (DESIGN §17.5): the layout, client-side routing by pushState, the
// session list for the sidebar. Plain ES modules, no build step.
import { html, render, useState, useEffect, useCallback, useRef } from "./lib.js";
import { get, setCSRF } from "./api.js";
import { Shell, readSide, saveSide } from "./components/shell.js";
import { usePagesTree } from "./kb/pages_panel.js";
import { Toasts, toast } from "./components/toast.js";
import { SessionView } from "./views/session.js";
import { NewView } from "./views/new.js";
import { UsageView } from "./views/usage.js";
import { SettingsView } from "./views/settings.js";
import { AdminUsersView } from "./views/admin_users.js";
import { ProfilesView } from "./views/profiles.js";
import { HistoryListView, HistoryFileView } from "./views/history.js";
import { AuditView } from "./views/audit.js";
import { SharesView } from "./views/shares.js";
import { EnrollView } from "./views/enroll.js";
import { MachinesView } from "./views/machines.js";
import { InboxView } from "./views/inbox.js";
import { DayView } from "./views/day.js";
import { TypeView, TypesIndexView, RecordView } from "./views/records.js";
import { LocationView } from "./views/location.js";
import { ApprovalsView } from "./views/approvals.js";
import { EventsView } from "./views/events.js";
import { KBHomeView } from "./views/kb_home.js";
import { HomeView } from "./views/home.js";
import { Explorer, FolderView } from "./views/explorer.js";
import { ProjectDock } from "./views/project_dock.js";
import { listPages } from "./kb/pages_api.js";
import { getProject, startProjectChat, projectHref } from "./kb/projects_api.js";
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
import { BrowserSettingsView } from "./views/browser_settings.js";
import { cx, themePref, setThemePref } from "./util.js";
import { setFolderOrder } from "./kb/tree_model.js";
import { t, initLocale, setLocale, onLocale } from "./i18n.js";

initLocale();

/** Paths the SPA handles (ui.go serves the shell for the same list). */
const spaPaths = new Set(["/", "/new", "/usage", "/settings", "/admin/users", "/profiles", "/history", "/audit", "/admin/enroll", "/admin/machines", "/inbox", "/approvals", "/events", "/browser"]);
function spaRoute(/** @type {string} */ path) {
  return spaPaths.has(path) || /^\/(s|history)\/[^/]+$/.test(path) ||
    /^\/(day|records)(\/[^/]+)?$/.test(path) || /^\/records\/id\/[^/]+$/.test(path) || // the records pages (DESIGN §29.9)
    path === "/location" || // the location settings (DESIGN §30.12)
    path === "/shares" || // the published share links
    path === "/sessions" || /^\/machines\/[^/]+$/.test(path) || // the session record (DESIGN §34.11)
    /^\/kb(\/(reading|links|access|offline)|\/(pages|maps|sessions)\/[^/]+)?$/.test(path); // the knowledge base (DESIGN §33.12)
}

/** A project page with its conversations panel beside it (DESIGN §37.5). */
function ProjectFrame({ app, id, search }) {
  const sid = new URLSearchParams(search).get("s") || "";
  const [open, setOpen] = useState(!!sid);
  const setSid = (/** @type {string} */ v) => { app.navigate(projectHref(id, v) + location.hash, true); if (v) setOpen(true); };
  return html`<div class=${cx("pc-wrap", open && "dock-open")}>
    <${KBPageView} key=${id} app=${app} id=${id} />
    <${ProjectDock} app=${app} project=${id} sid=${sid} onSid=${setSid} open=${open} onClose=${() => setOpen(false)} />
    <button type="button" class="pc-dockbtn" onClick=${() => setOpen(true)}>${t("dock.title")}</button>
  </div>`;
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

const NARROW = "(max-width: 900px)"; // the shell is a drawer, the right panel a sheet
const KB_RE = /^\/kb(?:\/(pages|maps|sessions|reading|links|access|offline)(?:\/([^/]+))?)?$/;
/** The explorer's routes: the /kb home, a folder or view node, a page. */
const explorerPath = (/** @type {RegExpExecArray|null} */ k) => !!k && (!k[1] || (k[1] === "pages" && !!k[2]));

function readPanelPref() {
  try { return localStorage.getItem("mado.panel") !== "closed"; } catch (e) { return true; }
}

function App() {
  const [me, setMe] = useState(null);
  const [bootErr, setBootErr] = useState("");
  const [, setNet] = useState(0); // re-render when the hub comes and goes (DESIGN §33.22)
  const [lang, setLang] = useState(0); // bumps on a locale change: the whole tree renders again
  const [loc, setLoc] = useState({ path: location.pathname, search: location.search });
  const [sessions, setSessions] = useState([]);
  const [approvals, setApprovals] = useState(/** @type {any[]} */ ([])); // pending, across sessions (DESIGN §31.10)
  const [drawer, setDrawer] = useState(false);
  const [sheet, setSheet] = useState(false);
  const [panel, setPanel] = useState(readPanelPref);
  const [folded, setFolded] = useState(false); // the docked browser view folds the details panel (not saved)
  const [pageTypes, setPageTypes] = useState(/** @type {Record<string, string>|null} */ (null));
  const [side, setSide] = useState(() => readSide(explorerPath(KB_RE.exec(location.pathname)) ? "pages" : "sessions"));
  const [narrow, setNarrow] = useState(() => matchMedia(NARROW).matches);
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
      if (m.locale) setLocale(m.locale);
      if (m.theme && m.theme !== themePref()) setThemePref(m.theme);
      setFolderOrder(m.folder_order);
      setMe(m);
      startSync();
      if (m.kb) listPages().then((r) => setPageTypes(Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.id, p.type]))), () => setPageTypes({}));
      if ((off || offline.isOffline()) && m.kb && location.pathname === "/") navigate("/kb", true);
    }, (e) => setBootErr(e.status === 0 || e.status >= 500 ? t("app.offline_boot") : e.message));
    boot();
    const offLang = onLocale(() => setLang((n) => n + 1));
    let was = offline.isOffline();
    const offNet = offline.subscribe(() => {
      const now = offline.isOffline();
      if (now === was) return;
      was = now;
      setNet((n) => n + 1);
      if (!now) { get("/api/me").then((m) => { setCSRF(m.csrf); setFolderOrder(m.folder_order); setMe(m); }, () => {}); refreshSessions(); }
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
      clearInterval(t); offNet(); offLang(); window.removeEventListener("popstate", onPop); document.removeEventListener("click", onClick);
      if ("serviceWorker" in navigator) navigator.serviceWorker.removeEventListener("message", onSW);
    };
  }, []);

  // Escape closes the drawer or the sheet, unless a field or dialog has used the key
  useEffect(() => {
    if (!drawer && !sheet) return;
    const onKey = (/** @type {KeyboardEvent} */ e) => {
      if (e.key !== "Escape" || e.defaultPrevented) return;
      setDrawer(false); setSheet(false);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [drawer, sheet]);

  // a page made since the types were read: read them again (the project frame needs its type)
  useEffect(() => {
    const k = /^\/kb\/pages\/([^/]+)$/.exec(loc.path);
    if (k && pageTypes && !(decodeURIComponent(k[1]) in pageTypes) && !offline.isOffline()) {
      listPages().then((r) => setPageTypes(Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.id, p.type]))), () => {});
    }
  }, [loc.path, !!pageTypes]);

  useEffect(() => {
    const t = loc.path.startsWith("/s/") ? (sessions.find((s) => "/s/" + s.id === loc.path) || {}).title : null;
    document.title = t ? `${t} · mado` : "mado";
  }, [loc, sessions]);

  useEffect(() => {
    const mq = matchMedia(NARROW), f = () => setNarrow(mq.matches);
    mq.addEventListener("change", f);
    return () => mq.removeEventListener("change", f);
  }, []);
  // the pages tree lives at the shell; it loads once the Pages panel or the explorer is first shown
  const kb = KB_RE.exec(loc.path);
  const params = new URLSearchParams(loc.search);
  const onExplorer = explorerPath(kb);
  const sm = /^\/s\/([^/]+)$/.exec(loc.path);
  const sHome = sm ? (sessions.find((/** @type {any} */ s) => s.id === decodeURIComponent(sm[1])) || {}).home || "" : "";
  const treeRoute = !kb ? { here: sHome } : kb[1] ? { pageID: kb[1] === "pages" ? decodeURIComponent(kb[2] || "") : "" }
    : { folder: params.get("folder") || "", view: params.get("view") || "", viewID: params.get("id") || "" };
  const kbOn = !!(me && me.kb);
  const pagesShown = kbOn && side.panel === "pages" && (narrow ? drawer : !side.closed);
  const setSideSaved = (/** @type {{panel: string, closed: boolean}} */ v) => { setSide(v); saveSide(v); };
  const pt = usePagesTree({ me: me || {}, navigate, sessions }, { ...treeRoute, active: pagesShown || (kbOn && onExplorer),
    onSlash: () => { if (!kbOn) return false; setSideSaved({ panel: "pages", closed: false }); if (narrow) setDrawer(true); } });
  // a rail switch: another panel shows itself, the shown one folds away (not inside the drawer)
  const onSwitch = (/** @type {string} */ id) => setSideSaved(narrow ? { ...side, panel: id }
    : side.panel === id ? { panel: id, closed: !side.closed } : { panel: id, closed: false });

  if (!me && bootErr) return html`<div class="boot boot-err"><p>${bootErr}</p><button type="button" onClick=${() => location.reload()}>${t("app.retry")}</button></div>`;
  if (!me) return html`<div class="boot">mado</div>`;

  const togglePanel = () => {
    if (folded) { setFolded(false); setPanel(true); return; } // the person wants the panel back
    const v = !panel;
    setPanel(v);
    try { localStorage.setItem("mado.panel", v ? "open" : "closed"); } catch (e) { /* private mode */ }
  };
  // Opens the right panel (the sheet on phones) without changing the saved preference.
  const app = { me, navigate, refreshSessions, refreshApprovals, setDrawer, setSheet, togglePanel, sessions, autoCollapse: setFolded };
  // "+" beside a project in the recents: a chat with the project's defaults, opened in its panel
  const newInProject = async (/** @type {string} */ pid) => {
    try {
      const d = await getProject(pid);
      const sid = await startProjectChat(me, pid, d.settings || {});
      refreshSessions();
      navigate(projectHref(pid, sid));
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  // "+" beside a folder: a chat that belongs to it (DESIGN §41.2)
  const newInFolder = async (/** @type {string} */ home) => {
    try {
      const sid = await startProjectChat(me, "", {}, null, home);
      refreshSessions();
      navigate("/s/" + sid);
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const m = /^\/s\/([^/]+)$/.exec(loc.path);
  const hm = /^\/history\/([^/]+)$/.exec(loc.path);
  const day = /^\/day(?:\/([^/]+))?$/.exec(loc.path);
  const rec = /^\/records(?:\/([^/]+))?$/.exec(loc.path);
  const recID = /^\/records\/id\/([^/]+)$/.exec(loc.path);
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
  else if (loc.path === "/shares" && !isOff) view = html`<${SharesView} app=${app} />`;
  else if (loc.path === "/admin/enroll") view = html`<${EnrollView} app=${app} />`;
  else if (loc.path === "/admin/machines") view = html`<${MachinesView} app=${app} />`;
  else if (loc.path === "/inbox" && me.inbox) view = html`<${InboxView} app=${app} search=${loc.search} />`;
  else if (day && me.records) view = html`<${DayView} app=${app} date=${day[1] || ""} />`;
  else if (recID && me.records) view = html`<${RecordView} key=${recID[1]} app=${app} id=${decodeURIComponent(recID[1])} />`;
  else if (rec && me.records) view = rec[1] ? html`<${TypeView} key=${rec[1]} app=${app} name=${decodeURIComponent(rec[1])} />` : html`<${TypesIndexView} app=${app} />`;
  else if (loc.path === "/location" && me.records) view = html`<${LocationView} app=${app} />`;
  else if (kb && me.kb && kb[1] === "pages" && kb[2] && pageTypes && pageTypes[decodeURIComponent(kb[2])] === "project" && !isOff) {
    view = html`<${ProjectFrame} key=${kb[2]} app=${app} id=${decodeURIComponent(kb[2])} search=${loc.search} />`;
  } else if (kb && me.kb && (!kb[1] || (kb[1] === "pages" && kb[2]))) {
    // the explorer: a folder listing, a view node or a page beside the shell's Pages panel (DESIGN §37.4)
    const pid = kb[1] ? decodeURIComponent(kb[2] || "") : "", folder = params.get("folder") || "";
    view = html`<${Explorer} app=${app} tree=${pt} pageID=${pid} folder=${folder} view=${pid ? "" : params.get("view") || ""} viewID=${params.get("id") || ""}>${(/** @type {any} */ a) => (pid ? kbView("pages", pid, a)
      : folder ? html`<${FolderView} key=${folder} app=${a} path=${folder} />` : kbView("", "", a))}<//>`;
  } else if (kb && me.kb) view = kbView(kb[1] || "", decodeURIComponent(kb[2] || ""), app);
  else if (loc.path === "/" && me.kb && !isOff) view = html`<${HomeView} app=${app} />`;
  else if (loc.path === "/sessions") view = html`<${SessionsView} app=${app} search=${loc.search} />`;
  else if (/^\/machines\/[^/]+$/.test(loc.path)) {
    const name = decodeURIComponent(loc.path.slice("/machines/".length));
    view = html`<${MachineView} key=${name} app=${app} name=${name} />`;
  }
  else if (loc.path === "/events") view = html`<${EventsView} app=${app} />`;
  else if (loc.path === "/approvals") view = html`<${ApprovalsView} app=${app} pending=${approvals} />`;
  else if (loc.path === "/usage") view = html`<${UsageView} app=${app} search=${loc.search} />`;
  else if (loc.path === "/settings") view = html`<${SettingsView} app=${app} />`;
  else if (loc.path === "/browser") view = html`<${BrowserSettingsView} app=${app} />`; // DESIGN §36.13
  else view = html`<${NewView} app=${app} kind=${params.get("kind") || ""}
    preset=${{ machine: params.get("machine") || "", cwd: params.get("cwd") || "", home: params.get("home") || "" }} />`;

  return html`<div class=${cx("app", m && !isOff ? "has-panel" : "no-panel", m && !isOff && (!panel || folded) && "panel-closed", drawer && "drawer-open", sheet && "sheet-open", side.closed && "side-closed")}>
    <${Shell} me=${me} sessions=${sessions} current=${m ? m[1] : ""} path=${loc.path} approvals=${approvals.length} onNewInProject=${me.kb ? newInProject : null}
      onNewInFolder=${me.kb && me.chat_enabled ? newInFolder : null} side=${side} onSwitch=${onSwitch} pt=${pt} />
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
