// Checks of the share renderer (frozen context, settling, neutralising). Run in a browser:
// import this module and await run() → [{name, ok, detail}].
import { renderPageForShare, neutralise, staticProblems } from "./page_share.js";

const PNG = Uint8Array.from(atob("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="), (c) => c.charCodeAt(0));
const SVG = '<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20" viewBox="0 0 40 20"><rect width="40" height="20" fill="#fff"/><text x="2" y="14">TLB</text></svg>';

const SRC = `<article data-type="project"><header><h1>共有の試験</h1><dl><dt>関連</dt><dd><a href="page:other">別ページ</a></dd></dl></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>先に <a href="#walk">流れ</a> を読む．<a href="page:other#s">他</a>，<a href="record:5">記録</a>，
<a href="attachment:a.pdf">資料</a>，<a href="item:it-self">自分の項目</a>，<a href="item:it-other">他の項目</a>．
<cite data-kind="session" data-ref="session:abc">会話</cite> と <cite data-kind="web" data-ref="https://example.org/x">外</cite>．
式 <span class="math">a^2+b^2</span> と</p><div class="math">\\int_0^1 x\\,dx</div></section>
<section id="walk" data-role="part"><h2>流れ</h2><p>本文．</p>
<table><thead><tr><th>k</th><th>v</th></tr></thead><tbody><tr><td>a</td><td>1</td></tr></tbody></table>
<pre><code data-lang="go">func f() int { return 1 } // c</code></pre>
<figure id="fi"><img src="attachment:small.png" alt="小"><figcaption>小さい画像</figcaption><p data-desc>d</p></figure>
<figure id="fb"><img src="attachment:big.png" alt="大"><figcaption>大きい画像</figcaption><p data-desc>d</p></figure>
<figure id="fd"><pre data-diagram="drawio"><code>&lt;mxGraphModel/&gt;</code></pre><figcaption>図 A</figcaption><p data-desc>d</p></figure>
<figure id="fe"><pre data-diagram="drawio"><code>broken</code></pre><figcaption>図 B</figcaption><p data-desc>d</p></figure>
<figure id="fw"><template data-widget><button onclick="x()">b</button><script>alert(1)</script></template><figcaption>対話</figcaption><p data-desc>説明</p></figure>
<figure id="fr"><div data-record="q1"></div><figcaption>地図の表</figcaption><p data-desc>d</p></figure>
<figure id="fp"><div data-pages="list1"></div><figcaption>一覧</figcaption><p data-desc>d</p></figure>
</section></article>`;

const RECORDS = {
  q1: { query: true, view: "map", type: "place", columns: ["name", "n"], rows: [["京都", "3"], ["大阪", "5"]], points: [{ i: 0, lat: 35, lon: 135 }], total: 2 },
  "pages:list1": { folder: "K", keys: ["title", "updated"], rows: [{ id: "p1", path: "K/a", title: "ページA", type: "note", updated_at: 1766000000000 },
    { id: "p2", path: "K/b", title: "秘密のページ", type: "note", label: "never", updated_at: 1766000000000 }], total: 2 },
};
const WORK = [
  { id: 1, attempts: 2, data: { number: 7, title: "開いた項目", kind: "task", status: "active", updated: "2026-12-20" } },
  { id: 2, data: { number: 8, title: "閉じた項目", kind: "task", status: "done", updated: "2026-12-21" } },
];

export let last = null;
export async function run() {
  const out = [];
  const ok = (/** @type {string} */ name, /** @type {any} */ cond, detail = "") => out.push({ name, ok: !!cond, detail: String(detail).slice(0, 400) });
  const deps = {
    svg: async (/** @type {string} */ xml) => { if (xml === "broken") throw new Error("not drawn"); return SVG; },
    fetchImage: async (/** @type {string} */ name) => name === "big.png" ? new Blob([new Uint8Array(6 << 20)], { type: "image/png" }) : new Blob([PNG], { type: "image/png" }),
    work: WORK,
  };
  const p = {
    id: "self", html: SRC, items: new Map(), records: RECORDS,
    targets: new Map([["it-self", { page_id: "self", section_id: "walk" }], ["it-other", { page_id: "other", section_id: "s" }]]),
    basis: { sections: { walk: { label: "observed", observed: "2026-12-01" }, summary: { label: "hypothesis" } } },
  };
  let r;
  try { r = await renderPageForShare(p, deps); last = r; } catch (e) { ok("renders", false, e); return out; }
  const doc = new DOMParser().parseFromString("<!DOCTYPE html><html><body>" + r.html + "</body></html>", "text/html");
  const b = doc.body;
  const q = (/** @type {string} */ s) => b.querySelector(s);
  ok("title from the header", r.title === "共有の試験", r.title);
  ok("no script, iframe, template, button or input", !q("script, iframe, template, button, input, select, textarea, object, embed"), r.html.slice(0, 200));
  const handlers = [...b.querySelectorAll("*")].flatMap((e) => [...e.attributes].filter((a) => /^on|^style$/i.test(a.name)).map((a) => e.localName + "@" + a.name));
  ok("no event handlers or inline styles", handlers.length === 0, handlers.join(" "));
  const urls = [...b.querySelectorAll("[href], [src]")].map((e) => e.getAttribute("href") || e.getAttribute("src") || "")
    .filter((u) => u.startsWith("/") || u.startsWith(location.origin) || !/^(#|https?:|data:image\/)/.test(u));
  ok("no hub URLs", urls.length === 0, urls.join(" "));
  ok("staticProblems finds nothing", staticProblems(r.html).length === 0, staticProblems(r.html).join(" "));
  ok("in-page anchor points at the section id", q('a[href="#kbs-walk"]')?.textContent === "流れ" && !!q("section#kbs-walk"), q("#kbs-summary p")?.innerHTML);
  const spans = [...b.querySelectorAll("span.share-link")].map((s) => s.textContent);
  ok("page:, record:, attachment: and other items become text", ["他", "記録", "資料", "他の項目", "別ページ"].every((x) => spans.includes(x)), spans.join("|"));
  ok("an item described on this page stays an anchor", [...b.querySelectorAll('a[href="#kbs-walk"]')].some((a) => a.textContent === "自分の項目"));
  const cites = [...b.querySelectorAll("cite")];
  ok("a session reference is not linked, a web one is", !cites[0]?.querySelector("a") && cites[1]?.querySelector("a")?.getAttribute("href") === "https://example.org/x" &&
    /noreferrer/.test(cites[1]?.querySelector("a")?.getAttribute("rel") || ""), cites.map((c) => c.outerHTML).join(" "));
  ok("marks and tools absent", !q(".pg-rd, .pg-u, .pg-bm, .pg-tools, .pg-edbtn, .pg-mapref, .pg-unread-count, [data-kb-blk]"));
  ok("inline math is MathML", !!q("#kbs-summary span.math math") && !q("span.math math[display=block]"), q("span.math")?.innerHTML.slice(0, 120));
  ok("display math is block MathML", q("div.math math")?.getAttribute("display") === "block", q("div.math")?.innerHTML.slice(0, 120));
  ok("code keeps the highlighter classes", !!q(".pg-code .pg-tk-kw") && !!q(".pg-code .pg-tk-com") && q(".pg-code-lang")?.textContent === "go");
  ok("table kept", q("#kbs-walk .pg-tablewrap td")?.textContent === "a");
  const small = q("#kbs-fi img");
  ok("image inlined as data URI", (small?.getAttribute("src") || "").startsWith("data:image/png;base64,") && !small?.hasAttribute("loading"), small?.outerHTML);
  ok("too large image omitted with a note and a warning", !q("#kbs-fb img") && !!q("#kbs-fb .share-omitted") && r.warnings.some((w) => w.code === "image_too_large" && w.detail === "big.png"),
    JSON.stringify(r.warnings));
  const dg = q("#kbs-fd img.share-dgm-img");
  ok("diagram as an SVG image", (dg?.getAttribute("src") || "").startsWith("data:image/svg+xml;base64,") && dg?.getAttribute("alt") === "図 A", dg?.outerHTML.slice(0, 120));
  ok("failed diagram: caption, note and warning", !q("#kbs-fe img") && !!q("#kbs-fe .share-omitted") && q("#kbs-fe figcaption")?.textContent === "図 B" &&
    r.warnings.some((w) => w.code === "diagram_failed" && w.detail === "図 B"));
  ok("widget: caption, description and a note only", !!q("#kbs-fw .share-omitted") && q("#kbs-fw figcaption")?.textContent === "対話" &&
    q("#kbs-fw details")?.hasAttribute("open") && !q("#kbs-fw iframe") && r.warnings.some((w) => w.code === "widget_omitted"));
  ok("map query falls back to the plain table", !q(".pg-recmap, .pg-recmap-wrap, .pg-rq-bar") && [...b.querySelectorAll("#kbs-fr td")].map((t) => t.textContent).join(",") === "京都,3,大阪,5",
    q("#kbs-fr")?.innerHTML.slice(0, 300));
  ok("page list: titles as text, no links", q("#kbs-fp .pl-title")?.textContent === "ページA" && !q("#kbs-fp a"), q("#kbs-fp")?.innerHTML.slice(0, 300));
  ok("page list: a labelled page is left out with a warning", !b.textContent?.includes("秘密のページ") && r.warnings.some((w) => w.code === "pages_hidden" && w.detail === "1"),
    JSON.stringify(r.warnings));
  ok("a reference that is not a URL shows no raw ref", !b.textContent?.includes("session:abc"), cites[0]?.outerHTML);
  ok("basis chips as text", q("#kbs-walk h2 .bs-chip.b-observed")?.textContent?.includes("2026-12-01") && !!q("#kbs-summary h2 .bs-chip.b-hypothesis"), q("#kbs-walk h2")?.outerHTML);
  const work = q("#kbs-work");
  ok("project work rows after the summary, open ones, no controls", !!work && work.previousElementSibling?.id === "kbs-summary" &&
    [...(work?.querySelectorAll("tbody tr") || [])].length === 1 && work?.textContent?.includes("開いた項目") && !work?.querySelector("button, select"), work?.outerHTML.slice(0, 300));
  ok("header values rendered with links neutralised", q("dl.share-props dd span.share-link")?.textContent === "別ページ");

  // the second line: whatever got in is removed
  const box = document.createElement("div");
  const dirty = `<p><a href="/kb/pages/x">in</a> <a href="${location.origin}/s/1">abs</a> <a href="//evil.example/x">proto</a> <a href="javascript:alert(1)">js</a>
    <a href="https://example.org/" onclick="x()">ext</a></p><img src="/api/kb/pages/x/attachments/a.png" alt="i"><div ${"sty" + "le"}="color:red" onmouseover="y()">d</div>
    <iframe src="/x"></iframe><script>1</script><svg><use href="#ok"/><a href="/z"><text>t</text></a></svg>`;
  box.append(...new DOMParser().parseFromString("<!DOCTYPE html><html><body>" + dirty + "</body></html>", "text/html").body.childNodes);
  neutralise(box);
  const left = staticProblems(box.innerHTML);
  ok("neutralise leaves nothing internal or active", left.length === 0 && !box.querySelector("iframe, script, img") && box.querySelectorAll("a").length === 1 &&
    box.querySelector("a")?.getAttribute("href") === "https://example.org/" && !box.querySelector("[onclick], [" + "sty" + "le], [onmouseover]") &&
    box.querySelector("use")?.getAttribute("href") === "#ok", left.join(" ") + " " + box.innerHTML);
  ok("staticProblems sees what neutralise removes", staticProblems('<a href="/x">a</a><img src="https://h/x.png"><p onclick="x">p</p><script></script>').length === 4);
  return out;
}
