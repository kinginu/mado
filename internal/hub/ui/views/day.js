// /day/{date}: one day's records in time order (DESIGN §29.9). Tap a record to edit
// it; Add lists the types; prev/next jump to the nearest days with records. With the
// location history on, a map of the day sits on top (DESIGN §30.12).
import { html, useState, useEffect, useCallback, useRef } from "../lib.js";
import { get, api } from "../api.js";
import { toast } from "../components/toast.js";
import { Page } from "./page.js";
import { RecordForm } from "../components/recform.js";
import { RecordEditor, DeletedLine } from "../components/records.js";
import { cx } from "../util.js";
import { loadTypes, typeMap, todayIn, browserZone, fmtDay, recClock, isDate } from "../recutil.js";
import { loadLocStatus, modeOf, fmtDistance, spanOn, placeKinds, isLocType } from "../locutil.js";
import { DayMap } from "../components/map.js";

/** Tells about a device zone that differs from the user's setting; Use sets it. */
function ZoneHint({ app }) {
  const dev = browserZone();
  const key = "mado.tzhint." + dev;
  const [hidden, setHidden] = useState(() => { try { return localStorage.getItem(key) === "no"; } catch (e) { return false; } });
  if (!dev || hidden || dev === app.me.timezone) return null;
  const use = async () => {
    try {
      Object.assign(app.me, await api("PATCH", "/api/me", { timezone: dev }));
      toast(`Time zone set to ${dev}`, "info");
      setHidden(true);
      app.navigate("/day", true);
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const no = () => { try { localStorage.setItem(key, "no"); } catch (e) { /* private mode */ } setHidden(true); };
  return html`<div class="notice warn tz-hint">Your records use ${app.me.timezone}; this device is in ${dev}.
    <span class="buttons"><button type="button" onClick=${use}>Use ${dev}</button>
    <button type="button" class="secondary" onClick=${no}>Not now</button></span></div>`;
}

/** The Add control: a list of the types, then an empty form. */
export function AddMenu({ types, onPick }) {
  const [open, setOpen] = useState(false);
  return html`<div class="add-menu">
    <button type="button" aria-expanded=${open} onClick=${() => setOpen(!open)}>+ Add</button>
    ${open && html`<div class="add-list" role="menu">${types.map((t) => html`<button key=${t.name} type="button" role="menuitem" class="add-item"
      onClick=${() => { setOpen(false); onPick(t); }}><span class="rec-icon">${t.icon || "•"}</span>${t.title}</button>`)}</div>`}
  </div>`;
}

/** "21:00 – 07:40" with the dates of ends on other days, and the duration. */
function SpanLine({ v, date }) {
  const sp = spanOn(v, date);
  return html`<span class="loc-span">
    ${sp.before && html`<span class="loc-cont" title="began on an earlier day">${fmtDay(sp.startDate, false)} </span>`}${sp.start}
    ${sp.end && html` – ${sp.after && html`<span class="loc-cont" title="ends on a later day">${fmtDay(sp.endDate, false)} </span>`}${sp.end}`}
    ${sp.duration && html`<span class="muted"> · ${sp.duration}</span>`}</span>`;
}

/** Names an unnamed stay in one step: a place at its coordinates, then the hub relabels its neighbours. */
function NamePlace({ v, onDone }) {
  const [name, setName] = useState("");
  const [kind, setKind] = useState("other");
  const [busy, setBusy] = useState(false);
  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    if (!name.trim()) return;
    setBusy(true);
    try {
      const r = await api("POST", "/api/loc/places", { name: name.trim(), kind, lat: v.data.lat, lon: v.data.lon });
      toast(`Named ${r.place.name}` + (r.relabelled ? `; ${r.relabelled} ${r.relabelled === 1 ? "record" : "records"} updated` : ""), "info");
      onDone();
    } catch (x) { toast(/** @type {any} */ (x).message); } finally { setBusy(false); }
  };
  return html`<form class="name-place" onSubmit=${save}>
    <input class="rf-input" placeholder="Name this place" aria-label="Place name" value=${name} onInput=${(e) => setName(e.currentTarget.value)} />
    <select class="rf-input" aria-label="Kind" value=${kind} onChange=${(e) => setKind(e.currentTarget.value)}>
      ${placeKinds.map((k) => html`<option key=${k} value=${k}>${k}</option>`)}</select>
    <button type="submit" disabled=${busy || !name.trim()}>${busy ? "Saving…" : "Name"}</button>
  </form>`;
}

/** A stay or trip in the day list: place or mode first, the span, the marker number. */
function LocHead({ v, date, n }) {
  const d = v.data || {};
  if (v.type === "stay") {
    return html`<span class="rec-icon loc-num" aria-hidden="true">${n}</span>
      <span class="rec-main"><span class=${d.place ? "loc-place" : "loc-place unnamed"}>${d.place || "Unnamed place"}</span>
        <span class="rec-type"><${SpanLine} v=${v} date=${date} /></span></span>`;
  }
  const m = modeOf(d.mode);
  const route = d.from_place && d.to_place ? `${d.from_place} → ${d.to_place}` : d.from_place ? `from ${d.from_place}` : d.to_place ? `to ${d.to_place}` : "";
  return html`<span class="rec-icon">${m.icon}</span>
    <span class="rec-main"><span class="loc-place">${m.label}${typeof d.distance_m === "number" && html`<span class="muted"> · ${fmtDistance(d.distance_m)}</span>`}
      ${route && html`<span class="loc-route"> · ${route}</span>`}</span>
      <span class="rec-type"><${SpanLine} v=${v} date=${date} /></span></span>`;
}

/** The location part of the day: the map config and the day (null while off or without data). */
function useLocDay(/** @type {string} */ date) {
  const [st, setSt] = useState(/** @type {any} */ (undefined)); // undefined: loading; null: off
  const [day, setDay] = useState(/** @type {any} */ (null));
  const load = useCallback(() => {
    if (!isDate(date)) return Promise.resolve();
    return loadLocStatus().then((s) => {
      setSt(s);
      if (!s) return;
      return get(`/api/loc/days/${date}`).then(setDay, () => setDay(null));
    }, () => setSt(null));
  }, [date]);
  return { st, day, load, reset: () => setDay(null) };
}

export function DayView({ app, date }) {
  const tz = app.me.timezone || "";
  const [day, setDay] = useState(/** @type {any} */ (null));
  const [types, setTypes] = useState(/** @type {any[]} */ ([]));
  const [open, setOpen] = useState(0); // the record id being edited
  const [adding, setAdding] = useState(/** @type {any} */ (null)); // a type
  const [sel, setSel] = useState(0); // the stay or trip highlighted on the map
  const loc = useLocDay(date);
  const listRef = useRef(/** @type {HTMLElement|null} */ (null));

  useEffect(() => {
    if (!isDate(date)) app.navigate("/day/" + todayIn(tz), true);
  }, [date]);
  const load = useCallback(() => {
    if (!isDate(date)) return;
    get(`/api/days/${date}`).then(setDay, (e) => toast(e.message));
    loc.load();
  }, [date]);
  useEffect(() => {
    setDay(null); setOpen(0); setAdding(null); setSel(0); loc.reset();
    load();
    loadTypes().then((r) => setTypes(r.types || []), (e) => toast(e.message));
  }, [date]);

  const tmap = typeMap(types);
  const today = todayIn(tz);
  const replace = (/** @type {any} */ v) => setDay((/** @type {any} */ d) => d && { ...d, records: d.records.map((/** @type {any} */ x) => (x.id === v.id ? v : x)) });
  const go = (/** @type {string} */ d) => d && app.navigate("/day/" + d);
  // The records, plus any stay or trip only the location day has (the two agree on
  // spans, DESIGN §30.12; this only guards a zone change), each once by id.
  const recs = day ? day.records.slice() : [];
  if (day && loc.day) {
    const have = new Set(recs.map((/** @type {any} */ v) => v.id));
    for (const v of [...(loc.day.stays || []), ...(loc.day.trips || [])]) if (!have.has(v.id)) recs.push(v);
    recs.sort((/** @type {any} */ a, /** @type {any} */ b) => a.ts - b.ts || a.id - b.id);
  }
  const stays = recs.filter((/** @type {any} */ v) => v.type === "stay" && !v.deleted_at);
  const stayNo = new Map(stays.map((/** @type {any} */ v, /** @type {number} */ i) => [v.id, i + 1]));
  const ld = loc.day;
  const showMap = !!(loc.st && loc.st.map && ld && (ld.path.length > 0 || stays.length > 0 || (ld.trips || []).length > 0));
  const pick = (/** @type {number} */ id) => {
    setSel(id);
    const el = listRef.current && listRef.current.querySelector(`[data-rec="${id}"]`);
    if (el) el.scrollIntoView({ block: "nearest", behavior: "smooth" });
  };
  const noLocSetup = loc.st && loc.st.points === 0 && loc.st.stays === 0 && (loc.st.devices || []).length === 0;

  return html`<${Page} app=${app} title=${date === today ? "Today" : "Day"}>
    <${ZoneHint} app=${app} />
    <div class="day-nav">
      <button type="button" class="secondary" disabled=${!day || !day.prev} title=${day && day.prev ? fmtDay(day.prev) : "no earlier records"}
        onClick=${() => go(day.prev)}>‹<span class="day-nav-d">${day && day.prev ? fmtDay(day.prev, false) : ""}</span></button>
      <h2 class="day-title">${fmtDay(date)}</h2>
      <button type="button" class="secondary" disabled=${!day || !day.next} title=${day && day.next ? fmtDay(day.next) : "no later records"}
        onClick=${() => go(day.next)}><span class="day-nav-d">${day && day.next ? fmtDay(day.next, false) : ""}</span>›</button>
    </div>
    <div class="day-tools">
      <button type="button" class="secondary" disabled=${date === today} onClick=${() => go(today)}>Today</button>
      <input type="date" class="day-pick" aria-label="Go to date" value=${date} onChange=${(e) => go(e.currentTarget.value)} />
      <span class="spacer"></span>
      <${AddMenu} types=${types} onPick=${(t) => { setOpen(0); setAdding(t); }} />
    </div>
    ${showMap && html`<${DayMap} cfg=${loc.st.map} day=${ld} stays=${stays} selected=${sel} onSelect=${pick} />`}
    ${adding && html`<div class="card rec-new">
      <div class="rec-new-h"><span class="rec-icon">${adding.icon || "•"}</span> New ${adding.title.toLowerCase()}</div>
      <${RecordForm} key=${adding.name} t=${adding} date=${date} tz=${tz} onCancel=${() => setAdding(null)}
        onSaved=${(v) => { setAdding(null); if (v.date !== date) go(v.date); else load(); }} />
    </div>`}
    ${!day ? html`<div class="muted">Loading…</div>`
      : recs.length === 0 && !adding ? html`<div class="empty-day muted">Nothing recorded on this day.<br />
          <span class="small">Tell mado in a chat (“I weighed 72.4 kg”), or use Add.</span></div>`
      : html`<ul class="list rec-list" ref=${listRef}>${recs.map((/** @type {any} */ v) => {
          const t = tmap[v.type];
          if (v.deleted_at) return html`<li key=${v.id} class="rec deleted"><${DeletedLine} v=${v} t=${t} onChange=${replace} /></li>`;
          const isOpen = open === v.id;
          const lt = isLocType(v.type);
          const cont = v.date !== date;
          return html`<li key=${v.id} data-rec=${v.id} class=${cx("rec", isOpen && "open", lt && "loc", sel === v.id && "sel", cont && "cont")}>
            <button type="button" class="rec-head" aria-expanded=${isOpen}
              onClick=${() => { setAdding(null); setOpen(isOpen ? 0 : v.id); if (lt) setSel(v.id); }}>
              ${lt ? html`<${LocHead} v=${v} date=${date} n=${stayNo.get(v.id)} />` : html`
                <span class="rec-icon">${(t && t.icon) || "•"}</span>
                <span class="rec-time">${recClock(v.time)}</span>
                <span class="rec-main"><span class="rec-type">${t ? t.title : v.type}</span>
                  <span class="rec-sum">${v.summary}</span></span>`}
              ${cont && html`<span class="rec-by muted" title=${"began on " + fmtDay(v.date)}>cont.</span>`}
              ${v.editor_kind === "assistant" && html`<span class="rec-by muted" title="written by the assistant">AI</span>`}
              ${v.type === "chat_digest" && Array.isArray(v.data.verified) && v.data.verified.length > 0 && html`<span class="rec-by rec-verified"
                title=${v.data.verified.map((/** @type {any} */ e) => `${e.statement} (${e.evidence})`).join("\n")}>✓ ${v.data.verified.length} verified</span>`}
            </button>
            ${v.type === "stay" && !v.data.place && typeof v.data.lat === "number" && (isOpen || sel === v.id) && html`<${NamePlace} key=${"np" + v.id} v=${v} onDone=${load} />`}
            ${isOpen && html`<${RecordEditor} t=${t} v=${v} tz=${tz} onClose=${() => setOpen(0)}
              onChange=${(nv) => { if (nv.deleted_at) replace(nv); else load(); }} />`}
          </li>`;
        })}</ul>`}
    ${noLocSetup && html`<p class="muted small loc-hint">📍 Keep a private location history: <a href="/location">set up a phone or import Google Timeline</a>.</p>`}
    <p class="muted small day-foot">Times are in each record's zone; your zone is ${tz || "the hub default"} (<a href="/settings">settings</a>).
      <a href="/records">All types</a>${loc.st && html`<a href="/location">Location</a>`}</p>
  <//>`;
}
