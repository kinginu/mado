// Fetch wrappers for the knowledge routes (DESIGN §33.11). Owned by K0; each track adds
// the wrappers of its own routes in its own module rather than here.
import { get, api } from "../api.js";
import * as off from "./offline_fetch.js"; // reads through the offline store (DESIGN §33.22)

const enc = encodeURIComponent;

/** @param {string} [q] */
export const listItems = off.listItems;
/** @param {string} id */
export const getItem = off.getItem;
/** @param {string} id @param {any} patch */
export const patchItem = (id, patch) => api("PATCH", "/api/kb/items/" + enc(id), patch);

/** @param {number} [since] server milliseconds from the last cursor */
export const getMarks = (since = 0) => get("/api/kb/marks" + (since ? "?since=" + since : ""));
/** @param {{read?: any[], understanding?: any[], positions?: any[], bookmarks?: any[]}} batch */
export const postMarks = (batch) => api("POST", "/api/kb/marks", batch);

/** @param {number} [min] */
export const sharedItems = off.sharedItems;
export const itemsWithoutPage = () => get("/api/kb/aggregate/no-page");
export const pagesOnNoMap = () => get("/api/kb/aggregate/no-map");
/** @param {number} [limit] */
export const itemsByRelations = (limit = 100) => get("/api/kb/aggregate/relations?limit=" + limit);
/** @param {string} mapID */
export const mapCounts = off.mapCounts;
