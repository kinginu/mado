// Structure editing by the person, desktop only (DESIGN §33.15, §33.17): the edit panel in
// the side view, drag to move with a drop preview, freeze, editions, map creation from a
// pasted outline, and the banner of pending model proposals. The client sends only the
// structural intent; the server decides every position and answers what moved.
import { html, useRef, useState } from "../lib.js";
import { toast } from "../components/toast.js";
import { patchItem } from "./api.js";
import {
  addLink, applyStructure, createMap, listMaps, decideProposal, freezeMap, insertPlacement, patchMap, patchPlacement, proposeEdition, recolour,
  relayout, removeLink, removePlacement, reorderChildren, unfreezeMap,
} from "./maps_api.js";

export const GROUP_JA = { plain: "並列", alternatives: "択一", sequence: "手順", tradeoff: "トレードオフ", parts: "構成要素" };
const GROUPS = /** @type {const} */ (["plain", "alternatives", "sequence", "tradeoff", "parts"]);
const ID_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;
export const ARR_JA = { hybrid: "ハブと領域", blocks: "新聞型" };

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

/** The maps routes' common refusals in Japanese (the hub answers in English for logs and tools). */
const REFUSALS = /** @type {[RegExp, string][]} */ ([
  [/has children on map .*remove the subtree/, "子があるので外せない（子を先に移すか，子ごと外す）"],
  [/cannot move \S+ under its own subtree/, "自分の下へは移せない"],
  [/the root of a map cannot move/, "地図の中心は動かせない"],
  [/is already on map/, "その項目はもうこの地図にある"],
  [/^(item|map) \S+ already exists/, "その id はもう使われている"],
  [/is not on map|^no item /, "その項目はこの地図にない"],
  [/^no map /, "その地図はない"],
  [/^no link /, "そのつながりはない"],
  [/a cross-link needs two different items/, "つながりには別々の二つの項目が要る"],
  [/a trade-off has exactly two sides|already has its two sides/, "対立は二つの側だけ"],
  [/axis and shared trait are for tradeoff groups only/, "軸と共通の性質は対立だけに付く"],
  [/a parent is required|already has the root/, "親を選ぶ"],
  [/a label \(ja or en\) is required|a title is required/, "名前が要る"],
  [/is a draft: .*freeze it first/, "下書きの地図は変更のたびに配置し直される：先に確定する"],
  [/is already frozen/, "地図はもう確定している"],
  [/is not frozen/, "地図は確定していない"],
  [/the order must name each child/, "並べ替えはすべての子を一度ずつ"],
  [/no free cells|has no lanes/, "領域に空きがない：地図を配置し直す"],
  [/at most 200 changes at once/, "一度に 200 件まで"],
  [/a page describes /, "ページがこの項目を説明しているので統合できない"],
  [/both items are on the same map/, "二つの項目が同じ地図にある：先にどちらかを外す"],
  [/the hub is unreachable/, "ハブに届かない"],
]);
/** A refusal for people: Japanese when known, else the hub's own text. */
export function refusalText(/** @type {any} */ e) {
  const m = (e && e.message) || String(e);
  const hit = REFUSALS.find(([re]) => re.test(m));
  return hit ? hit[1] : m;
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
    <text class="kbm-dragtext" x=${pv.x + 16} y=${pv.y - 12}>${pv.label}${pv.drop ? " → 「" + pv.drop.n.main + "」" + (pv.drop.zone === "into" ? "の子に" : pv.drop.zone === "before" ? "の前に" : "の後に") : ""}</text>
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
      if (onMap.has(item)) throw new Error("この地図にもうあります");
      const spec = { parent: sel, at: -1, group: cgrp };
      let r;
      if (given && p.known[item]) r = await insertPlacement(mapID, { ...spec, item_id: item });
      else {
        if (!cj.trim()) throw new Error("ラベルを入れてください");
        if (!ID_RE.test(item)) throw new Error("id は英小文字・数字・- で");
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
    if (!confirm("「" + lab(sel) + "」を地図から外しますか？" + (kids.length ? (sub ? "（子もまとめて）" : "") : ""))) return;
    act(async () => { await removePlacement(mapID, sel, sub); return null; });
  };
  const link = p.linking;
  return html`<div class="kbm-edit">
    ${err && html`<p class="kbm-err" role="alert">変更できません：${err}</p>`}
    <details open><summary>名前</summary>
      <div class="kbm-row"><input value=${ja} onInput=${(e) => setJa(e.currentTarget.value)} placeholder="日本語" aria-label="日本語のラベル" />
        <input value=${en} onInput=${(e) => setEn(e.currentTarget.value)} placeholder="English" aria-label="英語のラベル" />
        <button type="button" class="kbm-btn small" disabled=${busy} onClick=${rename}>保存</button></div>
      <div class="kbm-note">id: ${sel}（変わりません）</div>
    </details>
    <details open><summary>子を追加</summary>
      <div class="kbm-row"><input value=${cj} onInput=${(e) => setCj(e.currentTarget.value)} placeholder="日本語" disabled=${!!existing} aria-label="新しい子の日本語" />
        <input value=${ce} onInput=${(e) => setCe(e.currentTarget.value)} placeholder="English" disabled=${!!existing} aria-label="新しい子の英語" /></div>
      <div class="kbm-row"><input list="kbm-items" value=${cid} onInput=${(e) => setCid(e.currentTarget.value)} placeholder="既存の項目 id（検索）" aria-label="既存の項目" />
        <select value=${cgrp} onChange=${(e) => setCgrp(e.currentTarget.value)} aria-label="新しい子のまとまり">
          ${GROUPS.map((x) => html`<option key=${x} value=${x}>${GROUP_JA[x]}</option>`)}</select>
        <button type="button" class="kbm-btn small" disabled=${busy} onClick=${addChild}>追加</button></div>
      ${existing && html`<div class="kbm-note">既存：${existing.ja} / ${existing.en}${onMap.has(cid) ? "（この地図にあります）" : ""}</div>`}
      <datalist id="kbm-items">${Object.values(p.known).filter((x) => !onMap.has(x.id)).slice(0, 400).map((x) => html`<option key=${x.id} value=${x.id}>${x.ja} / ${x.en}</option>`)}</datalist>
    </details>
    <details open=${kids.length > 0}><summary>子のまとまり（${GROUP_JA[/** @type {"plain"} */ (pl.group)] || pl.group}）</summary>
      <div class="kbm-row"><select value=${grp} onChange=${(e) => setGrp(e.currentTarget.value)} aria-label="まとまりの種類">
        ${GROUPS.map((x) => html`<option key=${x} value=${x}>${GROUP_JA[x]}</option>`)}</select>
        <label class="kbm-inline">予定の子孫数 <input type="number" min="0" max="999" class="num" value=${expect} onInput=${(e) => setExpect(e.currentTarget.value)} /></label></div>
      ${grp === "tradeoff" && html`<div class="kbm-note">トレードオフの子は 2 つまで（両端を 1 行に並べます）</div>
        <div class="kbm-row"><input value=${ax.axis_ja} onInput=${(e) => setAx({ ...ax, axis_ja: e.currentTarget.value })} placeholder="軸 A ⇄ B" aria-label="軸" />
        <input value=${ax.axis_en} onInput=${(e) => setAx({ ...ax, axis_en: e.currentTarget.value })} placeholder="axis A ⇄ B" aria-label="軸（英語）" /></div>
        <div class="kbm-row"><input value=${ax.trait_ja} onInput=${(e) => setAx({ ...ax, trait_ja: e.currentTarget.value })} placeholder="共通の性質（任意）" aria-label="共通の性質" />
        <input value=${ax.trait_en} onInput=${(e) => setAx({ ...ax, trait_en: e.currentTarget.value })} placeholder="shared trait" aria-label="共通の性質（英語）" /></div>`}
      <div class="kbm-row"><button type="button" class="kbm-btn small" disabled=${busy} onClick=${saveGroup}>保存</button></div>
    </details>
    ${pl.parent && html`<details open><summary>位置</summary>
      <div class="kbm-row"><button type="button" class="kbm-btn small" disabled=${busy || pl.ord === 0} onClick=${() => shift(-1)}>↑ 前へ</button>
        <button type="button" class="kbm-btn small" disabled=${busy || pl.ord === sibs.length - 1} onClick=${() => shift(1)}>↓ 後へ</button>
        <span class="kbm-note">別の親へは地図上でドラッグ（項目の上：子に，上端・下端：前後に）</span></div>
    </details>`}
    <details open=${links.length > 0 || !!link}><summary>相互リンク（${links.length}）</summary>
      ${links.map((l) => html`<div class="kbm-row" key=${l.from + l.to}><span class="kbm-link-txt">${lab(l.from)} → ${lab(l.to)}：${l.ja}</span>
        <button type="button" class="kbm-btn small" onClick=${() => act(async () => { await removeLink(mapID, l.from, l.to); return null; })} aria-label="リンクを外す">×</button></div>`)}
      ${!link && html`<div class="kbm-row"><button type="button" class="kbm-btn small" onClick=${() => p.setLinking({ from: sel })}>リンクを張る…</button></div>`}
      ${link && !link.to && html`<div class="kbm-note">地図でリンク先をクリック</div>`}
      ${link && link.to && html`<div class="kbm-row"><span class="kbm-link-txt">${lab(link.from)} → ${lab(link.to)}</span></div>
        <div class="kbm-row"><input value=${phrase.ja} onInput=${(e) => setPhrase({ ...phrase, ja: e.currentTarget.value })} placeholder="語句" aria-label="リンクの語句" />
        <input value=${phrase.en} onInput=${(e) => setPhrase({ ...phrase, en: e.currentTarget.value })} placeholder="phrase" aria-label="リンクの語句（英語）" />
        <button type="button" class="kbm-btn small" onClick=${() => act(async () => { await addLink(mapID, { from: link.from, to: link.to, ja: phrase.ja, en: phrase.en }); p.setLinking(null); setPhrase({ ja: "", en: "" }); return null; })}>作成</button>
        <button type="button" class="kbm-btn small secondary" onClick=${() => p.setLinking(null)}>中止</button></div>`}
    </details>
    ${pl.parent && html`<details><summary>外す</summary>
      <div class="kbm-row">${kids.length > 0 && html`<label class="kbm-inline"><input type="checkbox" checked=${sub} onChange=${(e) => setSub(e.currentTarget.checked)} /> 子 ${kids.length} 件もまとめて</label>`}
        <button type="button" class="kbm-btn small danger" disabled=${busy || (kids.length > 0 && !sub)} onClick=${del}>地図から外す</button></div>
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
    <span class=${"kbm-state " + m.state}>${frozen ? "固定（版 " + m.edition + "）" : "下書き"}</span>
    <span class="kbm-note">${frozen ? "編集で動くのは影響するブロックの中だけ．動いた項目を表示します．" : "下書きでは編集のたびに配置し直します．"}</span>
    ${frozen
      ? html`<button type="button" class="kbm-btn small" onClick=${() => act("固定を解除しますか？以後は編集のたびに全体を配置し直すので，覚えた位置が変わります．", () => unfreezeMap(m.id))}>固定を解除</button>
        <button type="button" class="kbm-btn small" onClick=${p.onEdition}>新しい版…</button>`
      : html`<button type="button" class="kbm-btn small" onClick=${() => act("この配置で固定しますか？以後は位置が保たれます．", () => freezeMap(m.id))}>固定する</button>
        <button type="button" class="kbm-btn small" onClick=${() => act("", () => relayout(m.id))}>配置し直す</button>`}
    <label class="kbm-inline">種類 <select value=${kind} aria-label="地図の種類"
      onChange=${(e) => { const v = e.currentTarget.value; act(v === "project" ? "プロジェクトの地図にしますか？色は理解ではなく各項目の検証・進みを表します．" : "主題の地図に戻しますか？色は理解を表します（状態は残ります）．", () => patchMap(m.id, { kind: v })); }}>
      <option value="subject">主題（理解）</option><option value="project">プロジェクト（検証・進み）</option></select></label>
    <button type="button" class="kbm-btn small secondary" onClick=${() => act("領域の色を割り当て直しますか？覚えた色が変わります．", () => recolour(m.id))}>色を塗り直す</button>
  </div>`;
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
  return html`<div class="kbm-dialog" role="dialog" aria-label="新しい版"><div class="kbm-dialog-box">
    <h2>新しい版</h2>
    <p class="kbm-note">新しい版は今の配置の横に並べて比べ，採用するまで今の配置は変わりません．</p>
    <label class="kbm-inline">配置 <select value=${arr} onChange=${(e) => setArr(e.currentTarget.value)}>
      <option value="hybrid">${ARR_JA.hybrid}（hybrid）</option><option value="blocks">${ARR_JA.blocks}（blocks）</option></select></label>
    ${other
      ? html`<p class="kbm-warnbox">配置を変えると地図を一から並べ直します．ほとんどすべての項目の位置が変わり，覚えた場所は役に立たなくなります．比べる画面で動く数を確かめてから決めてください．</p>`
      : html`<label class="kbm-radio"><input type="radio" name="kind" checked=${kind === "conservative"} onChange=${() => setKind("conservative")} /> 控えめに整理（領域の大きさを数に合わせ直す．各トピックは自分の列に残る）</label>
        <label class="kbm-radio"><input type="radio" name="kind" checked=${kind === "grow-only"} onChange=${() => setKind("grow-only")} /> 広げるだけ（項目は動かさず，あふれた領域の外側の列を伸ばす）</label>`}
    <div class="kbm-row end"><button type="button" class="kbm-btn secondary" onClick=${p.onClose}>やめる</button>
      <button type="button" class="kbm-btn" disabled=${busy} onClick=${go}>比べる</button></div>
  </div></div>`;
}

/* ----------------------------------------------------------- proposals */

/** Pending model proposals: preview (drawn by the view), approve or reject through §31. */
export function ProposalBanner(/** @type {any} */ p) {
  const a = p.proposals[0];
  const pv = p.preview;
  const decide = async (/** @type {"approve"|"reject"} */ d) => {
    try { await run(() => decideProposal(a.approval_id, d)); toast(d === "approve" ? "提案を承認しました" : "提案を却下しました", "info"); p.onDecided(d); } catch (e) { /* toasted */ }
  };
  const m = pv && pv.result && pv.result.metrics;
  const hidden = (a.hidden || []).reduce((n, /** @type {number} */ x) => n + (x || 0), 0);
  return html`<div class="kbm-banner proposal">
    <span><b>AI の構造変更の提案${p.proposals.length > 1 ? "（" + p.proposals.length + " 件）" : ""}</b>：${a.title}${a.session_title ? "（" + a.session_title + "）" : ""}${a.reason ? "　" + a.reason : ""}</span>
    <button type="button" class="kbm-btn small" aria-pressed=${pv ? "true" : "false"} onClick=${() => p.onPreview(pv ? null : a)}>プレビュー</button>
    ${hidden > 0 && html`<span class="bad">他に ${hidden} 個の非表示の項目を含む（AI には見えない枝ごと外れる）</span>`}
    ${pv && pv.error && html`<span class="bad">プレビューできません：${pv.error}</span>`}
    ${m && html`<span class="kbm-metrics">追加 ${pv.added} ・動く項目 <b class=${m.moved ? "bad" : ""}>${m.moved}</b> / ${m.common}（最大 ${m.max_rows} 行）・順序の逆転 <b class=${m.order_violations ? "bad" : ""}>${m.order_violations}</b>${pv.result.overflow && pv.result.overflow.length ? html`・<b class="bad">あふれる領域 ${pv.result.overflow.map(p.label).join("，")}</b>` : ""}${p.draft ? "（下書き：全体を配置し直します）" : ""}</span>`}
    <button type="button" class="kbm-btn small" onClick=${() => decide("approve")}>承認</button>
    <button type="button" class="kbm-btn small danger" onClick=${() => decide("reject")}>却下</button>
    <a href="/approvals">カードを開く</a>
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
      if (!group) { errors.push((ln + 1) + " 行目：知らない種類「" + nm + "」"); group = "plain"; }
      axis = rest.join(":").trim();
    }
    let id = "";
    const idm = /\{([^}]+)\}\s*$/.exec(s);
    if (idm) { id = idm[1].trim(); s = s.slice(0, idm.index).trim(); if (!ID_RE.test(id)) errors.push((ln + 1) + " 行目：id「" + id + "」は使えません"); }
    const [ja, en] = s.split(/\s+\/\s+/);
    while (stack.length && stack[stack.length - 1].indent >= indent) stack.pop();
    const parent = stack.length ? stack[stack.length - 1].node : null;
    if (!parent && nodes.length) errors.push((ln + 1) + " 行目：根は 1 つだけです（字下げしてください）");
    const node = { ja: (ja || "").trim(), en: (en || "").trim(), id, group, axis_ja: group === "tradeoff" ? axis : "", parent: parent ? parent : null,
      depth: parent ? parent.depth + 1 : 0, children: /** @type {any[]} */ ([]), line: ln + 1 };
    if (parent) parent.children.push(node);
    if (node.depth > 4) errors.push((ln + 1) + " 行目：根から 4 段までです");
    if (group === "tradeoff" && !axis) errors.push((ln + 1) + " 行目：対立には軸（対立: A ⇄ B）が要ります");
    nodes.push(node);
    stack.push({ indent, node });
  });
  for (const n of nodes) if (n.group === "tradeoff" && n.children.length > 2) errors.push(n.line + " 行目：対立の子は 2 つまでです");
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
    setBusy("作成中…");
    try {
      await createMap({ id: mid, title_ja: tj.trim(), title_en: te.trim(), arrangement: arr, kind, outline: toOutline(root) });
      p.onCreated(mid);
    } catch (e) {
      toast(refusalText(e));
      setBusy("");
    }
  };
  const row = (/** @type {any} */ n) => html`<li key=${n.line}><span class="kbm-pv-label">${n.ja}${n.en ? " / " + n.en : ""}</span>
    <code>${n.use}</code>${n.existing ? html`<span class="kbm-tag">既存</span>` : null}
    ${n.group !== "plain" ? html`<span class="kbm-tag">${GROUP_JA[/** @type {"plain"} */ (n.group)]}${n.axis_ja ? "：" + n.axis_ja : ""}</span>` : null}
    ${n.children.length ? html`<ul>${n.children.map(row)}</ul>` : null}</li>`;
  return html`<div class="kbm-dialog" role="dialog" aria-label="新しい地図"><div class="kbm-dialog-box wide">
    <h2>新しい地図</h2>
    <div class="kbm-row"><input value=${mid} onInput=${(e) => setMid(e.currentTarget.value.trim())} placeholder="地図の id（英小文字）" aria-label="地図の id" />
      <input value=${tj} onInput=${(e) => setTj(e.currentTarget.value)} placeholder="題名" aria-label="題名" />
      <input value=${te} onInput=${(e) => setTe(e.currentTarget.value)} placeholder="English title" aria-label="英語の題名" />
      <select value=${arr} onChange=${(e) => setArr(e.currentTarget.value)} aria-label="配置"><option value="hybrid">${ARR_JA.hybrid}</option><option value="blocks">${ARR_JA.blocks}</option></select>
      <select value=${kind} onChange=${(e) => setKind(e.currentTarget.value)} aria-label="種類"><option value="subject">主題</option><option value="project">プロジェクト</option></select></div>
    <div class="kbm-create">
      <textarea value=${text} onInput=${(e) => setText(e.currentTarget.value)} rows="16" spellcheck="false" aria-label="アウトライン"
        placeholder=${"字下げしたアウトラインを貼り付け\n例：\nオペレーティングシステム / Operating systems\n  プロセス / Processes [手順]\n    生成 / Creation\n    終了 / Exit\n  スケジューリング / Scheduling [対立: 公平 ⇄ 応答性]\n    ラウンドロビン / Round robin {os-rr}\n    優先度 / Priority"}></textarea>
      <div class="kbm-preview">${root ? html`<ul class="kbm-tree">${row(root)}</ul>` : html`<p class="kbm-note">プレビューがここに出ます</p>`}
        ${parsed.errors.map((e) => html`<p class="kbm-err" key=${e}>${e}</p>`)}
        ${root && html`<p class="kbm-note">${parsed.nodes.length} 項目（新規 ${parsed.nodes.filter((n) => !n.existing).length}）．作成すると下書きとして配置されます．</p>`}</div>
    </div>
    <div class="kbm-row end">${busy && html`<span class="kbm-note">${busy}</span>`}
      <button type="button" class="kbm-btn secondary" onClick=${p.onClose}>やめる</button>
      <button type="button" class="kbm-btn" disabled=${!ok || !!busy} onClick=${create}>作成</button></div>
  </div></div>`;
}

/** An empty map: place its root (a new item, or an existing id). */
export function EmptyMap(/** @type {any} */ p) {
  const [ja, setJa] = useState(p.title || ""), [en, setEn] = useState(""), [busy, setBusy] = useState(false);
  const place = async () => {
    const id = slug(en, p.mapID, p.known || {});
    setBusy(true);
    try {
      if (!ID_RE.test(id)) throw new Error("id を作れません（英語のラベルを入れてください）");
      await insertPlacement(p.mapID, { item_id: id, parent: "", new: { ja: ja.trim(), en: en.trim() } });
      p.onChanged(null);
    } catch (e) { toast(refusalText(e)); setBusy(false); }
  };
  return html`<div class="kbm-empty"><p>この地図にはまだ項目がありません．まず根（地図全体の主題）を置きます．</p>
    <div class="kbm-row"><input value=${ja} onInput=${(e) => setJa(e.currentTarget.value)} placeholder="日本語" aria-label="根の日本語" />
      <input value=${en} onInput=${(e) => setEn(e.currentTarget.value)} placeholder="English" aria-label="根の英語" />
      <button type="button" class="kbm-btn small" disabled=${busy || !ja.trim()} onClick=${place}>根を置く</button></div></div>`;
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
  for (let i = 0; i < ops.length; i += 200) await applyStructure(id, ops.slice(i, i + 200), "「" + (tree.map.title_ja || tree.map.id) + "」の領域から");
  return id;
}
