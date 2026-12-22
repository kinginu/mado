// Small parts of the page view: understanding chips, the recall question, the outline,
// the resume bar, record tables, references and the reader pane.
import { html, useState, useEffect } from "../lib.js";
import * as marks from "./marks.js";
import { levelName, fmtMD, fmtMin } from "./page_util.js";
import { statusName } from "./colors.js";
import { t } from "../i18n.js";
import { readerView } from "./pages_api.js";
import { isOffline } from "./offline.js";
import { RecordMap, loadMapConfig } from "../components/map.js";

const LEVELS = ["unknown", "vague", "known"];

/** "Known (11/1)" or Unrated. */
export function levelText(/** @type {string} */ item, withDate = true) {
  const u = marks.understanding(item);
  if (!u || !u.level || u.level === "unrated") return levelName("unrated");
  return withDate && u.at ? t("kb.parts.level_at", { level: levelName(u.level), date: fmtMD(u.at) }) : levelName(u.level);
}

/** The understanding chip by a title or a section heading; changeable (DESIGN §33.7). */
export function UChip({ item, prefix }) {
  const [open, setOpen] = useState(false);
  const u = marks.understanding(item);
  const lv = u && u.level && u.level !== "unrated" ? u.level : "none";
  return html`<span class=${"pg-u pg-u-" + lv + (open ? " pg-u-open" : "")} data-u-item=${item}>
    <button type="button" class="pg-u-cur" title=${t("kb.parts.u_title")}
      onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); setOpen(!open); }}>${t("kb.parts.chip", { prefix: prefix || t("kb.parts.understanding"), v: levelText(item) })}</button>
    ${open && html`<span class="pg-u-menu">${LEVELS.map((v) => html`<button type="button" data-v=${v}
      onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); marks.setUnderstanding(item, /** @type {any} */ (v)); setOpen(false); }}>${levelName(v)}</button>`)}</span>`}
  </span>`;
}

/**
 * The project statuses of an item when it is placed only on project maps (null otherwise):
 * understanding means little for a project node, so the page shows its status instead.
 */
export function projectOnly(/** @type {any} */ d, /** @type {string} */ item) {
  const kinds = (d && d.map_kinds) || {};
  const ps = ((d && d.placements) || []).filter((/** @type {any} */ p) => p.item_id === item);
  if (!ps.length || ps.some((/** @type {any} */ p) => kinds[p.map_id] !== "project")) return null;
  return ((d && d.project) || []).filter((/** @type {any} */ s) => s.item_id === item);
}

/** Read-only status chips of a project node, each linking to the node on its map. */
export function StatusChips({ list, prefix }) {
  return html`${list.map((/** @type {any} */ s) => html`<a key=${s.map_id} class=${"pg-u pg-st pg-st-" + (s.status || "none")}
    href=${"/kb/maps/" + encodeURIComponent(s.map_id) + "?focus=" + encodeURIComponent(s.item_id)}
    title=${t("kb.parts.status_title", { map: s.title_ja || s.map_id })}>${t("kb.parts.chip", { prefix: prefix || t("kb.parts.status"), v: statusName(s.status) || t("kb.parts.status_none") })}${list.length > 1 ? t("kb.paren", { x: s.title_ja || s.map_id }) : ""}</a>`)}`;
}

/** The chip by a title or heading: the status on project-only items, else understanding. */
export function ItemChip({ d, item, prefix }) {
  const st = projectOnly(d, item);
  return st ? html`<${StatusChips} list=${st} prefix=${prefix} />` : html`<${UChip} item=${item} prefix=${prefix} />`;
}

/** The quiet "Could you explain it?" after revealing in recall mode. */
export function Ask({ item, label }) {
  const [chosen, setChosen] = useState("");
  return html`<div class="pg-ask" onClick=${(/** @type {Event} */ e) => e.stopPropagation()}>
    <span>${label ? t("kb.parts.ask_label", { label }) : t("kb.parts.ask")}</span>
    ${LEVELS.map((v) => html`<button type="button" data-v=${v} aria-pressed=${chosen === v ? "true" : "false"}
      onClick=${() => { marks.setUnderstanding(item, /** @type {any} */ (v)); setChosen(v); }}>${levelName(v)}</button>`)}
    ${chosen && html`<small class="pg-ask-done">${t("kb.parts.ask_done", { v: levelText(item) })}</small>`}
  </div>`;
}

/** The contents with the current section, unread dots and bookmark marks. */
export function Outline({ outline, current, unread, bookmarked, onGo }) {
  const tops = outline.filter((/** @type {any} */ s) => s.depth === 0);
  const item = (/** @type {any} */ s) => html`<a href=${"#" + s.id}
    class=${[s.id === current && "pg-on", unread.has(s.id) && "pg-unread", bookmarked.has(s.id) && "pg-bookmarked"].filter(Boolean).join(" ")}
    onClick=${(/** @type {Event} */ e) => { e.preventDefault(); onGo(s.id); }}>${s.heading}</a>`;
  return html`<nav class="pg-card pg-toc"><h3>${t("kb.parts.toc")}</h3><ol>${tops.map((s) => {
    const subs = outline.filter((/** @type {any} */ c) => c.parent === s.id);
    return html`<li>${item(s)}${subs.length > 0 && html`<ol>${subs.map((c) => html`<li>${item(c)}</li>`)}</ol>`}</li>`;
  })}</ol></nav>`;
}

/** The "last time" bar. */
export function ResumeBar({ heading, at, onGo, onClose }) {
  return html`<div class="pg-resume" role="status"><span>${t("kb.parts.resume_last")}<b>${heading}</b>${t("kb.paren", { x: fmtMin(at) })}</span>
    <button type="button" class="pg-resume-go" onClick=${onGo}>${t("kb.continue")}</button>
    <button type="button" class="pg-resume-x" aria-label=${t("kb.close")} onClick=${onClose}>×</button></div>`;
}

/** A record embed from GET …/records (`rec` undefined while loading, null when absent); `fixed` is a share's plain table. */
export function RecordTable({ id, rec, fixed = false }) {
  if (rec === undefined) return html`<div class="pg-recmeta muted">${t("kb.parts.rec_loading", { id })}</div>`;
  if (!rec) return html`<div class="pg-recmeta">${t("kb.parts.rec_missing", { id })}</div>`;
  if (rec.error) return html`<div class="pg-recmeta">${t("kb.parts.rec_error", { id, error: rec.error })}</div>`;
  if (rec.query) return rec.view === "map" && !fixed ? html`<${MapTable} rec=${rec} />` : html`<${QueryTable} rec=${rec} fixed=${fixed} />`;
  const num = (rec.columns || []).map((/** @type {string} */ _, /** @type {number} */ i) =>
    i > 0 && (rec.rows || []).length > 0 && (rec.rows || []).every((/** @type {string[]} */ r) => r[i] === "" || /^-?[\d.,]+%?$/.test(r[i] || "")));
  return html`<div class="pg-tablewrap"><table>
    ${rec.title && html`<caption>${rec.title}</caption>`}
    <thead><tr>${(rec.columns || []).map((/** @type {string} */ c, /** @type {number} */ i) => html`<th scope="col" class=${num[i] ? "pg-num" : ""}>${c}</th>`)}</tr></thead>
    <tbody>${(rec.rows || []).map((/** @type {any[]} */ r) => html`<tr>${r.map((v, i) => i === 0
      ? html`<th scope="row">${String(v)}</th>` : html`<td class=${num[i] ? "pg-num" : ""}>${String(v)}</td>`)}</tr>`)}</tbody>
  </table></div><p class="pg-recmeta">${fixed ? t("share.rec_frozen") : t("kb.parts.rec_live", { id })}${rec.type ? t("kb.paren", { x: rec.type }) : ""}${rec.more ? t("kb.parts.rec_more") : ""}</p>`;
}

const isNum = (/** @type {string} */ v) => /^-?[\d.,]+%?$/.test(v);

/**
 * A records query with view=map (DESIGN §38.2): pins over the hub's basemap, toggled with
 * the table; the table alone when the map is off, offline, without points or on failure.
 */
function MapTable({ rec }) {
  const points = rec.points || [];
  const [cfg, setCfg] = useState(/** @type {any} */ (undefined));
  const [asTable, setAsTable] = useState(false);
  const [failed, setFailed] = useState(false);
  const [sel, setSel] = useState(-1);
  useEffect(() => {
    if (!points.length || isOffline()) { setCfg(null); return; }
    let gone = false;
    // The hub's basemap, whether or not the location history is on: null when there is none.
    loadMapConfig().then((st) => { if (!gone) setCfg((st && st.map) || null); }, () => { if (!gone) setCfg(null); });
    return () => { gone = true; };
  }, [rec]);
  if (cfg === undefined) return html`<div class="pg-recmeta muted">${t("kb.loading")}</div>`;
  if (!cfg || failed) return html`<${QueryTable} rec=${rec} />`;
  const rows = rec.rows || [], cols = rec.columns || [];
  const missing = rows.length - points.length;
  const toggle = html`<button type="button" class="link pg-recmap-toggle" onClick=${() => setAsTable(!asTable)}>${asTable ? t("kb.parts.rmap_show_map") : t("kb.parts.rmap_show_table")}</button>`;
  if (asTable) return html`<div class="pg-recmap-wrap"><${QueryTable} rec=${rec} /><p class="pg-recmeta">${toggle}</p></div>`;
  const row = sel >= 0 ? rows[sel] : null;
  return html`<div class="pg-recmap-wrap">
    ${rec.title && html`<p class="pg-recmap-title">${rec.title}</p>`}
    <${RecordMap} cfg=${cfg} points=${points} labelOf=${(/** @type {number} */ i) => String((rows[i] || [])[0] || "")} selected=${sel}
      onSelect=${setSel} onFail=${() => setFailed(true)} label=${t("kb.parts.rmap_label", { type: rec.title || rec.type || "" })} />
    ${row && html`<div class="pg-recmap-card" role="status">
      <b>${row[0]}</b>
      ${cols.length > 1 && html`<dl>${cols.slice(1).map((/** @type {string} */ c, /** @type {number} */ i) => html`<dt>${c}</dt><dd>${row[i + 1]}</dd>`)}</dl>`}
      ${rec.type && html`<a href=${"/records/" + encodeURIComponent(rec.type)}>${t("kb.parts.rmap_open")}</a>`}
      <button type="button" class="link pg-recmap-x" aria-label=${t("kb.close")} onClick=${() => setSel(-1)}>×</button></div>`}
    <p class="pg-recmeta">${missing > 0 && html`${t("kb.parts.rmap_count", { n: rows.length, m: missing })} `}${toggle}</p>
    <p class="pg-recmeta">${t("kb.parts.rq_live", { type: rec.type || "" })}${rec.project ? t("kb.paren", { x: rec.project }) : ""}${rec.more ? t("kb.parts.rq_more") : ""}</p></div>`;
}

/** A records query table (DESIGN §38.2): sorted by a header click, filtered by text; `fixed` has neither. */
function QueryTable({ rec, fixed = false }) {
  const [sort, setSort] = useState({ col: -1, desc: false });
  const [q, setQ] = useState("");
  const cols = rec.columns || [];
  const num = cols.map((/** @type {string} */ _, /** @type {number} */ i) =>
    (rec.rows || []).length > 0 && (rec.rows || []).every((/** @type {string[]} */ r) => r[i] === "" || isNum(r[i] || "")));
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  let rows = (rec.rows || []).filter((/** @type {string[]} */ r) => {
    const s = r.join("\u0000").toLowerCase();
    return words.every((w) => s.includes(w));
  });
  if (sort.col >= 0) {
    const c = sort.col;
    rows = rows.slice().sort((/** @type {string[]} */ a, /** @type {string[]} */ b) => {
      const x = a[c] || "", y = b[c] || "";
      if (!x !== !y) return x ? -1 : 1; // empty cells last either way
      const d = num[c] ? parseFloat(x.replace(/,/g, "")) - parseFloat(y.replace(/,/g, "")) : x.localeCompare(y, undefined, { numeric: true });
      return sort.desc ? -d : d;
    });
  }
  const click = (/** @type {number} */ i) => setSort(sort.col === i ? { col: i, desc: !sort.desc } : { col: i, desc: false });
  const arrow = (/** @type {number} */ i) => sort.col === i ? (sort.desc ? " ▼" : " ▲") : "";
  return html`<div class="pg-rq">
    ${!fixed && html`<div class="pg-rq-bar"><input type="search" class="pg-rq-filter" placeholder=${t("kb.parts.rq_filter")} aria-label=${t("kb.parts.rq_filter")}
      value=${q} onInput=${(/** @type {any} */ e) => setQ(e.target.value)} />
      <span class="pg-recmeta">${t("kb.parts.rq_count", { n: rows.length, total: rec.total || 0 })}</span></div>`}
    <div class="pg-tablewrap"><table class="pg-rq-table">
    ${rec.title && html`<caption>${rec.title}</caption>`}
    <thead><tr>${cols.map((/** @type {string} */ c, /** @type {number} */ i) => html`<th scope="col" class=${num[i] ? "pg-num" : ""}
      aria-sort=${sort.col === i ? (sort.desc ? "descending" : "ascending") : undefined}>
      ${fixed ? c : html`<button type="button" class="pg-rq-sort" title=${t("kb.parts.rq_sort", { col: c })} onClick=${() => click(i)}>${c}${arrow(i)}</button>`}</th>`)}</tr></thead>
    <tbody>${rows.map((/** @type {string[]} */ r) => html`<tr>${r.map((v, i) => html`<td class=${num[i] ? "pg-num" : ""}>${String(v)}</td>`)}</tr>`)}</tbody>
  </table></div>
  <p class="pg-recmeta">${fixed ? t("share.rq_frozen", { type: rec.type || "" }) : t("kb.parts.rq_live", { type: rec.type || "" })}${rec.project ? t("kb.paren", { x: rec.project }) : ""}${rec.more ? t("kb.parts.rq_more") : ""}</p></div>`;
}

export const citeName = (/** @type {string} */ k) => ({ issue: "issue", pr: "PR", paper: t("kb.cite.paper"), book: t("kb.cite.book"), web: "Web", session: t("kb.cite.session") })[k] || t("kb.cite.other");
/** The external URL of a typed reference, or "" (only https and known forms). */
export function citeHref(/** @type {string} */ kind, /** @type {string} */ ref) {
  let m;
  if (kind === "session" && (m = /^session:([\w.-]+)$/.exec(ref))) return "/kb/sessions/" + encodeURIComponent(m[1]);
  if ((kind === "issue" || kind === "pr") && (m = /^([\w.-]+\/[\w.-]+)#(\d+)$/.exec(ref))) return `https://github.com/${m[1]}/${kind === "pr" ? "pull" : "issues"}/${m[2]}`;
  if (kind === "paper" && (m = /^arxiv:([\w.\/-]+)$/.exec(ref))) return "https://arxiv.org/abs/" + m[1];
  if (kind === "paper" && (m = /^doi:(\S+)$/.exec(ref))) return "https://doi.org/" + m[1];
  if (/^https:\/\/[^\s"<>]+$/.test(ref) && kind !== "book" && kind !== "session") return ref;
  return "";
}
/** A typed reference; `fixed` (a share) links only to https addresses and shows no raw ref. */
export function Cite({ kind, refv, kids, fixed = false }) {
  const href = fixed && !citeHref(kind, refv).startsWith("https://") ? "" : citeHref(kind, refv);
  const ext = href.startsWith("https://");
  return html`<cite class=${"pg-cite pg-cite-" + (kind || "other")}><span class="pg-cite-kind">${citeName(kind)}</span>
    ${href ? html`<a href=${href} target=${ext ? "_blank" : undefined} rel=${ext ? "noopener noreferrer" : undefined}>${kids}</a>` : kids}
    ${!href && refv && !fixed && html` <small class="muted">${refv}</small>`}</cite>`;
}

/** The model's view: the reader view as the tools page it (16 KB parts), with its section ids. */
export function ReaderPane({ pageID, version, focus }) {
  const [parts, setParts] = useState(/** @type {string[]} */ ([]));
  const [next, setNext] = useState(0);
  const [busy, setBusy] = useState(true);
  const [err, setErr] = useState("");
  const more = (/** @type {number} */ cur) => {
    setBusy(true);
    return readerView(pageID, "", cur).then((r) => {
      setParts((p) => (cur ? [...p, r.text || ""] : [r.text || ""]));
      setNext(r.next_cursor || 0);
      setBusy(false);
    }, (e) => { setErr(e.message); setBusy(false); });
  };
  useEffect(() => { setParts([]); setNext(0); more(0); }, [pageID, version]);
  const text = parts.join("");
  useEffect(() => {
    if (!focus || !text) return;
    const el = document.getElementById("kbai-" + focus);
    const pane = el && el.closest(".pg-aipane");
    if (el && pane) pane.scrollTop = Math.max(0, /** @type {HTMLElement} */ (el).offsetTop - 70);
  }, [focus, text]);
  if (err) return html`<div class="pg-aihead">${err}</div>`;
  if (!parts.length) return html`<div class="pg-aihead muted">${t("kb.loading")}</div>`;
  const bytes = new TextEncoder().encode(text).length;
  return html`<div class="pg-aihead"><b>${t("kb.parts.ai_title")}</b>　${t("kb.parts.ai_size", { parts: parts.length, chars: text.length, bytes })}</div>
    <pre class="pg-aitext">${text.split("\n").map((l) => {
      const m = /^#{1,4} .*\{#([a-z0-9-]+)/.exec(l);
      if (!m) return l + "\n";
      const i = l.lastIndexOf("{");
      return html`<span class="pg-ai-h" id=${"kbai-" + m[1]}>${l.slice(0, i)}<span class="pg-ai-id">${l.slice(i)}</span></span>${"\n"}`;
    })}</pre>
    ${next > 0 && html`<div class="pg-ai-more"><button type="button" class="secondary" disabled=${busy} onClick=${() => more(next)}>${t("kb.parts.ai_more", { cursor: String(next) })}</button>
      <small class="muted">${t("kb.parts.ai_more_note")}</small></div>`}`;
}
