// /kb/reading: per map the progress and the unread sections in map order (regions in
// order, then the tree depth-first, sequences in order), pages in progress, bookmarks.
// Owned by the page-ui track (DESIGN §33.18).
import { html, useState, useEffect } from "../lib.js";
import { Page } from "./page.js";
import * as marks from "../kb/marks.js";
import { listMaps, getMap, unreadCounts, itemIndex, pageHref } from "../kb/pages_api.js";
import { treeIndex, hueClass, itemLabel, fmtMin, goTo } from "../kb/page_util.js";
import { pool } from "./kb_home.js";
import { onFresh } from "../kb/offline.js";
import { t } from "../i18n.js";

export function KBReadingView({ app }) {
  const [data, setData] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  const [, setTick] = useState(0);
  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);
  const [fresh, setFresh] = useState(0);
  useEffect(() => onFresh(["maps", "map", "unread", "items"], () => setFresh((n) => n + 1)), []); // DESIGN §33.22
  useEffect(() => {
    (async () => {
      await marks.sync();
      const [items, ms, counts] = await Promise.all([itemIndex().catch(() => new Map()), listMaps().then((r) => r.maps || []), unreadCounts("", true)]);
      // the map views carry the placements in tree order and which page or section each node links
      const per = await pool(ms, 3, async (m) => {
        const view = await getMap(m.id);
        return { m, tree: view, ix: treeIndex(view), nodes: new Map(Object.entries(view.nodes || {})) };
      });
      /** @type {Map<string, any>} */
      const byID = new Map((counts.pages || []).map((/** @type {any} */ p) => [p.page_id, p]));
      setData({ items, per: per.filter(Boolean), pages: byID });
    })().catch((e) => setErr(e.message));
  }, [fresh]);

  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!a || !href || !href.startsWith("/kb/") || e.button !== 0 || e.metaKey || e.ctrlKey) return;
    e.preventDefault();
    goTo(app, href);
  };
  if (err) return html`<${Page} app=${app} title=${t("kb.reading.title")}><div class="kb-error">${err}</div></${Page}>`;
  if (!data) return html`<${Page} app=${app} title=${t("kb.reading.title")}><div class="muted kb-loading">${t("kb.loading")}</div></${Page}>`;

  const { items, per, pages } = data;
  /** The section and its nested ones, or every section of the page. */
  const sectionsOf = (/** @type {any} */ pg, /** @type {string} */ sid) => {
    const secs = pg.sections || [];
    return sid ? secs.filter((/** @type {any} */ s) => s.id === sid || s.parent === sid) : secs;
  };
  const isUnread = (/** @type {string} */ pid, /** @type {any} */ s) => marks.readState(pid, s.id, s.version) !== "read";
  const head = (/** @type {string} */ pid, /** @type {string} */ sid) => {
    const pg = pages.get(pid);
    const s = pg && (pg.sections || []).find((/** @type {any} */ x) => x.id === sid);
    return (pg ? pg.title : pid) + (s ? " › " + s.heading : "");
  };

  const maps = per.map((/** @type {any} */ p) => {
    const seen = new Set();
    let total = 0;
    /** @type {{region: string, rows: any[]}[]} */
    const groups = [];
    for (const id of p.ix.order()) {
      const n = /** @type {any} */ (p.nodes.get(id));
      if (!n || !n.has_page) continue;
      const pg = pages.get(n.page_id);
      if (!pg) continue;
      const pl = p.ix.by.get(id) || {};
      const region = pl.region || id;
      for (const s of sectionsOf(pg, n.section_id)) {
        const key = n.page_id + "#" + s.id;
        if (seen.has(key)) continue;
        seen.add(key);
        total++;
        if (!isUnread(n.page_id, s)) continue;
        let g = groups[groups.length - 1];
        if (!g || g.region !== region) groups.push((g = { region, rows: [] }));
        g.rows.push({ page: n.page_id, sid: s.id, item: id, state: marks.readState(n.page_id, s.id, s.version) });
      }
    }
    const left = groups.reduce((k, g) => k + g.rows.length, 0);
    return { ...p, groups, total, left };
  });
  const resume = marks.positions().filter((x) => pages.has(x.page_id));
  const bms = marks.bookmarks().filter((x) => pages.has(x.page_id));
  const unreadOf = (/** @type {string} */ pid) => (pages.get(pid).sections || []).filter((/** @type {any} */ s) => isUnread(pid, s)).length;

  return html`<${Page} app=${app} title=${t("kb.reading.title")}>
    <div class="kbr" onClick=${onClick}>
      <p class="muted kbr-intro">${t("kb.reading.intro")}</p>
      ${maps.map((/** @type {any} */ m) => html`<section class="kbr-map">
        <h2><a href=${"/kb/maps/" + encodeURIComponent(m.m.id)}>${m.m.title_ja || m.m.id}</a> <small class="muted">${t("kb.reading.left", { n: m.left, total: m.total })}</small></h2>
        <svg class="kbr-progress" viewBox="0 0 100 4" preserveAspectRatio="none" aria-hidden="true"><rect class="kbr-bg" width="100" height="4" />
          <rect class="kbr-done" width=${m.total ? Math.round((100 * (m.total - m.left)) / m.total) : 0} height="4" /></svg>
        ${!m.left && html`<p class="muted">${t("kb.reading.all_read")}</p>`}
        ${m.groups.map((g) => html`<div class=${"kbr-region " + hueClass(m.ix.hues[g.region])}><h3>${itemLabel(items, g.region)}</h3>
          <ul>${g.rows.map((r) => html`<li><a href=${pageHref(r.page, r.sid)}>${head(r.page, r.sid)}</a>
            ${r.state === "changed" && html`<span class="kbr-chg">${t("kb.changed")}</span>`} <small class="muted">${t("kb.paren", { x: itemLabel(items, r.item) })}</small></li>`)}</ul></div>`)}
      </section>`)}
      <section class="kbr-list"><h2>${t("kb.continue")} <small class="muted">${t("kb.reading.recent")}</small></h2>
        ${!resume.length ? html`<p class="muted">${t("kb.reading.none_yet")}</p>` : html`<ul>${resume.map((p) => html`<li>
          <a href=${"/kb/pages/" + encodeURIComponent(p.page_id) + "?resume=1"}>${head(p.page_id, p.section_id)}</a>
          <small class="muted"> ${fmtMin(p.at)} ${t("kb.home.unread_n", { n: unreadOf(p.page_id) })}</small></li>`)}</ul>`}</section>
      <section class="kbr-list"><h2>${t("kb.page.bookmark")}</h2>
        ${!bms.length ? html`<p class="muted">${t("kb.reading.none_yet")}</p>` : html`<ul>${bms.map((b) => html`<li>
          <a href=${pageHref(b.page_id, b.section_id)}>${head(b.page_id, b.section_id)}</a> <small class="muted">${fmtMin(b.at)}</small></li>`)}</ul>`}</section>
    </div>
  </${Page}>`;
}
