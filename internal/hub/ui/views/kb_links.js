// /kb/links: the aggregation view (DESIGN §33.15): which items sit on which maps, which
// pages describe them, what has no page and which pages are on no map, understanding and
// unread per map, and the region hues. Every row links to the map focused on the item.
import { html, useEffect, useMemo, useState } from "../lib.js";
import { Page } from "./page.js";
import { getItem, itemsByRelations, itemsWithoutPage, listItems, mapCounts, pagesOnNoMap, sharedItems } from "../kb/api.js";
import { getHues, getMap, listMaps } from "../kb/maps_api.js";
import { hueClass, itemHue, treeHues } from "../kb/colors.js";
import { GROUP_JA } from "../kb/map_edit.js";
import { LEVEL_JA } from "../kb/map_side.js";

const FILTERS = [["all", "すべて"], ["multi", "2 枚以上の地図"], ["nopage", "ページ未作成"], ["page", "作成済み"],
  ["vague", "曖昧"], ["unknown", "知らない・未評価"], ["unread", "未読あり"]];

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
      const t = d.trees[m.id];
      const c = d.counts[m.id];
      const by = t ? new Map(t.placements.map((/** @type {any} */ p) => [p.item_id, p])) : new Map();
      const hues = t ? treeHues(t) : {};
      for (const n of (c && c.nodes) || []) {
        const r = byItem.get(n.item_id);
        if (!r) continue;
        const p = by.get(n.item_id);
        const parent = p ? by.get(p.parent) : null;
        r.maps.push({ map: m, parent: parent ? parent.item_id : "", group: parent ? parent.group : "", hue: t ? itemHue({ map: { hues }, placements: t.placements }, n.item_id) : null });
        r.state = r.state || n;
      }
    }
    return [...byItem.values()].filter((r) => r.maps.length || r.state);
  }, [d]);

  if (err) return html`<${Page} app=${app} title="対応表"><div class="kbm-error">${err}</div></${Page}>`;
  if (!d) return html`<${Page} app=${app} title="対応表"><div class="muted">読み込み中…</div></${Page}>`;
  const label = (/** @type {string} */ id) => ((d.items.find((/** @type {any} */ x) => x.id === id) || {}).ja || id);
  const where = (/** @type {any} */ st) => st && st.has_page
    ? html`<a href=${pageHref(st.page_id, st.section_id)}>${st.page_id}</a>${st.section_id ? html` › #${st.section_id}` : " （ページ全体）"}`
    : html`<span class="muted">未作成</span>`;
  const placementLine = (/** @type {any} */ x, /** @type {string} */ item) => html`<span class="kbl-pl" key=${x.map.id}><${Swatch} hue=${x.hue} />
    <a href=${mapHref(x.map.id, item)}><b>${x.map.title_ja || x.map.id}</b></a> ${x.parent ? label(x.parent) : "—"}${x.group ? "（" + (GROUP_JA[/** @type {"plain"} */ (x.group)] || x.group) + "）" : ""}</span>`;

  const qq = q.trim().toLowerCase();
  const list = rows.filter((r) => {
    const lv = r.state ? r.state.level : "unrated";
    const ok = f === "multi" ? r.maps.length > 1 : f === "nopage" ? !(r.state && r.state.has_page) : f === "page" ? !!(r.state && r.state.has_page)
      : f === "vague" ? lv === "vague" : f === "unknown" ? lv === "unknown" || lv === "unrated" : f === "unread" ? !!(r.state && r.state.unread) : true;
    return ok && (!qq || (r.it.ja || "").toLowerCase().includes(qq) || (r.it.en || "").toLowerCase().includes(qq) || r.it.id.includes(qq));
  });
  const withPage = rows.filter((r) => r.state && r.state.has_page).length;

  return html`<${Page} app=${app} title="項目・地図・ページの対応" wide>
    <div class="kbl">
      <div class="kbl-stats">
        <span><b>${rows.length}</b> 項目</span><span><b>${d.maps.length}</b> 枚の地図</span>
        <span><b>${d.shared.length}</b> が 2 枚以上の地図に</span><span><b>${withPage}</b> がページを指す</span>
        <span><b>${d.nopage.length}</b> 未作成</span><span><b>${d.nomap.length}</b> ページが地図にない</span>
      </div>

      <h2>理解と既読（地図ごと）</h2>
      <div class="kbl-scroll"><table class="kbl-t">
        <thead><tr><th>地図</th><th class="n">項目</th><th class="n">知っている</th><th class="n">曖昧</th><th class="n">その他</th><th class="n">未読あり</th><th class="n">未作成</th><th>割合</th></tr></thead>
        <tbody>${d.maps.map((/** @type {any} */ m) => {
          const a = d.counts[m.id] && d.counts[m.id].counts.all;
          if (!a) return html`<tr key=${m.id}><td><a href=${"/kb/maps/" + enc(m.id)}>${m.title_ja || m.id}</a></td><td colspan="7" class="muted">集計なし</td></tr>`;
          return html`<tr key=${m.id}><td><a href=${"/kb/maps/" + enc(m.id)}>${m.title_ja || m.id}</a></td><td class="n">${a.total}</td><td class="n">${a.known}</td><td class="n">${a.vague}</td>
            <td class="n">${a.other}</td><td class="n">${a.unread}</td><td class="n">${a.no_page}</td>
            <td><span class="kbl-bar"><span class="k" data-w=${pct(a.known, a.total)}></span><span class="v" data-w=${pct(a.vague, a.total)}></span></span></td></tr>`;
        })}</tbody></table></div>

      <h2>色の割り当て</h2>
      <p class="muted">領域ごとに保存された色と，その決め方：ほかの地図で同じ項目が持つ色の票（領域の項目自身は重く数える），割り当てた色が得た票，
        そして別の色のまま残った共有項目（食い違い）．色は「色を塗り直す」まで変わりません．</p>
      <div class="kbl-grid">${d.maps.map((/** @type {any} */ m) => {
        const t = d.trees[m.id];
        const rep = d.hueReports[m.id];
        if (!t) return html`<section key=${m.id}><h3>${m.title_ja || m.id}</h3><p class="muted">地図を読めません</p></section>`;
        const hues = treeHues(t);
        const rows = (rep && rep.report) || t.placements.filter((/** @type {any} */ p) => p.depth === 1).map((/** @type {any} */ p) => ({ region: p.item_id, hue: hues[p.item_id], votes: {}, lost: [] }));
        const mapTitle = (/** @type {string} */ x) => ((d.maps.find((/** @type {any} */ y) => y.id === x) || {}).title_ja || x);
        return html`<section key=${m.id}><h3>${m.title_ja || m.id}</h3><table class="kbl-t"><thead><tr><th>領域</th><th>色</th><th>票</th><th>食い違い</th></tr></thead><tbody>
          ${rows.map((/** @type {any} */ r) => {
            const votes = Object.entries(r.votes || {}).sort((a, b) => b[1] - a[1]);
            return html`<tr key=${r.region}><td class="lab">${label(r.region)}</td><td class="hv"><${Swatch} hue=${hues[r.region] ?? r.hue} />${hues[r.region] ?? r.hue}°</td>
              <td class="hv">${votes.length ? html`<span>得票 ${r.votes_for || 0}</span>${votes.filter(([h]) => +h !== r.hue).map(([h, n]) => html`<span class="kbl-vote" key=${h}><${Swatch} hue=${+h} />${n}</span>`)}` : html`<span class="muted">票なし</span>`}</td>
              <td>${r.lost && r.lost.length ? r.lost.map((/** @type {any} */ x) => html`<span class="kbl-pl" key=${x.item + x.map}><a href=${mapHref(m.id, x.item)}>${label(x.item)}</a>：<${Swatch} hue=${x.hue} /><a href=${mapHref(x.map, x.item)}>${mapTitle(x.map)}</a></span>`) : html`<span class="muted">0</span>`}</td></tr>`;
          })}</tbody></table></section>`;
      })}</div>

      <div class="kbl-grid">
        <section><h2>2 枚以上の地図にある項目</h2><table class="kbl-t"><thead><tr><th>項目</th><th>各地図での親（まとまり）</th><th>ページ・節</th></tr></thead><tbody>
          ${d.shared.map((/** @type {any} */ s) => {
            const det = d.detail[s.id];
            const links = (det && det.links) || [];
            return html`<tr key=${s.id}><td class="lab">${s.ja}</td><td>${(det ? det.placements : []).map((/** @type {any} */ p) => {
              const t = d.trees[p.map_id];
              const hue = t ? itemHue({ map: { hues: treeHues(t) }, placements: t.placements }, s.id) : null;
              const m = d.maps.find((/** @type {any} */ x) => x.id === p.map_id) || { id: p.map_id };
              return placementLine({ map: m, parent: p.parent, group: (t && (t.placements.find((/** @type {any} */ x) => x.item_id === p.parent) || {}).group) || "", hue }, s.id);
            })}</td><td>${links.length ? links.map((/** @type {any} */ l) => html`<span class="kbl-pl" key=${l.page_id + l.section_id}><a href=${pageHref(l.page_id, l.section_id)}>${l.page_id}</a>${l.section_id ? " › #" + l.section_id : ""}</span>`) : html`<span class="muted">未作成</span>`}</td></tr>`;
          })}</tbody></table></section>
        <section><h2>関係の多い項目</h2><p class="muted">親・兄弟・子・相互リンクの相手の数（全地図）．</p><table class="kbl-t"><thead><tr><th>項目</th><th class="n">地図</th><th class="n">子</th><th class="n">リンク</th><th class="n">計</th></tr></thead><tbody>
          ${d.rel.map((/** @type {any} */ r) => html`<tr key=${r.id}><td class="lab"><a href=${mapHref(r.home_map || (r.maps && r.maps[0]) || "", r.id)}>${r.ja}</a></td>
            <td class="n">${r.maps}</td><td class="n">${r.children}</td><td class="n">${r.links}</td><td class="n">${r.total}</td></tr>`)}</tbody></table></section>
      </div>

      <h2>地図に載っていないページ</h2>
      ${d.nomap.length ? html`<ul>${d.nomap.map((/** @type {any} */ p) => html`<li key=${p.id}><a href=${pageHref(p.id, "")}>${p.title || p.id}</a> <span class="muted">${p.path}</span></li>`)}</ul>`
        : html`<p class="muted">なし．どのページもいずれかの地図の項目から指されています．</p>`}

      <h2>項目 → 地図とページ</h2>
      <div class="kbl-filters">
        ${FILTERS.map(([k, t]) => html`<button type="button" key=${k} aria-pressed=${f === k ? "true" : "false"} onClick=${() => setF(k)}>${t}</button>`)}
        <input type="search" placeholder="絞り込み" value=${q} onInput=${(e) => setQ(e.currentTarget.value)} aria-label="項目の絞り込み" />
        <span class="muted">${list.length} 件</span>
      </div>
      <div class="kbl-scroll"><table class="kbl-t kbl-fwd"><thead><tr><th>項目</th><th class="id">id</th><th>地図での配置（親とまとまり）</th><th>ページ・節</th><th>理解</th></tr></thead><tbody>
        ${list.map((r) => html`<tr key=${r.it.id}><td class="lab">${r.it.ja}${r.maps.length > 1 ? html`<span class="kbl-multi">地図 ${r.maps.length}</span>` : ""}</td>
          <td class="id">${r.it.id}</td><td>${r.maps.map((x) => placementLine(x, r.it.id))}</td>
          <td>${where(r.state)}${r.state && r.state.unread ? html` <span class="kbl-multi">未読あり</span>` : ""}</td>
          <td class="hv">${LEVEL_JA[/** @type {"known"} */ ((r.state && r.state.level) || "unrated")]}</td></tr>`)}
      </tbody></table></div>
    </div>
  </${Page}>`;
}

/** A width bucket (0..20, steps of 5 %) for the CSS bar, since inline widths are not allowed. */
function pct(/** @type {number} */ a, /** @type {number} */ b) {
  return String(b ? Math.round(a / b * 20) * 5 : 0);
}
