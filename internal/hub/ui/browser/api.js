// The browser's API calls (DESIGN §36.13): every HTTP route the panel and the settings
// page use, with §36's shapes. The live socket is live.js.
import { api, get } from "../api.js";

/** @param {string} sid */
export const sessionBrowser = (sid) => get("/api/sessions/" + encodeURIComponent(sid) + "/browser");
/** @param {string} sid */
export const startBrowser = (sid) => api("POST", "/api/sessions/" + encodeURIComponent(sid) + "/browser/start", {});
/** @param {string} sid */
export const removeSite = (sid, site) =>
  api("DELETE", "/api/sessions/" + encodeURIComponent(sid) + "/browser/sites/" + encodeURIComponent(site));

export const stopBrowser = (sid) => api("POST", "/api/sessions/" + encodeURIComponent(sid) + "/browser/stop", {});
/** @param {string} sid @param {"human"|"agent"} control @param {string} [note] */
export const setControl = (sid, control, note) =>
  api("POST", "/api/sessions/" + encodeURIComponent(sid) + "/browser/control", note ? { control, note } : { control });
/** @param {string} sid @param {number} [before] the oldest entry's id shown @param {number} [limit] */
export const actionLog = (sid, before, limit = 50) =>
  get("/api/sessions/" + encodeURIComponent(sid) + "/browser/actions?limit=" + limit + (before ? "&before=" + before : ""));
/** @param {string} sid @param {{on: boolean, allow?: string[]}} browser */
export const setSessionBrowser = (sid, browser) => api("PATCH", "/api/sessions/" + encodeURIComponent(sid), { browser });

export const browserSettings = () => get("/api/browser");
/** @param {any} settings */
export const putSettings = (settings) => api("PUT", "/api/browser/settings", settings);
/** @param {"allow"|"deny"} list @param {string} pattern */
export const addDomain = (list, pattern) => api("POST", "/api/browser/domains", { list, pattern });
/** @param {"allow"|"deny"} list @param {string} pattern */
export const removeDomain = (list, pattern) =>
  api("DELETE", "/api/browser/domains/" + list + "/" + encodeURIComponent(pattern));
export const stopInstance = () => api("POST", "/api/browser/stop", {});
export const clearProfile = () => api("POST", "/api/browser/clear-profile", { confirm: "clear" });
export const destinations = () => get("/api/browser/destinations");
/** @param {string} [sid] */
export const downloads = (sid) => get("/api/browser/downloads" + (sid ? "?session_id=" + encodeURIComponent(sid) : ""));
/** @param {string} id @param {string} sid */
export const attachDownload = (id, sid) =>
  api("POST", "/api/browser/downloads/" + encodeURIComponent(id) + "/attach", { session_id: sid });

/** The chat's pending browser approvals (the §31 requests of browser_* tools). @param {string} sid */
export const pendingApprovals = (sid) => get("/api/approvals").then((r) =>
  (r.approvals || []).filter((/** @type {any} */ a) => a.session_id === sid && a.state === "pending" && String(a.tool).startsWith("browser_")));
/** The chat's files (for a page's file chooser). @param {string} sid */
export const chatFiles = (sid) => get("/api/sessions/" + encodeURIComponent(sid)).then((r) => r.files || []);

/** A domain pattern as §36.8 rule 1 takes it: example.com or *.example.com (the hub normalises). */
export function validPattern(/** @type {string} */ p) {
  return /^(\*\.)?([a-z0-9¡-￿]([a-z0-9¡-￿-]{0,61}[a-z0-9¡-￿])?\.)+[a-z¡-￿][a-z0-9¡-￿-]{0,62}$/i.test(p) ||
    /^\d{1,3}(\.\d{1,3}){3}$/.test(p);
}
