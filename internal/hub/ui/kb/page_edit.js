// Editing by the person on desktops (DESIGN §33.18): corrections in place through the text
// route, the source editor of one section with the hub's checker live, version history
// with the hub's per-section diff, restore and recovery of deleted sections.
import { html, useState, useEffect, useRef } from "../lib.js";
import { problemText } from "./problems_ja.js";
import { parseArticle, parseSection, textBlocks, normText } from "./page_render.js";
import { patchPage, getSection, pageVersions, pageVersion, pageDiff, correctText, checkPage } from "./pages_api.js";
import { fmtMin } from "./page_util.js";
import { actor } from "./page_history.js";

// --------------------------------------------------------------- text of a block

/**
 * A block's text as the person sees it, in segments: source text nodes (with the map from
 * displayed to source offsets) and fixed separators ($ around TeX).
 */
export function blockSegments(/** @type {Element} */ block) {
  /** @type {{text: string, node?: Text, map?: number[], fixed?: boolean, raw?: boolean}[]} */
  const segs = [];
  const walk = (/** @type {Node} */ n) => {
    for (const c of n.childNodes) {
      if (c.nodeType === 3) {
        const t = /** @type {Text} */ (c);
        const { text, map } = normText(t.nodeValue || "");
        if (text) segs.push({ text, node: t, map });
      } else if (c.nodeType === 1) {
        const e = /** @type {Element} */ (c);
        if (e.localName === "span" && e.getAttribute("class") === "math") {
          const t = /** @type {Text|null} */ (e.firstChild && e.firstChild.nodeType === 3 && e.childNodes.length === 1 ? e.firstChild : null);
          segs.push({ text: "$", fixed: true });
          if (t) segs.push({ text: t.nodeValue || "", node: t, map: [...Array((t.nodeValue || "").length + 1).keys()], raw: true });
          segs.push({ text: "$", fixed: true });
        } else if (e.localName !== "template" && e.localName !== "svg") walk(e);
      }
    }
  };
  walk(block);
  return segs;
}

export const segText = (/** @type {any[]} */ segs) => segs.map((s) => s.text).join("");

/**
 * Locates a correction of a block's displayed text in the section source: the change
 * (common prefix and suffix) must fall inside one text run, not on markup or a TeX
 * delimiter. Returns the parsed section, the run and the change in the run's text.
 */
function locateFix(/** @type {string} */ sectionHTML, /** @type {number} */ index, /** @type {string} */ before, /** @type {string} */ after) {
  const sec = parseSection(sectionHTML);
  if (!sec) throw new Error("節のソースを読めない");
  // The block at the same place, else the one block with the same text (others may have moved it).
  const all = textBlocks(sec);
  let block = all[index];
  if (!block || segText(blockSegments(block)) !== before) {
    const same = all.filter((b) => segText(blockSegments(b)) === before);
    if (same.length !== 1) throw new Error(same.length ? "同じ文の段落が複数ある" : "段落が変わっている（他の編集）");
    block = same[0];
  }
  const segs = blockSegments(block);
  const old = segText(segs);
  if (after === old) return null;
  let p = 0;
  while (p < old.length && p < after.length && old[p] === after[p]) p++;
  let s = 0;
  while (s < old.length - p && s < after.length - p && old[old.length - 1 - s] === after[after.length - 1 - s]) s++;
  const a = p, b = old.length - s, ins = after.slice(p, after.length - s);
  let start = 0;
  for (const seg of segs) {
    const end = start + seg.text.length;
    if (!seg.fixed && seg.node && start <= a && b <= end && (a < end || a === b)) return { sec, seg, la: a - start, lb: b - start, ins };
    start = end;
  }
  throw new Error("書式や数式の区切りをまたぐ変更はソース編集で行う");
}

/**
 * Applies a correction to the section source locally (the optimistic view).
 * @returns {string} the new section source
 */
export function applyTextFix(/** @type {string} */ sectionHTML, /** @type {number} */ index, /** @type {string} */ before, /** @type {string} */ after) {
  const f = locateFix(sectionHTML, index, before, after);
  if (!f) return sectionHTML;
  const raw = f.seg.node.nodeValue || "";
  const m = /** @type {number[]} */ (f.seg.map);
  f.seg.node.nodeValue = raw.slice(0, m[f.la]) + f.ins + raw.slice(m[f.lb]);
  return f.sec.outerHTML;
}

const CONTEXT = 12;
/**
 * The text route's request for a correction: the changed span with up to CONTEXT
 * characters around it inside its run ({old, neu}), and the whole run ({oldRun, neuRun})
 * for a retry when the short form occurs more than once.
 */
export function textFixRequest(/** @type {string} */ sectionHTML, /** @type {number} */ index, /** @type {string} */ before, /** @type {string} */ after) {
  const f = locateFix(sectionHTML, index, before, after);
  if (!f) return null;
  const t = f.seg.text;
  let L = Math.max(0, f.la - CONTEXT), R = Math.min(t.length, f.lb + CONTEXT);
  while (L < f.la && /\s/.test(t[L])) L++;
  while (R > f.lb && /\s/.test(t[R - 1])) R--;
  if (!t.slice(L, R).trim()) { L = 0; R = t.length; }
  return {
    old: t.slice(L, R), neu: t.slice(L, f.la) + f.ins + t.slice(f.lb, R),
    oldRun: t, neuRun: t.slice(0, f.la) + f.ins + t.slice(f.lb),
  };
}

/** The hub's refusal of a correction in plain words. */
export function textFixError(/** @type {any} */ e) {
  const m = String((e && e.message) || "");
  if (e && e.status === 400 && /occurs \d+ times/.test(m)) return "同じ文字列が節の中に複数あるので直す場所を決められない．もっと長い範囲を書き換えるか，ソース編集で直す";
  if (e && e.status === 400 && /spans markup/.test(m)) return "書式・リンク・数式をまたぐ変更はソース編集で行う";
  if (e && e.status === 404) return "節にその文がない（他の編集で変わった）";
  if (e && e.status === 422) return problemsText(e.data);
  return m || "保存できなかった";
}

/**
 * Sends a correction through POST …/sections/{sid}/text; a short form that is ambiguous
 * is retried once with the whole text run.
 */
export async function sendTextFix(/** @type {string} */ pageID, /** @type {string} */ sid, /** @type {number} */ version,
  /** @type {string} */ sectionHTML, /** @type {number} */ index, /** @type {string} */ before, /** @type {string} */ after) {
  return sendFixRequest(pageID, sid, version, textFixRequest(sectionHTML, index, before, after));
}

/** Sends a request of textFixRequest against `version` (it may be newer than the one it was made on). */
export async function sendFixRequest(/** @type {string} */ pageID, /** @type {string} */ sid, /** @type {number} */ version, /** @type {any} */ req) {
  if (!req) return null;
  try {
    return await correctText(pageID, sid, version, req.old, req.neu, "本文の修正");
  } catch (e) {
    const ex = /** @type {any} */ (e);
    if (ex.status === 400 && /occurs \d+ times/.test(ex.message || "") && req.oldRun !== req.old) {
      return correctText(pageID, sid, version, req.oldRun, req.neuRun, "本文の修正");
    }
    throw e;
  }
}

/** Replaces one section of a page source (for the optimistic update). */
export function spliceLocal(/** @type {string} */ pageHTML, /** @type {string} */ sid, /** @type {string} */ secHTML) {
  const doc = new DOMParser().parseFromString("<!DOCTYPE html><html><body>" + pageHTML + "</body></html>", "text/html");
  const old = doc.getElementById(sid), neu = parseSection(secHTML);
  if (!old || !neu) return pageHTML;
  old.replaceWith(doc.importNode(neu, true));
  const art = doc.body.querySelector("article");
  return art ? art.outerHTML : pageHTML;
}

/** A section's source without its nested sections (its own content). */
export function ownSource(/** @type {string} */ src) {
  const s = parseSection(src);
  if (!s) return "";
  for (const c of [...s.children]) if (c.localName === "section") c.remove();
  return s.outerHTML;
}

/** An old version of a section with the current nested sections kept (restore). */
export function restoreHTML(/** @type {string} */ oldSrc, /** @type {string} */ curSrc) {
  const o = parseSection(oldSrc), c = parseSection(curSrc);
  if (!o || !c) return oldSrc;
  for (const x of [...o.children]) if (x.localName === "section") x.remove();
  for (const x of [...c.children]) if (x.localName === "section") o.appendChild(/** @type {Document} */ (o.ownerDocument).importNode(x, true));
  return o.outerHTML;
}

/** The source of one section inside a page source. */
export function sectionSource(/** @type {string} */ pageHTML, /** @type {string} */ sid) {
  const art = parseArticle(pageHTML);
  const s = art && art.querySelector(`section[id="${CSS.escape(sid)}"]`);
  return s ? s.outerHTML : "";
}

// --------------------------------------------------------------------- diffs

/** Tokens for a readable diff: ASCII words, single CJK characters, spaces, punctuation. */
const tokens = (/** @type {string} */ s) => s.match(/[A-Za-z0-9_]+|\s+|[\s\S]/g) || [];

/** A token diff [{t: "=", "-", "+", s}] (LCS; falls back to whole replacement when huge). */
export function diff(/** @type {string} */ a, /** @type {string} */ b, /** @type {(s: string) => string[]} */ split = tokens) {
  const x = split(a), y = split(b);
  const n = x.length, m = y.length;
  if (n * m > 4e6) return [{ t: "-", s: a }, { t: "+", s: b }];
  const L = Array.from({ length: n + 1 }, () => new Int32Array(m + 1));
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) L[i][j] = x[i] === y[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1]);
  /** @type {{t: string, s: string}[]} */
  const out = [];
  const push = (/** @type {string} */ t, /** @type {string} */ s) => { const l = out[out.length - 1]; if (l && l.t === t) l.s += s; else out.push({ t, s }); };
  let i = 0, j = 0;
  while (i < n && j < m) {
    if (x[i] === y[j]) { push("=", x[i]); i++; j++; }
    else if (L[i + 1][j] >= L[i][j + 1]) push("-", x[i++]);
    else push("+", y[j++]);
  }
  while (i < n) push("-", x[i++]);
  while (j < m) push("+", y[j++]);
  return out;
}
const lines = (/** @type {string} */ s) => s.split(/(?<=\n)/);

/** The visible text of a section source (own text and nested sections), for diffs. */
export function sectionText(/** @type {string} */ src) {
  const s = parseSection(src);
  if (!s) return "";
  const out = [];
  for (const e of s.querySelectorAll("h2, h3, p, li, dt, dd, th, td, caption, figcaption, pre, div.math")) {
    if (e.closest("template")) continue;
    if ((e.localName === "li" || e.localName === "dd") && e.querySelector("p, li")) continue;
    out.push(normText(e.textContent || "").text.trim());
  }
  return out.join("\n");
}

export function Diff({ a, b, source }) {
  const ops = source ? diff(a, b, lines) : diff(sectionText(a), sectionText(b));
  return html`<pre class=${"pg-diff" + (source ? " pg-diff-src" : "")}>${ops.map((o) =>
    o.t === "=" ? o.s : html`<span class=${o.t === "+" ? "pg-ins" : "pg-del"}>${o.s}</span>`)}</pre>`;
}

// ------------------------------------------------------- correction in place

/**
 * The inline editor of one text block. `ctx` = {page, version(sid), sectionHTML(sid),
 * onSaved(result), onConflict(sid, mine), optimistic(sid, html)}.
 */
export function TextFixEditor({ sid, index, text, ctx, onClose }) {
  const [val, setVal] = useState(text);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const ta = useRef(/** @type {HTMLTextAreaElement|null} */ (null));
  useEffect(() => { if (ta.current) { ta.current.focus(); ta.current.select(); } }, []);
  const save = async () => {
    const src = ctx.sectionHTML(sid);
    let neu;
    try { neu = applyTextFix(src, index, text, val); } catch (e) { setErr(/** @type {any} */ (e).message); return; }
    if (neu === src) { onClose(); return; }
    setBusy(true);
    const undo = ctx.optimistic(sid, neu);
    try {
      const r = await sendTextFix(ctx.page.id, sid, ctx.version(sid), src, index, text, val);
      onClose();
      ctx.onSaved(r);
    } catch (e) {
      undo();
      const ex = /** @type {any} */ (e);
      if (ex.status === 409) { onClose(); ctx.onConflict(sid, { before: src, mine: neu, index, text, val }); return; }
      setErr(textFixError(ex));
      setBusy(false);
    }
  };
  const key = (/** @type {KeyboardEvent} */ e) => {
    if (e.key === "Escape") { e.preventDefault(); onClose(); }
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); save(); }
  };
  return html`<div class="pg-fix" onClick=${(/** @type {Event} */ e) => e.stopPropagation()}>
    <textarea ref=${ta} rows=${Math.min(12, Math.max(2, Math.ceil(val.length / 38)))} value=${val}
      onInput=${(/** @type {any} */ e) => setVal(e.currentTarget.value)} onKeyDown=${key} disabled=${busy}></textarea>
    <div class="pg-fix-bar"><button type="button" onClick=${save} disabled=${busy}>保存</button>
      <button type="button" class="secondary" onClick=${onClose} disabled=${busy}>取消</button>
      <small class="muted">Ctrl+Enter で保存，Esc で取消．数式は $…$ の中だけ直せる</small></div>
    ${err && html`<div class="pg-fix-err">${err}</div>`}
  </div>`;
}

function problemsText(/** @type {any} */ data) {
  const ps = (data && data.problems) || [];
  return ps.length ? ps.map((/** @type {any} */ p) => (p.line ? `${p.line} 行: ` : "") + problemText(p)).join("\n") : "検査で拒否された";
}

// -------------------------------------------------------------- source editor

/**
 * The section's source inside the page source: the page with the section replaced by
 * `secSrc` and the line where the section starts, so the checker's lines map back.
 */
export function spliceForCheck(/** @type {string} */ pageHTML, /** @type {string} */ base, /** @type {string} */ secSrc) {
  const i = base ? pageHTML.indexOf(base) : -1;
  if (i < 0) return { html: "", first: 0 };
  return { html: pageHTML.slice(0, i) + secSrc + pageHTML.slice(i + base.length), first: pageHTML.slice(0, i).split("\n").length };
}

/** One checker problem as shown beside the editor (lines relative to the section). */
function ProblemRow({ p, first, lines }) {
  const ln = p.line && first ? p.line - first + 1 : 0;
  const inside = ln >= 1 && ln <= lines;
  return html`<li class=${p.severity === "warning" ? "pg-warn" : "pg-srv"}><span class="pg-ln">${inside ? ln + " 行" : p.section ? "#" + p.section : p.line ? "ページ " + p.line + " 行" : ""}</span>
    <span title=${p.message || ""}>${p.severity === "warning" ? "警告: " : ""}${problemText(p)}</span>${p.code ? html` <code class="muted">${p.code}</code>` : ""}</li>`;
}

export function SourceEditor({ page, pageHTML, sid, version, onSaved, onClose, onNext }) {
  const [src, setSrc] = useState(/** @type {string|null} */ (null));
  const [base, setBase] = useState({ html: "", version });
  const [val, setVal] = useState("");
  const [checked, setChecked] = useState(/** @type {{problems: any[], ok: boolean, busy: boolean}} */ ({ problems: [], ok: true, busy: false }));
  const [server, setServer] = useState(/** @type {any[]|null} */ (null));
  const [conflict, setConflict] = useState(/** @type {any} */ (null));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const load = async () => {
    const s = await getSection(page.id, sid);
    setSrc(s.html); setVal(s.html); setBase({ html: s.html, version: s.version });
  };
  useEffect(() => { load().catch((e) => setErr(e.message)); }, [sid]);
  const sp = spliceForCheck(pageHTML, base.html, val);
  // live validation by the hub's checker, debounced
  useEffect(() => {
    if (src == null || !sp.html) return;
    setChecked((c) => ({ ...c, busy: true }));
    let gone = false;
    const t = setTimeout(() => {
      checkPage(sp.html, page.id, page.type).then((r) => { if (!gone) setChecked({ problems: r.problems || [], ok: !!r.ok, busy: false }); },
        (e) => { if (!gone) setChecked({ problems: [{ severity: "error", message: "検査できなかった: " + e.message }], ok: false, busy: false }); });
    }, 500);
    return () => { gone = true; clearTimeout(t); };
  }, [val, src, base.html]);
  const save = async () => {
    setBusy(true); setErr(""); setServer(null);
    try {
      const r = await patchPage(page.id, [{ op: "replace", id: sid, version: base.version, html: val }], "ソースで編集");
      onSaved(r);
      onClose();
    } catch (e) {
      const ex = /** @type {any} */ (e);
      if (ex.status === 422) setServer((ex.data && ex.data.problems) || []);
      else if (ex.status === 409) {
        const cur = await getSection(page.id, sid);
        setConflict({ theirs: cur.html, version: cur.version });
      } else setErr(ex.message);
    }
    setBusy(false);
  };
  const lineCount = val.split("\n").length;
  const shown = server || checked.problems;
  return html`<div class="pg-srced">
    <div class="pg-srced-head"><b>ソース編集</b> <code>#${sid}</code> <small class="muted">版 ${base.version}</small>
      <span class="sp"></span>${onNext && html`<button type="button" class="link" onClick=${onNext}>次の節へ</button>`}
      <button type="button" class="link" onClick=${onClose}>閉じる</button></div>
    ${src == null ? html`<div class="muted">読み込み中…</div>` : html`<div class="pg-srced-body">
      <div class="pg-srced-edit">
        <div class="pg-srced-lines" aria-hidden="true">${Array.from({ length: lineCount }, (_, i) => html`<span>${i + 1}</span>`)}</div>
        <textarea spellcheck="false" value=${val} rows=${Math.min(40, lineCount + 2)} onInput=${(/** @type {any} */ e) => { setVal(e.currentTarget.value); setServer(null); }}></textarea>
      </div>
      <div class="pg-srced-problems" data-state=${server ? "saved" : checked.busy ? "busy" : checked.ok ? "ok" : "bad"}>
        <b>${server ? "保存を拒否した検査" : "検査"}</b>${!server && checked.busy ? html` <small class="muted">検査中…</small>` : ""}
        ${!shown.length && html`<p class="muted">問題なし（ハブの検査）</p>`}
        <ul>${shown.map((p) => html`<${ProblemRow} p=${p} first=${sp.first} lines=${lineCount} />`)}</ul>
      </div>
    </div>`}
    ${conflict && html`<div class="pg-conflict"><b>この節は開いた後に更新された（版 ${base.version} → ${conflict.version}）．</b>
      <p class="muted">開いたときの版と今の版の違い：</p><${Diff} a=${base.html} b=${conflict.theirs} />
      <button type="button" onClick=${() => { setBase({ html: conflict.theirs, version: conflict.version }); setConflict(null); }}>今の版に対して自分の編集で上書き</button>
      <button type="button" class="secondary" onClick=${() => { setVal(conflict.theirs); setBase({ html: conflict.theirs, version: conflict.version }); setConflict(null); }}>今の版を読み込み直す</button></div>`}
    ${err && html`<div class="pg-fix-err">${err}</div>`}
    <div class="pg-fix-bar"><button type="button" onClick=${save} disabled=${busy || src == null || val === base.html}>保存</button>
      <button type="button" class="secondary" onClick=${() => setVal(base.html)} disabled=${busy}>元に戻す</button></div>
  </div>`;
}

// ------------------------------------------------------------ version history

const STATUS_JA = /** @type {Record<string, string>} */ ({ changed: "変更", added: "追加", removed: "削除", moved: "移動" });

/** Where a section removed since `oldHTML` goes back: after its previous surviving sibling, else first in its parent. */
export function restorePosition(/** @type {string} */ oldHTML, /** @type {string} */ sid, /** @type {Set<string>} */ present) {
  const art = parseArticle(oldHTML);
  const s = art && art.querySelector(`section[id="${CSS.escape(sid)}"]`);
  if (!s) return null;
  for (let p = s.previousElementSibling; p; p = p.previousElementSibling) {
    if (p.localName === "section" && present.has(p.id)) return { after: p.id };
  }
  const par = s.parentElement && s.parentElement.closest("section");
  if (par && present.has(par.id)) return { parent: par.id };
  for (let n = s.nextElementSibling; n; n = n.nextElementSibling) {
    if (n.localName === "section" && present.has(n.id)) {
      const prev = n.previousElementSibling;
      return prev && prev.localName === "section" && present.has(prev.id) ? { after: prev.id } : null;
    }
  }
  return null;
}

/** A removed section's old source without nested sections that still exist elsewhere. */
function withoutPresent(/** @type {string} */ src, /** @type {Set<string>} */ present) {
  const s = parseSection(src);
  if (!s) return src;
  for (const c of [...s.querySelectorAll("section[id]")]) if (present.has(c.id)) c.remove();
  return s.outerHTML;
}

export function VersionsPanel({ page, sections, onSaved, onClose }) {
  const [list, setList] = useState(/** @type {any[]|null} */ (null));
  const [sel, setSel] = useState(/** @type {any} */ (null));
  const [d, setD] = useState(/** @type {any} */ (null));
  const [source, setSource] = useState(false);
  const [err, setErr] = useState("");
  useEffect(() => { pageVersions(page.id).then((r) => setList([...(r.versions || [])].sort((a, b) => b.version - a.version)), (e) => setErr(e.message)); }, [page.id, page.version]);
  useEffect(() => {
    if (!sel) return;
    setD(null);
    Promise.all([pageDiff(page.id, sel.version), pageVersion(page.id, sel.version)])
      .then(([df, v]) => setD({ ...df, oldHTML: v.html }), (e) => setErr(e.message));
  }, [sel, page.version]);
  const ver = Object.fromEntries(sections.map((/** @type {any} */ s) => [s.id, s.version]));
  const present = new Set(sections.map((/** @type {any} */ s) => s.id));
  const restore = async (/** @type {any} */ s) => {
    setErr("");
    try {
      let patch;
      if (s.status === "removed") {
        const at = restorePosition(d.oldHTML, s.id, present);
        if (!at) throw new Error("戻す位置が決まらない（前後の節もない）");
        patch = { op: "insert", ...at, html: withoutPresent(s.old_html, present) };
      } else patch = { op: "replace", id: s.id, version: ver[s.id], html: restoreHTML(s.old_html, s.new_html) };
      const r = await patchPage(page.id, [patch], `版 ${sel.version} の #${s.id} に戻す`);
      onSaved(r);
    } catch (e) { setErr(textFixError(e)); }
  };
  const ops = (/** @type {any[]} */ xs) => html`<pre class="pg-diff">${xs.map((o) =>
    o.op === "=" ? o.text : html`<span class=${o.op === "+" ? "pg-ins" : "pg-del"}>${o.text}</span>`)}</pre>`;
  const secs = d ? d.sections || [] : [];
  return html`<div class="pg-versions">
    <div class="pg-srced-head"><b>版の履歴</b><span class="sp"></span>
      <label class="muted"><input type="checkbox" checked=${source} onChange=${(/** @type {any} */ e) => setSource(e.currentTarget.checked)} /> ソースで比較</label>
      <button type="button" class="link" onClick=${onClose}>閉じる</button></div>
    ${err && html`<div class="pg-fix-err">${err}</div>`}
    ${!list ? html`<div class="muted">読み込み中…</div>` : html`<ol class="pg-verlist">${list.map((v) => html`<li>
      <button type="button" class=${sel && sel.version === v.version ? "link on" : "link"} disabled=${v.version === page.version}
        onClick=${() => setSel(v)}>版 ${v.version}${v.version === page.version ? "（今）" : ""}</button>${" "}<span class="muted">${fmtMin(v.at)} ${actor(v)}</span> ${v.summary || ""}${" "}<span class="muted">${(v.changed || []).map((/** @type {string} */ c) => "#" + c).join(" ")}</span></li>`)}</ol>`}
    ${sel && !d && html`<div class="muted">版 ${sel.version} と比べている…</div>`}
    ${sel && d && html`<div class="pg-verdiff">
      <p>版 ${sel.version} と今の版（${page.version}）の違い：${secs.length ? secs.length + " 節" : "なし"}</p>
      ${secs.map((/** @type {any} */ s) => html`<div class="pg-verdiff-sec" data-status=${s.status}><div class="pg-verdiff-head"><code>#${s.id}</code> ${s.heading || s.old_heading || ""}
        <span class=${"pg-vstat pg-vstat-" + s.status}>${STATUS_JA[s.status] || s.status}</span>
        ${s.status === "changed" && html`<button type="button" class="secondary" onClick=${() => restore(s)}>この節を版 ${sel.version} に戻す</button>`}
        ${s.status === "removed" && html`<button type="button" class="secondary" onClick=${() => restore(s)}>この節を版 ${sel.version} から復元する</button>`}
        ${s.status === "added" && html`<small class="muted">版 ${sel.version} にない節</small>`}</div>
        ${source ? html`<${Diff} a=${s.old_html ? ownSource(s.old_html) : ""} b=${s.new_html ? ownSource(s.new_html) : ""} source=${true} />`
          : s.diff ? ops(s.diff) : html`<${Diff} a=${s.old_html || ""} b=${s.new_html || ""} />`}</div>`)}
    </div>`}
  </div>`;
}
