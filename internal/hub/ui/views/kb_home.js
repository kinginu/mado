// /kb: the centre of the explorer at the root (the tree is beside it): search, continue reading, unread
// counts, the maps with their tallies, and the way to the reading list, the aggregation
// view and the sessions. Owned by the page-ui track (DESIGN §33.18).
import { html, useState, useEffect, useRef } from "../lib.js";
import { Page } from "./page.js";
import * as marks from "../kb/marks.js";
import { orderTop, folderOrder } from "../kb/tree_model.js";
import { listPages, listFolders, listMaps, mapCounts, search, listSessions, getSession, unreadCounts, pageHref } from "../kb/pages_api.js";
import { NewPageDialog } from "../kb/page_manage.js";
import { FolderSelect, folderRows, folderExtras } from "../components/folderselect.js";
import { onFresh } from "../kb/offline.js";
import { fmtMin, fmtDay, eventName, labelName, goTo, canEdit } from "../kb/page_util.js";
import { t } from "../i18n.js";

/** Runs fn over xs with at most n at a time. */
export async function pool(/** @type {any[]} */ xs, /** @type {number} */ n, /** @type {(x: any) => Promise<any>} */ fn) {
  const out = new Array(xs.length);
  let i = 0;
  await Promise.all(Array.from({ length: Math.min(n, xs.length) }, async () => {
    while (i < xs.length) { const k = i++; out[k] = await fn(xs[k]).catch(() => null); }
  }));
  return out;
}





export function Tally({ t: c }) {
  if (!c || !c.total) return null;
  const pct = (/** @type {number} */ v) => Math.round((100 * v) / c.total);
  return html`<div class="kbh-tally" title=${t("kb.home.tally_title", { known: c.known, vague: c.vague, other: c.other })}>
    <svg class="kbh-bar" viewBox="0 0 100 6" preserveAspectRatio="none" aria-hidden="true"><rect class="kbh-bg" width="100" height="6" />
      <rect class="kbh-k" width=${pct(c.known)} height="6" /><rect class="kbh-v" x=${pct(c.known)} width=${pct(c.vague)} height="6" /></svg>
    <span class="muted">${t("kb.home.tally", { n: c.total, known: c.known, vague: c.vague, unread: c.unread, missing: c.no_page })}</span></div>`;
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
  if (!rows) return html`<p class="muted">${t("kb.loading")}</p>`;
  return html`<div class="kbh-sp"><table><thead><tr><th scope="col">${t("kb.cite.session")}</th>${rows.pages.map(([id, title]) => html`<th scope="col"><a href=${pageHref(id, "")}>${title}</a></th>`)}</tr></thead>
    <tbody>${rows.cells.map((r) => html`<tr><th scope="row"><a href=${"/kb/sessions/" + encodeURIComponent(r.s.session_id)}>${r.s.title || r.s.session_id}</a>
      <small class="muted"> ${fmtDay(r.s.started_at)}</small></th>
      ${rows.pages.map(([id]) => html`<td>${r.c[id] ? r.c[id].map((k) => eventName(k)).join(t("kb.home.event_sep")) : ""}</td>`)}</tr>`)}</tbody></table></div>`;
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
  const [showSP, setShowSP] = useState(false);
  // ?new=<folder>&item=&title= opens the new-page form (the map's missing-page node links here)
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
      setPages(ps); setFolders(orderTop(fs, folderOrder()));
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
  const titles = Object.fromEntries((pages || []).map((p) => [p.id, p.title]));
  const resume = marks.positions().filter((p) => titles[p.page_id]).slice(0, 5);
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!a || !href || !href.startsWith("/kb/") || e.button !== 0 || e.metaKey || e.ctrlKey) return;
    e.preventDefault();
    goTo(app, href);
  };
  const tops = folders.filter((f) => !f.parent);

  return html`<${Page} app=${app} title=${t("kb.home.title")}>
    <div class="kbh" onClick=${onClick}>
      <div class="kbh-search"><input type="search" placeholder=${t("kb.home.search_ph")} title=${t("kb.home.search_title")} value=${q} aria-label=${t("kb.home.search")}
        onInput=${(/** @type {any} */ e) => { setQ(e.currentTarget.value); runSearch(e.currentTarget.value, scope); }} />
        ${tops.length > 0 && html`<${FolderSelect} rows=${folderRows(folders, folderExtras(app))} value=${scope} label=${t("kb.home.scope")} none=${t("kb.home.all")}
          onChange=${(/** @type {string} */ v) => { setScope(v); runSearch(q, v); }} />`}
        ${editable && html`<button type="button" class="kbh-new" onClick=${() => setNewIn("")}>${t("kb.home.new_page")}</button>`}</div>
      ${newIn != null && html`<${NewPageDialog} folder=${newIn} extra=${folderExtras(app)} item=${newFor.item} title=${newFor.title} onClose=${() => setNewIn(null)}
        onCreated=${(/** @type {string} */ id) => app.navigate("/kb/pages/" + encodeURIComponent(id) + "?edit=1")} />`}
      ${hits && html`<section class="kbh-hits"><h2>${t("kb.home.results")} <small class="muted">${t("kb.home.n_hits", { n: hits.length })}${scope ? t("kb.home.under", { scope }) : ""}</small></h2>
        ${!hits.length && html`<p class="muted">${t("kb.home.no_hits")}</p>`}
        <ul>${hits.map((x) => html`<li><a href=${pageHref(x.page_id, x.section_id)}><b>${x.title}</b> › ${x.heading}</a>
          <div class="muted kbh-path">${x.path}</div>
          ${x.snippet ? html`<div class="kbh-snip">${x.snippet}</div>` : x.lead && html`<div class="kbh-snip">${x.lead}</div>`}</li>`)}</ul></section>`}

      <nav class="kbh-entries">
        <a href="/kb/reading">${t("kb.reading.title")}<small>${t("kb.home.reading_sub")}</small></a>
        <a href="/kb/links">${t("kb.home.links")}<small>${t("kb.home.links_sub")}</small></a>
        <a href="/kb/offline">${t("kb.offline")}<small>${t("kb.home.offline_sub")}</small></a>
      </nav>

      ${resume.length > 0 && html`<section class="kbh-resume"><h2>${t("kb.continue")}</h2><ul>${resume.map((p) => html`<li>
        <a href=${"/kb/pages/" + encodeURIComponent(p.page_id) + "?resume=1"}>${titles[p.page_id]}</a>
        <span class="muted"> ${fmtMin(p.at)}${(unread[p.page_id] || {}).unread ? " · " + t("kb.home.unread_n", { n: unread[p.page_id].unread }) : ""}</span></li>`)}</ul></section>`}


      <section class="kbh-maps"><h2>${t("kb.home.maps")}</h2>
        ${err.maps ? html`<p class="kb-error">${err.maps}</p>` : !maps ? html`<p class="muted">${t("kb.loading")}</p>`
          : html`<ul>${maps.map((m) => html`<li><a href=${"/kb/maps/" + encodeURIComponent(m.id)}><b>${m.title_ja || m.id}</b></a>
            <span class=${"kbh-state kbh-" + m.state}>${m.state === "frozen" ? t("kb.home.frozen") : t("kb.home.draft")}</span>
            ${m.edition > 1 && html`<span class="muted"> ${t("kb.home.edition", { n: m.edition })}</span>`}
            <${Tally} t=${m.counts && m.counts.all} /></li>`)}</ul>`}
      </section>

      <section class="kbh-sessions"><h2>${t("kb.home.sessions")}</h2>
        <details onToggle=${(/** @type {any} */ e) => setShowSP(e.currentTarget.open)}><summary>${t("kb.home.sessions_pages")}</summary>
          ${showSP && html`<${SessionsPages} />`}</details>
      </section>
    </div>
  </${Page}>`;
}
