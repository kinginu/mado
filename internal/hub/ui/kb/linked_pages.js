// The pages that link a record with record:N (DESIGN §41.4): a person's meetings, shown
// in the people list and on the record's detail.
import { html, useState, useEffect } from "../lib.js";
import { get } from "../api.js";
import { TypeGlyph } from "./nav_parts.js";
import { t, fmtDate } from "../i18n.js";

/** The pages that link a record (a person's meetings), newest first. */
export function LinkedPages({ id }) {
  const [ps, setPs] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => { get("/api/kb/records/" + id + "/pages").then((r) => setPs(r.pages || []), () => setPs([])); }, [id]);
  if (!ps || !ps.length) return null;
  return html`<div class="tn-linked"><div class="small muted">${t("tree.linked_pages")}</div><ul>${ps.map((p) => html`<li key=${p.id}>
    <a href=${"/kb/pages/" + encodeURIComponent(p.id)}><${TypeGlyph} type=${p.type} />${p.title}</a>
    <span class="muted small"> ${p.date || fmtDate(p.updated_at)}</span></li>`)}</ul></div>`;
}

