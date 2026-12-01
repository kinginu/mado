// Notifications in Settings (DESIGN §31.10): this device's Web Push subscription and
// the user's devices; on iPhone only the Home Screen app, permission only from a tap.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { api, get } from "../api.js";
import { toast } from "./toast.js";
import { fmtTime } from "../util.js";

function keyBytes(/** @type {string} */ s) {
  const b = atob((s + "=".repeat((4 - (s.length % 4)) % 4)).replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(b, (c) => c.charCodeAt(0));
}

/** "iPhone · Safari": a label the user recognises in the device list. */
export function deviceName(/** @type {string} */ ua) {
  const os = /iPhone/.test(ua) ? "iPhone" : /iPad/.test(ua) ? "iPad" : /Android/.test(ua) ? "Android"
    : /Macintosh/.test(ua) ? "Mac" : /Windows/.test(ua) ? "Windows" : /Linux/.test(ua) ? "Linux" : "Device";
  const br = /Edg\//.test(ua) ? "Edge" : /Firefox\//.test(ua) ? "Firefox" : /Chrome\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : "Browser";
  return os + " · " + br;
}

const isIOS = () => /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
const standalone = () => matchMedia("(display-mode: standalone)").matches || /** @type {any} */ (navigator).standalone === true;
const supported = () => "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
const msTime = (/** @type {number} */ ms) => (ms ? fmtTime(new Date(ms).toISOString()) : "never");

/** The service worker's registration, or null when it does not come up. */
function registration() {
  return Promise.race([navigator.serviceWorker.ready, new Promise((res) => setTimeout(() => res(null), 4000))]);
}

export function PushSettings() {
  const [info, setInfo] = useState(/** @type {any} */ (null));
  const [sub, setSub] = useState(/** @type {PushSubscription|null} */ (null));
  const [perm, setPerm] = useState(supported() ? Notification.permission : "unsupported");
  const [busy, setBusy] = useState(false);
  const load = useCallback(() => get("/api/push").then(setInfo, () => setInfo({ enabled: false })), []);
  useEffect(() => {
    load();
    if (!supported()) return;
    registration().then((r) => r && /** @type {any} */ (r).pushManager.getSubscription()).then((s) => {
      setSub(s || null);
      // Keep the hub's copy current (it may have pruned it, or the keys changed).
      if (s && Notification.permission === "granted") api("POST", "/api/push/subscriptions", { ...s.toJSON(), device: deviceName(navigator.userAgent) }).then(load, () => {});
    }, () => {});
  }, []);
  if (!info) return null;
  if (!info.enabled) {
    return html`<section class="card"><h3 class="section-h first">Notifications</h3>
      <p class="small muted">Off on this hub (<code>[push] enabled = false</code>).</p></section>`;
  }
  // Called straight from the tap: iOS refuses a permission request made later.
  const enable = async () => {
    setBusy(true);
    try {
      const p = await Notification.requestPermission();
      setPerm(p);
      if (p !== "granted") { toast(p === "denied" ? "Notifications are blocked for mado in this browser" : "Not allowed"); return; }
      const reg = /** @type {any} */ (await registration());
      if (!reg) { toast("The app's service worker is not running; reload and try again"); return; }
      const s = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(info.public_key) });
      await api("POST", "/api/push/subscriptions", { ...s.toJSON(), device: deviceName(navigator.userAgent) });
      setSub(s);
      toast("This device gets notifications now", "info");
      load();
    } catch (e) {
      toast(/** @type {any} */ (e).message || "could not turn notifications on");
    } finally { setBusy(false); }
  };
  const disable = async () => {
    if (!sub) return;
    setBusy(true);
    try {
      await api("POST", "/api/push/unsubscribe", { endpoint: sub.endpoint });
      await sub.unsubscribe();
      setSub(null);
      load();
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const test = async (/** @type {string} */ id) => {
    try {
      await api("POST", "/api/push/test", id ? { id } : {});
      toast("Test sent; it should arrive within seconds", "info");
      setTimeout(load, 4000);
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const remove = async (/** @type {string} */ id) => {
    try { await api("DELETE", `/api/push/subscriptions/${encodeURIComponent(id)}`); load(); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const devices = info.subscriptions || [];
  let here;
  if (!supported()) {
    here = isIOS() && !standalone()
      ? html`<div class="notice">On iPhone and iPad, notifications work only in the app on the Home Screen. In Safari tap
          <strong>Share</strong> → <strong>Add to Home Screen</strong>, open mado from the new icon, then come back to Settings.</div>`
      : html`<div class="notice">This browser cannot receive Web Push notifications.</div>`;
  } else if (perm === "denied") {
    here = html`<div class="notice bad">Notifications are blocked for mado. Allow them in the browser's site settings
      ${isIOS() ? "(Settings → Notifications → mado)" : ""}, then reload this page.</div>`;
  } else if (sub && perm === "granted") {
    here = html`<p class="small">This device gets mado's notifications.</p>
      <div class="buttons"><button type="button" class="secondary" disabled=${busy} onClick=${() => test("")}>Send test notification</button>
        <button type="button" class="secondary" disabled=${busy} onClick=${disable}>Turn off on this device</button></div>`;
  } else {
    here = html`<p class="small muted">Get a notification on this device when an action waits for your approval.
      ${isIOS() ? " The browser asks for permission once you tap the button." : ""}</p>
      <div class="buttons"><button type="button" disabled=${busy} onClick=${enable}>Turn on notifications on this device</button></div>`;
  }
  return html`<section class="card push-card">
    <h3 class="section-h first">Notifications</h3>
    <p class="small muted">A notification says only that an approval waits (and that a reply is ready), with the chat's title:
      never what the action is, amounts, links or anything else from the request.</p>
    ${here}
    <h4 class="sub-h">Devices</h4>
    ${devices.length === 0 ? html`<div class="muted small">none</div>` : html`<ul class="push-devices">${devices.map((d) => html`<li key=${d.id}>
      <div><strong>${d.device || d.host}</strong> <span class="muted small">${d.host} · added ${msTime(d.created_at)}</span></div>
      <div class="muted small">last delivered ${msTime(d.last_success_at)}${d.last_error ? html` · <span class="err-text">${d.last_error}</span>` : ""}</div>
      <div class="buttons"><button type="button" class="secondary small-btn" onClick=${() => test(d.id)}>Test</button>
        <button type="button" class="deny small-btn" onClick=${() => remove(d.id)}>Remove</button></div>
    </li>`)}</ul>`}
  </section>`;
}
