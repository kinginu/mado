// The generated 関連 block (docs/page-vocabulary.md): per map the item's siblings with their
// group kind, children, grandchildren and cross-links; relations the same on every map
// once under 共通; then the items the body links to.
import { html } from "../lib.js";
import { GROUP_JA, kindLabel, hueClass, itemLabel, contextLabel } from "./page_util.js";
import { mapHref } from "./pages_api.js";

/** One map's relations of `item` as {kind, id, extra, key}. */
export function mapEntries(/** @type {any} */ ix, /** @type {any} */ tree, /** @type {string} */ item, /** @type {Map<string, any>} */ items) {
  const out = [];
  const add = (/** @type {string} */ kind, /** @type {string} */ id, /** @type {string} */ extra = "") =>
    out.push({ kind, id, extra, key: kind + "|" + id + "|" + extra });
  const me = ix.by.get(item);
  if (!me) return out;
  const groupOf = (/** @type {string} */ id) => (ix.by.get(id) || {}).group || "plain";
  if (me.parent) {
    const g = groupOf(me.parent);
    ix.children(me.parent).forEach((/** @type {string} */ s, /** @type {number} */ i) => {
      if (s !== item) add(`兄弟（${GROUP_JA[g] || g}）`, s, g === "sequence" ? kindLabel(g, i) : "");
    });
  }
  const gk = groupOf(item);
  ix.children(item).forEach((/** @type {string} */ c, /** @type {number} */ i) => add(`子（${GROUP_JA[gk] || gk}）`, c, gk === "sequence" ? kindLabel(gk, i) : ""));
  const walk = (/** @type {string} */ id, /** @type {number} */ d) => {
    for (const c of ix.children(id)) { if (d > 0) add("孫", c, itemLabel(items, id) + " の子"); walk(c, d + 1); }
  };
  walk(item, 0);
  /** @type {Set<string>} */
  const mine = new Set([item]);
  const all = (/** @type {string} */ id) => { for (const c of ix.children(id)) { mine.add(c); all(c); } };
  all(item);
  for (const l of tree.links || []) {
    if (mine.has(l.from)) add("相互リンク", l.to, `←「${l.ja}」` + (l.from !== item ? "← " + itemLabel(items, l.from) : ""));
    else if (mine.has(l.to)) add("相互リンク", l.from, `「${l.ja}」→` + (l.to !== item ? " " + itemLabel(items, l.to) : ""));
  }
  return out;
}

/**
 * @param {{item: string, maps: {tree: any, ix: any, ctx: any}[], items: Map<string, any>, bodyRefs: string[],
 *   target: (id: string, mapID?: string) => {href: string, missing: boolean}}} p
 */
export function Related({ item, maps, items, bodyRefs, target }) {
  const per = maps.map((m) => ({ ...m, ent: mapEntries(m.ix, m.tree, item, items) }));
  const common = per.length > 1 ? per[0].ent.filter((e) => per.every((q) => q.ent.some((f) => f.key === e.key))) : [];
  const ck = new Set(common.map((e) => e.key));
  const chip = (/** @type {any} */ e, /** @type {string} */ mapID) => {
    const t = target(e.id, mapID);
    return html`<a class=${t.missing ? "pg-rel pg-none" : "pg-rel"} href=${t.href}>${itemLabel(items, e.id)}${e.extra && html` <small>${e.extra}</small>`}${t.missing && html` <small>未作成</small>`}</a> `;
  };
  const list = (/** @type {any[]} */ ent, /** @type {string} */ mapID) => {
    const kinds = [...new Set(ent.map((e) => e.kind))];
    return html`<dl>${kinds.map((k) => html`<dt>${k}</dt><dd>${ent.filter((e) => e.kind === k).map((e) => chip(e, mapID))}</dd>`)}</dl>`;
  };
  const refs = bodyRefs.filter((id) => id !== item);
  if (!per.length && !refs.length) return null;
  return html`<section class="pg-related">
    <h2>関連 <small>${per.length > 1 ? `${per.length} 枚の地図から生成．どの地図でも同じ関係は「共通」に一度だけ` : "地図から生成"}</small></h2>
    ${common.length > 0 && html`<h3>共通</h3>${list(common, "")}`}
    ${per.map((q) => {
      const own = q.ent.filter((e) => !ck.has(e.key));
      const c = q.ctx || {};
      const crumbs = (c.breadcrumb || []).slice(1).map((/** @type {any} */ b) => b.ja || b.id).concat([itemLabel(items, item)]);
      return html`<h3 class=${"pg-maphead " + hueClass(c.hue != null ? c.hue : q.ix.hues[c.region || item])}><a href=${mapHref(q.tree.map.id, item)}>${c.title_ja || q.tree.map.title_ja || q.tree.map.id}</a>${" "}<small>${crumbs.join(" › ")}（${contextLabel(c)}）</small></h3>
        ${own.length ? list(own, q.tree.map.id) : html`<p class="pg-rel-none">この地図だけの関係はない</p>`}`;
    })}
    ${refs.length > 0 && html`<h3>本文からの参照 <small>地図に依らない</small></h3><dl><dt>参照</dt><dd>${refs.map((id) => chip({ id, extra: "" }, ""))}</dd></dl>`}
  </section>`;
}
