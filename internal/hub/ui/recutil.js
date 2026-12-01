// Records helpers (DESIGN §29.9): the type list, dates in a zone, value formatting.
import { get } from "./api.js";

/** @type {Promise<any>|null} */
let typesP = null;

/** GET /api/record-types, shared by the records pages until a type changes. */
export function loadTypes(force = false) {
  if (force || !typesP) {
    typesP = get("/api/record-types");
    typesP.catch(() => { typesP = null; });
  }
  return typesP;
}

export function invalidateTypes() { typesP = null; }

/** name -> type definition */
export function typeMap(/** @type {any[]} */ types) {
  /** @type {Record<string, any>} */
  const m = {};
  for (const t of types || []) m[t.name] = t;
  return m;
}

const pad = (/** @type {number} */ n) => String(n).padStart(2, "0");

/** Today's YYYY-MM-DD in an IANA zone (the browser's when tz is empty or unknown). */
export function todayIn(/** @type {string} */ tz) {
  const d = new Date();
  try {
    const parts = new Intl.DateTimeFormat("en-US", { timeZone: tz || undefined, year: "numeric", month: "2-digit", day: "2-digit" })
      .formatToParts(d);
    const p = (/** @type {string} */ k) => (parts.find((x) => x.type === k) || {}).value;
    return `${p("year")}-${p("month")}-${p("day")}`;
  } catch (e) {
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
  }
}

/** The browser's IANA zone, "" when unknown. */
export function browserZone() {
  try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (e) { return ""; }
}

export const isDate = (/** @type {string} */ s) => /^\d{4}-\d{2}-\d{2}$/.test(s || "");

/** A YYYY-MM-DD moved by n days. */
export function addDays(/** @type {string} */ date, /** @type {number} */ n) {
  const d = new Date(date + "T12:00:00Z");
  d.setUTCDate(d.getUTCDate() + n);
  return d.toISOString().slice(0, 10);
}

/** "Sun 22 Nov 2026" (long) or "22 Nov" (short) for a YYYY-MM-DD. */
export function fmtDay(/** @type {string} */ date, long = true) {
  if (!isDate(date)) return date || "";
  const d = new Date(date + "T12:00:00Z");
  const o = long ? { weekday: "short", day: "numeric", month: "short", year: "numeric", timeZone: "UTC" }
    : { day: "numeric", month: "short", timeZone: "UTC" };
  return d.toLocaleDateString("en-GB", /** @type {any} */ (o));
}

/** The local HH:MM of a record's RFC 3339 time (already in the record's zone). */
export function recClock(/** @type {string} */ time) {
  return (time || "").slice(11, 16);
}

/** Whole seconds as "1h30m", "45m", "1m30s", "0s" (Go-style, which the API accepts back). */
export function fmtDuration(/** @type {number} */ s) {
  s = Math.round(Number(s) || 0);
  const neg = s < 0 ? "-" : "";
  s = Math.abs(s);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), r = s % 60;
  const out = (h ? h + "h" : "") + (m ? m + "m" : "") + (r ? r + "s" : "");
  return neg + (out || "0s");
}

/** A duration for reading, rounded as the hub's summaries are: "50s", "7m20s" below ten
 * minutes, "45m" and "3h15m" to the minute, "2d4h" to the hour from a day. */
export function fmtDurationShort(/** @type {number} */ s) {
  s = Math.round(Number(s) || 0);
  if (s < 0) return "-" + fmtDurationShort(-s);
  if (s < 60) return s + "s";
  if (s < 600) return Math.floor(s / 60) + "m" + (s % 60 ? (s % 60) + "s" : "");
  const mins = Math.floor((s + 30) / 60);
  if (mins < 24 * 60) {
    const h = Math.floor(mins / 60), m = mins % 60;
    return (h ? h + "h" : "") + (m || !h ? m + "m" : "");
  }
  const hours = Math.floor((s + 1800) / 3600), d = Math.floor(hours / 24), h = hours % 24;
  return d + "d" + (h ? h + "h" : "");
}

export function fmtNumber(/** @type {number} */ x) {
  return Number(x).toLocaleString("en-US", { maximumFractionDigits: 2 });
}

export const fieldLabel = (/** @type {any} */ f) => f.label || f.key;

/** A field that holds ids of uploaded files (the meal type's photo_file_ids). */
export function isFileField(/** @type {any} */ f) {
  return (f.type === "list" && f.of === "text" && /file_ids$/.test(f.key)) || (f.type === "text" && /file_id$/.test(f.key));
}

/** Coordinates and ids (lat, start_lon, place_id, …): the form folds them away. */
export function isTechField(/** @type {any} */ f) {
  return !isFileField(f) && /^(lat|lon)$|_(lat|lon)$|(^|_)id$/.test(f.key);
}

const rfc3339 = /^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/;

/** A value as text for tables and history: units, durations (rounded unless exact), yes/no, lists joined. */
export function fmtValue(/** @type {any} */ f, /** @type {any} */ v, exact = false) {
  if (v === null || v === undefined || v === "") return "";
  switch (f.type) {
    case "number":
    case "integer":
      return typeof v === "number" ? fmtNumber(v) + (f.unit ? " " + f.unit : "") : String(v);
    case "duration":
      return typeof v === "number" ? (exact ? fmtDuration(v) : fmtDurationShort(v)) : String(v);
    case "bool":
      return v ? "yes" : "no";
    case "list": {
      if (!Array.isArray(v)) return String(v);
      if (isFileField(f)) return v.length === 1 ? "1 photo" : `${v.length} photos`;
      if (f.fields) {
        const first = f.fields.find((/** @type {any} */ x) => x.type === "text");
        const names = first ? v.map((/** @type {any} */ e) => e && e[first.key]).filter(Boolean) : [];
        return names.length ? names.join(", ") : `${v.length} ${v.length === 1 ? "entry" : "entries"}`;
      }
      return v.map((/** @type {any} */ e) => fmtValue({ ...f, type: f.of }, e, exact)).join(", ");
    }
    case "object":
      if (!v || typeof v !== "object") return String(v);
      return (f.fields || []).map((/** @type {any} */ x) => {
        const s = fmtValue(x, v[x.key], exact);
        return s && `${fieldLabel(x)}: ${s}`;
      }).filter(Boolean).join(" · ");
    default:
      // An RFC 3339 time in a text field (a stay's end) reads as its own local date and clock.
      if (f.type === "text" && typeof v === "string" && rfc3339.test(v)) {
        const m = /** @type {RegExpExecArray} */ (rfc3339.exec(v));
        return `${fmtDay(m[1], false)} ${m[2]}`;
      }
      return String(v);
  }
}

/** Editor kinds as people read them in the history. */
export const editorText = { user: "you", assistant: "assistant", import: "import", job: "job" };
