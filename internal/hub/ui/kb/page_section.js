// The compact read-only page for the map's side view and bottom sheet (DESIGN §33.15
// seam): the allow-list renderer with math, widgets, record embeds, the read toggles and
// understanding chips; no outline, no editing. Sections before the chosen one stay folded.
import { html, h, render, useState, useEffect, useRef } from "../lib.js";
import * as marks from "./marks.js";
import { getPage, pageRecords, itemIndex } from "./pages_api.js";
import { parseArticle, renderBody, headerOf } from "./page_render.js";
import { contentContext, itemTargets, ReadToggle } from "./page_body.js";
import { UChip } from "./page_parts.js";
import { itemLabel } from "./page_util.js";
import { t } from "../i18n.js";

/** @type {WeakMap<HTMLElement, HTMLElement>} the root rendered into each container */
const roots = new WeakMap();

/**
 * Renders page `pageId` read-only into `container`, starting at `sectionId` (the whole
 * page when empty) and scrolled to it.
 * @param {HTMLElement} container
 * @param {string} pageId
 * @param {string} sectionId
 * @returns {Promise<{title: string, path: string}>}
 */
export function renderPageSection(container, pageId, sectionId) {
  const old = roots.get(container);
  if (old) render(null, old);
  const root = document.createElement("div");
  container.replaceChildren(root);
  roots.set(container, root);
  return new Promise((resolve, reject) => {
    render(h(SectionView, { pageId, sectionId: sectionId || "", root, onReady: resolve, onError: reject }), root);
  });
}

function SectionView({ pageId, sectionId, root, onReady, onError }) {
  const [st, setSt] = useState(/** @type {any} */ (null));
  const [early, setEarly] = useState(false);
  const [, setTick] = useState(0);
  const box = useRef(/** @type {HTMLDivElement|null} */ (null));
  useEffect(() => {
    const off = marks.subscribe(() => { if (!root.isConnected) off(); else setTick((n) => n + 1); });
    marks.syncIfStale();
    return off;
  }, []);
  useEffect(() => {
    (async () => {
      const [d, items] = await Promise.all([getPage(pageId), itemIndex().catch(() => new Map())]);
      const art = parseArticle(d.page.html);
      if (!art) throw new Error(t("kb.page.no_article"));
      const refs = [...art.querySelectorAll("a[href^='item:']")].map((a) => (a.getAttribute("href") || "").slice(5));
      const [targets, records] = await Promise.all([itemTargets([], d.links, refs),
        /data-(record|pages)=/.test(d.page.html) ? pageRecords(pageId).then((r) => r.records || {}, () => ({})) : Promise.resolve({})]);
      setSt({ d, items, targets, records, title: headerOf(art).title || d.page.title });
    })().catch((e) => { setSt({ error: e.message || t("kb.section.load_failed") }); onError(e); });
  }, [pageId]);
  useEffect(() => {
    if (!st || st.error) return;
    onReady({ title: st.title, path: st.d.page.path });
    if (!sectionId) return;
    requestAnimationFrame(() => {
      const el = box.current && box.current.querySelector(`[data-sid="${CSS.escape(sectionId)}"]`);
      if (!el) return;
      let sc = /** @type {HTMLElement|null} */ (root.parentElement);
      while (sc && sc.scrollHeight <= sc.clientHeight + 1) sc = sc.parentElement;
      if (sc) sc.scrollTop += el.getBoundingClientRect().top - sc.getBoundingClientRect().top - 8;
    });
  }, [st]);
  if (!st) return html`<div class="muted kb-loading">${t("kb.loading")}</div>`;
  if (st.error) return html`<div class="kb-error">${st.error}</div>`;
  const { d, items, targets, records } = st;
  const art = parseArticle(d.page.html);
  if (!art) return null;
  const ver = Object.fromEntries((d.sections || []).map((/** @type {any} */ s) => [s.id, s.version]));
  // the top-level section that holds the chosen one; those before it stay folded
  const target = sectionId ? art.querySelector(`section[id="${CSS.escape(sectionId)}"]`) : null;
  let top = target;
  while (top && top.parentElement && top.parentElement.localName !== "article") top = top.parentElement;
  const before = new Set();
  if (top && !early) for (let s = top.previousElementSibling; s; s = s.previousElementSibling) if (s.localName === "section") before.add(s.id);
  const ctx = {
    ...contentContext({ id: pageId, items, targets, records }),
    heading: (/** @type {Element} */ sec, /** @type {string} */ tag, /** @type {any[]} */ kids) => {
      const its = (sec.getAttribute("data-item") || "").split(/\s+/).filter(Boolean);
      return h(tag, null, [...kids, html`<span class="pg-tools"><${ReadToggle} page=${pageId} sid=${sec.id} version=${ver[sec.id]} /></span>`,
        ...its.map((it) => html`<${UChip} item=${it} prefix=${its.length > 1 ? itemLabel(items, it) : ""} />`)]);
    },
    sectionClass: (/** @type {Element} */ sec) => [marks.readState(pageId, sec.id, ver[sec.id] || 1) !== "read" && "pg-unread",
      marks.readState(pageId, sec.id, ver[sec.id] || 1) === "changed" && "pg-changed", before.has(sec.id) && "pg-folded",
      sec.id === sectionId && "pg-target-quiet"].filter(Boolean).join(" "),
  };
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!href || !href.startsWith("#")) return;
    e.preventDefault();
    const el = box.current && box.current.querySelector(`[data-sid="${CSS.escape(href.slice(1))}"]`);
    if (el) { setEarly(true); requestAnimationFrame(() => el.scrollIntoView({ block: "start" })); }
  };
  return html`<div class="kb-pg pg-compact" ref=${box} onClick=${onClick}>
    ${before.size > 0 && html`<button type="button" class="link pg-unfold" onClick=${() => setEarly(true)}>${t("kb.section.earlier", { n: before.size })}</button>`}
    <article class="pg-article">${renderBody(art, ctx)}</article>
  </div>`;
}
