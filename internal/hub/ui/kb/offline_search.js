// Local search over the pages kept on this device (DESIGN §33.22): ids, titles, paths,
// headings, leads and section text, extracted when a page is stored; an in-memory list rebuilt when the
// store changes; substring matching after NFKC and lower case (works for Japanese).
import { entriesOf, generation } from "./offline.js";

const norm = (/** @type {string} */ s) => (s || "").normalize("NFKC").toLowerCase().replace(/\s+/g, " ");

/**
 * The searchable text of a page document (GET /api/kb/pages/{id}): stored next to it so
 * the index never parses HTML again. Each section's own text, without nested sections.
 */
export function docOf(/** @type {any} */ d) {
  const p = d.page || {};
  /** @type {{id: string, heading: string, text: string}[]} */
  const secs = [];
  try {
    const doc = new DOMParser().parseFromString(p.html || "", "text/html");
    for (const s of doc.querySelectorAll("section[id]")) {
      const h = s.querySelector(":scope > h1, :scope > h2, :scope > h3, :scope > h4, :scope > h5, :scope > h6");
      const parts = [];
      for (const c of s.children) {
        if (c.tagName === "SECTION" || c === h || c.tagName === "TEMPLATE" || c.tagName === "SCRIPT") continue;
        parts.push(c.textContent || "");
      }
      secs.push({ id: s.id, heading: (h && h.textContent || "").trim(), text: parts.join(" ").replace(/\s+/g, " ").trim() });
    }
  } catch (e) { /* no DOMParser: titles only */ }
  return { search: { title: p.title || "", path: p.path || "", lead: p.lead || "", label: p.label || "", sections: secs } };
}

/** @type {{gen: number, rows: any[]}|null} */
let index = null;

async function rows() {
  const g = generation();
  if (index && index.gen === g) return index.rows;
  const es = await entriesOf("page");
  const out = [];
  for (const e of es) {
    const s = e.search;
    if (!s) continue;
    const pid = e.key;
    out.push({ page_id: pid, path: s.path, title: s.title, lead: s.lead, label: s.label, section_id: "", heading: "", hay: norm(s.title + " " + s.lead + " " + s.path + " " + pid), text: s.lead });
    for (const x of s.sections) out.push({ page_id: pid, path: s.path, title: s.title, lead: s.lead, label: s.label, section_id: x.id, heading: x.heading,
      hay: norm(x.heading + " " + x.text), text: x.text });
  }
  index = { gen: g, rows: out };
  return out;
}

/** Hits shaped like GET /api/kb/search: {hits: [{page_id, path, title, lead, section_id, heading, label, snippet}], local: true}. */
export async function localSearch(/** @type {string} */ q, prefix = "", limit = 30) {
  const terms = norm(q).split(" ").filter(Boolean);
  if (!terms.length) return { hits: [], local: true };
  const hits = [];
  const seen = new Set();
  for (const r of await rows()) {
    if (prefix && !(r.path === prefix || r.path.startsWith(prefix + "/"))) continue;
    if (!terms.every((t) => r.hay.includes(t) || norm(r.title).includes(t))) continue;
    const key = r.page_id + "#" + r.section_id;
    if (seen.has(key)) continue;
    seen.add(key);
    const i = norm(r.text).indexOf(terms[0]);
    const snippet = i < 0 ? "" : (i > 30 ? "…" : "") + r.text.slice(Math.max(0, i - 30), i + 50) + (i + 50 < r.text.length ? "…" : "");
    hits.push({ page_id: r.page_id, path: r.path, title: r.title, lead: r.lead, section_id: r.section_id, heading: r.heading || r.title, label: r.label, snippet });
    if (hits.length >= limit) break;
  }
  return { hits, local: true };
}
