// The generated 関連 block (docs/page-vocabulary.md): per map the item's siblings with their
// group kind, children, grandchildren and cross-links; relations the same on every map
// once under 共通; then the items the body links to.
import { html } from "../lib.js";
import { groupName, kindLabel, hueClass, itemLabel, contextLabel } from "./page_util.js";
import { t } from "../i18n.js";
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
      if (s !== item) add(t("kb.rel.siblings", { group: groupName(g) }), s, g === "sequence" ? kindLabel(g, i) : "");
    });
  }
  const gk = groupOf(item);
  ix.children(item).forEach((/** @type {string} */ c, /** @type {number} */ i) => add(t("kb.rel.children", { group: groupName(gk) }), c, gk === "sequence" ? kindLabel(gk, i) : ""));
  const walk = (/** @type {string} */ id, /** @type {number} */ d) => {
    for (const c of ix.children(id)) { if (d > 0) add(t("kb.rel.grandchildren"), c, t("kb.rel.child_of", { name: itemLabel(items, id) })); walk(c, d + 1); }
  };
  walk(item, 0);
  /** @type {Set<string>} */
  const mine = new Set([item]);
  const all = (/** @type {string} */ id) => { for (const c of ix.children(id)) { mine.add(c); all(c); } };
  all(item);
  for (const l of tree.links || []) {
    if (mine.has(l.from)) add(t("kb.rel.links"), l.to, t("kb.rel.link_in", { label: l.ja }) + (l.from !== item ? "← " + itemLabel(items, l.from) : ""));
    else if (mine.has(l.to)) add(t("kb.rel.links"), l.from, t("kb.rel.link_out", { label: l.ja }) + (l.to !== item ? " " + itemLabel(items, l.to) : ""));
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
    const tg = target(e.id, mapID);
    return html`<a class=${tg.missing ? "pg-rel pg-none" : "pg-rel"} href=${tg.href}>${itemLabel(items, e.id)}${e.extra && html` <small>${e.extra}</small>`}${tg.missing && html` <small>${t("kb.rel.missing")}</small>`}</a> `;
  };
  const list = (/** @type {any[]} */ ent, /** @type {string} */ mapID) => {
    const kinds = [...new Set(ent.map((e) => e.kind))];
    return html`<dl>${kinds.map((k) => html`<dt>${k}</dt><dd>${ent.filter((e) => e.kind === k).map((e) => chip(e, mapID))}</dd>`)}</dl>`;
  };
  const refs = bodyRefs.filter((id) => id !== item);
  if (!per.length && !refs.length) return null;
  return html`<section class="pg-related">
    <h2>関連 <small>${per.length > 1 ? t("kb.rel.from_n_maps", { n: per.length }) : t("kb.rel.from_map")}</small></h2>
    ${common.length > 0 && html`<h3>${t("kb.rel.common")}</h3>${list(common, "")}`}
    ${per.map((q) => {
      const own = q.ent.filter((e) => !ck.has(e.key));
      const c = q.ctx || {};
      const crumbs = (c.breadcrumb || []).slice(1).map((/** @type {any} */ b) => b.ja || b.id).concat([itemLabel(items, item)]);
      return html`<h3 class=${"pg-maphead " + hueClass(c.hue != null ? c.hue : q.ix.hues[c.region || item])}><a href=${mapHref(q.tree.map.id, item)}>${c.title_ja || q.tree.map.title_ja || q.tree.map.id}</a>${" "}<small>${crumbs.join(" › ")}${t("kb.paren", { x: contextLabel(c) })}</small></h3>
        ${own.length ? list(own, q.tree.map.id) : html`<p class="pg-rel-none">${t("kb.rel.none_own")}</p>`}`;
    })}
    ${refs.length > 0 && html`<h3>${t("kb.rel.body_refs")} <small>${t("kb.rel.body_refs_note")}</small></h3><dl><dt>${t("kb.cite.other")}</dt><dd>${refs.map((id) => chip({ id, extra: "" }, ""))}</dd></dl>`}
  </section>`;
}
