// Checks of the reader's link context and the header values. Run in a browser by importing
// this module from the hub's /ui/<version>/kb/ path and calling run() → [{name, ok, detail}].
import { h, render } from "../lib.js";
import { parseArticle, headerOf, renderInline } from "./page_render.js";
import { contentContext } from "./page_body.js";

const SRC = `<article data-type="meeting"><header><h1>m</h1><dl><dt>日付</dt><dd>2026-12-01</dd>
<dt>参加者</dt><dd><a href="record:7">A さん</a>、<a href="page:other#s">B</a> と <strong>C</strong></dd></dl></header>
<section id="s" data-role="summary"><h2>概要</h2><p>x</p></section></article>`;

export function run() {
  const out = [];
  const ok = (/** @type {string} */ name, /** @type {boolean} */ cond, detail = "") => out.push({ name, ok: !!cond, detail });
  const ctx = contentContext({ id: "self", items: new Map(), targets: new Map([["it-a", { page_id: "other", section_id: "s" }], ["it-b", { page_id: "self", section_id: "s" }]]), records: {} });
  const box = document.createElement("div");
  document.body.append(box);
  const one = (/** @type {string} */ href) => {
    render(h("p", null, ctx.link(href, ["x"])), box);
    return box.querySelector("p > *");
  };
  const href = (/** @type {Element|null} */ e) => (e && e.localName === "a" ? e.getAttribute("href") : null);
  let e = one("record:42");
  ok("record:N links to the record view", href(e) === "/records/id/42" && !e?.hasAttribute("target") && !e?.className, e?.outerHTML);
  e = one("record:0");
  ok("record:0 is not a link", e?.localName === "span", e?.outerHTML);
  e = one("record:x");
  ok("record:x is not a link", e?.localName === "span", e?.outerHTML);
  e = one("page:other#s");
  ok("page: link keeps its section", href(e) === "/kb/pages/other#s", e?.outerHTML);
  e = one("item:it-a");
  ok("item: link goes to its page", href(e) === "/kb/pages/other#s", e?.outerHTML);
  e = one("item:it-b");
  ok("item: on the page itself is an anchor", href(e) === "#s", e?.outerHTML);

  const head = headerOf(/** @type {Element} */ (parseArticle(SRC)));
  const [date, people] = head.props;
  ok("header text values stay text", date[0] === "日付" && date[1] === "2026-12-01" && people[1] === "A さん、B と C", JSON.stringify(head.props.map((p) => p.slice(0, 2))));
  render(h("dl", null, head.props.map(([k, v, dd]) => h("div", null, h("dt", null, k), h("dd", null, dd ? renderInline(dd, ctx) : v)))), box);
  const dds = box.querySelectorAll("dd");
  ok("header date renders as text", dds[0]?.textContent === "2026-12-01" && !dds[0]?.querySelector("a"), dds[0]?.innerHTML);
  const as = [...(dds[1]?.querySelectorAll("a") || [])].map((a) => a.getAttribute("href"));
  ok("header links render as links", as.join(" ") === "/records/id/7 /kb/pages/other#s" && !!dds[1]?.querySelector("strong") &&
    dds[1]?.textContent === "A さん、B と C", dds[1]?.innerHTML);
  render(null, box);
  box.remove();
  return out;
}
