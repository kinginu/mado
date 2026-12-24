// Shares (frozen static snapshots the hub pushes to another host): the hub's routes, thin.
import { api, get } from "../api.js";
import { t } from "../i18n.js";

/** {enabled, base_url, items: [{id, kind, ref, title, options, has_password, size, state, last_error, created_at, revoked_at, url}]} */
export const listShares = () => get("/api/shares");
/** {kind, ref, title, html?, options} → {token, sha256, size, title, warnings} */
export const previewShare = (/** @type {any} */ body) => api("POST", "/api/shares/preview", body, { timeoutMs: 120000 });
/** → {id, url, state}; 409 when the preview's token expired */
export const publishShare = (/** @type {string} */ token, /** @type {string} */ password) => api("POST", "/api/shares", { token, password });
export const revokeShare = (/** @type {string} */ id) => api("DELETE", "/api/shares/" + encodeURIComponent(id));
/** → {missing: [ids], orphans: [names]} */
export const checkShares = () => api("POST", "/api/shares/check", {});

/** The standalone document of a preview; `download` asks for it as a file. */
export const previewHref = (/** @type {string} */ token, download = false) =>
  "/share-preview/" + encodeURIComponent(token) + (download ? "?download=1" : "");

/** Where a share's source lives in mado. */
export const sourceHref = (/** @type {any} */ s) => s.kind === "session" ? "/s/" + encodeURIComponent(s.ref) : "/kb/pages/" + encodeURIComponent(s.ref);

export const fmtSize = (/** @type {number} */ n) => n < 1024 ? n + " B" : n < 1 << 20 ? Math.round(n / 1024) + " KB" : (n / (1 << 20)).toFixed(1) + " MB";

export const stateName = (/** @type {string} */ s) => ({ uploading: t("share.state.uploading"), live: t("share.state.live"), failed: t("share.state.failed"),
  revoked: t("share.state.revoked"), revoke_failed: t("share.state.revoke_failed") })[s] || s;

/** The sentence of a warning from the hub or from rendering, with its detail (a name, a caption) after it. */
export function warningText(/** @type {{code: string, detail?: string}} */ w) {
  const msg = ({
    label_ask: t("share.warn.label_ask"), label_never: t("share.warn.label_never"), scope_unrecorded: t("share.warn.scope_unrecorded"),
    restricted_reads: t("share.warn.restricted_reads"), vault_releases: t("share.warn.vault_releases"),
    diagram_failed: t("share.warn.diagram_failed"), diagram_too_large: t("share.warn.diagram_too_large"), image_failed: t("share.warn.image_failed"),
    image_too_large: t("share.warn.image_too_large"), widget_omitted: t("share.warn.widget_omitted"), math_failed: t("share.warn.math_failed"),
    images_omitted: t("share.warn.images_omitted"), browser_omitted: t("share.warn.browser_omitted"), private_links: t("share.warn.private_links"), pages_hidden: t("share.warn.pages_hidden"),
  })[w.code] || t("share.warn.unknown", { code: w.code });
  return w.detail ? t("share.warn.with_detail", { msg, d: w.detail }) : msg;
}

/** Warnings that need an explicit confirmation before publishing. */
export const STRONG = new Set(["label_never", "scope_unrecorded", "vault_releases"]);

/** Copies text to the clipboard; false when the browser refused. */
export async function copyText(/** @type {string} */ s) {
  try { await navigator.clipboard.writeText(s); return true; } catch (e) { return false; }
}
