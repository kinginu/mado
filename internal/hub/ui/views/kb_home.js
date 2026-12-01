// /kb: the knowledge home: search, 続きから読む, the folder tree of pages with unread
// counts, the maps with their tallies, and the way to the reading list, the aggregation
// view and the sessions. Owned by the page-ui track (DESIGN §33.18).
import { html, useState, useEffect, useRef } from "../lib.js";
import { Page } from "./page.js";
import * as marks from "../kb/marks.js";
import { listPages, listFolders, listMaps, mapCounts, search, listSessions, getSession, unreadCounts, pageHref } from "../kb/pages_api.js";
import { NewPageDialog } from "../kb/page_manage.js";
import { PinButton } from "../kb/offline_ui.js";
import { onFresh } from "../kb/offline.js";
import { fmtMin, fmtDay, EVENT_JA, goTo, canEdit } from "../kb/page_util.js";

/** Runs fn over xs with at most n at a time. */
export async function pool(/** @type {any[]} */ xs, /** @type {number} */ n, /** @type {(x: any) => Promise<any>} */ fn) {
  const out = new Array(xs.length);
  let i = 0;
  await Promise.all(Array.from({ length: Math.min(n, xs.length) }, async () => {
    while (i < xs.length) { const k = i++; out[k] = await fn(xs[k]).catch(() => null); }
  }));
  return out;
}

const dirOf = (/** @type {string} */ path) => path.split("/").slice(0, -1).join("/");

/**
 * The folder tree from GET /api/kb/folders and the pages: {name, path, total, folders: [],
 * pages: [], unread}; unread sums the sections not read under the folder.
 */
function folderTree(/** @type {any[]} */ folders, /** @type {any[]} */ pages, /** @type {Record<string, any>} */ unread) {
  /** @type {Map<string, any>} */
  const by = new Map([["", { name: "", path: "", total: pages.length, folders: [], pages: [], unread: 0 }]]);
  for (const f of folders) by.set(f.path, { ...f, folders: [], pages: [], unread: 0 });
  for (const f of folders) (by.get(f.parent || "") || by.get("")).folders.push(by.get(f.path));
  for (const p of pages) {
    const n = (unread[p.id] || {}).unread || 0;
    const dir = dirOf(p.path);
    (by.get(dir) || by.get("")).pages.push({ ...p, leaf: p.path.split("/").pop() });
    for (let d = dir; ; d = dirOf(d)) { const f = by.get(d); if (f) f.unread += n; if (!d) break; }
  }
  return by.get("");
}

function Folder({ f, unread, open, toggle, onNew, editable }) {
  const isOpen = open.has(f.path);
  return html`<li class="kbh-folder">
    <button type="button" class="kbh-fold" aria-expanded=${isOpen ? "true" : "false"} onClick=${() => toggle(f.path)}>
      <span class="kbh-caret">${isOpen ? "▾" : "▸"}</span>${f.num ? html`<span class="kbh-num">${f.num}</span>${f.title}` : f.name}${f.imported > 0 && f.imported === f.total ? html`<span class="kbh-label" title="取り込みで作られたページだけのフォルダ">取り込み</span>` : ""}<small class="muted kbh-total">${f.total}</small>${f.unread > 0 && html`<span class="kbh-n" title="未読の節">${f.unread}</span>`}</button>
    <${PinButton} kind="folder" id=${f.path} compact=${true} />
    ${editable && isOpen && html`<button type="button" class="link kbh-newin" title="このフォルダに新しいページ" onClick=${() => onNew(f.path)}>＋</button>`}
    ${isOpen && html`<ul>${f.folders.map((/** @type {any} */ c) => html`<${Folder} f=${c} unread=${unread} open=${open} toggle=${toggle} onNew=${onNew} editable=${editable} />`)}
      ${f.pages.map((/** @type {any} */ p) => html`<${PageRow} p=${p} u=${unread[p.id]} />`)}</ul>`}
  </li>`;
}

function PageRow({ p, u }) {
  const n = (u && u.unread) || 0, ch = (u && u.changed) || 0;
  return html`<li class="kbh-page"><a href=${pageHref(p.id, "")}>${p.title || p.leaf}</a>
    ${n > 0 && html`<span class="kbh-n" title=${`未読の節${ch ? `（うち更新あり ${ch}）` : ""}`}>${n}</span>`}
    ${p.label && p.label !== "normal" && html`<span class=${"kbh-label kbh-label-" + p.label}>${p.label === "never" ? "AI 不可" : "要承認"}</span>`}
    ${p.lead && html`<div class="kbh-lead muted">${p.lead}</div>`}</li>`;
}

function Tally({ t }) {
  if (!t || !t.total) return null;
  const pct = (/** @type {number} */ v) => Math.round((100 * v) / t.total);
  return html`<div class="kbh-tally" title=${`知っている ${t.known}，曖昧 ${t.vague}，ほか ${t.other}`}>
    <svg class="kbh-bar" viewBox="0 0 100 6" preserveAspectRatio="none" aria-hidden="true"><rect class="kbh-bg" width="100" height="6" />
      <rect class="kbh-k" width=${pct(t.known)} height="6" /><rect class="kbh-v" x=${pct(t.known)} width=${pct(t.vague)} height="6" /></svg>
    <span class="muted">${t.total} 項目 · 知っている ${t.known} · 曖昧 ${t.vague} · 未読あり ${t.unread} · 未作成 ${t.no_page}</span></div>`;
}

function SessionsPages() {
  const [rows, setRows] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  useEffect(() => {
    (async () => {
      const ss = (await listSessions()).sessions || [];
      const det = await pool(ss, 4, (s) => getSession(s.session_id));
      /** @type {Map<string, string>} */
      const pages = new Map();
      const cells = ss.map((s, i) => {
        /** @type {Record<string, string[]>} */
        const c = {};
        for (const p of ((det[i] || {}).pages || [])) { c[p.page_id] = p.kinds || []; pages.set(p.page_id, p.title || p.page_id); }
        return { s, c };
      });
      setRows({ cells: cells.filter((r) => Object.keys(r.c).length).sort((a, b) => (b.s.started_at || 0) - (a.s.started_at || 0)), pages: [...pages] });
    })().catch((e) => setErr(e.message));
  }, []);
  if (err) return html`<p class="muted">${err}</p>`;
  if (!rows) return html`<p class="muted">読み込み中…</p>`;
  return html`<div class="kbh-sp"><table><thead><tr><th scope="col">セッション</th>${rows.pages.map(([id, t]) => html`<th scope="col"><a href=${pageHref(id, "")}>${t}</a></th>`)}</tr></thead>
    <tbody>${rows.cells.map((r) => html`<tr><th scope="row"><a href=${"/kb/sessions/" + encodeURIComponent(r.s.session_id)}>${r.s.title || r.s.session_id}</a>
      <small class="muted"> ${fmtDay(r.s.started_at)}</small></th>
      ${rows.pages.map(([id]) => html`<td>${r.c[id] ? r.c[id].map((k) => EVENT_JA[k] || k).join("・") : ""}</td>`)}</tr>`)}</tbody></table></div>`;
}

export function KBHomeView({ app }) {
  const [pages, setPages] = useState(/** @type {any[]|null} */ (null));
  const [folders, setFolders] = useState(/** @type {any[]} */ ([]));
  const [maps, setMaps] = useState(/** @type {any[]|null} */ (null));
  const [unread, setUnread] = useState(/** @type {Record<string, any>} */ ({}));
  const [err, setErr] = useState({ pages: "", maps: "" });
  const [q, setQ] = useState("");
  const [scope, setScope] = useState("");
  const [hits, setHits] = useState(/** @type {any[]|null} */ (null));
  const [open, setOpen] = useState(/** @type {Set<string>} */ (new Set()));
  const [showSP, setShowSP] = useState(false);
  // ?new=<folder>&item=&title= opens the new-page form (the map's 未作成 node links here)
  const q0 = new URLSearchParams(location.search);
  const [newIn, setNewIn] = useState(/** @type {string|null} */ (q0.has("new") ? q0.get("new") : null));
  const newFor = { item: q0.get("item") || "", title: q0.get("title") || "" };
  const [, setTick] = useState(0);
  const timer = useRef(0);
  const editable = canEdit();

  const loadUnread = () => unreadCounts().then((r) => setUnread(Object.fromEntries((r.pages || []).map((/** @type {any} */ p) => [p.page_id, p]))), () => {});
  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);
  const load = () => {
    marks.sync().then(loadUnread);
    Promise.all([listPages(), listFolders()]).then(([r, f]) => {
      const ps = r.pages || [], fs = f.folders || [];
      setPages(ps); setFolders(fs);
      let saved = null;
      try { saved = JSON.parse(localStorage.getItem("mado.kb.folders") || "null"); } catch (e) { /* private */ }
      setOpen(new Set(saved || (ps.length <= 40 ? fs.map((/** @type {any} */ x) => x.path) : fs.filter((/** @type {any} */ x) => !x.parent).map((/** @type {any} */ x) => x.path))));
    }, (e) => setErr((x) => ({ ...x, pages: e.message })));
    listMaps().then(async (r) => {
      const ms = r.maps || [];
      const cs = await pool(ms, 4, (m) => mapCounts(m.id));
      setMaps(ms.map((/** @type {any} */ m, /** @type {number} */ i) => ({ ...m, counts: cs[i] && cs[i].counts })));
    }, (e) => setErr((x) => ({ ...x, maps: e.message })));
  };
  useEffect(load, []);
  // a stored copy was shown first: fresh lists replace it in place (DESIGN §33.22)
  useEffect(() => onFresh(["pages", "folders", "maps", "counts", "unread"], load), []);
  // the hub's counts follow once queued marks are flushed
  const pend = marks.pending();
  useEffect(() => { if (pages && !pend) loadUnread(); }, [pend]);

  const runSearch = (/** @type {string} */ v, /** @type {string} */ sc) => {
    clearTimeout(timer.current);
    if (!v.trim()) { setHits(null); return; }
    timer.current = setTimeout(() => {
      search(v.trim(), sc).then((r) => setHits(r.hits || []), (e) => { setHits([]); setErr((x) => ({ ...x, pages: e.message })); });
    }, 250);
  };
  const toggle = (/** @type {string} */ path) => setOpen((o) => {
    const n = new Set(o);
    if (n.has(path)) n.delete(path); else n.add(path);
    try { localStorage.setItem("mado.kb.folders", JSON.stringify([...n])); } catch (e) { /* private */ }
    return n;
  });
  const titles = Object.fromEntries((pages || []).map((p) => [p.id, p.title]));
  const resume = marks.positions().filter((p) => titles[p.page_id]).slice(0, 5);
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!a || !href || !href.startsWith("/kb/") || e.button !== 0 || e.metaKey || e.ctrlKey) return;
    e.preventDefault();
    goTo(app, href);
  };
  const tree = pages ? folderTree(folders, pages, unread) : null;
  const tops = folders.filter((f) => !f.parent);

  return html`<${Page} app=${app} title="知識">
    <div class="kbh" onClick=${onClick}>
      <div class="kbh-search"><input type="search" placeholder="ページを検索（見出しと本文，2 文字から）" value=${q} aria-label="検索"
        onInput=${(/** @type {any} */ e) => { setQ(e.currentTarget.value); runSearch(e.currentTarget.value, scope); }} />
        ${tops.length > 0 && html`<select aria-label="検索する範囲" value=${scope} onChange=${(/** @type {any} */ e) => { setScope(e.currentTarget.value); runSearch(q, e.currentTarget.value); }}>
          <option value="">すべて</option>${folders.map((f) => html`<option value=${f.path}>${f.path}</option>`)}</select>`}
        ${editable && html`<button type="button" class="kbh-new" onClick=${() => setNewIn("")}>新しいページ</button>`}</div>
      ${newIn != null && html`<${NewPageDialog} folder=${newIn} item=${newFor.item} title=${newFor.title} onClose=${() => setNewIn(null)}
        onCreated=${(/** @type {string} */ id) => app.navigate("/kb/pages/" + encodeURIComponent(id) + "?edit=1")} />`}
      ${hits && html`<section class="kbh-hits"><h2>検索結果 <small class="muted">${hits.length} 件${scope ? "（" + scope + " の下）" : ""}</small></h2>
        ${!hits.length && html`<p class="muted">見つからない</p>`}
        <ul>${hits.map((x) => html`<li><a href=${pageHref(x.page_id, x.section_id)}><b>${x.title}</b> › ${x.heading}</a>
          <div class="muted kbh-path">${x.path}</div>
          ${x.snippet ? html`<div class="kbh-snip">${x.snippet}</div>` : x.lead && html`<div class="kbh-snip">${x.lead}</div>`}</li>`)}</ul></section>`}

      <nav class="kbh-entries">
        <a href="/kb/reading">読む順<small>地図の順に未読の節</small></a>
        <a href="/kb/links">つながり<small>共有項目・未作成・地図にないページ</small></a>
        <a href="/kb/offline">オフライン<small>この端末に保存するもの・同期・容量</small></a>
      </nav>

      ${resume.length > 0 && html`<section class="kbh-resume"><h2>続きから読む</h2><ul>${resume.map((p) => html`<li>
        <a href=${"/kb/pages/" + encodeURIComponent(p.page_id) + "?resume=1"}>${titles[p.page_id]}</a>
        <span class="muted"> ${fmtMin(p.at)}${(unread[p.page_id] || {}).unread ? ` · 未読 ${unread[p.page_id].unread} 節` : ""}</span></li>`)}</ul></section>`}

      <section class="kbh-tree"><h2>ページ <small class="muted">${pages ? pages.length : ""}</small></h2>
        ${err.pages ? html`<p class="kb-error">${err.pages}</p>` : !tree ? html`<p class="muted">読み込み中…</p>`
          : html`<ul class="kbh-root">${tree.folders.map((/** @type {any} */ f) => html`<${Folder} f=${f} unread=${unread} open=${open} toggle=${toggle} onNew=${setNewIn} editable=${editable} />`)}
            ${tree.pages.map((/** @type {any} */ p) => html`<${PageRow} p=${p} u=${unread[p.id]} />`)}</ul>`}
      </section>

      <section class="kbh-maps"><h2>地図</h2>
        ${err.maps ? html`<p class="kb-error">${err.maps}</p>` : !maps ? html`<p class="muted">読み込み中…</p>`
          : html`<ul>${maps.map((m) => html`<li><a href=${"/kb/maps/" + encodeURIComponent(m.id)}><b>${m.title_ja || m.id}</b></a>
            <span class=${"kbh-state kbh-" + m.state}>${m.state === "frozen" ? "確定" : "下書き"}</span>
            ${m.edition > 1 && html`<span class="muted"> 第 ${m.edition} 版</span>`}
            <${Tally} t=${m.counts && m.counts.all} /></li>`)}</ul>`}
      </section>

      <section class="kbh-sessions"><h2>セッション</h2>
        <details onToggle=${(/** @type {any} */ e) => setShowSP(e.currentTarget.open)}><summary>セッション × ページ</summary>
          ${showSP && html`<${SessionsPages} />`}</details>
      </section>
    </div>
  </${Page}>`;
}
