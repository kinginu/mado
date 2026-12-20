// The allow-list renderer of page sources (docs/page-vocabulary.md). The stored HTML was
// checked by the hub, but the page is never inserted as markup: the source is parsed into
// an inert document and walked, and only the vocabulary's elements and attributes are
// recreated as Preact nodes, so a checker bug cannot become script in the app's origin.
import { h } from "../lib.js";
import { highlight } from "./page_code.js";
import { t } from "../i18n.js";

/** Elements of the vocabulary and the attributes copied (data-* handled by the walker). */
export const ELEMENTS = /** @type {Record<string, string[]>} */ ({
  article: ["data-type", "data-item"], header: [], section: ["id", "data-role", "data-item"],
  h1: [], h2: [], h3: [], p: ["data-desc"], ul: [], ol: [], li: [], dl: [], dt: [], dd: [],
  pre: [], code: ["data-lang"], table: [], caption: [], thead: [], tbody: [], tr: [], th: ["scope"], td: [],
  aside: ["data-kind"], div: ["class", "data-record", "data-pages"], figure: ["id"], figcaption: [], img: ["src", "alt", "width", "height"],
  template: ["data-widget", "data-height"], strong: [], em: [], a: ["href"], span: ["class"],
  cite: ["data-kind", "data-ref"],
});
const GEOMETRY = ["x", "y", "x1", "y1", "x2", "y2", "cx", "cy", "r", "rx", "ry", "width", "height", "d", "points",
  "transform", "text-anchor", "dominant-baseline", "dx", "dy"];
const STROKE = ["stroke-width", "stroke-dasharray", "stroke-dashoffset", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit"];
export const SVG_ELEMENTS = /** @type {Record<string, string[]>} */ ({
  svg: ["viewBox", "role", "aria-hidden", "class"], g: ["class", "transform", ...STROKE], rect: ["class", ...GEOMETRY, ...STROKE],
  line: ["class", ...GEOMETRY, ...STROKE], path: ["class", ...GEOMETRY, ...STROKE], circle: ["class", ...GEOMETRY, ...STROKE],
  text: ["class", ...GEOMETRY], tspan: ["class", ...GEOMETRY], use: ["class", "x", "y", "width", "height", "transform", ...STROKE],
  defs: [], clipPath: ["transform", "clipPathUnits"],
});
/** Value grammars of SVG attributes (docs/page-vocabulary.md); a value that fails is dropped. */
const NUM = "[-+]?(?:\\d+\\.?\\d*|\\.\\d+)(?:[eE][-+]?\\d+)?";
const UNUM = "(?:\\d{1,7}(?:\\.\\d{1,8})?|\\.\\d{1,8})";
const SVG_VALUES = /** @type {Record<string, RegExp>} */ ({
  "stroke-width": new RegExp("^" + UNUM + "(?:px)?$"), "stroke-dashoffset": new RegExp("^-?" + UNUM + "$"),
  "stroke-miterlimit": new RegExp("^" + UNUM + "$"), "stroke-dasharray": new RegExp("^(?:none|" + UNUM + "(?:[ ,]+" + UNUM + "){0,15})$"),
  "stroke-linecap": /^(?:butt|round|square)$/, "stroke-linejoin": /^(?:miter|round|bevel)$/, clipPathUnits: /^(?:userSpaceOnUse|objectBoundingBox)$/,
  transform: new RegExp("^(?:[ \\t\\n]*(?:matrix|translate|scale|rotate|skewX|skewY)\\((?:[ \\t\\n,]*" + NUM + ")+[ \\t\\n]*\\)[ \\t\\n]*,?)+$"),
});
const SVG_ID = /^[A-Za-z][A-Za-z0-9_-]{0,63}$/;
/** The checker bounds use per figure; the renderer stops at the same count. */
const MAX_USES = 8000;
export const SVG_CLASSES = new Set(["box", "box-accent", "line", "line-accent", "txt", "txt-small", "txt-strong", "txt-mono"]);
const ASIDE_KINDS = new Set(["caution", "tip", "note"]);
const CITE_KINDS = new Set(["issue", "pr", "paper", "book", "web", "session"]);
/** Elements whose whitespace-only text children are layout, not content. */
const BLOCKISH = new Set(["article", "header", "section", "ul", "ol", "dl", "table", "thead", "tbody", "tr", "figure", "aside", "div"]);
/** Blocks the person may correct in place (DESIGN §33.18). */
export const TEXT_BLOCKS = new Set(["p", "li", "dt", "dd", "td", "th", "figcaption", "caption"]);
const SAFE_VALUE = /^[\w\s.,:;()#%+\-/]*$/;
const CODE_LANG = /^[A-Za-z0-9][A-Za-z0-9+#-]{0,23}$/;
const IMG_SRC = /^attachment:([^/\\:#?\x00-\x1f]{1,200})$/;

/** Inline SVGs share the document's id namespace: each rendered article gets its own scope. */
const scopes = new WeakMap();
let scopeSeq = 0;
function scopeOf(/** @type {Element} */ article) {
  let s = scopes.get(article);
  if (!s) { s = "kbg" + (++scopeSeq).toString(36); scopes.set(article, s); }
  return s;
}

/** Parses a page source into an inert document and returns its article (or null). */
export function parseArticle(/** @type {string} */ html) {
  const doc = new DOMParser().parseFromString("<!DOCTYPE html><html><body>" + html + "</body></html>", "text/html");
  return doc.body.querySelector("article");
}

/** Parses one section's source and returns the section element (or null). */
export function parseSection(/** @type {string} */ html) {
  const doc = new DOMParser().parseFromString("<!DOCTYPE html><html><body>" + html + "</body></html>", "text/html");
  return doc.body.querySelector("section");
}

// A source line break inside Japanese prose: nothing between two CJK characters or next
// to full-width punctuation, else one space (the same rule as the mock-up's renderer).
const KANA = /[぀-ヿ㐀-鿿]/, PUNCT = /[　-〿！-／：-＠［-｀｛-･]/;
/**
 * The displayed text of a source text node and, per displayed character, its index in
 * the source (map[text.length] = raw.length), so a correction maps back to the source.
 */
export function normText(/** @type {string} */ raw) {
  let text = "";
  /** @type {number[]} */
  const map = [];
  const re = /[ \t]*\n\s*/g;
  let last = 0, m;
  while ((m = re.exec(raw))) {
    for (let i = last; i < m.index; i++) { text += raw[i]; map.push(i); }
    const a = raw[m.index - 1] || "", b = raw[m.index + m[0].length] || "";
    const tight = !a ? PUNCT.test(b) : !b ? PUNCT.test(a) : (KANA.test(a) && KANA.test(b)) || PUNCT.test(a) || PUNCT.test(b);
    if (!tight) { text += " "; map.push(m.index); }
    last = m.index + m[0].length;
  }
  for (let i = last; i < raw.length; i++) { text += raw[i]; map.push(i); }
  map.push(raw.length);
  return { text, map };
}

/** The outline: top-level and nested sections with their headings. */
export function outlineOf(/** @type {Element} */ article) {
  const out = [];
  for (const s of article.querySelectorAll("section[id]")) {
    const hd = s.querySelector(":scope > h2, :scope > h3");
    out.push({
      id: s.id, role: s.getAttribute("data-role") || "", items: (s.getAttribute("data-item") || "").split(/\s+/).filter(Boolean),
      heading: hd ? normText(hd.textContent || "").text.trim() : s.id, depth: s.parentElement && s.parentElement.closest("section") ? 1 : 0,
      parent: s.parentElement && s.parentElement.closest("section") ? /** @type {Element} */ (s.parentElement.closest("section")).id : "",
    });
  }
  return out;
}

/** Title and header properties ([[term, text, dd]]; render dd with renderInline). */
export function headerOf(/** @type {Element} */ article) {
  const h1 = article.querySelector("header > h1");
  const props = [];
  for (const dt of article.querySelectorAll("header > dl > dt")) {
    const dd = dt.nextElementSibling;
    const ok = dd && dd.localName === "dd";
    props.push([(dt.textContent || "").trim(), ok ? normText(dd.textContent || "").text.trim() : "", ok ? dd : null]);
  }
  return { title: h1 ? normText(h1.textContent || "").text.trim() : "", props, type: article.getAttribute("data-type") || "", item: article.getAttribute("data-item") || "" };
}

/** The characters of a section's own text (heading and nested sections excluded). */
export function ownChars(/** @type {Element} */ sec) {
  let n = 0;
  for (const c of sec.children) if (c.localName !== "section" && !/^h[23]$/.test(c.localName)) n += (c.textContent || "").replace(/\s+/g, "").length;
  return n;
}

/**
 * The page body as Preact nodes. `ctx` supplies what depends on the view:
 *   link(href, kids), heading(sectionEl, tag, kids), sectionClass(sectionEl), math(tex, display),
 *   attachment(name) → the URL of an attachment of the page (image figures),
 *   widget(tpl, caption, descID), diagram(xml, caption, descID, sectionID, n), record(id), cite(kind, ref, kids), after(sectionEl) (appended to
 *   the section), block(sectionID, n, tag) → {props, extra} for the n-th text block
 * @param {Element} article
 * @param {any} ctx
 * @param {boolean} [inline] only the element's own content (see renderInline)
 */
export function renderBody(article, ctx, inline = false) {
  /** @type {{sid: string, n: number, dg: number}[]} */
  const stack = [];
  let figN = 0;
  const scope = scopeOf(article);

  /** @returns {any[]} */
  function kids(/** @type {Node} */ node, /** @type {boolean} */ pre) {
    const out = [];
    const blockish = node.nodeType === 1 && BLOCKISH.has(/** @type {Element} */ (node).localName);
    for (const c of node.childNodes) {
      if (c.nodeType === 3) {
        const v = c.nodeValue || "";
        if (blockish && !v.trim()) continue;
        out.push(pre ? v : normText(v).text);
      } else if (c.nodeType === 1) {
        const r = el(/** @type {Element} */ (c), pre);
        if (r != null) out.push(r);
      }
    }
    return out;
  }

  function attrs(/** @type {Element} */ e, /** @type {string[]} */ allowed) {
    /** @type {Record<string, string>} */
    const a = {};
    for (const name of allowed) {
      if (!e.hasAttribute(name) || name === "href" || name === "class" || name === "id" || name.startsWith("data-")) continue;
      const v = e.getAttribute(name) || "";
      if (SAFE_VALUE.test(v) && !/url\s*\(|javascript:/i.test(v)) a[name] = v;
    }
    return a;
  }

  /**
   * One inline figure. Ids exist only on the children of <defs> and are rewritten to
   * `<scope>f<n>-<id>`, so a use or clip-path resolves only inside its own figure.
   */
  function svgFigure(/** @type {Element} */ root, /** @type {string} */ caption, /** @type {string} */ desc, /** @type {number} */ k) {
    const prefix = scope + "f" + k + "-";
    /** @type {Map<string, string>} id → element name */
    const defs = new Map();
    for (const d of root.children) {
      if (d.localName !== "defs") continue;
      for (const c of d.children) {
        const id = c.getAttribute("id") || "";
        if (SVG_ID.test(id) && !defs.has(id)) defs.set(id, c.localName);
      }
    }
    let uses = 0;
    /** @returns {any} */
    function svg(/** @type {Element} */ e, /** @type {boolean} */ inDefs) {
      const name = e.localName;
      const allowed = SVG_ELEMENTS[name];
      if (!allowed || e.namespaceURI !== "http://www.w3.org/2000/svg") return null;
      if ((name === "defs" && e.parentElement !== root) || (name === "clipPath" && !inDefs)) return null;
      /** @type {Record<string, string>} */
      const a = {};
      for (const n of allowed) {
        if (n === "class" || !e.hasAttribute(n)) continue;
        const v = e.getAttribute(n) || "";
        const re = SVG_VALUES[n];
        if (re ? re.test(v) : SAFE_VALUE.test(v) && !/url\s*\(|javascript:/i.test(v)) a[n] = v;
      }
      const cls = (e.getAttribute("class") || "").split(/\s+/).filter((c) => SVG_CLASSES.has(c));
      if (cls.length) a.class = cls.join(" ");
      const id = e.getAttribute("id");
      if (id && e.parentElement && e.parentElement.localName === "defs" && defs.has(id)) a.id = prefix + id;
      const clip = /^url\(#([A-Za-z][A-Za-z0-9_-]{0,63})\)$/.exec(e.getAttribute("clip-path") || "");
      if (clip && defs.get(clip[1]) === "clipPath") a["clip-path"] = "url(#" + prefix + clip[1] + ")";
      if (name === "use") {
        const m = /^#([A-Za-z][A-Za-z0-9_-]{0,63})$/.exec(e.getAttribute("href") || "");
        if (!m || !defs.has(m[1]) || defs.get(m[1]) === "clipPath" || ++uses > MAX_USES) return null;
        a.href = "#" + prefix + m[1];
      }
      const ch = [];
      if (name === "svg") {
        a.role = "img";
        if (caption) ch.push(h("title", null, caption));
        if (desc) ch.push(h("desc", null, desc));
      }
      for (const c of e.childNodes) {
        if (c.nodeType === 3) { if ((c.nodeValue || "").trim() && (name === "text" || name === "tspan")) ch.push(c.nodeValue); }
        else if (c.nodeType === 1) { const r = svg(/** @type {Element} */ (c), inDefs || name === "defs"); if (r) ch.push(r); }
      }
      return h(name, a, ch);
    }
    return svg(root, false);
  }

  /** A raster image from the page's attachments (attachment:NAME only). */
  function image(/** @type {Element} */ e) {
    const m = IMG_SRC.exec(e.getAttribute("src") || "");
    const alt = e.getAttribute("alt") || "";
    if (!m || !ctx.attachment) return h("p", { class: "pg-imgmissing" }, alt);
    /** @type {Record<string, any>} */
    const a = { src: ctx.attachment(m[1]), alt, loading: "lazy", decoding: "async", referrerpolicy: "no-referrer" };
    for (const n of ["width", "height"]) { const v = e.getAttribute(n) || ""; if (/^[1-9]\d{0,3}$/.test(v)) a[n] = v; }
    return h("img", a);
  }

  /** A code block: its language as a label and, for a few languages, token classes. */
  function codeBlock(/** @type {Element} */ e) {
    const c = e.querySelector(":scope > code");
    const text = (c || e).textContent || "";
    const lang = c && CODE_LANG.test(c.getAttribute("data-lang") || "") ? c.getAttribute("data-lang") || "" : "";
    if (!lang) return h("pre", null, h("code", null, text));
    return h("div", { class: "pg-code" }, h("span", { class: "pg-code-lang" }, lang),
      h("pre", null, h("code", { "data-lang": lang }, highlight(text, lang))));
  }

  function figure(/** @type {Element} */ f) {
    const k = figN++;
    const cap = f.querySelector(":scope > figcaption");
    const desc = f.querySelector(":scope > p[data-desc]");
    const capText = cap ? normText(cap.textContent || "").text.trim() : "";
    const descText = desc ? normText(desc.textContent || "").text.trim() : "";
    const descID = "kbfig-desc-" + k;
    const tpl = f.querySelector(":scope > template[data-widget]");
    const rec = f.querySelector(":scope > div[data-record]");
    const pl = f.querySelector(":scope > div[data-pages]");
    const sv = f.querySelector(":scope > svg");
    const img = f.querySelector(":scope > img");
    const dg = f.querySelector(":scope > pre[data-diagram]");
    const ch = [];
    let kind = "pg-svgfig";
    if (tpl) { kind = "pg-widget"; ch.push(ctx.widget(tpl, capText, descText ? descID : "")); }
    else if (rec) { kind = "pg-record"; ch.push(ctx.record(rec.getAttribute("data-record") || "")); }
    else if (pl) { kind = "pg-record"; ch.push(ctx.pages ? ctx.pages(pl.getAttribute("data-pages") || "") : null); }
    else if (sv) ch.push(h("div", { class: "pg-figbox" }, svgFigure(sv, capText, descText, k)));
    else if (img) { kind = "pg-imgfig"; ch.push(h("div", { class: "pg-figbox" }, image(img))); }
    else if (dg) {
      const top = stack[stack.length - 1];
      kind = "pg-dgmfig";
      // numbered within the section, which is how a save finds the diagram again
      ch.push(ctx.diagram ? ctx.diagram(dg.textContent || "", capText, descText ? descID : "", top ? top.sid : "", top ? top.dg++ : 0) : codeBlock(dg));
    }
    if (cap) { const bp = blockProps(cap); ch.push(h("figcaption", bp.props, [...kids(cap, false), bp.extra])); }
    if (desc) {
      ch.push(h("details", { class: "pg-desc" }, h("summary", null, tpl ? t("kb.fig.widget_desc") : t("kb.fig.desc")),
        h("p", { id: descID }, kids(desc, false))));
    }
    const fid = f.getAttribute("id");
    return h("figure", { class: kind, id: fid && /^[a-z][a-z0-9-]*$/.test(fid) ? "kbs-" + fid : undefined }, ch);
  }

  /** Numbers a text block of the current section; the view may add props and children. */
  function blockProps(/** @type {Element} */ e) {
    const top = stack[stack.length - 1];
    if (!top || !TEXT_BLOCKS.has(e.localName) || !ctx.block) return { props: null, extra: null };
    return ctx.block(top.sid, top.n++, e.localName) || { props: null, extra: null };
  }

  /** @returns {any} */
  function el(/** @type {Element} */ e, /** @type {boolean} */ pre) {
    const tag = e.localName;
    if (e.namespaceURI !== "http://www.w3.org/1999/xhtml") return null;
    if (!(tag in ELEMENTS)) {
      // Not in the vocabulary: keep the text of harmless inline wrappers, drop the rest.
      return /^(script|style|iframe|object|embed|img|video|audio|link|meta|base|form|input|button|textarea|select|svg|math|noscript|frame|frameset|picture|source|canvas)$/.test(tag)
        ? null : kids(e, pre);
    }
    switch (tag) {
      case "header": return null; // the view draws the header
      case "section": {
        const id = e.getAttribute("id") || "";
        if (!/^[a-z][a-z0-9-]*$/.test(id)) return kids(e, pre);
        stack.push({ sid: id, n: 0, dg: 0 });
        const ch = [];
        let first = true;
        for (const c of e.childNodes) {
          if (c.nodeType === 3) { if ((c.nodeValue || "").trim()) ch.push(normText(c.nodeValue || "").text); continue; }
          if (c.nodeType !== 1) continue;
          const ce = /** @type {Element} */ (c);
          if (first && /^h[23]$/.test(ce.localName)) {
            ch.push(ctx.heading(e, ce.localName, kids(ce, false)));
            if (ctx.underHeading) { const u = ctx.underHeading(e); if (u) ch.push(u); }
            first = false;
            continue;
          }
          first = false;
          const r = el(ce, false);
          if (r != null) ch.push(r);
        }
        stack.pop();
        if (ctx.after) ch.push(ctx.after(e));
        const role = e.getAttribute("data-role") || "";
        return h("section", { id: "kbs-" + id, "data-sid": id, "data-role": /^[a-z-]+$/.test(role) ? role : undefined, class: ctx.sectionClass(e) }, ch);
      }
      case "figure": return figure(e);
      case "template": return null; // only inside a figure
      case "table": return h("div", { class: "pg-tablewrap" }, h("table", null, kids(e, false)));
      case "pre": return codeBlock(e);
      case "img": return null; // only inside a figure
      case "a": return ctx.link(e.getAttribute("href") || "", kids(e, pre));
      case "cite": {
        const kind = e.getAttribute("data-kind") || "";
        return ctx.cite(CITE_KINDS.has(kind) ? kind : "", e.getAttribute("data-ref") || "", kids(e, pre));
      }
      case "span": case "div": {
        const cls = (e.getAttribute("class") || "").trim();
        if (cls === "math") return ctx.math(e.textContent || "", tag === "div");
        if (tag === "div" && e.hasAttribute("data-record")) return ctx.record(e.getAttribute("data-record") || "");
        if (tag === "div" && e.hasAttribute("data-pages")) return ctx.pages ? ctx.pages(e.getAttribute("data-pages") || "") : null;
        return kids(e, pre);
      }
      case "aside": {
        const k = e.getAttribute("data-kind") || "";
        return h("aside", { "data-kind": ASIDE_KINDS.has(k) ? k : "note" }, kids(e, false));
      }
      case "th": {
        const bp = blockProps(e);
        return h("th", { scope: e.getAttribute("scope") === "row" ? "row" : "col", ...bp.props }, [...kids(e, false), bp.extra]);
      }
      case "p": if (e.hasAttribute("data-desc")) return null; // only inside a figure
    }
    const bp = blockProps(e);
    return h(tag, { ...attrs(e, ELEMENTS[tag]), ...bp.props }, bp.extra ? [...kids(e, pre), bp.extra] : kids(e, pre));
  }

  if (inline) return kids(article, false);
  const out = [];
  for (const c of article.children) {
    const r = el(c, false);
    if (r != null) out.push(r);
  }
  return out;
}

/** The content of one element outside a section (a header value), links through ctx.link. */
export function renderInline(/** @type {Element} */ e, /** @type {any} */ ctx) {
  return renderBody(e, ctx, true);
}

/**
 * The text blocks of one section in render order (the same order blockProps numbers
 * them), for corrections in place.
 */
export function textBlocks(/** @type {Element} */ sec) {
  const out = [];
  const walk = (/** @type {Element} */ e) => {
    for (const c of e.children) {
      if (c.localName === "section" || c.localName === "template" || c.localName === "header") continue;
      if (c.localName === "p" && c.hasAttribute("data-desc")) continue;
      if (c.localName === "figure") {
        for (const f of c.children) if (f.localName === "figcaption") out.push(f);
        continue;
      }
      if (TEXT_BLOCKS.has(c.localName)) out.push(c);
      walk(c);
    }
  };
  walk(sec);
  return out;
}

