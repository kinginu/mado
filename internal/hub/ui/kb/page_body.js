// What the page view and the compact section view share: the renderer context for links,
// math, widgets, record embeds and references, the read toggle of a heading, and where
// an item is described (DESIGN §33.18).
import { html } from "../lib.js";
import * as marks from "./marks.js";
import { MathTeX } from "./page_math.js";
import { Widget } from "./page_widget.js";
import { RecordTable, Cite } from "./page_parts.js";
import { attachmentURL, pageHref, mapHref, getItem } from "./pages_api.js";
import { itemLabel, fmtMin } from "./page_util.js";

/**
 * Where items are described: page or section links from map views' nodes, the page's own
 * links and the items' own links; an item without a page goes to its map position.
 * @returns {Promise<Map<string, {page_id?: string, section_id?: string, map?: string}>>}
 */
export async function itemTargets(/** @type {any[]} */ views, /** @type {any[]} */ pageLinks, /** @type {string[]} */ extra) {
  /** @type {Map<string, any>} */
  const t = new Map();
  for (const v of views) {
    for (const [it, n] of Object.entries(v.nodes || {})) {
      const node = /** @type {any} */ (n);
      if (node.has_page && node.page_id) t.set(it, { page_id: node.page_id, section_id: node.section_id || "" });
      else if (!t.has(it)) t.set(it, { map: v.map.id });
    }
  }
  for (const l of pageLinks || []) if (!t.has(l.item_id) || !t.get(l.item_id).page_id) t.set(l.item_id, { page_id: l.page_id, section_id: l.section_id });
  const rest = [...new Set(extra)].filter((it) => !t.has(it));
  const infos = await Promise.all(rest.map((it) => getItem(it).catch(() => null)));
  rest.forEach((it, i) => {
    const inf = infos[i];
    if (!inf) return;
    const l = (inf.links || [])[0], p = (inf.placements || [])[0];
    if (l) t.set(it, { page_id: l.page_id, section_id: l.section_id });
    else if (p) t.set(it, { map: p.map_id });
  });
  return t;
}

/** The read toggle of a section heading: ✓, or an unread dot (with 更新あり). */
export function ReadToggle({ page, sid, version }) {
  const state = marks.readState(page, sid, version || 1), rm = marks.readMark(page, sid);
  return html`<button type="button" class="pg-rd" onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); marks.setRead(page, sid, version || 1, state === "read" ? "unread" : "read"); }}
    title=${state === "read" ? `既読（${rm ? fmtMin(rm.at) : ""}）．押すと未読に戻す` : state === "changed" ? "未読：読んだ後に更新あり．押すと既読にする" : "未読．押すと既読にする"}>${state === "read" ? "✓" : state === "changed" ? html`<i></i><small>更新あり</small>` : html`<i></i>`}</button>`;
}

/**
 * The renderer context's content parts for page `id`. `targets` comes from itemTargets,
 * `records` from GET …/records (undefined while loading).
 */
export function contentContext(/** @type {{id: string, items: Map<string, any>, targets: Map<string, any>, records: any}} */ o) {
  return {
    link: (/** @type {string} */ href, /** @type {any[]} */ kids) => {
      let m;
      if ((m = /^item:([a-z0-9][a-z0-9-]*)$/.exec(href))) {
        const t = o.targets.get(m[1]) || {};
        if (t.page_id) {
          const self = t.page_id === o.id;
          return html`<a href=${self ? "#" + (t.section_id || "") : pageHref(t.page_id, t.section_id)} title=${itemLabel(o.items, m[1])}>${kids}</a>`;
        }
        return html`<a href=${t.map ? mapHref(t.map, m[1]) : "/kb/links"} class="pg-missing" title=${itemLabel(o.items, m[1]) + "：未作成（地図で位置を見る）"}>${kids}</a>`;
      }
      if ((m = /^page:([a-z0-9][a-z0-9-]*)(?:#([a-z][a-z0-9-]*))?$/.exec(href))) return html`<a href=${pageHref(m[1], m[2] || "")}>${kids}</a>`;
      if ((m = /^#([a-z][a-z0-9-]*)$/.exec(href))) return html`<a href=${href}>${kids}</a>`;
      if ((m = /^attachment:([^#\s]+)(#page=\d+)?$/.exec(href))) return html`<a href=${attachmentURL(o.id, m[1]) + (m[2] || "")} target="_blank" rel="noopener" class="pg-attach">${kids}</a>`;
      return html`<span class="pg-badlink">${kids}</span>`;
    },
    attachment: (/** @type {string} */ name) => attachmentURL(o.id, name),
    math: (/** @type {string} */ tex, /** @type {boolean} */ display) => html`<${MathTeX} tex=${tex} display=${display} />`,
    widget: (/** @type {Element} */ tpl, /** @type {string} */ cap, /** @type {string} */ descID) => html`<${Widget} tpl=${tpl} caption=${cap} descID=${descID} />`,
    record: (/** @type {string} */ rid) => html`<${RecordTable} id=${rid} rec=${o.records === undefined ? undefined : (o.records || {})[rid] || null} />`,
    cite: (/** @type {string} */ kind, /** @type {string} */ ref, /** @type {any[]} */ kids) => html`<${Cite} kind=${kind} refv=${ref} kids=${kids} />`,
  };
}
