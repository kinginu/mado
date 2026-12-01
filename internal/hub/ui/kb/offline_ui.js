// The offline track's pieces in other views (DESIGN §33.22): the freshness indicator, the
// pin controls (「この端末に保存」), the session pin, the notice for views that need the hub,
// the logout guard for unsent marks and opening stored attachments offline.
import { html, useState, useEffect } from "../lib.js";
import { toast } from "../components/toast.js";
import * as off from "./offline.js";
import * as sync from "./offline_sync.js";
import * as marks from "./marks.js";

const p2 = (/** @type {number} */ n) => String(n).padStart(2, "0");
/** Unix ms as "12/01 18:20". */
export function fmtSync(/** @type {number} */ ms) {
  if (!ms) return "未同期";
  const d = new Date(ms);
  return `${p2(d.getMonth() + 1)}/${p2(d.getDate())} ${p2(d.getHours())}:${p2(d.getMinutes())}`;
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
 * (「オフライン · 12/01 18:20 に同期」), a stored copy shown because the hub did not answer,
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
  if (offline) text = `オフライン · ${at} に同期`;
  else if (shown) text = `ハブに届かない · ${at} に同期した版`;
  else if (pr.running) text = `同期中 ${pr.phase}${pr.total ? ` ${pr.done}/${pr.total}` : ""}`;
  return html`<a class=${"kbo-bar" + (offline || shown ? " kbo-bar-off" : "")} href="/kb/offline" role="status"
    title=${offline ? "編集・チャット・ハブでの検索は使えない．印・しおり・理解・想起モードは使え，あとで送られる．" : ""}>
    ${text && html`<span>${text}</span>`}${n > 0 && html`<span class="kbo-pend">未送信の印 ${n} 件</span>`}
    ${offline && html`<small class="kbo-note">編集・チャット・ハブ検索は使えない（印・しおりは使える）</small>`}</a>`;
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
 * 「この端末に保存」 for a map, a folder (path prefix) or a page; folders and pages also
 * take 「この端末に残さない」 (stored per device; deletes what is kept).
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
    sync.pinAndSync(what, id, !on).then(() => toast(!on ? "この端末に保存する（同期中）" : "端末への保存をやめた", "info"));
  };
  const exclude = (/** @type {Event} */ e) => {
    e.preventDefault(); e.stopPropagation();
    if (!ex && on) off.setPin(what, id, false);
    off.setExcluded(exWhat, id, !ex).then(() => toast(!ex ? "この端末に残さない（保存分は消した）" : "この端末に残してよい", "info"));
  };
  const label = ex ? "端末に残さない" : on ? "端末に保存済み" : kept ? (byMap ? "地図の保存で端末にある" : "フォルダの保存で端末にある") : "この端末に保存";
  return html`<span class=${"kbo-pin" + (on ? " on" : "") + (kept && !ex ? " kept" : "") + (ex ? " ex" : "") + (compact ? " compact" : "")}>
    <button type="button" class="kbo-pinbtn" aria-pressed=${on ? "true" : "false"} disabled=${ex} onClick=${toggle}
      title=${on ? "オフライン用の保存をやめる" : kept ? (byMap ? "地図「" + byMap + "」" : "フォルダ「" + byFolder + "」") + "を保存しているので，このページも端末にある．押すとページ自体も保存する" : "オフラインでも読めるよう，この端末に保存して同期する"}>
      <svg viewBox="0 0 12 12" aria-hidden="true"><path d="M6 1v7M3 5l3 3 3-3M2 10.5h8" /></svg>${compact ? "" : html`<span class="kbo-pinlabel"> ${label}</span>`}</button>
    ${kind !== "map" && html`<button type="button" class="kbo-exbtn" aria-pressed=${ex ? "true" : "false"} onClick=${exclude}
      title=${ex ? "この端末に残してよい" : "この端末には残さない（開いても保存しない）"}>${ex ? "残してよい" : "残さない"}</button>`}</span>`;
}

/** 「この会話を端末に保存」 for a session the hub has a transcript of. */
export function PinSession({ id }) {
  const p = usePins();
  if (!off.currentUser() || !p) return null;
  const on = p.sessions.includes(id);
  return html`<button type="button" class=${"kbo-pinsess" + (on ? " on" : "")} aria-pressed=${on ? "true" : "false"}
    disabled=${off.isOffline()}
    onClick=${(/** @type {Event} */ e) => { e.preventDefault(); e.stopPropagation(); sync.pinAndSync("sessions", id, !on); }}>${on ? "端末に保存済みの会話 ✓" : "この会話を端末に保存"}</button>`;
}

// --- the logout guard: unsent marks are sent first, or their loss is confirmed

/** @param {HTMLFormElement} form */
async function guardedLogout(form) {
  const n = marks.pending();
  if (n > 0) {
    if (!off.isOffline()) {
      if (!confirm(`未送信の印が ${n} 件ある．送ってからログアウトする．`)) return;
      try { await off.withTimeout(marks.flush(), 15000); } catch (e) {
        if (!confirm(`印 ${n} 件を送れなかった．破棄してログアウトする？`)) return;
      }
    } else if (!confirm(`オフラインのため未送信の印 ${n} 件を送れない．破棄してログアウトする？`)) return;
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
      if (!b) { toast("この添付はこの端末にない（オフライン）．ページを「この端末に保存」にすると添付も保存される（1 件 10 MB まで）"); return; }
      const url = URL.createObjectURL(b.blob);
      const w = window.open(url, "_blank");
      if (!w) location.href = url;
      setTimeout(() => URL.revokeObjectURL(url), 60000);
    }, () => toast("添付を読み出せない"));
  }, true);
}
