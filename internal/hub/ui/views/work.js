// Work items and attempts of a project (DESIGN §39.6): the Work table on a project page
// and, for the items without a project, on the inbox's Tasks tab (DESIGN §39.12),
// the item's side sheet with its attempts in time order, the compare view of ongoing
// attempts, Adopt and Drop, the Start session form and the summary editor.
import { html, render, useState, useEffect, useRef, useCallback } from "../lib.js";
import { get, api } from "../api.js";
import { toast } from "../components/toast.js";
import { t, fmtDate } from "../i18n.js";
import { cx } from "../util.js";

const OPEN = ["proposed", "planned", "active", "waiting"];
const KINDS = ["issue", "task", "investigation", "design"];
const STATUSES = ["proposed", "planned", "active", "waiting", "done", "merged", "closed"];

export const kindLabel = (/** @type {string} */ k) => ({ issue: t("work.kind.issue"), task: t("work.kind.task"),
  investigation: t("work.kind.investigation"), design: t("work.kind.design") })[k] || k;
export const statusLabel = (/** @type {string} */ s) => ({ proposed: t("work.status.proposed"), planned: t("work.status.planned"), active: t("work.status.active"),
  waiting: t("work.status.waiting"), done: t("work.status.done"), merged: t("work.status.merged"), closed: t("work.status.closed") })[s] || s;
const attemptStatus = (/** @type {string} */ s) => ({ ongoing: t("work.attempt_status.ongoing"), adopted: t("work.attempt_status.adopted"),
  dropped: t("work.attempt_status.dropped"), inconclusive: t("work.attempt_status.inconclusive") })[s] || s;
const byLabel = (/** @type {string} */ b) => ({ session: t("work.by.session"), hub: t("work.by.hub"), person: t("work.by.person") })[b] || t("work.by.none");

/** "W-2" when the item has a number, else its record id. */
export const itemRef = (/** @type {any} */ it) => (it.data && it.data.number ? "W-" + it.data.number : "#" + it.id);
const shortDay = (/** @type {string} */ d) => (d ? fmtDate(new Date(d + "T12:00:00"), { month: "2-digit", day: "2-digit" }) : "");

const W = (/** @type {number} */ id) => "/api/work/" + id;

/** Where a session of a project ("" = none) opens: on the project page, or on its own. */
const sessionHref = (/** @type {string} */ project, /** @type {string} */ sid) =>
  project ? "/kb/pages/" + encodeURIComponent(project) + "?s=" + encodeURIComponent(sid) : "/s/" + encodeURIComponent(sid);

/** The Work block of a project page (project "" = the inbox's items without a project):
 * filters, the sortable table, and the open item's sheet. */
export function WorkBlock({ app, project, title = "" }) {
  const [items, setItems] = useState(/** @type {any[]|null} */ (null));
  const [kind, setKind] = useState("");
  const [status, setStatus] = useState("open");
  const [sort, setSort] = useState({ key: "updated", desc: true });
  const [open, setOpen] = useState(/** @type {number} */ (0));
  const [adding, setAdding] = useState(false);
  const src = project ? "/api/kb/projects/" + encodeURIComponent(project) + "/work" : "/api/inbox/work";
  const load = useCallback(() => get(src).then((r) => setItems(r.items || []), () => setItems([])), [src]);
  useEffect(() => { load(); }, [load]);
  useEffect(() => {
    const m = /^#work-(\d+)$/.exec(location.hash);
    if (m) setOpen(+m[1]);
  }, []);
  if (items === null) return html`<section class="wk-block"><h2>${title || t("work.title")}</h2><p class="muted">${t("work.loading")}</p></section>`;
  const rows = workRows(items, kind, status, sort);
  const th = (/** @type {string} */ k, /** @type {string} */ label) => html`<th scope="col"><button type="button" class="wk-sort"
    aria-sort=${sort.key === k ? (sort.desc ? "descending" : "ascending") : "none"}
    onClick=${() => setSort({ key: k, desc: sort.key === k ? !sort.desc : k === "updated" })}>${label}${sort.key === k ? (sort.desc ? " ▾" : " ▴") : ""}</button></th>`;
  return html`<section class="wk-block" id="kbs-work">
    <h2>${title || t("work.title")}</h2>
    <div class="wk-filters">
      <span class="wk-seg">${["", ...KINDS].map((k) => html`<button type="button" aria-pressed=${kind === k ? "true" : "false"} onClick=${() => setKind(k)}>${k ? kindLabel(k) : t("work.all")}</button>`)}</span>
      <label class="wk-st">${t("work.status")} <select value=${status} onChange=${(/** @type {any} */ e) => setStatus(e.currentTarget.value)}>
        <option value="open">${t("work.status.open")}</option><option value="all">${t("work.status.all")}</option>
        ${STATUSES.map((s) => html`<option value=${s}>${statusLabel(s)}</option>`)}</select></label>
      <button type="button" class="secondary wk-add" title=${t("work.new_title")} onClick=${() => setAdding(!adding)}>＋ ${t("work.new")}</button>
    </div>
    ${adding && html`<${NewItem} project=${project} onDone=${(/** @type {number} */ id) => { setAdding(false); load(); if (id) setOpen(id); }} />`}
    ${rows.length === 0 ? html`<p class="muted">${items.length ? t("work.none_match") : t("work.none")}</p>`
      : html`<div class="wk-tablewrap"><table class="wk-table"><thead><tr>
        ${th("id", t("work.col.id"))}${th("title", t("work.col.title"))}${th("kind", t("work.col.kind"))}${th("status", t("work.status"))}
        ${th("next", t("work.col.next"))}${th("attempts", t("work.col.attempts"))}${th("updated", t("work.col.updated"))}</tr></thead>
        <tbody>${rows.map((it) => {
          const d = it.data || {};
          return html`<tr key=${it.id} class=${cx(open === it.id && "on")} onClick=${() => setOpen(it.id)}>
            <td class="wk-id">${itemRef(it)}</td>
            <td class="wk-title"><b>${d.title}</b>${d.summary && html`<div class="wk-sum">${d.summary}</div>`}</td>
            <td><span class=${"wk-kind k-" + d.kind}>${kindLabel(d.kind)}</span></td>
            <td><span class=${"wk-status s-" + d.status}>${statusLabel(d.status)}</span></td>
            <td class="wk-next">${d.next_step || ""}${d.blocker && html`<div class="wk-blocked">${t("work.blocked", { x: d.blocker })}</div>`}</td>
            <td class="wk-n">${it.attempts || 0}${it.ongoing > 0 && html`<i class="wk-dot" title=${t("work.ongoing_title", { n: it.ongoing })}></i>`}</td>
            <td class="wk-upd">${shortDay(d.updated || it.date)}</td></tr>`;
        })}</tbody></table></div>`}
    ${open > 0 && html`<${Portal}><${ItemSheet} key=${open} app=${app} project=${project} id=${open} onClose=${() => { setOpen(0); load(); }} onChanged=${load} /></${Portal}>`}
  </section>`;
}

/** The items a filter keeps, in the order of `sort` ({key, desc}). */
function workRows(/** @type {any[]} */ items, /** @type {string} */ kind, /** @type {string} */ status, /** @type {{key: string, desc: boolean}} */ sort) {
  const val = (/** @type {any} */ it, /** @type {string} */ k) => {
    const d = it.data || {};
    switch (k) {
      case "id": return d.number || it.id;
      case "attempts": return it.attempts || 0;
      case "updated": return d.updated || it.date || "";
      case "next": return d.next_step || d.blocker || "";
      default: return d[k] || "";
    }
  };
  const rows = items.filter((it) => (!kind || it.data.kind === kind) && (status === "all" || (status === "open" ? OPEN.includes(it.data.status) : it.data.status === status)));
  rows.sort((a, b) => {
    const x = val(a, sort.key), y = val(b, sort.key);
    const c = typeof x === "number" && typeof y === "number" ? x - y : String(x).localeCompare(String(y));
    return sort.desc ? -c : c;
  });
  return rows;
}

/**
 * The Work block as a share shows it: the rows the block opens with (not done, newest
 * first) in the same columns, as a plain table without filters, sheets or controls.
 */
export function StaticWorkTable({ items, title = "" }) {
  const rows = workRows(items || [], "", "open", { key: "updated", desc: true });
  return html`<section class="wk-block" id="kbs-work">
    <h2>${title || t("work.title")}</h2>
    ${rows.length === 0 ? html`<p class="muted">${t("work.none")}</p>`
      : html`<div class="wk-tablewrap"><table class="wk-table"><thead><tr>
        <th scope="col">${t("work.col.id")}</th><th scope="col">${t("work.col.title")}</th><th scope="col">${t("work.col.kind")}</th>
        <th scope="col">${t("work.status")}</th><th scope="col">${t("work.col.next")}</th><th scope="col">${t("work.col.attempts")}</th>
        <th scope="col">${t("work.col.updated")}</th></tr></thead>
        <tbody>${rows.map((it) => {
          const d = it.data || {};
          return html`<tr>
            <td class="wk-id">${itemRef(it)}</td>
            <td class="wk-title"><b>${d.title}</b>${d.summary && html`<div class="wk-sum">${d.summary}</div>`}</td>
            <td><span class=${"wk-kind k-" + d.kind}>${kindLabel(d.kind)}</span></td>
            <td><span class=${"wk-status s-" + d.status}>${statusLabel(d.status)}</span></td>
            <td class="wk-next">${d.next_step || ""}${d.blocker && html`<div class="wk-blocked">${t("work.blocked", { x: d.blocker })}</div>`}</td>
            <td class="wk-n">${it.attempts || 0}</td>
            <td class="wk-upd">${shortDay(d.updated || it.date)}</td></tr>`;
        })}</tbody></table></div>`}
  </section>`;
}

/** Renders its children into a node of its own on the body, above the page's columns. */
export function Portal({ children }) {
  const ref = useRef(/** @type {HTMLDivElement|null} */ (null));
  useEffect(() => {
    const d = document.createElement("div");
    document.body.appendChild(d);
    ref.current = d;
    return () => { render(null, d); d.remove(); };
  }, []);
  useEffect(() => { if (ref.current) render(children, ref.current); });
  return null;
}

function NewItem({ project, onDone }) {
  const [title, setTitle] = useState("");
  const [kind, setKind] = useState("task");
  const go = async (/** @type {Event} */ e) => {
    e.preventDefault();
    try {
      const r = await api("POST", "/api/records", { type: "work", project, data: { kind, title, status: "planned", updated: new Date().toISOString().slice(0, 10) } });
      onDone(r.id);
    } catch (err) { toast(/** @type {any} */ (err).message); }
  };
  return html`<form class="wk-new" onSubmit=${go}>
    <label>${t("work.new_kind")} <select value=${kind} onChange=${(/** @type {any} */ e) => setKind(e.currentTarget.value)}>${KINDS.map((k) => html`<option value=${k}>${kindLabel(k)}</option>`)}</select></label>
    <label class="wk-grow">${t("work.new_name")} <input value=${title} required onInput=${(/** @type {any} */ e) => setTitle(e.currentTarget.value)} /></label>
    <button type="submit">${t("work.save")}</button><button type="button" class="secondary" onClick=${() => onDone(0)}>${t("work.cancel")}</button>
  </form>`;
}

/** The side sheet of one item: its fields, actions, the compare view and the attempts. */
function ItemSheet({ app, project, id, onClose, onChanged }) {
  const [d, setD] = useState(/** @type {any} */ (null));
  const [mode, setMode] = useState("");
  const load = useCallback(() => get(W(id)).then(setD, (e) => toast(e.message)), [id]);
  useEffect(() => { load(); }, [load]);
  useEffect(() => {
    const k = (/** @type {KeyboardEvent} */ e) => { if (e.key === "Escape") onClose(); };
    document.addEventListener("keydown", k);
    return () => document.removeEventListener("keydown", k);
  }, []);
  if (!d) return html`<aside class=${cx("wk-sheet", document.querySelector(".pc-dock") && "wk-beside")}><p class="muted">${t("work.loading")}</p></aside>`;
  const it = d.item, dd = it.data || {};
  const atts = d.attempts || [];
  const ongoing = atts.filter((/** @type {any} */ a) => a.data.status === "ongoing");
  const changed = () => { load(); onChanged(); };
  const decide = async (/** @type {any} */ a, /** @type {string} */ decision) => {
    try { await api("POST", "/api/attempts/" + a.id + "/decide", { decision }); changed(); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const ask = async () => {
    try {
      const { startProjectChat } = await import("../kb/projects_api.js");
      const sid = await startProjectChat(app.me, project, {}, project ? [{ kind: "page", id: project, title: project }] : null);
      await api("POST", "/api/sessions/" + sid + "/send", { text: t("work.ask") + ": " + itemRef(it) + " " + dd.title + " (read record:" + it.id + ")" }).catch(() => {});
      app.refreshSessions();
      app.navigate(sessionHref(project, sid));
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  return html`<aside class=${cx("wk-sheet", document.querySelector(".pc-dock") && "wk-beside")} role="dialog" aria-label=${dd.title}>
    <div class="wk-sh-head"><span class=${"wk-kind k-" + dd.kind}>${kindLabel(dd.kind)}</span><span class="wk-id">${itemRef(it)}</span>
      <b class="wk-sh-title">${dd.title}</b><button type="button" class="icon-btn" aria-label=${t("work.close")} onClick=${onClose}>×</button></div>
    <div class="wk-sh-body">
      ${mode === "edit" ? html`<${ItemEdit} it=${it} onDone=${() => { setMode(""); changed(); }} />` : html`<dl class="wk-fields">
        <div><dt>${t("work.status")}</dt><dd><span class=${"wk-status s-" + dd.status}>${statusLabel(dd.status)}</span></dd></div>
        <div><dt>${t("work.summary")}</dt><dd>${dd.summary || ""}</dd></div>
        <div><dt>${t("work.next_step")}</dt><dd>${dd.next_step || ""}</dd></div>
        <div><dt>${t("work.blocker")}</dt><dd>${dd.blocker || t("work.none_value")}</dd></div>
        <div><dt>${t("work.updated")}</dt><dd>${shortDay(dd.updated || it.date)}</dd></div>
        ${(dd.links || []).length > 0 && html`<div><dt>${t("work.links")}</dt><dd>${dd.links.join(", ")}</dd></div>`}
      </dl>`}
      <div class="wk-actions">
        <button type="button" onClick=${() => setMode(mode === "start" ? "" : "start")}>${t("work.start")}</button>
        <button type="button" class="secondary" onClick=${() => setMode(mode === "edit" ? "" : "edit")}>${t("work.edit")}</button>
        <button type="button" class="secondary" onClick=${ask}>${t("work.ask")}</button>
      </div>
      ${mode === "start" && html`<${StartForm} app=${app} project=${project} it=${it} onCancel=${() => setMode("")} />`}
      <h3 class="wk-h">${t("work.attempts")} <small class="muted">${t("work.in_order", { n: atts.length })}</small></h3>
      ${ongoing.length >= 2 && html`<${Compare} atts=${ongoing} sessions=${d.sessions || {}} onDecide=${decide} />`}
      ${atts.map((/** @type {any} */ a, /** @type {number} */ i) => html`<${AttemptCard} key=${a.id} n=${i + 1} a=${a} s=${(d.sessions || {})[a.data.session_id]}
        project=${project} adopted=${dd.adopted === a.id} onDecide=${decide} onSaved=${changed} />`)}
    </div>
  </aside>`;
}

function ItemEdit({ it, onDone }) {
  const [v, setV] = useState({ ...it.data });
  const field = (/** @type {string} */ k, /** @type {string} */ label) => html`<label>${label}<textarea rows="2" value=${v[k] || ""}
    onInput=${(/** @type {any} */ e) => setV({ ...v, [k]: e.currentTarget.value })}></textarea></label>`;
  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    const data = { ...v, updated: new Date().toISOString().slice(0, 10) };
    for (const k of ["summary", "next_step", "blocker"]) if (!data[k]) data[k] = null;
    try { await api("PATCH", "/api/records/" + it.id, { data }); toast(t("work.saved"), "info"); onDone(); } catch (err) { toast(/** @type {any} */ (err).message); }
  };
  return html`<form class="wk-form" onSubmit=${save}>
    <label>${t("work.new_name")}<input value=${v.title || ""} onInput=${(/** @type {any} */ e) => setV({ ...v, title: e.currentTarget.value })} /></label>
    <label>${t("work.status")}<select value=${v.status} onChange=${(/** @type {any} */ e) => setV({ ...v, status: e.currentTarget.value })}>
      ${STATUSES.map((s) => html`<option value=${s}>${statusLabel(s)}</option>`)}</select></label>
    ${field("summary", t("work.summary"))}${field("next_step", t("work.next_step"))}${field("blocker", t("work.blocker"))}
    <div class="buttons"><button type="submit">${t("work.save")}</button><button type="button" class="secondary" onClick=${onDone}>${t("work.cancel")}</button></div>
  </form>`;
}

/** Ongoing attempts side by side: approach, outcome, what each verified, the next step. */
function Compare({ atts, sessions, onDecide }) {
  const row = (/** @type {string} */ label, /** @type {(a:any)=>any} */ f) => html`<tr><th scope="row">${label}</th>${atts.map((/** @type {any} */ a) => html`<td>${f(a)}</td>`)}</tr>`;
  return html`<div class="wk-compare"><div class="wk-cmp-head"><b>${t("work.compare")}</b> <span class="muted">${t("work.compare_sub", { n: atts.length })}</span></div>
    <div class="wk-tablewrap"><table><tbody>
      ${row(t("work.attempt"), (a) => html`#${a.id} · ${a.data.session_kind || ""}${(sessions[a.data.session_id] || {}).machine ? " · " + sessions[a.data.session_id].machine : ""}`)}
      ${row(t("work.approach"), (a) => a.data.approach)}
      ${row(t("work.outcome"), (a) => a.data.outcome || "")}
      ${row(t("work.verified"), (a) => html`<ul class="wk-ul">${(a.data.verified || []).map((/** @type {any} */ v) => html`<li><b>${v.statement}</b></li>`)}</ul>`)}
      ${row(t("work.next_step"), (a) => a.data.next_step || "")}
      ${row("", (a) => html`<div class="buttons"><button type="button" onClick=${() => onDecide(a, "adopt")}>${t("work.adopt")}</button>
        <button type="button" class="secondary" onClick=${() => onDecide(a, "drop")}>${t("work.drop")}</button></div>`)}
    </tbody></table></div></div>`;
}

const lines = (/** @type {string} */ s) => s.split("\n").map((x) => x.trim()).filter(Boolean);

/** One attempt: its summary as fields, the marker of who wrote it, Edit, Adopt and Drop. */
function AttemptCard({ n, a, s, project, adopted, onDecide, onSaved }) {
  const d = a.data || {};
  const [edit, setEdit] = useState(false);
  const [showBrief, setShowBrief] = useState(false);
  const list = (/** @type {string[]} */ xs) => html`<ul class="wk-ul">${xs.map((x) => html`<li>${x}</li>`)}</ul>`;
  const f = (/** @type {string} */ label, /** @type {any} */ v) => v && (!Array.isArray(v) || v.length) ? html`<div><dt>${label}</dt><dd>${v}</dd></div>` : null;
  return html`<div class=${cx("wk-att", "a-" + d.status, adopted && "adopted")}>
    <div class="wk-att-head"><b>#${n}</b><span class=${"wk-kind k-" + (d.session_kind || "")}>${d.session_kind || ""}</span>
      <span class="muted">${[d.machine, a.date ? shortDay(a.date) : ""].filter(Boolean).join(" · ")}</span>
      <span class=${"wk-astatus s-" + d.status}>${attemptStatus(d.status)}</span></div>
    <div class="wk-att-title">${d.approach}</div>
    ${edit ? html`<${SummaryEdit} a=${a} onDone=${(/** @type {boolean} */ saved) => { setEdit(false); if (saved) onSaved(); }} />` : html`<dl class="wk-fields">
      ${f(t("work.goal"), d.goal)}${f(t("work.outcome"), d.outcome)}
      ${f(t("work.verified"), (d.verified || []).length > 0 && html`<ul class="wk-ul">${d.verified.map((/** @type {any} */ v) => html`<li>${v.statement} <span class="wk-ev">${v.evidence}</span></li>`)}</ul>`)}
      ${f(t("work.inferred"), (d.inferred || []).length > 0 && list(d.inferred))}
      ${f(t("work.changed"), (d.changed || []).length > 0 && html`<ul class="wk-ul">${d.changed.map((/** @type {any} */ c) => html`<li><s>${c.old}</s> → ${c.new}${c.correction ? html` <span class="wk-ev">${t("work.correction", { id: c.correction })}</span>` : ""}</li>`)}</ul>`)}
      ${f(t("work.dead_ends"), (d.dead_ends || []).length > 0 && list(d.dead_ends))}
      ${f(t("work.next_step"), d.next_step)}
      ${f(t("work.artifacts"), (d.artifacts || []).length > 0 && list(d.artifacts))}
    </dl>`}
    ${showBrief && d.brief && html`<pre class="wk-brief">${d.brief}</pre>`}
    <div class="wk-att-foot">
      ${d.session_id && html`<a href=${sessionHref(project, d.session_id)}>${t("work.open_session")} →</a>`}
      ${d.brief && html`<button type="button" class="link" onClick=${() => setShowBrief(!showBrief)}>${t("work.brief")}</button>`}
      <span class=${cx("wk-by", "by-" + (d.summary_by || "none"))} title=${d.summary_by === "hub" ? t("work.by.hub_title") : ""}>${byLabel(d.summary_by)}</span>
      ${s && s.state && html`<span class="muted small">${s.state}</span>`}
      <span class="wk-grow"></span>
      ${!edit && html`<button type="button" class="secondary" onClick=${() => setEdit(true)}>${t("work.edit_summary")}</button>`}
      ${d.status === "ongoing" || d.status === "inconclusive" ? html`<button type="button" onClick=${() => onDecide(a, "adopt")}>${t("work.adopt")}</button>
        <button type="button" class="secondary" onClick=${() => onDecide(a, "drop")}>${t("work.drop")}</button>`
        : html`<button type="button" class="secondary" onClick=${() => onDecide(a, "reopen")}>${t("work.reopen")}</button>`}
    </div>
  </div>`;
}

/** The person's edit of a summary: plain text, lists one per line; it is marked as theirs. */
function SummaryEdit({ a, onDone }) {
  const d = a.data || {};
  const [v, setV] = useState({
    goal: d.goal || "", outcome: d.outcome || "", next_step: d.next_step || "",
    verified: (d.verified || []).map((/** @type {any} */ x) => x.statement + " — " + x.evidence).join("\n"),
    inferred: (d.inferred || []).join("\n"), dead_ends: (d.dead_ends || []).join("\n"),
  });
  const ta = (/** @type {string} */ k, /** @type {string} */ label, hint = "") => html`<label>${label}${hint && html` <small class="muted">${hint}</small>`}
    <textarea rows="3" value=${/** @type {any} */ (v)[k]} onInput=${(/** @type {any} */ e) => setV({ ...v, [k]: e.currentTarget.value })}></textarea></label>`;
  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    const verified = lines(v.verified).map((l) => {
      const [st, ...ev] = l.split(/\s+—\s+/);
      return { statement: st, evidence: ev.join(" — ") };
    }).filter((x) => x.statement && x.evidence);
    const data = { goal: v.goal || null, outcome: v.outcome || null, next_step: v.next_step || null, verified,
      inferred: lines(v.inferred), dead_ends: lines(v.dead_ends), summary_by: "person", summary_at: new Date().toISOString() };
    try { await api("PATCH", "/api/records/" + a.id, { data }); onDone(true); } catch (err) { toast(/** @type {any} */ (err).message); }
  };
  return html`<form class="wk-form" onSubmit=${save}>
    ${ta("goal", t("work.goal"))}${ta("outcome", t("work.outcome"))}${ta("verified", t("work.verified"), t("work.verified_hint"))}
    ${ta("inferred", t("work.inferred"), t("work.lines_hint"))}${ta("dead_ends", t("work.dead_ends"), t("work.lines_hint"))}${ta("next_step", t("work.next_step"))}
    <div class="buttons"><button type="submit">${t("work.save")}</button><button type="button" class="secondary" onClick=${() => onDone(false)}>${t("work.cancel")}</button></div>
  </form>`;
}

/** Start session: kind, machine, directory, the prefilled brief and the worktree note. */
function StartForm({ app, project, it, onCancel }) {
  const [kind, setKind] = useState("code");
  const [machines, setMachines] = useState(/** @type {any[]} */ ([]));
  const [machine, setMachine] = useState("");
  const [cwd, setCwd] = useState("");
  const [approach, setApproach] = useState("");
  const [brief, setBrief] = useState("");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    get(W(it.id) + "/brief").then((r) => {
      const all = r.brief || "";
      const i = all.lastIndexOf("\n", all.length - 2);
      setBrief(all.slice(0, i + 1).trimEnd() + "\n");
      setNote(all.slice(i + 1).trim());
      setMachine((m) => m || r.machine || "");
      setCwd((c) => c || r.cwd || "");
    }, (e) => toast(e.message));
    get("/api/machines").then((r) => {
      const ms = (r.machines || []).filter((/** @type {any} */ m) => m.online);
      setMachines(ms);
      setMachine((m) => m || (ms[0] && ms[0].name) || "");
    }, () => {});
  }, [it.id]);
  const m = machines.find((x) => x.name === machine);
  const go = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setBusy(true);
    try {
      const text = (brief.trimEnd() + (note.trim() ? "\n\n" + note.trim() : "")).trim();
      const r = await api("POST", W(it.id) + "/start", { kind, approach, brief: text, machine: kind === "code" ? machine : "", cwd: kind === "code" ? cwd : "" });
      if (r.error) toast(r.error);
      toast(t("work.started"), "info");
      app.refreshSessions();
      app.navigate(sessionHref(project, r.session_id));
    } catch (err) { toast(/** @type {any} */ (err).message); } finally { setBusy(false); }
  };
  return html`<form class="wk-start" onSubmit=${go}>
    <b>${t("work.start_for", { id: itemRef(it) })}</b>
    <div class="wk-row"><span class="wk-lab">${t("work.kind_label")}</span><span class="wk-seg">${["chat", "code"].map((k) => html`<button type="button"
      aria-pressed=${kind === k ? "true" : "false"} onClick=${() => setKind(k)}>${k === "chat" ? t("work.chat") : t("work.code")}</button>`)}</span></div>
    ${kind === "code" && html`<label class="wk-row"><span class="wk-lab">${t("work.machine")}</span><select value=${machine} onChange=${(/** @type {any} */ e) => setMachine(e.currentTarget.value)}>
      ${machines.map((x) => html`<option key=${x.name} value=${x.name}>${x.name}</option>`)}${machine && !m && html`<option value=${machine}>${machine}</option>`}</select></label>
    <label class="wk-row"><span class="wk-lab">${t("work.directory")}</span><input list="wk-cwds" value=${cwd} required onInput=${(/** @type {any} */ e) => setCwd(e.currentTarget.value)} />
      <datalist id="wk-cwds">${((m && m.projects) || []).map((/** @type {string} */ p) => html`<option value=${p} />`)}</datalist></label>`}
    <label class="wk-row"><span class="wk-lab">${t("work.approach")}</span><input value=${approach} required maxlength="200" onInput=${(/** @type {any} */ e) => setApproach(e.currentTarget.value)} /></label>
    <label class="wk-row wk-top"><span class="wk-lab">${t("work.brief")}</span><textarea rows="12" value=${brief} onInput=${(/** @type {any} */ e) => setBrief(e.currentTarget.value)}></textarea></label>
    <label class="wk-row wk-top"><span class="wk-lab">${t("work.note")}</span><textarea rows="2" value=${note} onInput=${(/** @type {any} */ e) => setNote(e.currentTarget.value)}></textarea></label>
    <p class="muted small wk-hint">${t("work.note_hint")}</p>
    <div class="buttons"><button type="button" class="secondary" onClick=${onCancel}>${t("work.cancel")}</button>
      <button type="submit" disabled=${busy || !approach || (kind === "code" && (!machine || !cwd))}>${t("work.go")}</button></div>
  </form>`;
}
