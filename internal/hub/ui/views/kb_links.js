// /kb/links: the aggregation view (DESIGN §33.15): which items sit on which maps, which
// pages describe them, what has no page and which pages are on no map, understanding and
// unread per map, and the region hues. Every row links to the map focused on the item.
import { html, useEffect, useMemo, useState } from "../lib.js";
import { Page } from "./page.js";
import { getItem, itemsByRelations, itemsWithoutPage, listItems, mapCounts, pagesOnNoMap, sharedItems } from "../kb/api.js";
import { getHues, getMap, listMaps } from "../kb/maps_api.js";
import { hueClass, itemHue, treeHues } from "../kb/colors.js";
import { groupName } from "../kb/map_edit.js";
import { levelName } from "../kb/map_side.js";
import { t } from "../i18n.js";

/** The list filters, named at render time. */
const filters = () => [["all", t("map.links.f_all")], ["multi", t("map.links.f_multi")], ["nopage", t("map.links.f_nopage")], ["page", t("map.links.f_page")],
  ["vague", t("map.level.vague")], ["unknown", t("map.legend.unknown_unrated")], ["unread", t("map.links.f_unread")]];

const enc = encodeURIComponent;
const mapHref = (/** @type {string} */ m, /** @type {string} */ item) => "/kb/maps/" + enc(m) + "?focus=" + enc(item);
const pageHref = (/** @type {string} */ p, /** @type {string} */ s) => "/kb/pages/" + enc(p) + (s ? "#" + enc(s) : "");

function Swatch({ hue }) {
  return html`<span class=${"kbl-sw kb-c " + hueClass(hue)} data-d="1" data-u="known"></span>`;
}

export function KBLinksView({ app }) {
  const [d, setD] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  const [f, setF] = useState(() => new URLSearchParams(location.search).get("f") || "all");
  const [q, setQ] = useState("");

  useEffect(() => {
    let gone = false;
    (async () => {
      const [items, shared, nopage, nomap, rel] = await Promise.all([listItems(), sharedItems(2), itemsWithoutPage(), pagesOnNoMap(),
        itemsByRelations(15)]);
      const maps = (await listMaps()).maps || [];
      const trees = /** @type {Record<string, any>} */ ({});
      const counts = /** @type {Record<string, any>} */ ({});
      const hueReports = /** @type {Record<string, any>} */ ({});
      await Promise.all(maps.map(async (/** @type {any} */ m) => {
        [trees[m.id], counts[m.id], hueReports[m.id]] = await Promise.all([getMap(m.id).catch(() => null), mapCounts(m.id).catch(() => null),
          getHues(m.id).catch(() => null)]);
      }));
      // Shared items: parent and group per map, and their page links, from the item route.
      const detail = /** @type {Record<string, any>} */ ({});
      await Promise.all((shared.items || []).map(async (/** @type {any} */ s) => { detail[s.id] = await getItem(s.id).catch(() => null); }));
      if (!gone) setD({ items: items.items || [], shared: shared.items || [], nopage: nopage.items || [], nomap: nomap.pages || [], rel: rel.items || [], maps, trees, counts, hueReports, detail });
    })().catch((e) => { if (!gone) setErr(e.message); });
    return () => { gone = true; };
  }, []);

  const rows = useMemo(() => {
    if (!d) return [];
    const byItem = new Map();
    for (const it of d.items) byItem.set(it.id, { it, maps: [], state: null });
    for (const m of d.maps) {
      const tr = d.trees[m.id];
      const c = d.counts[m.id];
      const by = tr ? new Map(tr.placements.map((/** @type {any} */ p) => [p.item_id, p])) : new Map();
      const hues = tr ? treeHues(tr) : {};
      for (const n of (c && c.nodes) || []) {
        const r = byItem.get(n.item_id);
        if (!r) continue;
        const p = by.get(n.item_id);
        const parent = p ? by.get(p.parent) : null;
        r.maps.push({ map: m, parent: parent ? parent.item_id : "", group: parent ? parent.group : "", hue: tr ? itemHue({ map: { hues }, placements: tr.placements }, n.item_id) : null });
        r.state = r.state || n;
      }
    }
    return [...byItem.values()].filter((r) => r.maps.length || r.state);
  }, [d]);

  if (err) return html`<${Page} app=${app} title=${t("map.links.short_title")}><div class="kbm-error">${err}</div></${Page}>`;
  if (!d) return html`<${Page} app=${app} title=${t("map.links.short_title")}><div class="muted">${t("map.loading")}</div></${Page}>`;
  const label = (/** @type {string} */ id) => ((d.items.find((/** @type {any} */ x) => x.id === id) || {}).ja || id);
  const where = (/** @type {any} */ st) => st && st.has_page
    ? html`<a href=${pageHref(st.page_id, st.section_id)}>${st.page_id}</a>${st.section_id ? html` › #${st.section_id}` : t("map.paren", { x: t("map.side.whole_page") })}`
    : html`<span class="muted">${t("map.side.no_page")}</span>`;
  const placementLine = (/** @type {any} */ x, /** @type {string} */ item) => html`<span class="kbl-pl" key=${x.map.id}><${Swatch} hue=${x.hue} />
    <a href=${mapHref(x.map.id, item)}><b>${x.map.title_ja || x.map.id}</b></a> ${x.parent ? label(x.parent) : "—"}${x.group ? t("map.paren", { x: groupName(x.group) }) : ""}</span>`;

  const qq = q.trim().toLowerCase();
  const list = rows.filter((r) => {
    const lv = r.state ? r.state.level : "unrated";
    const ok = f === "multi" ? r.maps.length > 1 : f === "nopage" ? !(r.state && r.state.has_page) : f === "page" ? !!(r.state && r.state.has_page)
      : f === "vague" ? lv === "vague" : f === "unknown" ? lv === "unknown" || lv === "unrated" : f === "unread" ? !!(r.state && r.state.unread) : true;
    return ok && (!qq || (r.it.ja || "").toLowerCase().includes(qq) || (r.it.en || "").toLowerCase().includes(qq) || r.it.id.includes(qq));
  });
  const withPage = rows.filter((r) => r.state && r.state.has_page).length;

  return html`<${Page} app=${app} title=${t("map.links.title")} wide>
    <div class="kbl">
      <div class="kbl-stats">
        <span><b>${rows.length}</b> ${t("map.links.s_items")}</span><span><b>${d.maps.length}</b> ${t("map.links.s_maps")}</span>
        <span><b>${d.shared.length}</b> ${t("map.links.s_shared")}</span><span><b>${withPage}</b> ${t("map.links.s_with_page")}</span>
        <span><b>${d.nopage.length}</b> ${t("map.links.s_nopage")}</span><span><b>${d.nomap.length}</b> ${t("map.links.s_nomap")}</span>
      </div>

      <h2>${t("map.links.h_understanding")}</h2>
      <div class="kbl-scroll"><table class="kbl-t">
        <thead><tr><th>${t("map.links.c_map")}</th><th class="n">${t("map.links.c_items")}</th><th class="n">${t("map.level.known")}</th><th class="n">${t("map.level.vague")}</th><th class="n">${t("map.links.c_other")}</th><th class="n">${t("map.links.f_unread")}</th><th class="n">${t("map.side.no_page")}</th><th>${t("map.links.c_share")}</th></tr></thead>
        <tbody>${d.maps.map((/** @type {any} */ m) => {
          const a = d.counts[m.id] && d.counts[m.id].counts.all;
          if (!a) return html`<tr key=${m.id}><td><a href=${"/kb/maps/" + enc(m.id)}>${m.title_ja || m.id}</a></td><td colspan="7" class="muted">${t("map.links.no_counts")}</td></tr>`;
          return html`<tr key=${m.id}><td><a href=${"/kb/maps/" + enc(m.id)}>${m.title_ja || m.id}</a></td><td class="n">${a.total}</td><td class="n">${a.known}</td><td class="n">${a.vague}</td>
            <td class="n">${a.other}</td><td class="n">${a.unread}</td><td class="n">${a.no_page}</td>
            <td><span class="kbl-bar"><span class="k" data-w=${pct(a.known, a.total)}></span><span class="v" data-w=${pct(a.vague, a.total)}></span></span></td></tr>`;
        })}</tbody></table></div>

      <h2>${t("map.links.h_hues")}</h2>
      <p class="muted">${t("map.links.hues_note")}</p>
      <div class="kbl-grid">${d.maps.map((/** @type {any} */ m) => {
        const tr = d.trees[m.id];
        const rep = d.hueReports[m.id];
        if (!tr) return html`<section key=${m.id}><h3>${m.title_ja || m.id}</h3><p class="muted">${t("map.links.map_unreadable")}</p></section>`;
        const hues = treeHues(tr);
        const rows = (rep && rep.report) || tr.placements.filter((/** @type {any} */ p) => p.depth === 1).map((/** @type {any} */ p) => ({ region: p.item_id, hue: hues[p.item_id], votes: {}, lost: [] }));
        const mapTitle = (/** @type {string} */ x) => ((d.maps.find((/** @type {any} */ y) => y.id === x) || {}).title_ja || x);
        return html`<section key=${m.id}><h3>${m.title_ja || m.id}</h3><table class="kbl-t"><thead><tr><th>${t("map.links.c_region")}</th><th>${t("map.links.c_hue")}</th><th>${t("map.links.c_votes")}</th><th>${t("map.links.c_lost")}</th></tr></thead><tbody>
          ${rows.map((/** @type {any} */ r) => {
            const votes = Object.entries(r.votes || {}).sort((a, b) => b[1] - a[1]);
            return html`<tr key=${r.region}><td class="lab">${label(r.region)}</td><td class="hv"><${Swatch} hue=${hues[r.region] ?? r.hue} />${hues[r.region] ?? r.hue}°</td>
              <td class="hv">${votes.length ? html`<span>${t("map.links.votes_for", { n: r.votes_for || 0 })}</span>${votes.filter(([h]) => +h !== r.hue).map(([h, n]) => html`<span class="kbl-vote" key=${h}><${Swatch} hue=${+h} />${n}</span>`)}` : html`<span class="muted">${t("map.links.no_votes")}</span>`}</td>
              <td>${r.lost && r.lost.length ? r.lost.map((/** @type {any} */ x) => html`<span class="kbl-pl" key=${x.item + x.map}><a href=${mapHref(m.id, x.item)}>${label(x.item)}</a>${t("map.sep")}<${Swatch} hue=${x.hue} /><a href=${mapHref(x.map, x.item)}>${mapTitle(x.map)}</a></span>`) : html`<span class="muted">0</span>`}</td></tr>`;
          })}</tbody></table></section>`;
      })}</div>

      <div class="kbl-grid">
        <section><h2>${t("map.links.h_shared")}</h2><table class="kbl-t"><thead><tr><th>${t("map.links.c_item")}</th><th>${t("map.links.c_parent_per_map")}</th><th>${t("map.links.c_page")}</th></tr></thead><tbody>
          ${d.shared.map((/** @type {any} */ s) => {
            const det = d.detail[s.id];
            const links = (det && det.links) || [];
            return html`<tr key=${s.id}><td class="lab">${s.ja}</td><td>${(det ? det.placements : []).map((/** @type {any} */ p) => {
              const tr = d.trees[p.map_id];
              const hue = tr ? itemHue({ map: { hues: treeHues(tr) }, placements: tr.placements }, s.id) : null;
              const m = d.maps.find((/** @type {any} */ x) => x.id === p.map_id) || { id: p.map_id };
              return placementLine({ map: m, parent: p.parent, group: (tr && (tr.placements.find((/** @type {any} */ x) => x.item_id === p.parent) || {}).group) || "", hue }, s.id);
            })}</td><td>${links.length ? links.map((/** @type {any} */ l) => html`<span class="kbl-pl" key=${l.page_id + l.section_id}><a href=${pageHref(l.page_id, l.section_id)}>${l.page_id}</a>${l.section_id ? " › #" + l.section_id : ""}</span>`) : html`<span class="muted">${t("map.side.no_page")}</span>`}</td></tr>`;
          })}</tbody></table></section>
        <section><h2>${t("map.links.h_related")}</h2><p class="muted">${t("map.links.related_note")}</p><table class="kbl-t"><thead><tr><th>${t("map.links.c_item")}</th><th class="n">${t("map.links.c_maps")}</th><th class="n">${t("map.links.c_children")}</th><th class="n">${t("map.links.c_links")}</th><th class="n">${t("map.links.c_total")}</th></tr></thead><tbody>
          ${d.rel.map((/** @type {any} */ r) => html`<tr key=${r.id}><td class="lab"><a href=${mapHref(r.home_map || (r.maps && r.maps[0]) || "", r.id)}>${r.ja}</a></td>
            <td class="n">${r.maps}</td><td class="n">${r.children}</td><td class="n">${r.links}</td><td class="n">${r.total}</td></tr>`)}</tbody></table></section>
      </div>

      <h2>${t("map.links.h_nomap")}</h2>
      ${d.nomap.length ? html`<ul>${d.nomap.map((/** @type {any} */ p) => html`<li key=${p.id}><a href=${pageHref(p.id, "")}>${p.title || p.id}</a> <span class="muted">${p.path}</span></li>`)}</ul>`
        : html`<p class="muted">${t("map.links.nomap_none")}</p>`}

      <h2>${t("map.links.h_forward")}</h2>
      <div class="kbl-filters">
        ${filters().map(([k, name]) => html`<button type="button" key=${k} aria-pressed=${f === k ? "true" : "false"} onClick=${() => setF(k)}>${name}</button>`)}
        <input type="search" placeholder=${t("map.links.filter")} value=${q} onInput=${(e) => setQ(e.currentTarget.value)} aria-label=${t("map.links.filter_label")} />
        <span class="muted">${t("map.links.count", { n: list.length })}</span>
      </div>
      <div class="kbl-scroll"><table class="kbl-t kbl-fwd"><thead><tr><th>${t("map.links.c_item")}</th><th class="id">id</th><th>${t("map.links.c_placement")}</th><th>${t("map.links.c_page")}</th><th>${t("map.side.understanding")}</th></tr></thead><tbody>
        ${list.map((r) => html`<tr key=${r.it.id}><td class="lab">${r.it.ja}${r.maps.length > 1 ? html`<span class="kbl-multi">${t("map.links.on_maps", { n: r.maps.length })}</span>` : ""}</td>
          <td class="id">${r.it.id}</td><td>${r.maps.map((x) => placementLine(x, r.it.id))}</td>
          <td>${where(r.state)}${r.state && r.state.unread ? html` <span class="kbl-multi">${t("map.links.f_unread")}</span>` : ""}</td>
          <td class="hv">${levelName((r.state && r.state.level) || "unrated")}</td></tr>`)}
      </tbody></table></div>
    </div>
  </${Page}>`;
}

/** A width bucket (0..20, steps of 5 %) for the CSS bar, since inline widths are not allowed. */
function pct(/** @type {number} */ a, /** @type {number} */ b) {
  return String(b ? Math.round(a / b * 20) * 5 : 0);
}
