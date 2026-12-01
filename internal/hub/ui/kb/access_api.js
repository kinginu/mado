// Fetch wrappers for the access settings routes (DESIGN §33.19). Owned by the ai-tools track.
import { get, api } from "../api.js";

const enc = encodeURIComponent;

export const getAccess = () => get("/api/kb/access");
/** @param {string} type @param {string} label "" resets to the default */
export const setTypeLabel = (type, label) => api("PUT", "/api/kb/access/types/" + enc(type), { label });
/** @param {string} map */
export const getBranches = (map) => get("/api/kb/access/maps/" + enc(map) + "/branches");
/** @param {string} map @param {string} item @param {string} label "" removes it */
export const setBranchLabel = (map, item, label) => api("PUT", "/api/kb/access/maps/" + enc(map) + "/branches/" + enc(item), { label });
/** @param {{provider: string, subject_kind: string, subject: string, effect: string}} rule effect "" deletes it */
export const setProviderRule = (rule) => api("PUT", "/api/kb/access/providers", rule);
/** @param {number} [limit] */
export const getAudit = (limit = 50) => get("/api/kb/access/audit?limit=" + limit);
