// The record form (DESIGN §29.9): generated from a type's fields, used to add and to
// edit everywhere. Inputs keep their raw text, so a refused save loses nothing; the
// API's 400 message is shown at the top and next to the field it names.
import { html, useState, useRef } from "../lib.js";
import { api } from "../api.js";
import { toast } from "./toast.js";
import { cx } from "../util.js";
import { fieldLabel, fmtDuration, isFileField, isTechField, recClock, todayIn } from "../recutil.js";

let nextKey = 1;

/** The element of a list as a field of its own. */
function elemField(/** @type {any} */ f) {
  return f.fields ? { key: f.key, type: "object", fields: f.fields }
    : { key: f.key, type: f.of, values: f.values, unit: f.unit, min: f.min, max: f.max };
}

/** A stored value as the form's draft: strings for scalars, {k, v} rows for lists. */
export function toDraft(/** @type {any} */ f, /** @type {any} */ v) {
  switch (f.type) {
    case "list":
      return (Array.isArray(v) ? v : []).map((e) => ({ k: nextKey++, v: toDraft(elemField(f), e) }));
    case "object": {
      /** @type {Record<string, any>} */
      const o = {};
      for (const x of f.fields || []) o[x.key] = toDraft(x, v && typeof v === "object" ? v[x.key] : undefined);
      return o;
    }
    case "bool":
      return v === true ? "true" : v === false ? "false" : "";
    case "duration":
      return v === null || v === undefined ? "" : typeof v === "number" ? fmtDuration(v) : String(v);
    default:
      return v === null || v === undefined ? "" : String(v);
  }
}

/**
 * The draft as data; undefined means absent. Client errors (a number that is not one)
 * go to ctx.errs; ctx.paths maps the path the API will name to the draft's path, since
 * empty list rows are left out.
 */
function fromDraft(/** @type {any} */ f, /** @type {any} */ d, /** @type {string} */ path, /** @type {string} */ sent, /** @type {any} */ ctx) {
  ctx.paths.push([sent, path]);
  switch (f.type) {
    case "list": {
      const out = [];
      (d || []).forEach((/** @type {any} */ row, /** @type {number} */ i) => {
        const v = fromDraft(elemField(f), row.v, `${path}[${i}]`, `${sent}[${out.length}]`, ctx);
        if (v !== undefined) out.push(v);
      });
      return out.length ? out : undefined;
    }
    case "object": {
      /** @type {Record<string, any>} */
      const o = {};
      for (const x of f.fields || []) {
        const v = fromDraft(x, d ? d[x.key] : undefined, `${path}.${x.key}`, `${sent}.${x.key}`, ctx);
        if (v !== undefined) o[x.key] = v;
      }
      return Object.keys(o).length ? o : undefined;
    }
  }
  const s = String(d ?? "").trim();
  if (s === "") return undefined;
  switch (f.type) {
    case "number":
    case "integer": {
      const n = Number(s.replace(",", "."));
      if (!isFinite(n) || (f.type === "integer" && !Number.isInteger(n))) {
        ctx.errs.push({ path, msg: f.type === "integer" ? "expected a whole number" : "expected a number" });
        return undefined;
      }
      return n;
    }
    case "duration":
      return /^\d+$/.test(s) ? Number(s) : s;
    case "bool":
      return s === "true";
    default:
      return s;
  }
}

/** "items[1].kcal" from the API's "meal.items[1].kcal: …" mapped to the draft's path. */
function errorPath(/** @type {string} */ msg, /** @type {string} */ typeName, /** @type {[string, string][]} */ paths) {
  const m = /^([a-z][a-z0-9_]*(?:\.[a-z0-9_]+|\[\d+\])*): /.exec(msg || "");
  if (!m || !m[1].startsWith(typeName + ".")) return "";
  const p = m[1].slice(typeName.length + 1);
  let best = null;
  for (const [sent, draft] of paths) {
    if ((p === sent || p.startsWith(sent + ".") || p.startsWith(sent + "[")) && (!best || sent.length > best[0].length)) best = [sent, draft];
  }
  return best ? best[1] + p.slice(best[0].length) : p;
}

const multiline = (/** @type {any} */ f, /** @type {string} */ v) =>
  /^(note|notes|summary|description|text|body)$/.test(f.key) || (v || "").includes("\n") || (v || "").length > 60;

function ScalarInput({ f, value, onChange, id, invalid }) {
  const set = (/** @type {any} */ e) => onChange(e.currentTarget.value);
  const cls = cx("rf-input", invalid && "invalid");
  switch (f.type) {
    case "number":
    case "integer":
      return html`<span class="rf-num"><input id=${id} class=${cls} type="text" inputmode=${f.type === "integer" ? "numeric" : "decimal"}
        value=${value} onInput=${set} autocomplete="off" />${f.unit && html`<span class="rf-unit">${f.unit}</span>`}</span>`;
    case "bool":
      return html`<select id=${id} class=${cls} value=${value} onChange=${set}>
        <option value="">–</option><option value="true">yes</option><option value="false">no</option></select>`;
    case "enum":
      return html`<select id=${id} class=${cls} value=${value} onChange=${set}>
        <option value="">–</option>${(f.values || []).map((v) => html`<option key=${v} value=${v}>${v}</option>`)}</select>`;
    case "date":
      return html`<input id=${id} class=${cls} type="date" value=${value} onInput=${set} />`;
    case "time":
      return html`<input id=${id} class=${cls} type="time" step=${value.length > 5 ? 1 : 60} value=${value} onInput=${set} />`;
    case "duration":
      return html`<input id=${id} class=${cx(cls, "rf-dur")} type="text" placeholder="e.g. 1h30m" value=${value} onInput=${set} autocomplete="off" />`;
    default:
      return multiline(f, value)
        ? html`<textarea id=${id} class=${cls} rows="2" value=${value} onInput=${set}></textarea>`
        : html`<input id=${id} class=${cls} type="text" value=${value} onInput=${set} />`;
  }
}

/** Thumbnails of the files a field names, with remove and upload (POST /api/files, purpose record). */
function FilesInput({ f, rows, onChange }) {
  const [busy, setBusy] = useState(false);
  const input = useRef(null);
  const ids = f.type === "list" ? rows.map((/** @type {any} */ r) => r.v).filter(Boolean) : rows ? [rows] : [];
  const upload = async (/** @type {any} */ e) => {
    const files = Array.from(e.currentTarget.files || []);
    e.currentTarget.value = "";
    if (!files.length) return;
    setBusy(true);
    const added = [];
    for (const file of files) {
      const fd = new FormData();
      fd.append("purpose", "record");
      fd.append("file", file);
      try { added.push((await api("POST", "/api/files", fd)).id); } catch (err) { toast(`${file.name}: ${err.message}`); }
    }
    setBusy(false);
    if (!added.length) return;
    if (f.type === "list") onChange(rows.concat(added.map((id) => ({ k: nextKey++, v: id }))));
    else onChange(added[0]);
  };
  const remove = (/** @type {string} */ id) => {
    if (f.type === "list") onChange(rows.filter((/** @type {any} */ r) => r.v !== id));
    else onChange("");
  };
  return html`<div class="rf-files">
    ${ids.map((id) => html`<span key=${id} class="rf-photo">
      <a href=${"/files/" + encodeURIComponent(id)} target="_blank" rel="noopener"><img class="rf-thumb" src=${"/files/" + encodeURIComponent(id)} alt="photo" loading="lazy" /></a>
      <button type="button" class="rf-x" aria-label="Remove photo" onClick=${() => remove(id)}>×</button>
    </span>`)}
    ${(f.type === "list" || !ids.length) && html`<button type="button" class="secondary rf-add-photo" disabled=${busy} onClick=${() => input.current && input.current.click()}>
      ${busy ? "Uploading…" : "Add photo"}</button>`}
    <input ref=${input} class="hidden-input" type="file" accept="image/*" multiple=${f.type === "list"} onChange=${upload} />
  </div>`;
}

/** A list: rows with move up/down and remove; a list of objects renders compact rows. */
function ListInput({ f, rows, onChange, path, err }) {
  const ef = elemField(f);
  const move = (/** @type {number} */ i, /** @type {number} */ d) => {
    const n = rows.slice();
    [n[i], n[i + d]] = [n[i + d], n[i]];
    onChange(n);
  };
  const what = fieldLabel(f).toLowerCase().replace(/([^s])s$/, "$1"); // "Exercises" -> "exercise"
  return html`<div class="rf-list">
    ${rows.map((/** @type {any} */ r, /** @type {number} */ i) => html`<div key=${r.k} class=${cx("rf-item", ef.type === "object" && "obj")}>
      <div class="rf-item-body">
        ${ef.type === "object"
          ? html`<${ObjectInput} fields=${ef.fields} value=${r.v} path=${`${path}[${i}]`} err=${err} compact
              onChange=${(v) => onChange(rows.map((x) => (x.k === r.k ? { k: x.k, v } : x)))} />`
          : html`<${ScalarInput} f=${ef} value=${r.v} id=${`rf-${r.k}`} invalid=${err.path === `${path}[${i}]`}
              onChange=${(v) => onChange(rows.map((x) => (x.k === r.k ? { k: x.k, v } : x)))} />`}
        ${err.path === `${path}[${i}]` && html`<div class="rf-err">${err.msg}</div>`}
      </div>
      <div class="rf-item-tools">
        <button type="button" class="icon-btn" aria-label="Move up" disabled=${i === 0} onClick=${() => move(i, -1)}>↑</button>
        <button type="button" class="icon-btn" aria-label="Move down" disabled=${i === rows.length - 1} onClick=${() => move(i, 1)}>↓</button>
        <button type="button" class="icon-btn" aria-label="Remove" onClick=${() => onChange(rows.filter((x) => x.k !== r.k))}>×</button>
      </div>
    </div>`)}
    <button type="button" class="link rf-more" onClick=${() => onChange(rows.concat({ k: nextKey++, v: toDraft(ef, undefined) }))}>+ Add ${what}</button>
  </div>`;
}

function FieldInput({ f, value, onChange, path, err }) {
  if (isFileField(f)) return html`<${FilesInput} f=${f} rows=${value} onChange=${onChange} />`;
  if (f.type === "list") return html`<${ListInput} f=${f} rows=${value} onChange=${onChange} path=${path} err=${err} />`;
  if (f.type === "object") return html`<${ObjectInput} fields=${f.fields} value=${value} onChange=${onChange} path=${path} err=${err} />`;
  return html`<${ScalarInput} f=${f} value=${value} onChange=${onChange} id=${"rf-" + path} invalid=${err.path === path} />`;
}

/** The fields of an object; compact: labels small, scalars side by side (rows of a list). */
function ObjectInput({ fields, value, onChange, path, err, compact }) {
  return html`<div class=${cx("rf-obj", compact && "compact")}>
    ${(fields || []).map((f) => {
      const p = path ? `${path}.${f.key}` : f.key;
      const nested = f.type === "list" || f.type === "object";
      return html`<div key=${f.key} class=${cx("rf-field", nested && "nested", f.type === "text" && "wide")}>
        <label class="rf-label" for=${nested ? undefined : "rf-" + p}>${fieldLabel(f)}${f.required && html`<span class="rf-req" title="required"> *</span>`}</label>
        <${FieldInput} f=${f} value=${value[f.key]} path=${p} err=${err}
          onChange=${(v) => onChange({ ...value, [f.key]: v })} />
        ${!compact && f.description && !isFileField(f) && html`<div class="rf-hint muted">${f.description}</div>`}
        ${err.path === p && html`<div class="rf-err">${err.msg}</div>`}
      </div>`;
    })}
  </div>`;
}

/**
 * Add (record null) or edit a record of type t. date is the default day of a new
 * record; onSaved gets the record view the API answers.
 * @param {{t:any, record?:any, date?:string, tz?:string, onSaved:(v:any)=>void, onCancel:()=>void, children?:any}} props
 */
export function RecordForm({ t, record, date, tz, onSaved, onCancel, children }) {
  const top = { type: "object", fields: t.fields };
  const [draft, setDraft] = useState(() => toDraft(top, record ? record.data : undefined));
  const [when, setWhen] = useState(() => ({ date: record ? record.date : date || todayIn(tz || ""), time: record ? recClock(record.time) : "" }));
  const [error, setError] = useState(/** @type {{path:string,msg:string,text:string}|null} */ (null));
  const [busy, setBusy] = useState(false);
  // Coordinates and ids fold away; a new record that needs one opens them.
  const [techOpen, setTechOpen] = useState(() => !record && t.fields.some((/** @type {any} */ f) => f.required && isTechField(f)));
  const err = error || { path: "", msg: "", text: "" };

  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    const ctx = { errs: [], paths: [] };
    /** @type {Record<string, any>} */
    const data = {};
    for (const f of t.fields) {
      const v = fromDraft(f, draft[f.key], f.key, f.key, ctx);
      if (v !== undefined) data[f.key] = v;
      else if (record) data[f.key] = null; // PATCH merges: null removes the key
    }
    if (ctx.errs.length) {
      const c = ctx.errs[0];
      setError({ path: c.path, msg: c.msg, text: `${fieldLabel(t.fields.find((/** @type {any} */ f) => c.path.startsWith(f.key)) || { key: c.path })}: ${c.msg}` });
      return;
    }
    /** @type {Record<string, any>} */
    const body = { data };
    const changedWhen = !record || when.date !== record.date || when.time !== recClock(record.time);
    if (changedWhen && when.date) {
      if (when.time) body.ts = `${when.date} ${when.time}`;
      else body.date = when.date;
    }
    setBusy(true);
    try {
      const v = record ? await api("PATCH", `/api/records/${record.id}`, body) : await api("POST", "/api/records", { type: t.name, ...body });
      setError(null);
      onSaved(v);
    } catch (x) {
      const ex = /** @type {any} */ (x);
      if (ex.status === 400) {
        const p = errorPath(ex.message, t.name, ctx.paths);
        setError({ path: p, msg: ex.message.replace(/^[^:]*: /, ""), text: ex.message });
      } else toast(ex.message);
    } finally {
      setBusy(false);
    }
  };
  const today = todayIn(tz || "");
  const main = t.fields.filter((/** @type {any} */ f) => !isTechField(f));
  const tech = t.fields.filter(isTechField);
  const techShown = techOpen || (!!err.path && tech.some((/** @type {any} */ f) => err.path === f.key || err.path.startsWith(f.key + ".")));
  return html`<form class="rf" onSubmit=${save} novalidate>
    ${error && html`<div class="notice bad rf-top-err" role="alert">${error.text}</div>`}
    <div class="rf-when">
      <label class="rf-field"><span class="rf-label">Date</span>
        <input class="rf-input" type="date" value=${when.date} onInput=${(e) => setWhen({ ...when, date: e.currentTarget.value })} /></label>
      <label class="rf-field"><span class="rf-label">Time</span>
        <input class="rf-input" type="time" value=${when.time} onInput=${(e) => setWhen({ ...when, time: e.currentTarget.value })} /></label>
      <span class="rf-zone muted small">${record ? record.tz : tz}${!record && !when.time && html`<br />${when.date === today ? "time: now" : "time: 12:00"}`}</span>
    </div>
    <${ObjectInput} fields=${main} value=${draft} onChange=${setDraft} path="" err=${err} />
    ${tech.length > 0 && html`<details class="rf-tech" open=${techShown} onToggle=${(e) => setTechOpen(e.currentTarget.open)}>
      <summary class="small">Coordinates and ids</summary>
      <${ObjectInput} fields=${tech} value=${draft} onChange=${setDraft} path="" err=${err} />
    </details>`}
    <div class="buttons rf-buttons">
      <button type="submit" disabled=${busy}>${busy ? "Saving…" : record ? "Save" : "Add"}</button>
      <button type="button" class="secondary" onClick=${onCancel}>Cancel</button>
      <span class="spacer"></span>
      ${children}
    </div>
  </form>`;
}
