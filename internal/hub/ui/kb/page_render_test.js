// Checks of the allow-list renderer's figure and code extensions. Run in a browser by
// importing this module from the hub's /ui/<version>/kb/ path and calling run() → [{name, ok, detail}].
import { h, render } from "../lib.js";
import { parseArticle, renderBody } from "./page_render.js";

const glyphFig = (/** @type {string} */ id, /** @type {string} */ d) => `<figure id="${id}"><svg viewBox="0 0 20 10"><defs><path id="g0-1" d="${d}"/>` +
  `<clipPath id="c"><rect x="0" y="0" width="5" height="5"/></clipPath></defs><use href="#g0-1" x="1" class="txt"/>` +
  `<g clip-path="url(#c)"><path d="M0 0L9 9" class="line" stroke-width="0.4" stroke-dasharray="3 2"/></g></svg><figcaption>c</figcaption><p data-desc>d</p></figure>`;

const SRC = `<article data-type="note"><header><h1>t</h1></header><section id="s" data-role="part"><h2>s</h2>
${glyphFig("fa", "M0 0L1 0L1 1Z")}${glyphFig("fb", "M0 0L2 0L2 2Z")}
<figure id="fx"><svg viewBox="0 0 1 1"><defs><path id="p" d="M0 0"/></defs><use href="https://evil.example/x.svg#p"/><use href="#p" onload="alert(1)" transform="url(javascript:alert(1))"/>
<path d="M0 0" stroke-width="1;background:url(x)" stroke-dasharray="javascript:x" ${"sty" + "le"}="fill:red"/></svg><figcaption>c</figcaption><p data-desc>d</p></figure>
<figure id="fi"><img src="attachment:a b.png" alt="図" width="320" onerror="alert(1)"><figcaption>c</figcaption><p data-desc>d</p></figure>
<figure id="fj"><img src="https://evil.example/a.png" alt="外部"><figcaption>c</figcaption><p data-desc>d</p></figure>
<pre><code data-lang="c++">int a = 1; // one</code></pre>
<pre><code data-lang="x&quot; onclick=&quot;y">z</code></pre>
</section></article>`;

export function run() {
  const out = [];
  const ok = (/** @type {string} */ name, /** @type {boolean} */ cond, detail = "") => out.push({ name, ok: !!cond, detail });
  const art = parseArticle(SRC);
  const box = document.createElement("div");
  document.body.append(box);
  const ctx = {
    link: (/** @type {string} */ _h, /** @type {any} */ k) => h("span", null, k), heading: (/** @type {any} */ _s, /** @type {string} */ t, /** @type {any} */ k) => h(t, null, k),
    sectionClass: () => "", math: (/** @type {string} */ t) => t, widget: () => null, record: () => null, cite: () => null,
    attachment: (/** @type {string} */ n) => "/api/kb/pages/t/attachments/" + encodeURIComponent(n),
  };
  render(h("article", null, renderBody(/** @type {Element} */ (art), ctx)), box);
  const [fa, fb] = [box.querySelector("#kbs-fa"), box.querySelector("#kbs-fb")];
  const idA = fa && fa.querySelector("defs > path")?.id, idB = fb && fb.querySelector("defs > path")?.id;
  ok("glyph ids are scoped per figure", idA && idB && idA !== idB && idA.endsWith("-g0-1"), `${idA} ${idB}`);
  ok("use resolves in its own figure", fa?.querySelector("use")?.getAttribute("href") === "#" + idA && fb?.querySelector("use")?.getAttribute("href") === "#" + idB);
  const clipA = fa?.querySelector("g[clip-path]")?.getAttribute("clip-path") || "";
  ok("clip-path is scoped", clipA === "url(#" + fa?.querySelector("clipPath")?.id + ")" && clipA.includes("-c)"), clipA);
  ok("stroke attributes kept", fa?.querySelector("path.line")?.getAttribute("stroke-dasharray") === "3 2" && fa?.querySelector("path.line")?.getAttribute("stroke-width") === "0.4");
  const fx = box.querySelector("#kbs-fx");
  ok("external use dropped, bad values dropped", fx?.querySelectorAll("use").length === 1 && !fx?.querySelector("use")?.hasAttribute("transform") &&
    !fx?.querySelector("use")?.hasAttribute("onload") && !fx?.querySelector("svg > path")?.hasAttribute("stroke-width") &&
    !fx?.querySelector("svg > path")?.hasAttribute("stroke-dasharray") && !fx?.querySelector("svg > path")?.hasAttribute("style"), fx?.innerHTML.slice(0, 300));
  const img = box.querySelector("#kbs-fi img");
  ok("image from the attachment route", img?.getAttribute("src") === "/api/kb/pages/t/attachments/a%20b.png" && img?.getAttribute("alt") === "図" &&
    img?.getAttribute("width") === "320" && !img?.hasAttribute("onerror"), img?.outerHTML);
  ok("external image not loaded", !box.querySelector("#kbs-fj img") && (box.querySelector("#kbs-fj")?.textContent || "").includes("外部"));
  const code = box.querySelector(".pg-code");
  ok("language label and tokens", code?.querySelector(".pg-code-lang")?.textContent === "c++" && !!code?.querySelector(".pg-tk-kw") && !!code?.querySelector(".pg-tk-com"), code?.innerHTML);
  ok("bad language is plain code", box.querySelectorAll(".pg-code").length === 1 && ![...box.querySelectorAll("code")].some((c) => c.hasAttribute("onclick")));
  render(null, box);
  box.remove();
  return out;
}
