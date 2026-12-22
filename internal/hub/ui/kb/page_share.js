// A page as a share shows it: the page view's renderer with a share context (no hub links,
// no controls), its asynchronous parts settled and inlined, serialised as a static fragment.
import { h, render } from "../lib.js";
import { parseArticle, renderBody, renderInline, headerOf } from "./page_render.js";
import { renderTeX } from "./page_math.js";
import { diagramSVG } from "./page_diagram.js";
import { RecordTable, Cite } from "./page_parts.js";
import { PageListEmbed } from "./page_list.js";
import { attachmentURL } from "./pages_api.js";
import { basisName } from "./page_basis.js";
import { StaticWorkTable } from "../views/work.js";
import { get } from "../api.js";
import { t } from "../i18n.js";

/** Inlined images above this size are left out; so is every one once the fragment passes TOTAL_MAX. */
export const IMAGE_MAX = 5 << 20;
export const TOTAL_MAX = 20 << 20;
export const DIAGRAM_MS = 10000;
const ANCHOR = /^#([a-z][a-z0-9-]*)$/;
const IMG_MARK = "data:,share-img-";

/** Elements a share never carries; renderBody makes none of them, this is the second line. */
const DROP = "script,iframe,frame,frameset,object,embed,form,input,button,textarea,select,option,link,meta,base,style,template,noscript,audio,video,source,track,canvas,dialog,portal";
const URL_ATTRS = new Set(["href", "src", "xlink:href", "action", "formaction", "poster", "data", "cite", "background", "srcset", "ping", "longdesc", "manifest", "codebase"]);

/**
 * The share context of renderBody for page `o.id`, and the images and diagrams left to settle.
 * @param {{id: string, items?: Map<string, any>, targets?: Map<string, any>, records?: any, basis?: any}} o
 */
export function shareContext(o) {
  const parts = { images: /** @type {string[]} */ ([]), diagrams: /** @type {{xml: string, caption: string}[]} */ ([]), hiddenPages: 0 };
  const targets = o.targets || new Map();
  const ctx = {
    link: (/** @type {string} */ href, /** @type {any[]} */ kids) => {
      let m;
      if ((m = ANCHOR.exec(href))) return h("a", { href: "#kbs-" + m[1] }, kids);
      if ((m = /^item:([a-z0-9][a-z0-9-]*)$/.exec(href))) {
        const tg = targets.get(m[1]) || {};
        if (tg.page_id === o.id && tg.section_id && /^[a-z][a-z0-9-]*$/.test(tg.section_id)) return h("a", { href: "#kbs-" + tg.section_id }, kids);
      }
      if (/^https?:\/\/[^\s"<>]+$/.test(href)) return h("a", { href, rel: "noopener noreferrer" }, kids);
      // page:, record:, attachment: and items described elsewhere are not part of the share
      return h("span", { class: "share-link" }, kids);
    },
    heading: (/** @type {Element} */ sec, /** @type {string} */ tag, /** @type {any[]} */ kids) =>
      h(tag, null, [...kids, basisChip(o.basis && o.basis.sections ? o.basis.sections[sec.id] : null)]),
    sectionClass: () => undefined,
    attachment: (/** @type {string} */ name) => { parts.images.push(name); return IMG_MARK + (parts.images.length - 1); },
    math: (/** @type {string} */ tex, /** @type {boolean} */ display) => {
      const src = (tex || "").trim();
      return h(display ? "div" : "span", { class: display ? "math pg-math-display" : "math", "data-tex": src }, src);
    },
    widget: () => h("p", { class: "share-omitted" }, t("share.omit.widget")),
    diagram: (/** @type {string} */ xml, /** @type {string} */ cap) => {
      parts.diagrams.push({ xml, caption: cap });
      return h("div", { class: "share-dgm", "data-dgm": String(parts.diagrams.length - 1) });
    },
    record: (/** @type {string} */ rid) => h(RecordTable, { id: rid, rec: (o.records || {})[rid] || null, fixed: true }),
    pages: (/** @type {string} */ ref) => {
      const list = (o.records || {})["pages:" + ref] || null;
      // a page labelled ask or never keeps even its title out of a share
      const rows = list && list.rows ? list.rows.filter((/** @type {any} */ r) => !r.label || r.label === "normal") : null;
      const hidden = list && list.rows ? list.rows.length - rows.length : 0;
      parts.hiddenPages += hidden;
      return h(PageListEmbed, { refv: ref, list: hidden ? { ...list, rows, total: Math.max(0, (list.total || 0) - hidden) } : list, fixed: true });
    },
    cite: (/** @type {string} */ kind, /** @type {string} */ ref, /** @type {any[]} */ kids) => h(Cite, { kind, refv: ref, kids, fixed: true }),
  };
  return { ctx, parts };
}

/** A section's basis as static text: the label, with its date when observed. */
export function basisChip(/** @type {any} */ s) {
  if (!s || !s.label) return null;
  const text = s.label === "observed" && s.observed ? t("share.basis_observed_on", { label: basisName(s.label), d: s.observed }) : basisName(s.label);
  return h("span", { class: "bs-chip b-" + s.label }, text);
}

/** UTF-8 text as base64. */
function b64(/** @type {string} */ s) {
  const b = new TextEncoder().encode(s);
  let bin = "";
  for (let i = 0; i < b.length; i += 0x8000) bin += String.fromCharCode(...b.subarray(i, i + 0x8000));
  return btoa(bin);
}

function dataURL(/** @type {Blob} */ blob) {
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(String(r.result));
    r.onerror = () => reject(r.error);
    r.readAsDataURL(blob);
  });
}

function omitted(/** @type {string} */ text) {
  const p = document.createElement("p");
  p.className = "share-omitted";
  p.textContent = text;
  return p;
}

/**
 * Settles formulas (KaTeX), diagrams (SVG images) and images (data: URIs within the caps) in `root`.
 * @param {Element} root
 * @param {{images: string[], diagrams: {xml: string, caption: string}[]}} parts
 * @param {string} pageID
 * @param {{code: string, detail: string}[]} warnings
 * @param {{svg?: (xml: string, ms: number) => Promise<string>, fetchImage?: (name: string) => Promise<Blob>}} [deps]
 */
export async function settle(root, parts, pageID, warnings, deps = {}) {
  const svgOf = deps.svg || diagramSVG;
  const fetchImage = deps.fetchImage || (async (/** @type {string} */ name) => {
    const r = await fetch(attachmentURL(pageID, name), { credentials: "same-origin" });
    if (!r.ok) throw new Error(String(r.status));
    return r.blob();
  });
  let total = root.innerHTML.length;
  const fits = (/** @type {number} */ n) => total + n <= TOTAL_MAX;

  for (const el of [...root.querySelectorAll(".math[data-tex]")]) {
    const tex = el.getAttribute("data-tex") || "";
    try { await renderTeX(/** @type {HTMLElement} */ (el), tex, el.localName === "div"); } catch (e) {
      warnings.push({ code: "math_failed", detail: tex.slice(0, 80) });
    }
    el.removeAttribute("title");
  }

  for (const el of [...root.querySelectorAll(".share-dgm[data-dgm]")]) {
    const d = parts.diagrams[+(el.getAttribute("data-dgm") || 0)];
    let svg = "";
    try { svg = d ? await svgOf(d.xml, DIAGRAM_MS) : ""; } catch (e) { svg = ""; }
    const src = svg ? "data:image/svg+xml;base64," + b64(svg) : "";
    if (!src || !fits(src.length)) {
      warnings.push({ code: src ? "diagram_too_large" : "diagram_failed", detail: (d && d.caption) || "" });
      el.replaceWith(omitted(src ? t("share.omit.too_large") : t("share.omit.diagram")));
      continue;
    }
    const img = document.createElement("img");
    img.className = "share-dgm-img";
    img.alt = (d && d.caption) || t("kb.diagram.title");
    img.src = src;
    total += src.length;
    el.replaceWith(img);
  }

  for (const img of [...root.querySelectorAll("img")]) {
    const src = img.getAttribute("src") || "";
    if (!src.startsWith(IMG_MARK)) continue;
    const name = parts.images[+src.slice(IMG_MARK.length)] || "";
    img.removeAttribute("loading");
    let blob = null;
    try { blob = await fetchImage(name); } catch (e) { blob = null; }
    if (!blob || !/^image\//.test(blob.type)) {
      warnings.push({ code: "image_failed", detail: name });
      img.replaceWith(omitted(t("share.omit.image")));
      continue;
    }
    if (blob.size > IMAGE_MAX || !fits(Math.ceil(blob.size * 4 / 3) + 40)) {
      warnings.push({ code: "image_too_large", detail: name });
      img.replaceWith(omitted(t("share.omit.too_large")));
      continue;
    }
    const url = await dataURL(blob);
    img.setAttribute("src", url);
    total += url.length;
  }
}

/** Whether a URL in a share points into the hub (or anywhere but https, http, an anchor or an inlined image). */
function hubURL(/** @type {string} */ name, /** @type {string} */ v, /** @type {string} */ origin) {
  const s = v.trim();
  if (name === "href" || name === "xlink:href") {
    if (s.startsWith("#")) return false;
    if (/^https?:\/\//i.test(s)) return !!origin && s.toLowerCase().startsWith(origin.toLowerCase());
    return true;
  }
  if (name === "src") return !/^data:image\/(png|jpeg|gif|webp|avif|bmp|svg\+xml)[;,]/i.test(s);
  return true;
}

/**
 * Removes from `root` everything a static share may not carry: active elements, event
 * handlers, inline styles, and URLs into the hub (a link keeps its text, an image becomes a note).
 */
export function neutralise(/** @type {Element} */ root, origin = location.origin) {
  for (const e of [...root.querySelectorAll(DROP)]) e.remove();
  for (const e of [...root.querySelectorAll("*")]) {
    if (!root.contains(e)) continue; // inside an element dropped or replaced above
    for (const a of [...e.attributes]) {
      const n = a.name.toLowerCase();
      if (n.startsWith("on") || n === "style" || n === "srcdoc") { e.removeAttribute(a.name); continue; }
      if (!URL_ATTRS.has(n) || !hubURL(n, a.value, origin)) continue;
      if (e.localName === "a" && (n === "href" || n === "xlink:href")) {
        const span = document.createElement("span");
        span.className = "share-link";
        span.append(...e.childNodes);
        e.replaceWith(span);
        break;
      }
      if (e.localName === "img") { e.replaceWith(omitted(t("share.omit.image"))); break; }
      e.removeAttribute(a.name);
    }
  }
  for (const d of root.querySelectorAll("details")) d.setAttribute("open", "");
}

/** What would make a fragment not static (empty when it is fine): checked on the markup sent. */
export function staticProblems(/** @type {string} */ fragment, origin = location.origin) {
  const doc = new DOMParser().parseFromString("<!DOCTYPE html><html><body>" + fragment + "</body></html>", "text/html");
  const out = [];
  for (const e of doc.body.querySelectorAll(DROP)) out.push("<" + e.localName + ">");
  for (const e of doc.body.querySelectorAll("*")) {
    for (const a of e.attributes) {
      const n = a.name.toLowerCase();
      if (n.startsWith("on") || n === "style" || n === "srcdoc") out.push(e.localName + "[" + n + "]");
      else if (URL_ATTRS.has(n) && hubURL(n, a.value, origin)) out.push(e.localName + "[" + n + "=" + a.value.slice(0, 60) + "]");
    }
  }
  return out;
}

/**
 * The page as a share fragment from what the page view loaded; a project page gets its Work rows after the summary.
 * @param {{id: string, html: string, items?: Map<string, any>, targets?: Map<string, any>, records?: any, basis?: any}} p
 * @param {{svg?: (xml: string, ms: number) => Promise<string>, fetchImage?: (name: string) => Promise<Blob>, work?: any[]|null}} [deps]
 * @returns {Promise<{html: string, title: string, warnings: {code: string, detail: string}[]}>}
 */
export async function renderPageForShare(p, deps = {}) {
  const art = parseArticle(p.html);
  if (!art) throw new Error(t("kb.page.no_article"));
  const head = headerOf(art);
  const { ctx, parts } = shareContext(p);
  /** @type {{code: string, detail: string}[]} */
  const warnings = [];
  const body = renderBody(art, ctx);
  if (head.type === "project" && Array.isArray(body)) {
    const work = deps.work !== undefined ? deps.work
      : await get("/api/kb/projects/" + encodeURIComponent(p.id) + "/work").then((r) => r.items || [], () => null);
    if (work) {
      const i = body.findIndex((/** @type {any} */ v) => v && v.props && v.props["data-sid"] === "summary");
      body.splice(i + 1, 0, h(StaticWorkTable, { items: work }));
    }
  }
  if (parts.hiddenPages) warnings.push({ code: "pages_hidden", detail: String(parts.hiddenPages) });
  for (const f of art.querySelectorAll("figure > template[data-widget]")) {
    const cap = f.parentElement && f.parentElement.querySelector(":scope > figcaption");
    warnings.push({ code: "widget_omitted", detail: cap ? (cap.textContent || "").trim() : "" });
  }
  const props = head.props.length ? h("dl", { class: "share-props" }, head.props.map(([k, v, dd]) =>
    h("div", null, h("dt", null, k), h("dd", null, dd ? renderInline(/** @type {Element} */ (dd), ctx) : v)))) : null;
  const box = document.createElement("div");
  render(h("article", { class: "pg-article share-article" }, [props, ...body]), box);
  // the rendered nodes are copied, so settling and checking never touch Preact's tree
  const out = /** @type {HTMLElement} */ (box.cloneNode(true));
  render(null, box);
  await settle(out, parts, p.id, warnings, deps);
  neutralise(out);
  const html = out.innerHTML;
  const bad = staticProblems(html);
  if (bad.length) throw new Error(t("share.not_static", { what: bad.slice(0, 3).join(", ") }));
  return { html, title: head.title, warnings };
}
