// /records: the record types with counts, pending proposals, own types edited as
// JSON. /records/{type}: a chart over a range and a searchable, paged table;
// /records/id/{id}: one record (DESIGN §29.9).
import { html, useState, useEffect, useCallback } from "../lib.js";
import { get, api } from "../api.js";
import { toast } from "../components/toast.js";
import { Page } from "./page.js";
import { Chart, periodTime, DAY } from "../components/chart.js";
import { RecordForm } from "../components/recform.js";
import { RecordEditor, DeletedLine } from "../components/records.js";
import { FieldList, RecordTypeCard } from "../components/rectype.js";
import { cx } from "../util.js";
import {
  loadTypes, invalidateTypes, todayIn, addDays, fmtDay, fmtDuration, fmtDurationShort, fmtNumber, fmtValue, fieldLabel, recClock,
} from "../recutil.js";

const PAGE = 50;
const ranges = [
  { id: "7d", label: "7 d", days: 7, group: "day" },
  { id: "30d", label: "30 d", days: 30, group: "day" },
  { id: "90d", label: "90 d", days: 90, group: "day" },
  { id: "1y", label: "1 y", days: 365, group: "week" },
  { id: "all", label: "all", days: 0, group: "week" },
];

/** The Monday on or before a YYYY-MM-DD (aggregate weeks start on Monday). */
function monday(/** @type {string} */ d) {
  const wd = new Date(d + "T12:00:00Z").getUTCDay();
  return addDays(d, -((wd + 6) % 7));
}

function readRange() {
  try { return localStorage.getItem("mado.chart.range") || "30d"; } catch (e) { return "30d"; }
}

const aggText = { avg: "average", sum: "total", min: "lowest", max: "highest", count: "records", last: "latest" };

/** " (kg)" when the chart's fields share a unit. */
function unitOf(/** @type {any} */ t, /** @type {any} */ chart) {
  if (chart.agg === "count") return "";
  const us = new Set(chart.fields.map((/** @type {string} */ k) => (t.fields.find((/** @type {any} */ f) => f.key === k) || {}).unit || ""));
  const u = us.size === 1 ? [...us][0] : "";
  return u ? ` (${u})` : "";
}

/** One chart per chart field (fields may have different units: never two y axes). */
function ChartSection({ t, tz }) {
  const [range, setRange] = useState(readRange);
  const [data, setData] = useState(/** @type {any[]|null} */ (null));
  const chart = t.views.chart;
  const r = ranges.find((x) => x.id === range) || ranges[1];
  const today = todayIn(tz);
  const from = r.days ? addDays(today, -(r.days - 1)) : "";
  useEffect(() => {
    setData(null);
    Promise.all(chart.fields.map((f) => get(`/api/records/aggregate?type=${encodeURIComponent(t.name)}&fn=${chart.agg}` +
      `&field=${encodeURIComponent(f)}&group=${r.group}&to=${today}` + (from ? `&from=${from}` : ""))))
      .then(setData, (e) => { toast(e.message); setData([]); });
  }, [t.name, range]);
  const pick = (/** @type {string} */ id) => {
    setRange(id);
    try { localStorage.setItem("mado.chart.range", id); } catch (e) { /* private mode */ }
  };
  const slot = r.group === "week" ? 7 * DAY : DAY;
  const short = r.days && r.days <= 90;
  return html`<section class="card chart-card">
    <div class="chart-head"><h3 class="section-h first">${aggText[chart.agg] || chart.agg} per ${r.group}${unitOf(t, chart)}</h3>
      <div class="tabs chart-ranges" role="group" aria-label="Range">${ranges.map((x) => html`<button key=${x.id} type="button"
        class=${cx("tab", x.id === range && "active")} aria-pressed=${x.id === range} onClick=${() => pick(x.id)}>${x.label}</button>`)}</div></div>
    ${!data ? html`<div class="muted chart-wait">Loading…</div>` : chart.fields.map((key, i) => {
      const f = t.fields.find((/** @type {any} */ x) => x.key === key) || { key, type: "number" };
      const groups = ((data[i] && data[i].groups) || []).filter((/** @type {any} */ g) => g.n > 0 && g.value !== null);
      const first = groups.length ? groups[0].period : today;
      const dFrom = periodTime(r.group === "week" ? monday(from || first) : from || first);
      const dTo = periodTime(r.group === "week" ? monday(today) : today);
      const fmt = (/** @type {number} */ v) => (f.type === "duration" ? fmtDurationShort(v) : fmtNumber(v) + (f.unit ? " " + f.unit : ""));
      return html`<div key=${key} class="chart-one">
        ${chart.fields.length > 1 && html`<div class="chart-name">${fieldLabel(f)}</div>`}
        <${Chart} points=${groups} from=${dFrom} to=${dTo} slot=${slot} bars=${chart.agg === "sum" || chart.agg === "count"}
          fmt=${(v) => (chart.agg === "count" ? fmtNumber(v) : fmt(v))} title=${`${t.title}: ${fieldLabel(f)}`}
          tick=${(v) => (f.type === "duration" && chart.agg !== "count" ? fmtDuration(v) : fmtNumber(v))}
          clock=${f.type === "duration" && chart.agg !== "count"}
          label=${(p) => (r.group === "week" ? "week of " + fmtDay(p, false) : fmtDay(p))}
          xlabel=${(ms) => {
            const d = new Date(ms).toISOString().slice(0, 10);
            return short ? fmtDay(d, false) : new Date(ms).toLocaleDateString("en-GB", { month: "short", year: "numeric", timeZone: "UTC" });
          }} />
      </div>`;
    })}
  </section>`;
}

export function TypeView({ app, name }) {
  const tz = app.me.timezone || "";
  const [t, setT] = useState(/** @type {any} */ (null));
  const [missing, setMissing] = useState(false);
  const [q, setQ] = useState("");
  const [qInput, setQInput] = useState("");
  const [offset, setOffset] = useState(0);
  const [page, setPage] = useState(/** @type {any} */ (null));
  const [open, setOpen] = useState(0);
  const [adding, setAdding] = useState(false);
  const [all, setAll] = useState(/** @type {any[]} */ ([]));
  const [rev, setRev] = useState(0); // bumps on every write, so the chart reloads

  useEffect(() => {
    setT(null); setMissing(false); setOffset(0); setQ(""); setQInput(""); setOpen(0); setAdding(false);
    loadTypes().then((r) => {
      setAll(r.types || []);
      const x = (r.types || []).find((/** @type {any} */ y) => y.name === name);
      if (x) setT(x); else setMissing(true);
    }, (e) => toast(e.message));
  }, [name]);
  const load = useCallback(() => {
    get(`/api/records?type=${encodeURIComponent(name)}&limit=${PAGE}&offset=${offset}` + (q ? `&q=${encodeURIComponent(q)}` : ""))
      .then(setPage, (e) => toast(e.message));
  }, [name, offset, q]);
  useEffect(load, [load]);

  if (missing) return html`<${Page} app=${app} title="Records"><p class="notice bad">There is no record type “${name}”.</p>
    <a href="/records">All types</a><//>`;
  if (!t) return html`<${Page} app=${app} title="Records"><div class="muted">Loading…</div><//>`;
  const cols = (t.views.columns && t.views.columns.length ? t.views.columns : t.fields.map((/** @type {any} */ f) => f.key))
    .map((/** @type {string} */ k) => t.fields.find((/** @type {any} */ f) => f.key === k)).filter(Boolean);
  const replace = (/** @type {any} */ v) => setPage((/** @type {any} */ p) => p && { ...p, records: p.records.map((/** @type {any} */ x) => (x.id === v.id ? v : x)) });
  const recs = page ? page.records : [];
  const search = (/** @type {Event} */ e) => { e.preventDefault(); setOffset(0); setOpen(0); setQ(qInput.trim()); };

  return html`<${Page} app=${app} title=${t.title} wide>
    <div class="type-head">
      <h2 class="page-h"><span class="rec-icon">${t.icon || "•"}</span> ${t.title}
        <span class="muted small"> ${t.count} ${t.count === 1 ? "record" : "records"}</span></h2>
      <span class="spacer"></span>
      <a class="button secondary" href="/records">All types</a>
      <button type="button" onClick=${() => { setOpen(0); setAdding(!adding); }}>+ Add</button>
    </div>
    ${t.description && html`<p class="muted type-desc">${t.description}</p>`}
    ${adding && html`<div class="card rec-new">
      <${RecordForm} t=${t} tz=${tz} onCancel=${() => setAdding(false)}
        onSaved=${() => { setAdding(false); invalidateTypes(); setRev(rev + 1); if (offset) setOffset(0); else load(); }} />
    </div>`}
    ${t.views.chart && t.count > 0 && html`<${ChartSection} key=${t.name + ":" + rev} t=${t} tz=${tz} />`}
    <form class="toolbar type-search" onSubmit=${search}>
      <label class="grow">Search<input type="search" value=${qInput} placeholder="words in any text field"
        onInput=${(e) => setQInput(e.currentTarget.value)} /></label>
      <button type="submit" class="secondary">Search</button>
      ${q && html`<button type="button" class="link" onClick=${() => { setQInput(""); setQ(""); setOffset(0); }}>clear</button>`}
    </form>
    ${!page ? html`<div class="muted">Loading…</div>` : recs.length === 0
      ? html`<p class="muted">${q ? "No record matches." : "No records yet."}</p>`
      : html`<div class="table-wrap"><table class="data rec-table">
        <thead><tr><th>When</th>${cols.map((/** @type {any} */ f) => html`<th key=${f.key} class=${f.type === "number" || f.type === "integer" ? "num" : ""}>${fieldLabel(f)}</th>`)}</tr></thead>
        <tbody>${recs.map((/** @type {any} */ v) => {
          if (v.deleted_at) return html`<tr key=${v.id} class="deleted"><td colspan=${cols.length + 1}><${DeletedLine} v=${v} t=${t} onChange=${(nv) => { setRev(rev + 1); replace(nv); }} /></td></tr>`;
          const isOpen = open === v.id;
          const row = html`<tr key=${v.id} class=${cx("rec-row", isOpen && "open")} tabindex="0" aria-expanded=${isOpen}
            onClick=${() => { setAdding(false); setOpen(isOpen ? 0 : v.id); }}
            onKeyDown=${(e) => { if (e.key === "Enter" && e.target === e.currentTarget) setOpen(isOpen ? 0 : v.id); }}>
            <td class="rec-when" data-label="When"><a href=${"/day/" + v.date} onClick=${(e) => e.stopPropagation()}>${fmtDay(v.date, false)}</a> ${recClock(v.time)}</td>
            ${cols.map((/** @type {any} */ f) => html`<td key=${f.key} data-label=${fieldLabel(f)}
              class=${cx("rec-cell", (f.type === "number" || f.type === "integer") && "num")}>${fmtValue(f, v.data[f.key])}</td>`)}
          </tr>`;
          if (!isOpen) return row;
          return html`${row}<tr key=${v.id + "e"} class="rec-edit-row"><td colspan=${cols.length + 1}>
            <${RecordEditor} t=${t} v=${v} tz=${tz} onClose=${() => setOpen(0)} onChange=${(nv) => { setRev(rev + 1); if (nv.deleted_at) replace(nv); else load(); }} />
          </td></tr>`;
        })}</tbody></table></div>
        <div class="pager">
          <button type="button" class="secondary" disabled=${offset === 0} onClick=${() => { setOpen(0); setOffset(Math.max(0, offset - PAGE)); }}>‹ Newer</button>
          <span class="muted small">${offset + 1}–${offset + recs.length}</span>
          <button type="button" class="secondary" disabled=${!page.more} onClick=${() => { setOpen(0); setOffset(offset + PAGE); }}>Older ›</button>
        </div>`}
    ${all.length > 1 && html`<p class="muted small">Other types: ${all.filter((x) => x.name !== name).map((x, i) => html`${i ? ", " : ""}<a href=${"/records/" + x.name}>${x.title}</a>`)}</p>`}
  <//>`;
}

/** /records/id/{id}: one record in the editor, the target of a page's record:N link. */
export function RecordView({ app, id }) {
  const tz = app.me.timezone || "";
  const [st, setSt] = useState(/** @type {any} */ (null)); // {v, t} or {missing: true}
  const [form, setForm] = useState(0); // bumps on Cancel: the form starts again from the record
  useEffect(() => {
    setSt(null);
    if (!/^[1-9][0-9]{0,17}$/.test(id)) { setSt({ missing: true }); return; }
    Promise.all([get(`/api/records/${id}`), loadTypes()]).then(([v, r]) => {
      setSt(v.deleted_at ? { missing: true } : { v, t: (r.types || []).find((/** @type {any} */ x) => x.name === v.type) || null });
    }, (e) => { if (e.status === 404) setSt({ missing: true }); else toast(e.message); });
  }, [id]);

  if (!st) return html`<${Page} app=${app} title="Records"><div class="muted">Loading…</div><//>`;
  if (st.missing) return html`<${Page} app=${app} title="Records"><p class="notice bad">There is no record #${id}.</p>
    <a href="/records">All types</a><//>`;
  const { v, t } = st;
  const title = t ? t.title : v.type;
  const changed = (/** @type {any} */ nv) => {
    if (nv.deleted_at) { invalidateTypes(); app.navigate("/records/" + encodeURIComponent(v.type)); }
    else setSt({ v: nv, t });
  };
  return html`<${Page} app=${app} title=${title} wide>
    <div class="type-head">
      <h2 class="page-h"><span class="rec-icon">${(t && t.icon) || "•"}</span> ${title} <span class="muted small">#${v.id}</span></h2>
      <span class="spacer"></span>
      <a class="button secondary" href=${"/records/" + encodeURIComponent(v.type)}>All ${title} records</a>
    </div>
    <p class="muted small"><a href=${"/day/" + v.date}>${fmtDay(v.date, false)}</a> ${recClock(v.time)}</p>
    <div class="card"><${RecordEditor} key=${form} t=${t} v=${v} tz=${tz} onChange=${changed} onClose=${() => setForm(form + 1)} /></div>
  <//>`;
}

const template = {
  name: "sleep",
  title: "Sleep",
  icon: "😴",
  description: "A night's sleep.",
  summary: "{hours} h[ · {quality}]",
  fields: [
    { key: "hours", label: "Hours", type: "number", unit: "h", required: true, min: 0, max: 24 },
    { key: "quality", label: "Quality", type: "enum", values: ["poor", "ok", "good"] },
    { key: "note", label: "Note", type: "text" },
  ],
  views: { columns: ["hours", "quality", "note"], chart: { fields: ["hours"], agg: "avg" } },
};

/** The definition as the API takes it back (without the view's extra keys). */
function definitionJSON(/** @type {any} */ t) {
  const { builtin, count, created_at, updated_at, ...def } = t;
  return JSON.stringify(def, null, 2);
}

function TypeEditor({ t, onSaved, onCancel }) {
  const [text, setText] = useState(() => (t ? definitionJSON(t) : JSON.stringify(template, null, 2)));
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const save = async () => {
    let body;
    try { body = JSON.parse(text); } catch (e) { setErr("not valid JSON: " + /** @type {any} */ (e).message); return; }
    setBusy(true);
    try {
      const v = t ? await api("PUT", `/api/record-types/${encodeURIComponent(t.name)}`, body) : await api("POST", "/api/record-types", body);
      setErr("");
      onSaved(v);
    } catch (e) {
      setErr(/** @type {any} */ (e).message);
    } finally {
      setBusy(false);
    }
  };
  return html`<div class="card type-editor">
    <h3 class="section-h first">${t ? `Edit ${t.name}` : "New type"}</h3>
    <p class="muted small">The definition as JSON (DESIGN §29.2): name, title, icon, description, summary, fields, views.
      ${t && t.count > 0 && " This type has records: existing fields must keep their key and type, and new fields cannot be required."}</p>
    ${err && html`<div class="notice bad" role="alert">${err}</div>`}
    <div class="stack"><textarea class="code" rows="18" spellcheck="false" value=${text} onInput=${(e) => setText(e.currentTarget.value)}></textarea></div>
    <div class="buttons"><button type="button" disabled=${busy} onClick=${save}>${busy ? "Saving…" : t ? "Save" : "Create"}</button>
      <button type="button" class="secondary" onClick=${onCancel}>Cancel</button></div>
  </div>`;
}

export function TypesIndexView({ app }) {
  const [types, setTypes] = useState(/** @type {any[]|null} */ (null));
  const [props, setProps] = useState(/** @type {any[]} */ ([]));
  const [shown, setShown] = useState("");
  const [editing, setEditing] = useState(/** @type {any} */ (null)); // a type, or "new"
  const load = useCallback(() => {
    loadTypes(true).then((r) => setTypes(r.types || []), (e) => toast(e.message));
    get("/api/record-types/proposals").then((r) => setProps(r.proposals || []), (e) => toast(e.message));
  }, []);
  useEffect(load, []);
  const del = async (/** @type {any} */ t) => {
    if (!confirm(`Delete the type ${t.title}? Only a type without records can be deleted.`)) return;
    try { await api("DELETE", `/api/record-types/${encodeURIComponent(t.name)}`); load(); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const decided = (/** @type {any} */ p) => {
    setProps((ps) => ps.map((x) => (x.id === p.id ? p : x)));
    if (p.state === "approved") loadTypes(true).then((r) => setTypes(r.types || []), () => {});
  };
  const row = (/** @type {any} */ t) => html`<li key=${t.name} class="type-row">
    <div class="type-line">
      <a class="type-link" href=${"/records/" + t.name}><span class="rec-icon">${t.icon || "•"}</span> ${t.title}</a>
      <code class="fl-key">${t.name}</code>
      <span class="muted small">${t.count} ${t.count === 1 ? "record" : "records"}</span>
      <span class="spacer"></span>
      <button type="button" class="link" aria-expanded=${shown === t.name} onClick=${() => setShown(shown === t.name ? "" : t.name)}>definition</button>
      ${!t.builtin && html`<button type="button" class="link" onClick=${() => setEditing(t)}>edit</button>
        <button type="button" class="link danger" disabled=${t.count > 0} title=${t.count > 0 ? "a type with records cannot be deleted" : ""} onClick=${() => del(t)}>delete</button>`}
    </div>
    ${shown === t.name && html`<div class="type-def">
      ${t.description && html`<p class="small">${t.description}</p>`}
      <${FieldList} fields=${t.fields} />
      <div class="muted small">Summary: <code>${t.summary}</code></div>
      <details class="more"><summary>JSON</summary><pre>${definitionJSON(t)}</pre></details>
    </div>`}
  </li>`;
  const builtins = (types || []).filter((t) => t.builtin), own = (types || []).filter((t) => !t.builtin);
  const pending = props; // proposed when loaded; a decided card stays until the next visit
  return html`<${Page} app=${app} title="Records" wide>
    <div class="type-head"><h2 class="page-h">Record types</h2><span class="spacer"></span>
      <a class="button secondary" href="/day">Today</a>
      <button type="button" onClick=${() => setEditing("new")}>+ New type</button></div>
    <p class="muted small">The assistant records what you tell it in a chat with these types; you can correct everything here.</p>
    ${editing && html`<${TypeEditor} key=${editing === "new" ? "new" : editing.name} t=${editing === "new" ? null : editing}
      onCancel=${() => setEditing(null)} onSaved=${(t) => { setEditing(null); toast(`Saved ${t.title}`, "info"); load(); }} />`}
    ${pending.length > 0 && html`<h3 class="section-h">Proposals</h3>
      ${pending.map((p) => html`<${RecordTypeCard} key=${p.id} p=${p} onDecided=${decided} session />`)}`}
    ${!types ? html`<div class="muted">Loading…</div>` : html`
      <h3 class="section-h">Built in</h3><ul class="list types">${builtins.map(row)}</ul>
      <h3 class="section-h">Yours</h3>
      ${own.length ? html`<ul class="list types">${own.map(row)}</ul>`
        : html`<p class="muted small">None yet. Ask in a chat (“track my sleep”) and approve the proposal, or use New type.</p>`}`}
  <//>`;
}
