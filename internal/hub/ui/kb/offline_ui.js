// The offline track's pieces in other views (DESIGN §33.22): the freshness indicator, the
// pin controls ("Offline"), the session pin, the notice for views that need the hub,
// the logout guard for unsent marks and opening stored attachments offline.
import { html, useState, useEffect } from "../lib.js";
import { toast } from "../components/toast.js";
import * as off from "./offline.js";
import * as sync from "./offline_sync.js";
import * as marks from "./marks.js";
import { t, fmtDate } from "../i18n.js";

/** Unix ms as a short month, day and time. */
export function fmtSync(/** @type {number} */ ms) {
  if (!ms) return t("kb.offline.never_synced");
  return fmtDate(ms, { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

/** Re-renders on every change of the store, the sync and the marks queue. */
export function useOffline() {
  const [, set] = useState(0);
  useEffect(() => {
    const f = () => set((n) => n + 1);
    const a = off.subscribe(f), b = sync.subscribe(f), c = marks.subscribe(f);
    return () => { a(); b(); c(); };
  }, []);
}

/**
 * The indicator on every knowledge view: offline with the sync time of what is shown
 * ("Offline · synced 12/1 18:20"), a stored copy shown because the hub did not answer,
 * the running sync, unsent marks. Links to the offline settings.
 */
export function OfflineBar() {
  useOffline();
  const offline = off.isOffline();
  const shown = off.servedSince();
  const pr = sync.progress();
  const n = marks.pending();
  if (!offline && !shown && !pr.running && !n) return null;
  const at = fmtSync(shown || pr.last);
  let text = "";
  if (offline) text = t("kb.offline.bar_offline", { at });
  else if (shown) text = t("kb.offline.bar_stale", { at });
  else if (pr.running) text = t("kb.offline.bar_syncing", { phase: sync.phaseName(pr.phase) }) + (pr.total ? ` ${pr.done}/${pr.total}` : "");
  return html`<a class=${"kbo-bar" + (offline || shown ? " kbo-bar-off" : "")} href="/kb/offline" role="status"
    title=${offline ? t("kb.offline.bar_title") : ""}>
    ${text && html`<span>${text}</span>`}${n > 0 && html`<span class="kbo-pend">${t("kb.unsent_marks", { n })}</span>`}
    ${offline && html`<small class="kbo-note">${t("kb.offline.bar_note")}</small>`}</a>`;
}

/** @type {Promise<any>|null} */
let pinsP = null;
off.subscribe(() => { pinsP = null; });
function usePins() {
  const [p, setP] = useState(/** @type {any} */ (null));
  useOffline();
  if (!pinsP) pinsP = off.pins();
  useEffect(() => { let gone = false; pinsP && pinsP.then((v) => { if (!gone) setP(v); }); return () => { gone = true; }; });
  return p;
}

const PLURAL = /** @type {Record<string, "maps"|"folders"|"pages"|"sessions">} */ ({ map: "maps", folder: "folders", page: "pages", session: "sessions" });

/**
 * The "Offline" pin for a map, a folder (path prefix) or a page; folders and pages also
 * take "Exclude" (stored per device; deletes what is kept).
 */
export function PinButton({ kind, id, compact = false, path = "", maps = /** @type {string[]} */ ([]) }) {
  const p = usePins();
  if (!off.currentUser() || !p) return null;
  const what = PLURAL[kind];
  const on = p[what].includes(id);
  // a page a pinned map or folder already keeps says so (pinning it too keeps it on its own)
  const byMap = kind === "page" && !on ? maps.find((m) => p.maps.includes(m)) : "";
  const byFolder = kind === "page" && !on && !byMap ? p.folders.find((f) => path === f || path.startsWith(f.replace(/\/$/, "") + "/")) : "";
  const kept = !!(byMap || byFolder);
  const exWhat = kind === "folder" ? "prefixes" : "pages";
  const ex = kind !== "map" && off.exclusions()[exWhat].includes(id);
  const toggle = (/** @type {Event} */ e) => {
    e.preventDefault(); e.stopPropagation();
    sync.pinAndSync(what, id, !on).then(() => toast(!on ? t("kb.pin.toast_on") : t("kb.pin.toast_off"), "info"));
  };
  const exclude = (/** @type {Event} */ e) => {
    e.preventDefault(); e.stopPropagation();
    if (!ex && on) off.setPin(what, id, false);
    off.setExcluded(exWhat, id, !ex).then(() => toast(!ex ? t("kb.pin.toast_ex") : t("kb.pin.toast_unex"), "info"));
  };
  const label = ex ? t("kb.pin.excluded") : on ? t("kb.pin.on") : kept ? (byMap ? t("kb.pin.kept_map") : t("kb.pin.kept_folder")) : t("kb.pin.off");
  return html`<span class=${"kbo-pin" + (on ? " on" : "") + (kept && !ex ? " kept" : "") + (ex ? " ex" : "") + (compact ? " compact" : "")}>
    <button type="button" class="kbo-pinbtn" aria-pressed=${on ? "true" : "false"} disabled=${ex} onClick=${toggle}
      title=${on ? t("kb.pin.title_on") : kept ? (byMap ? t("kb.pin.title_kept_map", { name: byMap }) : t("kb.pin.title_kept_folder", { name: byFolder })) : t("kb.pin.title_off")}>
      <svg viewBox="0 0 12 12" aria-hidden="true"><path d="M6 1v7M3 5l3 3 3-3M2 10.5h8" /></svg>${compact ? "" : html`<span class="kbo-pinlabel"> ${label}</span>`}</button>
    ${kind !== "map" && html`<button type="button" class="kbo-exbtn" aria-pressed=${ex ? "true" : "false"} onClick=${exclude}
      title=${ex ? t("kb.pin.toast_unex") : t("kb.pin.ex_title")}>${ex ? t("kb.pin.unexclude") : t("kb.pin.exclude")}</button>`}</span>`;
}

/** The "Offline" pin for a session the hub has a transcript of. */
export function PinSession({ id }) {
  const p = usePins();
  if (!off.currentUser() || !p) return null;
  const on = p.sessions.includes(id);
  return html`<button type="button" class=${"kbo-pinsess" + (on ? " on" : "")} aria-pressed=${on ? "true" : "false"}
    disabled=${off.isOffline()} title=${on ? t("kb.pin.sess_title_on") : t("kb.pin.sess_title_off")}
    onClick=${(/** @type {Event} */ e) => { e.preventDefault(); e.stopPropagation(); sync.pinAndSync("sessions", id, !on); }}>${on ? t("kb.pin.sess_on") : t("kb.pin.off")}</button>`;
}

// --- the logout guard: unsent marks are sent first, or their loss is confirmed

/** @param {HTMLFormElement} form */
async function guardedLogout(form) {
  const n = marks.pending();
  if (n > 0) {
    if (!off.isOffline()) {
      if (!confirm(t("kb.logout.send_first", { n }))) return;
      try { await off.withTimeout(marks.flush(), 15000); } catch (e) {
        if (!confirm(t("kb.logout.send_failed", { n }))) return;
      }
    } else if (!confirm(t("kb.logout.offline", { n }))) return;
  }
  const offline = off.isOffline();
  marks.clearLocal();
  await off.withTimeout(off.wipe(), 4000).catch(() => {});
  if (offline) {
    // the hub cannot be told now: the device data is gone and the hub's session ends at the next start online
    off.setLogoutPending(true);
    location.replace("/");
    return;
  }
  /** @type {any} */ (form).__madoGuarded = true;
  form.submit();
}

/** Ends the hub's session left over from a logout made offline (called once the hub answered). */
export function finishPendingLogout(/** @type {string} */ csrf) {
  if (!off.logoutPending()) return false;
  off.setLogoutPending(false);
  const f = document.createElement("form");
  f.method = "post"; f.action = "/logout";
  const i = document.createElement("input");
  i.type = "hidden"; i.name = "csrf"; i.value = csrf;
  f.append(i);
  document.body.append(f);
  /** @type {any} */ (f).__madoGuarded = true;
  f.submit();
  return true;
}

if (typeof document !== "undefined") {
  document.addEventListener("submit", (e) => {
    const f = /** @type {HTMLFormElement} */ (e.target);
    if (!f || !f.getAttribute || (f.getAttribute("action") || "") !== "/logout" || /** @type {any} */ (f).__madoGuarded) return;
    e.preventDefault();
    guardedLogout(f);
  }, true);

  // attachments offline: the stored copy (pinned pages only), else say it is not here
  document.addEventListener("click", (e) => {
    if (!off.isOffline()) return;
    const a = /** @type {HTMLElement} */ (e.target).closest && /** @type {HTMLAnchorElement|null} */ (/** @type {HTMLElement} */ (e.target).closest("a[href]"));
    const m = a && /^\/api\/kb\/pages\/([^/]+)\/attachments\/([^/#?]+)/.exec(new URL(a.href, location.href).pathname);
    if (!m) return;
    e.preventDefault(); e.stopPropagation();
    off.getBlob(decodeURIComponent(m[1]), decodeURIComponent(m[2])).then((b) => {
      if (!b) { toast(t("kb.offline.no_attachment")); return; }
      const url = URL.createObjectURL(b.blob);
      const w = window.open(url, "_blank");
      if (!w) location.href = url;
      setTimeout(() => URL.revokeObjectURL(url), 60000);
    }, () => toast(t("kb.offline.attachment_error")));
  }, true);
}
