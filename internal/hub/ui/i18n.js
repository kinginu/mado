// The UI's own words (DESIGN §37.1): t(key, params) looks a key up in the chosen locale's
// table, then in English, then returns the key. Page content is never translated here.
import en from "./locales/en.js";
import ja from "./locales/ja.js";

/** The locales the settings page offers; the name is in its own language. */
export const LOCALES = [{ id: "en", name: "English" }, { id: "ja", name: "日本語" }];
/** @type {Record<string, Record<string, any>>} */
const TABLES = { en, ja };
const LS_KEY = "mado.locale";

let cur = "en";
/** @type {Set<() => void>} */
const listeners = new Set();

function stored() {
  try { return localStorage.getItem(LS_KEY) || ""; } catch (e) { return ""; }
}

/** The current locale id ("en" or "ja"). */
export function locale() { return cur; }

/** Switches the locale (unknown ids fall back to English) and tells the listeners. */
export function setLocale(/** @type {string} */ id, remember = true) {
  const next = TABLES[id] ? id : "en";
  if (remember) { try { localStorage.setItem(LS_KEY, next); } catch (e) { /* private mode */ } }
  document.documentElement.lang = next;
  if (next === cur) return;
  cur = next;
  for (const f of [...listeners]) { try { f(); } catch (e) { console.error(e); } }
}

/** Calls fn after every locale change; returns the unsubscribe function. */
export function onLocale(/** @type {() => void} */ fn) { listeners.add(fn); return () => { listeners.delete(fn); }; }

/** The locale this device used last, before the hub has answered. */
export function initLocale() { setLocale(stored() || "en", false); }

const plurals = new Map();
function pluralRule(/** @type {string} */ loc) {
  let p = plurals.get(loc);
  if (!p) { p = new Intl.PluralRules(loc); plurals.set(loc, p); }
  return p;
}

/**
 * The text for key: `{name}` in the message is replaced by params.name. A message may be
 * an object of plural forms ({one, other}, chosen by params.n through Intl.PluralRules).
 * @param {string} key
 * @param {Record<string, any>} [params]
 * @returns {string}
 */
export function t(key, params) {
  let m = TABLES[cur][key];
  let loc = cur;
  if (m === undefined) { m = en[key]; loc = "en"; }
  if (m === undefined) return key;
  if (typeof m === "object") {
    const n = params && typeof params.n === "number" ? params.n : 0;
    m = m[pluralRule(loc).select(n)] ?? m.other ?? "";
  }
  if (!params) return m;
  return m.replace(/\{(\w+)\}/g, (/** @type {string} */ all, /** @type {string} */ k) =>
    params[k] === undefined || params[k] === null ? all : typeof params[k] === "number" ? fmtNum(params[k]) : String(params[k]));
}

/** Whether a key has a message in English (for optional labels such as page types). */
export function has(/** @type {string} */ key) { return en[key] !== undefined; }

/** A number in the locale's digits and grouping. */
export function fmtNum(/** @type {number} */ n, /** @type {Intl.NumberFormatOptions} */ opts = {}) {
  return new Intl.NumberFormat(cur, opts).format(n);
}

/** A date or time (Date, ms or ISO text) through Intl.DateTimeFormat. */
export function fmtDate(/** @type {Date|number|string} */ d, /** @type {Intl.DateTimeFormatOptions} */ opts = { dateStyle: "medium" }) {
  const v = d instanceof Date ? d : new Date(d);
  if (isNaN(v.getTime())) return "";
  return new Intl.DateTimeFormat(cur, opts).format(v);
}

/** "5 min ago", "yesterday", "3 days ago": the time since `d` (ms, ISO or Date), coarse. */
export function fmtAgo(/** @type {Date|number|string} */ d, now = Date.now()) {
  const v = (d instanceof Date ? d : new Date(d)).getTime();
  if (isNaN(v)) return "";
  const s = Math.round((v - now) / 1000);
  const rtf = new Intl.RelativeTimeFormat(cur, { numeric: "auto" });
  const a = Math.abs(s);
  if (a < 60) return rtf.format(0, "second");
  if (a < 3600) return rtf.format(Math.round(s / 60), "minute");
  if (a < 86400) return rtf.format(Math.round(s / 3600), "hour");
  if (a < 86400 * 30) return rtf.format(Math.round(s / 86400), "day");
  return fmtDate(v, { dateStyle: "medium" });
}

/** A list joined the locale's way ("a, b and c"). */
export function fmtList(/** @type {string[]} */ xs) {
  try { return new Intl.ListFormat(cur, { style: "short", type: "conjunction" }).format(xs); } catch (e) { return xs.join(", "); }
}
