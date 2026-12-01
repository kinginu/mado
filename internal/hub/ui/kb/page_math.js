// TeX in pages: vendored KaTeX (vendor/katex.mjs) with MathML output only, loaded the first
// time a page with math is shown. MathML needs no inline styles and no fonts, so the
// hub's CSP stays as it is; the TeX source stays visible until KaTeX has loaded.
import { html, useRef, useLayoutEffect } from "../lib.js";

/** @type {Promise<any>|null} */
let katex = null;
export function loadKatex() {
  if (!katex) katex = import("../vendor/katex.mjs").then((m) => m.default, (e) => { katex = null; throw e; });
  return katex;
}

/** Renders TeX into el as MathML; on a TeX error shows the source marked as an error. */
export async function renderTeX(/** @type {HTMLElement} */ el, /** @type {string} */ tex, /** @type {boolean} */ display) {
  const k = await loadKatex();
  try {
    k.render(tex, el, { output: "mathml", displayMode: display, throwOnError: true, strict: "ignore", trust: false, maxExpand: 500 });
    el.classList.remove("pg-texerr");
  } catch (e) {
    el.textContent = tex;
    el.classList.add("pg-texerr");
    el.title = String(/** @type {any} */ (e).message || e);
  }
}

/** One formula: <span class="math"> or <div class="math"> of the vocabulary. */
export function MathTeX({ tex, display }) {
  const ref = useRef(/** @type {HTMLElement|null} */ (null));
  const src = (tex || "").trim();
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.textContent = src;
    renderTeX(el, src, !!display).catch(() => {});
  }, [src, display]);
  return display
    ? html`<div class="math pg-math-display" ref=${ref} data-tex=${src}></div>`
    : html`<span class="math" ref=${ref} data-tex=${src}></span>`;
}
