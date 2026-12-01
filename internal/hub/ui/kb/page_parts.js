// Small parts of the page view: understanding chips, the recall question, the outline,
// the resume bar, record tables, references and the reader pane.
import { html, useState, useEffect } from "../lib.js";
import * as marks from "./marks.js";
import { LEVEL_JA, fmtMD, fmtMin } from "./page_util.js";
import { STATUS_JA } from "./colors.js";
import { readerView } from "./pages_api.js";

const LEVELS = ["unknown", "vague", "known"];

/** "知っている（11/01）" or 未評価. */
export function levelText(/** @type {string} */ item, withDate = true) {
  const u = marks.understanding(item);
  if (!u || !u.level || u.level === "unrated") return "未評価";
  return (LEVEL_JA[u.level] || u.level) + (withDate && u.at ? `（${fmtMD(u.at)}）` : "");
}

/** The understanding chip by a title or a section heading; changeable (DESIGN §33.7). */
export function UChip({ item, prefix }) {
  const [open, setOpen] = useState(false);
  const u = marks.understanding(item);
  const lv = u && u.level && u.level !== "unrated" ? u.level : "none";
  return html`<span class=${"pg-u pg-u-" + lv + (open ? " pg-u-open" : "")} data-u-item=${item}>
    <button type="button" class="pg-u-cur" title="理解（想起したときに付ける．読んだだけでは変わらない）"
      onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); setOpen(!open); }}>${prefix ? prefix + "：" : "理解："}${levelText(item)}</button>
    ${open && html`<span class="pg-u-menu">${LEVELS.map((v) => html`<button type="button" data-v=${v}
      onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); marks.setUnderstanding(item, /** @type {any} */ (v)); setOpen(false); }}>${LEVEL_JA[v]}</button>`)}</span>`}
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
    title=${"地図「" + (s.title_ja || s.map_id) + "」の状態（地図で変える）"}>${prefix ? prefix + "：" : "状態："}${STATUS_JA[/** @type {"done"} */ (s.status)] || "未設定"}${list.length > 1 ? "（" + (s.title_ja || s.map_id) + "）" : ""}</a>`)}`;
}

/** The chip by a title or heading: the status on project-only items, else understanding. */
export function ItemChip({ d, item, prefix }) {
  const st = projectOnly(d, item);
  return st ? html`<${StatusChips} list=${st} prefix=${prefix} />` : html`<${UChip} item=${item} prefix=${prefix} />`;
}

/** The quiet 「説明できた？」 after revealing in recall mode. */
export function Ask({ item, label }) {
  const [chosen, setChosen] = useState("");
  return html`<div class="pg-ask" onClick=${(/** @type {Event} */ e) => e.stopPropagation()}>
    <span>${label ? label + "：説明できた？" : "説明できた？"}</span>
    ${LEVELS.map((v) => html`<button type="button" data-v=${v} aria-pressed=${chosen === v ? "true" : "false"}
      onClick=${() => { marks.setUnderstanding(item, /** @type {any} */ (v)); setChosen(v); }}>${LEVEL_JA[v]}</button>`)}
    ${chosen && html`<small class="pg-ask-done">記録：${levelText(item)}</small>`}
  </div>`;
}

/** 目次 with the current section, unread dots and bookmark marks. */
export function Outline({ outline, current, unread, bookmarked, onGo }) {
  const tops = outline.filter((/** @type {any} */ s) => s.depth === 0);
  const item = (/** @type {any} */ s) => html`<a href=${"#" + s.id}
    class=${[s.id === current && "pg-on", unread.has(s.id) && "pg-unread", bookmarked.has(s.id) && "pg-bookmarked"].filter(Boolean).join(" ")}
    onClick=${(/** @type {Event} */ e) => { e.preventDefault(); onGo(s.id); }}>${s.heading}</a>`;
  return html`<nav class="pg-card pg-toc"><h3>目次</h3><ol>${tops.map((s) => {
    const subs = outline.filter((/** @type {any} */ c) => c.parent === s.id);
    return html`<li>${item(s)}${subs.length > 0 && html`<ol>${subs.map((c) => html`<li>${item(c)}</li>`)}</ol>`}</li>`;
  })}</ol></nav>`;
}

/** 前回の続き bar. */
export function ResumeBar({ heading, at, onGo, onClose }) {
  return html`<div class="pg-resume" role="status"><span>前回の続き：<b>${heading}</b>（${fmtMin(at)}）</span>
    <button type="button" class="pg-resume-go" onClick=${onGo}>続きから読む</button>
    <button type="button" class="pg-resume-x" aria-label="閉じる" onClick=${onClose}>×</button></div>`;
}

/** A record embed from GET …/records (`rec` undefined while loading, null when absent). */
export function RecordTable({ id, rec }) {
  if (rec === undefined) return html`<div class="pg-recmeta muted">記録 <code>${id}</code> を読み込み中…</div>`;
  if (!rec) return html`<div class="pg-recmeta">記録 <code>${id}</code> を取得できない</div>`;
  if (rec.error) return html`<div class="pg-recmeta">記録 <code>${id}</code>：${rec.error}</div>`;
  const num = (rec.columns || []).map((/** @type {string} */ _, /** @type {number} */ i) =>
    i > 0 && (rec.rows || []).length > 0 && (rec.rows || []).every((/** @type {string[]} */ r) => r[i] === "" || /^-?[\d.,]+%?$/.test(r[i] || "")));
  return html`<div class="pg-tablewrap"><table>
    ${rec.title && html`<caption>${rec.title}</caption>`}
    <thead><tr>${(rec.columns || []).map((/** @type {string} */ c, /** @type {number} */ i) => html`<th scope="col" class=${num[i] ? "pg-num" : ""}>${c}</th>`)}</tr></thead>
    <tbody>${(rec.rows || []).map((/** @type {any[]} */ r) => html`<tr>${r.map((v, i) => i === 0
      ? html`<th scope="row">${String(v)}</th>` : html`<td class=${num[i] ? "pg-num" : ""}>${String(v)}</td>`)}</tr>`)}</tbody>
  </table></div><p class="pg-recmeta">記録 <code>${id}</code> のライブ表示${rec.type ? "（" + rec.type + "）" : ""}${rec.more ? "．続きは記録の画面で" : ""}</p>`;
}

const CITE_JA = /** @type {Record<string,string>} */ ({ issue: "issue", pr: "PR", paper: "論文", book: "書籍", web: "Web", session: "セッション" });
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
export function Cite({ kind, refv, kids }) {
  const href = citeHref(kind, refv);
  const ext = href.startsWith("https://");
  return html`<cite class=${"pg-cite pg-cite-" + (kind || "other")}><span class="pg-cite-kind">${CITE_JA[kind] || "参照"}</span>
    ${href ? html`<a href=${href} target=${ext ? "_blank" : undefined} rel=${ext ? "noopener noreferrer" : undefined}>${kids}</a>` : kids}
    ${!href && refv && html` <small class="muted">${refv}</small>`}</cite>`;
}

/** AI が読む形: the reader view as the tools page it (16 KB parts), with its section ids. */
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
  if (!parts.length) return html`<div class="pg-aihead muted">読み込み中…</div>`;
  const bytes = new TextEncoder().encode(text).length;
  return html`<div class="pg-aihead"><b>AI が読む形</b>　${parts.length} 回目まで ${text.length} 文字 / ${bytes} バイト（文字数でありトークン数ではない）</div>
    <pre class="pg-aitext">${text.split("\n").map((l) => {
      const m = /^#{1,4} .*\{#([a-z0-9-]+)/.exec(l);
      if (!m) return l + "\n";
      const i = l.lastIndexOf("{");
      return html`<span class="pg-ai-h" id=${"kbai-" + m[1]}>${l.slice(0, i)}<span class="pg-ai-id">${l.slice(i)}</span></span>${"\n"}`;
    })}</pre>
    ${next > 0 && html`<div class="pg-ai-more"><button type="button" class="secondary" disabled=${busy} onClick=${() => more(next)}>続きを読む（cursor=${next}）</button>
      <small class="muted">モデルも 16 KB ずつ続きを取る</small></div>`}`;
}
