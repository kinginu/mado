// The map's side view (DESIGN §33.15): a right-hand pane on desktops, a bottom sheet on
// phones (half height, draggable to full). It shows the linked page at the linked section
// through the renderPageSection seam; the map itself never holds page content. Subject
// maps set understanding here, project maps the node's status.
import { html, useEffect, useRef, useState } from "../lib.js";
import { STATUS_JA, hueClass } from "./colors.js";
import { renderPageSection } from "./page_section.js";
import { getStatus } from "./maps_api.js";

export const LEVEL_JA = { unknown: "知らない", vague: "曖昧", known: "知っている", unrated: "未評価" };

/** A status event's summary ("item: old -> new (note)") as 「進行中（note）」. */
function statusLine(/** @type {string} */ s) {
  const m = /->\s*(\w*)(?:\s+\((.*)\))?\s*$/.exec(s || "");
  if (!m) return s;
  const st = m[1] ? STATUS_JA[/** @type {"done"} */ (m[1])] || m[1] : "なし";
  return m[2] ? st + "（" + m[2] + "）" : st;
}

function shortDate(/** @type {number} */ ms) {
  if (!ms) return "";
  const d = new Date(ms);
  return (d.getMonth() + 1) + "/" + String(d.getDate()).padStart(2, "0");
}

/**
 * @param {{item: any, state: any, hue: number|null, lang: string, phone: boolean,
 *   others: {map: string, title: string, path: string, hue: number|null}[],
 *   understanding: {level: string, at: number}|null, onLevel: (l: string) => void, onClose: () => void,
 *   project?: boolean, step?: boolean, onStatus?: (s: string) => void,
 *   children?: any}} p
 */
export function SideView(p) {
  const body = useRef(/** @type {HTMLDivElement|null} */ (null));
  const [sheet, setSheet] = useState("half");
  const [dragH, setDragH] = useState(0);
  const [err, setErr] = useState("");
  const [title, setTitle] = useState("");
  const drag = useRef(/** @type {any} */ (null));
  const st = p.state || {};
  const page = st.has_page ? st.page_id : "";
  const section = st.has_page ? st.section_id || "" : "";

  useEffect(() => {
    setErr("");
    setTitle("");
    const el = body.current;
    if (!el) return;
    el.replaceChildren();
    if (!page) return;
    let gone = false;
    renderPageSection(el, page, section).then((r) => { if (!gone) setTitle(r.title); },
      (e) => { if (!gone) setErr(e.message || "ページを読み込めません"); });
    return () => { gone = true; };
  }, [page, section]);
  useEffect(() => { setSheet("half"); }, [p.item && p.item.id]);
  // a project node's status history: who set what, with the note and the session
  const [hist, setHist] = useState(/** @type {any[]} */ ([]));
  useEffect(() => {
    setHist([]);
    if (!p.project || !p.mapID || !p.item) return;
    let gone = false;
    getStatus(p.mapID, p.item.id).then((r) => { if (!gone) setHist((r.history || []).slice().reverse()); }, () => {});
    return () => { gone = true; };
  }, [p.project, p.mapID, p.item && p.item.id, st.status, st.status_at]);

  // Bottom-sheet drag in 5 % steps (classes, since the CSP forbids style attributes).
  const onDown = (/** @type {PointerEvent} */ e) => {
    if (!p.phone || /** @type {HTMLElement} */ (e.target).closest("a,button")) return;
    const el = /** @type {HTMLElement} */ (e.currentTarget).closest(".kbm-side");
    drag.current = { y: e.clientY, h: el ? el.getBoundingClientRect().height : 0, moved: false };
    try { /** @type {HTMLElement} */ (e.currentTarget).setPointerCapture(e.pointerId); } catch (err) { /* synthetic pointer */ }
  };
  const onMove = (/** @type {PointerEvent} */ e) => {
    const d = drag.current;
    if (!d) return;
    const dy = e.clientY - d.y;
    if (Math.abs(dy) > 4) d.moved = true;
    if (!d.moved) return;
    const pct = Math.max(10, Math.min(100, Math.round((d.h - dy) / innerHeight * 20) * 5));
    setDragH(pct);
  };
  const onUp = () => {
    const d = drag.current;
    if (!d) return;
    drag.current = null;
    const h = dragH;
    setDragH(0);
    if (!d.moved) setSheet(sheet === "half" ? "full" : "half");
    else if (h > 68) setSheet("full");
    else if (h < 30) p.onClose();
    else setSheet("half");
  };

  const it = p.item || {};
  const label = p.lang === "en" ? it.en || it.ja : it.ja || it.en || it.id;
  const u = p.understanding;
  const cls = "kbm-side kb-c " + hueClass(p.hue) + (p.phone ? " phone sheet-" + sheet : "") + (dragH ? " dragging h" + dragH : "");
  const status = st.status || "";
  const choices = p.step ? ["todo", "doing", "done"] : ["unverified", "verified", "refuted"];
  const shown = status || (p.step ? "todo" : "unverified");
  return html`<aside class=${cls} data-d="1" data-u="known" aria-label="項目の表示">
    ${p.phone && html`<div class="kbm-grip" title="ドラッグで高さを変える" onPointerDown=${onDown} onPointerMove=${onMove} onPointerUp=${onUp} onPointerCancel=${onUp}><span></span></div>`}
    <div class="kbm-side-head" onPointerDown=${onDown} onPointerMove=${onMove} onPointerUp=${onUp} onPointerCancel=${onUp}>
      <div class="kbm-side-title">
        <span class="kbm-side-label" title=${label}>${label}</span>
        ${(p.lang === "both" || p.lang === "ja") && it.en && html`<span class="kbm-side-en">${it.en}</span>`}
        <span class="kbm-side-where">${page ? (section ? "節 #" + section : "ページ全体") + (title ? "　" + title : "") : ""}</span>
        ${p.others.map((o) => html`<span class="kbm-side-other" key=${o.map}>他の地図：<a href=${"/kb/maps/" + encodeURIComponent(o.map) + "?focus=" + encodeURIComponent(it.id)}>
          <span class=${"kbm-swatch kb-c " + hueClass(o.hue)} data-d="1" data-u="known"></span>${o.title}${o.path ? " › " + o.path : ""}</a></span>`)}
        ${p.project
          ? html`<span class="kbm-understand kbm-status">
              <span>${p.step ? "進み" : "検証"}：${STATUS_JA[/** @type {"done"} */ (shown)]}${st.status_at ? "（" + shortDate(st.status_at) + (st.status_by && st.status_by !== "person" ? "・" + st.status_by : "") + "）" : ""}</span>
              ${choices.map((v) => html`<button type="button" key=${v} class=${"st-" + v} aria-pressed=${shown === v ? "true" : "false"} disabled=${!p.onStatus}
                title=${p.onStatus ? "" : "オフライン：状態の設定にはハブが要る"} onClick=${() => p.onStatus && p.onStatus(v)}>${STATUS_JA[/** @type {"done"} */ (v)]}</button>`)}
            </span>`
          : html`<span class="kbm-understand">
              <span>理解：${u && u.level !== "unrated" ? LEVEL_JA[/** @type {"known"} */ (u.level)] + (u.at ? "（" + shortDate(u.at) + "）" : "") : "未評価"}</span>
              ${["unknown", "vague", "known"].map((v) => html`<button type="button" key=${v} aria-pressed=${u && u.level === v ? "true" : "false"}
                onClick=${() => p.onLevel(v)}>${LEVEL_JA[/** @type {"known"} */ (v)]}</button>`)}
            </span>`}
      </div>
      ${page && html`<a class="kbm-open" href=${"/kb/pages/" + encodeURIComponent(page) + (section ? "#" + section : "")}>ページを開く</a>`}
      <button type="button" class="kbm-close" aria-label="閉じる" onClick=${p.onClose}>×</button>
    </div>
    ${p.children}
    ${hist.length > 0 && html`<ol class="kbm-status-hist">${hist.slice(0, 5).map((e) => html`<li key=${e.id}>
      <span class="muted">${shortDate(e.at)}</span> ${e.actor_kind === "person" ? "本人" : e.model || e.actor_kind}：${statusLine(e.summary)}
      ${e.session_id && html` <a href=${"/kb/sessions/" + encodeURIComponent(e.session_id)}>セッション</a>`}</li>`)}</ol>`}
    <div class="kbm-side-body">
      ${!page && html`<p class="kbm-missing">未作成　<a href=${"/kb?new=&item=" + encodeURIComponent(it.id) + "&title=" + encodeURIComponent(it.ja || it.en || it.id)}>ページを作る</a></p>`}
      ${err && html`<p class="kbm-missing">${err}</p>`}
      <div class="kbm-side-page" ref=${body}></div>
    </div>
  </aside>`;
}
