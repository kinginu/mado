// Projects (DESIGN §37.3): the list for the home, one project with its sessions, its
// defaults, and starting a chat or a code session that belongs to it.
import { get, api } from "../api.js";
import { delEntries } from "./offline.js";

const P = (/** @type {string} */ id) => "/api/kb/projects/" + encodeURIComponent(id);

export const listProjects = () => get("/api/kb/projects");
export const getProject = (/** @type {string} */ id) => get(P(id));
export const putSettings = (/** @type {string} */ id, /** @type {any} */ s) => api("PUT", P(id) + "/settings", s);
export const setSessionProject = (/** @type {string} */ sid, /** @type {string} */ project) => api("PATCH", "/api/sessions/" + sid, { project });
export const setSessionHome = (/** @type {string} */ sid, /** @type {string} */ home) => api("PATCH", "/api/sessions/" + sid, { home });
export const setSessionContext = (/** @type {string} */ sid, /** @type {any[]} */ context) => api("PATCH", "/api/sessions/" + sid, { context });

/** The SPA path of a project page with a session open in its panel. */
export function projectHref(/** @type {string} */ id, sid = "") {
  return "/kb/pages/" + encodeURIComponent(id) + (sid ? "?s=" + encodeURIComponent(sid) : "");
}

/**
 * Starts a chat in a project with its defaults (else the hub's: Claude Code when a chat
 * worker is up, else the default light model) and returns the session id.
 */
export async function startProjectChat(/** @type {any} */ me, /** @type {string} */ project, /** @type {any} */ settings = {}, /** @type {any[]|null} */ context = null, home = "") {
  const cc = (me && me.claude_chat) || {};
  const backend = settings.chat_backend || (cc.available ? cc.default_backend || "claude" : "light");
  let body;
  if (backend === "claude") {
    body = { kind: "chat", backend: "claude", profile: settings.chat_profile || cc.default_profile || "subscription", main_model: settings.chat_model || "" };
  } else {
    let model = settings.chat_model || "";
    if (!model) {
      const r = await get("/api/chat/models");
      const d = (r.models || []).find((/** @type {any} */ m) => m.default) || (r.models || [])[0];
      model = d ? d.name : "";
    }
    body = { kind: "chat", backend: "light", model };
  }
  const where = home ? { home } : { project }; // a folder home (DESIGN §41.2) or a project
  const r = await api("POST", "/api/sessions", context ? { ...body, ...where, context } : { ...body, ...where });
  return /** @type {string} */ (r.id);
}

/** Starts a code session in a project on the given machine and directory. */
export async function startProjectCode(/** @type {string} */ project, /** @type {string} */ machine, /** @type {string} */ cwd) {
  const r = await api("POST", "/api/sessions", { kind: "code", machine, cwd, profile: "subscription", project });
  return /** @type {string} */ (r.id);
}

// Archives (DESIGN §38.5): the dry run, archive, delete, the list and restore.
export const archivePlan = (/** @type {string} */ id, /** @type {string} */ scope) => get(P(id) + "/archive?scope=" + encodeURIComponent(scope));
export const archiveProject = (/** @type {string} */ id, /** @type {string} */ scope) => api("POST", P(id) + "/archive", { scope });
export const deleteProject = (/** @type {string} */ id, /** @type {string} */ confirm, /** @type {boolean} */ bundle) => api("POST", P(id) + "/delete", { confirm, bundle });
export const listArchives = () => get("/api/kb/archives");
export const restoreArchive = (/** @type {string} */ id) => api("POST", "/api/kb/archives/" + encodeURIComponent(id) + "/restore", {});
export const archivedRef = (/** @type {string} */ kind, /** @type {string} */ ref) => get("/api/kb/archived/" + kind + "/" + encodeURIComponent(ref));

/** Drops the stored lists (and the given pages) so the views read them fresh after an archive or a restore. */
export function forgetLists(/** @type {string[]} */ pageIDs = []) {
  /** @type {[string, string][]} */
  const pairs = [["pages", ""], ["folders", ""], ["unread", "|0"], ["unread", "|1"], ["ksessions", ""]];
  for (const id of pageIDs) pairs.push(["page", id], ["records", id], ["prov", id]);
  return delEntries(pairs).catch(() => {});
}
