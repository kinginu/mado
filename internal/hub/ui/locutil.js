// Location helpers (DESIGN §30.12): the feature probe, stay and trip wording, times
// in a record's zone.
import { get } from "./api.js";
import { fmtDurationShort } from "./recutil.js";

/** @type {Promise<any>|null} */
let statusP = null;

/** GET /api/loc/status, or null when the hub has the location history off (404). */
export function loadLocStatus(force = false) {
  if (force || !statusP) {
    statusP = get("/api/loc/status").catch((e) => {
      statusP = null;
      if (e.status === 404) return null;
      throw e;
    });
  }
  return statusP;
}

export const modes = {
  walking: { icon: "🚶", label: "Walking", color: "#2f9e5b" },
  running: { icon: "🏃", label: "Running", color: "#2f9e5b" },
  cycling: { icon: "🚲", label: "Cycling", color: "#1c9aa6" },
  driving: { icon: "🚗", label: "Driving", color: "#3b6fd6" },
  transit: { icon: "🚆", label: "Transit", color: "#9b59c9" },
  flying: { icon: "✈️", label: "Flying", color: "#7d7a73", dashed: true },
  boat: { icon: "⛴️", label: "Boat", color: "#1c7fb8" },
  unknown: { icon: "🧭", label: "Moving", color: "#7d7a73", dashed: true },
};

export const modeOf = (/** @type {string} */ m) => /** @type {any} */ (modes)[m] || modes.unknown;

export const placeKinds = ["home", "work", "gym", "other"];

/** "850 m", "12.3 km". */
export function fmtDistance(/** @type {number} */ m) {
  if (typeof m !== "number" || !isFinite(m)) return "";
  if (m < 1000) return Math.round(m) + " m";
  return (m < 10000 ? (m / 1000).toFixed(1) : Math.round(m / 1000).toString()) + " km";
}

/** The YYYY-MM-DD and HH:MM of an instant in a zone. */
export function partsIn(/** @type {string|number} */ t, /** @type {string} */ tz) {
  const d = new Date(t);
  if (isNaN(d.getTime())) return { date: "", clock: "" };
  try {
    const f = new Intl.DateTimeFormat("en-CA", { timeZone: tz || undefined, year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
    const p = Object.fromEntries(f.formatToParts(d).map((x) => [x.type, x.value]));
    return { date: `${p.year}-${p.month}-${p.day}`, clock: `${p.hour}:${p.minute}` };
  } catch (e) {
    return { date: d.toISOString().slice(0, 10), clock: d.toISOString().slice(11, 16) };
  }
}

/** A stay or trip's span as seen from one day: start and end clocks, and whether it runs over the day's edges. */
export function spanOn(/** @type {any} */ v, /** @type {string} */ date) {
  const end = v.data && v.data.end ? partsIn(v.data.end, v.tz) : { date: "", clock: "" };
  return {
    start: v.time.slice(11, 16), startDate: v.date, end: end.clock, endDate: end.date,
    before: v.date < date, after: !!end.date && end.date > date,
    duration: typeof (v.data && v.data.duration) === "number" ? fmtDurationShort(v.data.duration) : "",
  };
}

export const isLocType = (/** @type {string} */ t) => t === "stay" || t === "trip";
