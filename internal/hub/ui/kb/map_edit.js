// Structure editing by the person, desktop only (DESIGN §33.15, §33.17): the edit panel in
// the side view, drag to move with a drop preview, freeze, editions, map creation from a
// pasted outline, and the banner of pending model proposals. The client sends only the
// structural intent; the server decides every position and answers what moved.
import { html, useRef, useState, useEffect } from "../lib.js";
import { t, fmtList } from "../i18n.js";
import { toast } from "../components/toast.js";
import { patchItem } from "./api.js";
import {
  addLink, applyStructure, createMap, listMaps, decideProposal, freezeMap, insertPlacement, patchMap, patchPlacement, proposeEdition, recolour,
  relayout, removeLink, removePlacement, reorderChildren, unfreezeMap, setMapFolder,
} from "./maps_api.js";

/** A child group's name in the current locale (unknown kinds as they are). */
export const groupName = (/** @type {string} */ g) => /** @type {Record<string, string>} */ ({
  plain: t("map.group.plain"), alternatives: t("map.group.alternatives"), sequence: t("map.group.sequence"),
  tradeoff: t("map.group.tradeoff"), parts: t("map.group.parts"),
})[g] || g;
const GROUPS = /** @type {const} */ (["plain", "alternatives", "sequence", "tradeoff", "parts"]);
const ID_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;
/** A layout arrangement's name in the current locale. */
export const arrName = (/** @type {string} */ a) => /** @type {Record<string, string>} */ ({
  hybrid: t("map.arr.hybrid"), blocks: t("map.arr.blocks"),
})[a] || a;

/** An item id from an English label, unique among the known items. */
export function slug(/** @type {string} */ en, /** @type {string} */ prefix, /** @type {Record<string, any>} */ taken) {
  let base = (en || "").toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40);
  if (!base) base = prefix + "-" + Math.random().toString(36).slice(2, 7);
  else if (prefix && !base.startsWith(prefix + "-")) base = prefix + "-" + base;
  base = base.replace(/^[^a-z0-9]+/, "").slice(0, 60);
  let id = base, i = 2;
  while (taken[id]) id = base + "-" + i++;
  return id;
}

/** The maps routes' common refusals in plain words (the hub's own text is for logs and tools). */
const REFUSALS = /** @type {[RegExp, () => string][]} */ ([
  [/has children on map .*remove the subtree/, () => t("map.err.has_children")],
  [/cannot move \S+ under its own subtree/, () => t("map.err.own_subtree")],
  [/the root of a map cannot move/, () => t("map.err.root_fixed")],
  [/is already on map/, () => t("map.err.already_on_map")],
  [/^(item|map) \S+ already exists/, () => t("map.err.id_taken")],
  [/is not on map|^no item /, () => t("map.err.not_on_map")],
  [/^no map /, () => t("map.err.no_map")],
  [/^no link /, () => t("map.err.no_link")],
  [/a cross-link needs two different items/, () => t("map.err.link_two_items")],
  [/a trade-off has exactly two sides|already has its two sides/, () => t("map.err.tradeoff_two")],
  [/axis and shared trait are for tradeoff groups only/, () => t("map.err.axis_tradeoff_only")],
  [/a parent is required|already has the root/, () => t("map.err.parent_required")],
  [/a label \(ja or en\) is required|a title is required/, () => t("map.err.name_required")],
  [/is a draft: .*freeze it first/, () => t("map.err.draft_freeze_first")],
  [/is already frozen/, () => t("map.err.already_frozen")],
  [/is not frozen/, () => t("map.err.not_frozen")],
  [/the order must name each child/, () => t("map.err.order_each_child")],
  [/no free cells|has no lanes/, () => t("map.err.no_room")],
  [/at most 200 changes at once/, () => t("map.err.too_many_changes")],
  [/a page describes /, () => t("map.err.page_describes")],
  [/both items are on the same map/, () => t("map.err.same_map")],
  [/the hub is unreachable/, () => t("map.err.unreachable")],
]);
/** A refusal for people: the plain words when known, else the hub's own text. */
export function refusalText(/** @type {any} */ e) {
  const m = (e && e.message) || String(e);
  const hit = REFUSALS.find(([re]) => re.test(m));
  return hit ? hit[1]() : m;
}

async function run(/** @type {() => Promise<any>} */ f) {
  try { return await f(); } catch (e) { toast(refusalText(e)); throw e; }
}

/* ---------------------------------------------------------------- drag */

/**
 * Drag a node onto another (becomes its last child) or onto the upper or lower edge of a
 * node (becomes its sibling before or after). Returns the handlers and the preview.
 */
export function useDrag(/** @type {any} */ o) {
  const [target, setTarget] = useState("");
  const [pv, setPv] = useState(/** @type {any} */ (null));
  const st = useRef(/** @type {any} */ (null));
  const dropped = useRef(0);

  const point = (/** @type {PointerEvent} */ e) => {
    const r = o.svgRef.current.getBoundingClientRect();
    const { s, tx, ty } = o.pz.current.get();
    return { x: (e.clientX - r.left - tx) / s, y: (e.clientY - r.top - ty) / s };
  };
  const inSubtree = (/** @type {string} */ root, /** @type {string} */ x) => {
    for (let p = o.g.byId.get(x); p; p = o.g.byId.get(p.parent)) if (p.item_id === root) return true;
    return false;
  };
  const down = (/** @type {PointerEvent} */ e) => {
    if (!o.enabled || !o.g) return;
    const n = /** @type {Element} */ (e.target).closest("[data-id]");
    const nid = n && n.getAttribute("data-id");
    const p = nid && o.g.byId.get(nid);
    if (!p || p.depth < 2) return;
    e.stopImmediatePropagation();
    st.current = { id: nid, x: e.clientX, y: e.clientY, active: false };
    try { /** @type {Element} */ (e.currentTarget).setPointerCapture(e.pointerId); } catch (err) { /* synthetic pointer */ }
  };
  const move = (/** @type {PointerEvent} */ e) => {
    const d = st.current;
    if (!d) return;
    if (!d.active && Math.hypot(e.clientX - d.x, e.clientY - d.y) < 6) return;
    d.active = true;
    const pt = point(e);
    let best = null;
    for (const n of o.g.nodes.values()) {
      const top = n.y - n.fs * 0.95 - 4, bot = top + n.h + 10;
      if (pt.x < n.x - 8 || pt.x > n.x + n.w + 8 || pt.y < top || pt.y > bot) continue;
      const dist = Math.abs(pt.y - (top + bot) / 2);
      if (!best || dist < best.dist) best = { n, dist, f: (pt.y - top) / (bot - top) };
    }
    let drop = null;
    if (best && best.n.id !== d.id && !inSubtree(d.id, best.n.id)) {
      const zone = best.n.depth >= 2 ? (best.f < 0.3 ? "before" : best.f > 0.7 ? "after" : "into") : "into";
      drop = { to: best.n.id, zone, n: best.n };
    }
    d.drop = drop;
    setTarget(drop && drop.zone === "into" ? drop.to : "");
    const label = o.g.nodes.get(d.id);
    setPv({ x: pt.x, y: pt.y, label: label ? label.main : d.id, drop });
  };
  const up = async () => {
    const d = st.current;
    st.current = null;
    setTarget(""); setPv(null);
    if (!d || !d.active) return;
    dropped.current = Date.now();
    if (!d.drop) return;
    const tp = o.g.byId.get(d.drop.to);
    const me = o.g.byId.get(d.id);
    let patch;
    if (d.drop.zone === "into") patch = { parent: d.drop.to, at: -1 };
    else {
      let at = tp.ord + (d.drop.zone === "after" ? 1 : 0);
      if (me.parent === tp.parent && me.ord < at) at--;
      patch = { parent: tp.parent, at };
    }
    try { o.onDone(await run(() => patchPlacement(o.id, d.id, patch)), d.id); } catch (e) { /* toasted */ }
  };
  const preview = pv && html`<g class="kbm-dragpv">
    ${pv.drop && pv.drop.zone !== "into" && html`<line class="kbm-dropline" x1=${pv.drop.n.x - 10} x2=${pv.drop.n.x + Math.max(60, pv.drop.n.w)}
      y1=${pv.drop.zone === "before" ? pv.drop.n.y - pv.drop.n.fs - 2 : pv.drop.n.y + 6} y2=${pv.drop.zone === "before" ? pv.drop.n.y - pv.drop.n.fs - 2 : pv.drop.n.y + 6} />`}
    <text class="kbm-dragtext" x=${pv.x + 16} y=${pv.y - 12}>${pv.label}${pv.drop ? " → " + (pv.drop.zone === "into" ? t("map.edit.drop_into", { label: pv.drop.n.main })
      : pv.drop.zone === "before" ? t("map.edit.drop_before", { label: pv.drop.n.main }) : t("map.edit.drop_after", { label: pv.drop.n.main })) : ""}</text>
  </g>`;
  return { down, move, up, target, preview, justDropped: () => Date.now() - dropped.current < 300 };
}

/* ---------------------------------------------------------- edit panel */

/** The edit tools for the selected node, shown in the side view while editing. */
export function EditPanel(/** @type {any} */ p) {
  const { tree, items, sel } = p;
  const pl = tree.placements.find((/** @type {any} */ x) => x.item_id === sel);
  const it = items[sel] || { ja: "", en: "" };
  const [ja, setJa] = useState(it.ja || "");
  const [en, setEn] = useState(it.en || "");
  const [cj, setCj] = useState(""), [ce, setCe] = useState(""), [cid, setCid] = useState(""), [cgrp, setCgrp] = useState("plain");
  const [grp, setGrp] = useState(pl ? pl.group : "plain");
  const [ax, setAx] = useState({ axis_ja: pl && pl.axis_ja || "", axis_en: pl && pl.axis_en || "", trait_ja: pl && pl.trait_ja || "", trait_en: pl && pl.trait_en || "" });
  const [expect, setExpect] = useState(pl && pl.expect ? String(pl.expect) : "");
  const [sub, setSub] = useState(false);
  const [phrase, setPhrase] = useState({ ja: "", en: "" });
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  if (!pl) return null;
  const mapID = tree.map.id;
  const onMap = new Set(tree.placements.map((/** @type {any} */ x) => x.item_id));
  const kids = tree.placements.filter((/** @type {any} */ x) => x.parent === sel);
  const sibs = tree.placements.filter((/** @type {any} */ x) => x.parent === pl.parent).sort((/** @type {any} */ a, /** @type {any} */ b) => a.ord - b.ord);
  const links = tree.links.filter((/** @type {any} */ l) => l.from === sel || l.to === sel);
  const lab = (/** @type {string} */ x) => (items[x] || {}).ja || x;
  const act = async (/** @type {() => Promise<any>} */ f, focus = "") => {
    if (busy) return;
    setBusy(true);
    setErr("");
    try { const r = await f(); await p.onChanged(r, focus); } catch (e) { setErr(refusalText(e)); } finally { setBusy(false); }
  };

  const existing = cid && p.known[cid];
  const addChild = () => {
    const given = cid.trim();
    const item = given || slug(ce, mapID, { ...p.known, ...items });
    act(async () => {
      if (onMap.has(item)) throw new Error(t("map.edit.err_on_map"));
      const spec = { parent: sel, at: -1, group: cgrp };
      let r;
      if (given && p.known[item]) r = await insertPlacement(mapID, { ...spec, item_id: item });
      else {
        if (!cj.trim()) throw new Error(t("map.edit.err_label"));
        if (!ID_RE.test(item)) throw new Error(t("map.edit.err_id"));
        r = await insertPlacement(mapID, { ...spec, item_id: item, new: { ja: cj.trim(), en: ce.trim() } });
      }
      setCj(""); setCe(""); setCid(""); setCgrp("plain");
      return r;
    }, item);
  };
  const rename = () => act(async () => {
    await patchItem(sel, { ja: ja.trim(), en: en.trim() });
    return null;
  });
  const saveGroup = () => act(() => patchPlacement(mapID, sel, {
    group: grp, expect: expect ? +expect : 0, ...(grp === "tradeoff" ? ax : {}),
  }));
  const shift = (/** @type {number} */ d) => act(() => {
    const order = sibs.map((/** @type {any} */ x) => x.item_id);
    const i = order.indexOf(sel), j = i + d;
    if (j < 0 || j >= order.length) return Promise.resolve(null);
    [order[i], order[j]] = [order[j], order[i]];
    return reorderChildren(mapID, pl.parent, order);
  });
  const del = () => {
    if (!confirm(kids.length && sub ? t("map.edit.remove_confirm_sub", { label: lab(sel) }) : t("map.edit.remove_confirm", { label: lab(sel) }))) return;
    act(async () => { await removePlacement(mapID, sel, sub); return null; });
  };
  const link = p.linking;
  return html`<div class="kbm-edit">
    ${err && html`<p class="kbm-err" role="alert">${t("map.edit.cannot_change", { err })}</p>`}
    <details open><summary>${t("map.edit.name")}</summary>
      <div class="kbm-row"><input value=${ja} onInput=${(e) => setJa(e.currentTarget.value)} placeholder=${t("map.edit.ph_ja")} aria-label=${t("map.edit.label_ja")} />
        <input value=${en} onInput=${(e) => setEn(e.currentTarget.value)} placeholder=${t("map.edit.ph_en")} aria-label=${t("map.edit.label_en")} />
        <button type="button" class="kbm-btn small" disabled=${busy} onClick=${rename}>${t("map.edit.save")}</button></div>
      <div class="kbm-note">${t("map.edit.id_fixed", { id: sel })}</div>
    </details>
    <details open><summary>${t("map.edit.add_child")}</summary>
      <div class="kbm-row"><input value=${cj} onInput=${(e) => setCj(e.currentTarget.value)} placeholder=${t("map.edit.ph_ja")} disabled=${!!existing} aria-label=${t("map.edit.child_ja")} />
        <input value=${ce} onInput=${(e) => setCe(e.currentTarget.value)} placeholder=${t("map.edit.ph_en")} disabled=${!!existing} aria-label=${t("map.edit.child_en")} /></div>
      <div class="kbm-row"><input list="kbm-items" value=${cid} onInput=${(e) => setCid(e.currentTarget.value)} placeholder=${t("map.edit.ph_existing")} aria-label=${t("map.edit.existing_item")} />
        <select value=${cgrp} onChange=${(e) => setCgrp(e.currentTarget.value)} aria-label=${t("map.edit.child_group")}>
          ${GROUPS.map((x) => html`<option key=${x} value=${x}>${groupName(x)}</option>`)}</select>
        <button type="button" class="kbm-btn small" disabled=${busy} onClick=${addChild}>${t("map.edit.add")}</button></div>
      ${existing && html`<div class="kbm-note">${t("map.edit.existing", { ja: existing.ja, en: existing.en })}${onMap.has(cid) ? t("map.edit.existing_on_map") : ""}</div>`}
      <datalist id="kbm-items">${Object.values(p.known).filter((x) => !onMap.has(x.id)).slice(0, 400).map((x) => html`<option key=${x.id} value=${x.id}>${x.ja} / ${x.en}</option>`)}</datalist>
    </details>
    <details open=${kids.length > 0}><summary>${t("map.edit.grouping", { group: groupName(pl.group) })}</summary>
      <div class="kbm-row"><select value=${grp} onChange=${(e) => setGrp(e.currentTarget.value)} aria-label=${t("map.edit.group_kind")}>
        ${GROUPS.map((x) => html`<option key=${x} value=${x}>${groupName(x)}</option>`)}</select>
        <label class="kbm-inline">${t("map.edit.expect")} <input type="number" min="0" max="999" class="num" value=${expect} onInput=${(e) => setExpect(e.currentTarget.value)} /></label></div>
      ${grp === "tradeoff" && html`<div class="kbm-note">${t("map.edit.tradeoff_note")}</div>
        <div class="kbm-row"><input value=${ax.axis_ja} onInput=${(e) => setAx({ ...ax, axis_ja: e.currentTarget.value })} placeholder=${t("map.edit.ph_axis")} aria-label=${t("map.edit.axis")} />
        <input value=${ax.axis_en} onInput=${(e) => setAx({ ...ax, axis_en: e.currentTarget.value })} placeholder="axis A ⇄ B" aria-label=${t("map.edit.axis_en")} /></div>
        <div class="kbm-row"><input value=${ax.trait_ja} onInput=${(e) => setAx({ ...ax, trait_ja: e.currentTarget.value })} placeholder=${t("map.edit.ph_trait")} aria-label=${t("map.edit.trait")} />
        <input value=${ax.trait_en} onInput=${(e) => setAx({ ...ax, trait_en: e.currentTarget.value })} placeholder="shared trait" aria-label=${t("map.edit.trait_en")} /></div>`}
      <div class="kbm-row"><button type="button" class="kbm-btn small" disabled=${busy} onClick=${saveGroup}>${t("map.edit.save")}</button></div>
    </details>
    ${pl.parent && html`<details open><summary>${t("map.edit.position")}</summary>
      <div class="kbm-row"><button type="button" class="kbm-btn small" disabled=${busy || pl.ord === 0} onClick=${() => shift(-1)}>${t("map.edit.earlier")}</button>
        <button type="button" class="kbm-btn small" disabled=${busy || pl.ord === sibs.length - 1} onClick=${() => shift(1)}>${t("map.edit.later")}</button>
        <span class="kbm-note">${t("map.edit.drag_note")}</span></div>
    </details>`}
    <details open=${links.length > 0 || !!link}><summary>${t("map.edit.links", { n: links.length })}</summary>
      ${links.map((l) => html`<div class="kbm-row" key=${l.from + l.to}><span class="kbm-link-txt">${lab(l.from)} → ${lab(l.to)}${t("map.sep")}${l.ja}</span>
        <button type="button" class="kbm-btn small" onClick=${() => act(async () => { await removeLink(mapID, l.from, l.to); return null; })} aria-label=${t("map.edit.unlink")}>×</button></div>`)}
      ${!link && html`<div class="kbm-row"><button type="button" class="kbm-btn small" title=${t("map.edit.link_title")} onClick=${() => p.setLinking({ from: sel })}>${t("map.edit.link")}</button></div>`}
      ${link && !link.to && html`<div class="kbm-note">${t("map.edit.link_pick")}</div>`}
      ${link && link.to && html`<div class="kbm-row"><span class="kbm-link-txt">${lab(link.from)} → ${lab(link.to)}</span></div>
        <div class="kbm-row"><input value=${phrase.ja} onInput=${(e) => setPhrase({ ...phrase, ja: e.currentTarget.value })} placeholder=${t("map.edit.ph_phrase")} aria-label=${t("map.edit.phrase")} />
        <input value=${phrase.en} onInput=${(e) => setPhrase({ ...phrase, en: e.currentTarget.value })} placeholder="phrase" aria-label=${t("map.edit.phrase_en")} />
        <button type="button" class="kbm-btn small" onClick=${() => act(async () => { await addLink(mapID, { from: link.from, to: link.to, ja: phrase.ja, en: phrase.en }); p.setLinking(null); setPhrase({ ja: "", en: "" }); return null; })}>${t("map.edit.create")}</button>
        <button type="button" class="kbm-btn small secondary" onClick=${() => p.setLinking(null)}>${t("map.edit.cancel")}</button></div>`}
    </details>
    ${pl.parent && html`<details><summary>${t("map.edit.remove_head")}</summary>
      <div class="kbm-row">${kids.length > 0 && html`<label class="kbm-inline"><input type="checkbox" checked=${sub} onChange=${(e) => setSub(e.currentTarget.checked)} /> ${t("map.edit.with_children", { n: kids.length })}</label>`}
        <button type="button" class="kbm-btn small danger" disabled=${busy || (kids.length > 0 && !sub)} onClick=${del}>${t("map.edit.remove")}</button></div>
    </details>`}
  </div>`;
}

/** Map-level controls while editing: state, kind, freeze, re-layout, edition, recolour. */
export function MapAdmin(/** @type {any} */ p) {
  const m = p.tree.map;
  const frozen = m.state === "frozen";
  const kind = p.tree.kind || "subject";
  const act = async (/** @type {string} */ q, /** @type {() => Promise<any>} */ f) => {
    if (q && !confirm(q)) return;
    try { await run(f); await p.onChanged(null); } catch (e) { /* toasted */ }
  };
  return html`<div class="kbm-admin">
    <span class=${"kbm-state " + m.state}>${frozen ? t("map.admin.frozen", { n: m.edition }) : t("map.admin.draft")}</span>
    <span class="kbm-note">${frozen ? t("map.admin.frozen_note") : t("map.admin.draft_note")}</span>
    ${frozen
      ? html`<button type="button" class="kbm-btn small" onClick=${() => act(t("map.admin.unfreeze_confirm"), () => unfreezeMap(m.id))}>${t("map.admin.unfreeze")}</button>
        <button type="button" class="kbm-btn small" onClick=${p.onEdition}>${t("map.admin.new_edition")}</button>`
      : html`<button type="button" class="kbm-btn small" onClick=${() => act(t("map.admin.freeze_confirm"), () => freezeMap(m.id))}>${t("map.admin.freeze")}</button>
        <button type="button" class="kbm-btn small" onClick=${() => act("", () => relayout(m.id))}>${t("map.admin.relayout")}</button>`}
    <label class="kbm-inline">${t("map.admin.kind")} <select value=${kind} aria-label=${t("map.admin.kind_label")}
      onChange=${(e) => { const v = e.currentTarget.value; act(v === "project" ? t("map.admin.to_project_confirm") : t("map.admin.to_subject_confirm"), () => patchMap(m.id, { kind: v })); }}>
      <option value="subject">${t("map.admin.kind_subject")}</option><option value="project">${t("map.admin.kind_project")}</option></select></label>
    <button type="button" class="kbm-btn small secondary" onClick=${() => act(t("map.admin.recolour_confirm"), () => recolour(m.id))}>${t("map.admin.recolour")}</button>
    <${MapFolder} id=${m.id} />
  </div>`;
}

/** The folder the map shows in, in the tree (DESIGN §41.3): set here, else its pages' folder. */
function MapFolder({ id }) {
  const [pl, setPl] = useState(/** @type {any} */ (null));
  const [v, setV] = useState("");
  useEffect(() => { listMaps().then((r) => { const m = (r.maps || []).find((/** @type {any} */ x) => x.id === id) || {}; setPl(m); setV(m.folder_set || ""); }, () => {}); }, [id]);
  if (!pl) return null;
  const save = async () => { try { const r = await setMapFolder(id, v.trim()); setPl({ ...pl, ...r }); } catch (e) { toast(/** @type {any} */ (e).message); } };
  return html`<label class="kbm-inline">${t("map.folder")} <input class="kbm-folder" value=${v} placeholder=${t("map.folder_auto", { name: pl.folder && !pl.folder_set ? pl.folder : t("map.folder_none") })}
    onInput=${(/** @type {any} */ e) => setV(e.currentTarget.value)} onBlur=${save} onKeyDown=${(/** @type {KeyboardEvent} */ e) => { if (e.key === "Enter") save(); }} /></label>`;
}

/* ------------------------------------------------------------ editions */

export function EditionDialog(/** @type {any} */ p) {
  const [kind, setKind] = useState("conservative");
  const [arr, setArr] = useState(p.tree.map.arrangement);
  const [busy, setBusy] = useState(false);
  const other = arr !== p.tree.map.arrangement;
  const go = async () => {
    setBusy(true);
    try { p.onProposed(await run(() => proposeEdition(p.tree.map.id, { arrangement: arr, kind: other ? "conservative" : kind }))); } catch (e) { setBusy(false); }
  };
  return html`<div class="kbm-dialog" role="dialog" aria-label=${t("map.edition.new")}><div class="kbm-dialog-box">
    <h2>${t("map.edition.new")}</h2>
    <p class="kbm-note">${t("map.edition.dialog_note")}</p>
    <label class="kbm-inline">${t("map.edition.arrangement")} <select value=${arr} onChange=${(e) => setArr(e.currentTarget.value)}>
      ${["hybrid", "blocks"].map((x) => html`<option key=${x} value=${x}>${t("map.edition.arr_option", { name: arrName(x), id: x })}</option>`)}</select></label>
    ${other
      ? html`<p class="kbm-warnbox">${t("map.edition.rearrange_warn")}</p>`
      : html`<label class="kbm-radio" title=${t("map.edition.conservative_title")}><input type="radio" name="kind" checked=${kind === "conservative"} onChange=${() => setKind("conservative")} /> ${t("map.edition.conservative")}</label>
        <label class="kbm-radio" title=${t("map.edition.grow_title")}><input type="radio" name="kind" checked=${kind === "grow-only"} onChange=${() => setKind("grow-only")} /> ${t("map.edition.grow")}</label>`}
    <div class="kbm-row end"><button type="button" class="kbm-btn secondary" onClick=${p.onClose}>${t("map.edit.close_dialog")}</button>
      <button type="button" class="kbm-btn" disabled=${busy} onClick=${go}>${t("map.edition.compare")}</button></div>
  </div></div>`;
}

/* ----------------------------------------------------------- proposals */

/** Pending model proposals: preview (drawn by the view), approve or reject through §31. */
export function ProposalBanner(/** @type {any} */ p) {
  const a = p.proposals[0];
  const pv = p.preview;
  const decide = async (/** @type {"approve"|"reject"} */ d) => {
    try { await run(() => decideProposal(a.approval_id, d)); toast(d === "approve" ? t("map.proposal.approved") : t("map.proposal.rejected"), "info"); p.onDecided(d); } catch (e) { /* toasted */ }
  };
  const m = pv && pv.result && pv.result.metrics;
  const hidden = (a.hidden || []).reduce((n, /** @type {number} */ x) => n + (x || 0), 0);
  return html`<div class="kbm-banner proposal">
    <span><b>${p.proposals.length > 1 ? t("map.proposal.head_n", { n: p.proposals.length }) : t("map.proposal.head")}</b>${t("map.sep")}${a.title}${a.session_title ? t("map.paren", { x: a.session_title }) : ""}${a.reason ? t("map.space") + a.reason : ""}</span>
    <button type="button" class="kbm-btn small" aria-pressed=${pv ? "true" : "false"} onClick=${() => p.onPreview(pv ? null : a)}>${t("map.proposal.preview")}</button>
    ${hidden > 0 && html`<span class="bad">${t("map.proposal.hidden", { n: hidden })}</span>`}
    ${pv && pv.error && html`<span class="bad">${t("map.proposal.preview_failed", { err: pv.error })}</span>`}
    ${m && html`<span class="kbm-metrics">${t("map.proposal.added", { n: pv.added })}${t("map.dot")}${t("map.metrics.moving")} <b class=${m.moved ? "bad" : ""}>${m.moved}</b> / ${m.common}${t("map.metrics.max_rows", { n: m.max_rows })}${t("map.dot")}${t("map.metrics.order")} <b class=${m.order_violations ? "bad" : ""}>${m.order_violations}</b>${pv.result.overflow && pv.result.overflow.length ? html`${t("map.dot")}<b class="bad">${t("map.proposal.overflow", { list: fmtList(pv.result.overflow.map(p.label)) })}</b>` : ""}${p.draft ? t("map.proposal.draft") : ""}</span>`}
    <button type="button" class="kbm-btn small" onClick=${() => decide("approve")}>${t("map.proposal.approve")}</button>
    <button type="button" class="kbm-btn small danger" onClick=${() => decide("reject")}>${t("map.proposal.reject")}</button>
    <a href="/approvals">${t("map.proposal.open_card")}</a>
  </div>`;
}

/* --------------------------------------------------------- create map */

/**
 * Parses an indented outline: one node per line, nesting by indentation, bullets ignored.
 * A line is `日本語 / English {id} [kind]`; kind is 択一, 手順, 構成要素, 並列, or
 * `対立: A ⇄ B` (also the English group names).
 */
export function parseOutline(/** @type {string} */ text) {
  const errors = [];
  /** @type {any[]} */
  const nodes = [];
  const stack = /** @type {{indent: number, node: any}[]} */ ([]);
  const kinds = { "択一": "alternatives", "手順": "sequence", "順序": "sequence", "対立": "tradeoff", "トレードオフ": "tradeoff", "構成要素": "parts", "構成": "parts", "並列": "plain" };
  text.split(/\r?\n/).forEach((raw, ln) => {
    if (!raw.trim()) return;
    const m = /^([ \t　]*)(?:[-*・•]\s+)?(.*)$/.exec(raw) || ["", "", raw];
    const indent = m[1].replace(/\t/g, "    ").replace(/　/g, "  ").length;
    let s = m[2].trim();
    let group = "plain", axis = "";
    const k = /\[([^\]]+)\]\s*$/.exec(s);
    if (k) {
      s = s.slice(0, k.index).trim();
      const [name, ...rest] = k[1].split(/[:：]/);
      const nm = name.trim();
      group = /** @type {any} */ (kinds)[nm] || (GROUPS.includes(/** @type {any} */ (nm)) ? nm : "");
      if (!group) { errors.push(t("map.outline.unknown_kind", { line: ln + 1, kind: nm })); group = "plain"; }
      axis = rest.join(":").trim();
    }
    let id = "";
    const idm = /\{([^}]+)\}\s*$/.exec(s);
    if (idm) { id = idm[1].trim(); s = s.slice(0, idm.index).trim(); if (!ID_RE.test(id)) errors.push(t("map.outline.bad_id", { line: ln + 1, id })); }
    const [ja, en] = s.split(/\s+\/\s+/);
    while (stack.length && stack[stack.length - 1].indent >= indent) stack.pop();
    const parent = stack.length ? stack[stack.length - 1].node : null;
    if (!parent && nodes.length) errors.push(t("map.outline.one_root", { line: ln + 1 }));
    const node = { ja: (ja || "").trim(), en: (en || "").trim(), id, group, axis_ja: group === "tradeoff" ? axis : "", parent: parent ? parent : null,
      depth: parent ? parent.depth + 1 : 0, children: /** @type {any[]} */ ([]), line: ln + 1 };
    if (parent) parent.children.push(node);
    if (node.depth > 4) errors.push(t("map.outline.too_deep", { line: ln + 1 }));
    if (group === "tradeoff" && !axis) errors.push(t("map.outline.need_axis", { line: ln + 1 }));
    nodes.push(node);
    stack.push({ indent, node });
  });
  for (const n of nodes) if (n.group === "tradeoff" && n.children.length > 2) errors.push(t("map.outline.tradeoff_two", { line: n.line }));
  return { nodes, errors };
}

/** The outline as the OutlineNode tree POST /api/kb/maps takes. */
function toOutline(/** @type {any} */ n) {
  /** @type {any} */
  const o = { id: n.use, ja: n.ja, en: n.en };
  if (n.group !== "plain") o.group = n.group;
  if (n.axis_ja) o.axis_ja = n.axis_ja;
  if (n.children.length) o.children = n.children.map(toOutline);
  return o;
}

export function CreateMapDialog(/** @type {any} */ p) {
  const [text, setText] = useState("");
  const [mid, setMid] = useState("");
  const [tj, setTj] = useState(""), [te, setTe] = useState("");
  const [arr, setArr] = useState("hybrid");
  const [kind, setKind] = useState("subject");
  const [busy, setBusy] = useState("");
  const parsed = parseOutline(text);
  const prefix = mid || "map";
  // ids for the preview: written ones, existing items with the same labels, else from English
  const taken = { ...p.items };
  for (const n of parsed.nodes) {
    if (n.id) { n.use = n.id; n.existing = !!p.items[n.id]; taken[n.id] = 1; continue; }
    // reuse an existing item only when both labels match; a bare Japanese word is too ambiguous
    const same = n.en ? Object.values(p.items).find((/** @type {any} */ x) => x.ja === n.ja && (x.en || "").toLowerCase() === n.en.toLowerCase()) : null;
    if (same) { n.use = same.id; n.existing = true; continue; }
    n.use = slug(n.en, prefix, taken);
    taken[n.use] = 1;
  }
  const root = parsed.nodes[0];
  const ok = root && ID_RE.test(mid) && tj.trim() && !parsed.errors.length;
  const create = async () => {
    setBusy(t("map.create.busy"));
    try {
      await createMap({ id: mid, title_ja: tj.trim(), title_en: te.trim(), arrangement: arr, kind, outline: toOutline(root) });
      p.onCreated(mid);
    } catch (e) {
      toast(refusalText(e));
      setBusy("");
    }
  };
  const row = (/** @type {any} */ n) => html`<li key=${n.line}><span class="kbm-pv-label">${n.ja}${n.en ? " / " + n.en : ""}</span>
    <code>${n.use}</code>${n.existing ? html`<span class="kbm-tag">${t("map.create.existing")}</span>` : null}
    ${n.group !== "plain" ? html`<span class="kbm-tag">${groupName(n.group)}${n.axis_ja ? t("map.sep") + n.axis_ja : ""}</span>` : null}
    ${n.children.length ? html`<ul>${n.children.map(row)}</ul>` : null}</li>`;
  return html`<div class="kbm-dialog" role="dialog" aria-label=${t("map.create.title")}><div class="kbm-dialog-box wide">
    <h2>${t("map.create.title")}</h2>
    <div class="kbm-row"><input value=${mid} onInput=${(e) => setMid(e.currentTarget.value.trim())} placeholder=${t("map.create.ph_id")} aria-label=${t("map.create.id")} />
      <input value=${tj} onInput=${(e) => setTj(e.currentTarget.value)} placeholder=${t("map.create.ph_title")} aria-label=${t("map.create.ph_title")} />
      <input value=${te} onInput=${(e) => setTe(e.currentTarget.value)} placeholder="English title" aria-label=${t("map.create.title_en")} />
      <select value=${arr} onChange=${(e) => setArr(e.currentTarget.value)} aria-label=${t("map.edition.arrangement")}><option value="hybrid">${arrName("hybrid")}</option><option value="blocks">${arrName("blocks")}</option></select>
      <select value=${kind} onChange=${(e) => setKind(e.currentTarget.value)} aria-label=${t("map.admin.kind")}><option value="subject">${t("map.create.subject")}</option><option value="project">${t("map.create.project")}</option></select></div>
    <div class="kbm-create">
      <textarea value=${text} onInput=${(e) => setText(e.currentTarget.value)} rows="16" spellcheck="false" aria-label=${t("map.create.outline")}
        placeholder=${t("map.create.outline_ph")}></textarea>
      <div class="kbm-preview">${root ? html`<ul class="kbm-tree">${row(root)}</ul>` : html`<p class="kbm-note">${t("map.create.preview_here")}</p>`}
        ${parsed.errors.map((e) => html`<p class="kbm-err" key=${e}>${e}</p>`)}
        ${root && html`<p class="kbm-note">${t("map.create.summary", { n: parsed.nodes.length, fresh: parsed.nodes.filter((n) => !n.existing).length })}</p>`}</div>
    </div>
    <div class="kbm-row end">${busy && html`<span class="kbm-note">${busy}</span>`}
      <button type="button" class="kbm-btn secondary" onClick=${p.onClose}>${t("map.edit.close_dialog")}</button>
      <button type="button" class="kbm-btn" disabled=${!ok || !!busy} onClick=${create}>${t("map.edit.create")}</button></div>
  </div></div>`;
}

/** An empty map: place its root (a new item, or an existing id). */
export function EmptyMap(/** @type {any} */ p) {
  const [ja, setJa] = useState(p.title || ""), [en, setEn] = useState(""), [busy, setBusy] = useState(false);
  const place = async () => {
    const id = slug(en, p.mapID, p.known || {});
    setBusy(true);
    try {
      if (!ID_RE.test(id)) throw new Error(t("map.empty.err_id"));
      await insertPlacement(p.mapID, { item_id: id, parent: "", new: { ja: ja.trim(), en: en.trim() } });
      p.onChanged(null);
    } catch (e) { toast(refusalText(e)); setBusy(false); }
  };
  return html`<div class="kbm-empty"><p>${t("map.empty.note")}</p>
    <div class="kbm-row"><input value=${ja} onInput=${(e) => setJa(e.currentTarget.value)} placeholder=${t("map.edit.ph_ja")} aria-label=${t("map.empty.root_ja")} />
      <input value=${en} onInput=${(e) => setEn(e.currentTarget.value)} placeholder=${t("map.edit.ph_en")} aria-label=${t("map.empty.root_en")} />
      <button type="button" class="kbm-btn small" disabled=${busy || !ja.trim()} onClick=${place}>${t("map.empty.place")}</button></div></div>`;
}

/* ----------------------------------------------------- split a region */

/**
 * A new draft map from a node and everything under it: the same items, groups, axes and
 * the cross-links inside it. The original map is left as it is. Answers the new map id.
 */
export async function splitRegion(/** @type {any} */ tree, /** @type {string} */ root, /** @type {string} */ title) {
  const kids = new Map();
  for (const p of tree.placements) {
    if (!kids.has(p.parent)) kids.set(p.parent, []);
    kids.get(p.parent).push(p);
  }
  const rootP = tree.placements.find((/** @type {any} */ p) => p.item_id === root);
  const fields = (/** @type {any} */ p) => ({ group: p.group || "plain", expect: p.expect || 0,
    ...(p.axis_ja ? { axis_ja: p.axis_ja } : {}), ...(p.axis_en ? { axis_en: p.axis_en } : {}),
    ...(p.trait_ja ? { trait_ja: p.trait_ja } : {}), ...(p.trait_en ? { trait_en: p.trait_en } : {}) });
  // nodes first, then their groups (a trade-off needs its two sides in place)
  const ops = [], groups = [{ op: "group", item: root, ...fields(rootP || {}) }];
  const inside = new Set([root]);
  for (let q = [root]; q.length;) {
    const id = /** @type {string} */ (q.shift());
    for (const c of (kids.get(id) || []).sort((/** @type {any} */ a, /** @type {any} */ b) => a.ord - b.ord)) {
      ops.push({ op: "insert", item: c.item_id, parent: id });
      if ((c.group && c.group !== "plain") || c.expect || c.axis_ja || c.axis_en) groups.push({ op: "group", item: c.item_id, ...fields(c) });
      inside.add(c.item_id);
      q.push(c.item_id);
    }
  }
  ops.push(...groups);
  for (const l of tree.links || []) if (inside.has(l.from) && inside.has(l.to)) ops.push({ op: "link", item: l.from, to: l.to, ja: l.ja || "", en: l.en || "" });
  const taken = new Set();
  let id = (tree.map.id + "-" + root).slice(0, 60);
  try { for (const m of (await listMaps()).maps || []) taken.add(m.id); } catch (e) { /* the create answers 409 */ }
  for (let n = 2; taken.has(id); n++) id = (tree.map.id + "-" + root).slice(0, 56) + "-" + n;
  await createMap({ id, title_ja: title, arrangement: tree.map.arrangement, kind: tree.kind || "subject", root });
  for (let i = 0; i < ops.length; i += 200) await applyStructure(id, ops.slice(i, i + 200), t("map.split.reason", { title: tree.map.title_ja || tree.map.id }));
  return id;
}
