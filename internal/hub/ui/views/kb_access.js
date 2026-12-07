// /kb/access: what models may read (DESIGN §33.9, §33.19): record type labels, map
// branch labels, provider rules and the read audit. Owned by the ai-tools track.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import { getAccess, setTypeLabel, getBranches, setBranchLabel, setProviderRule, getAudit } from "../kb/access_api.js";

import { labelName, recordTypeName, eventSummary } from "../kb/page_util.js";
import { t, fmtDate } from "../i18n.js";
const labelHelp = () => [
  ["normal", t("kb.access.help_normal")],
  ["ask", t("kb.access.help_ask")],
  ["never", t("kb.access.help_never")],
];

const fmt = (/** @type {number} */ ms) => fmtDate(ms, { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" });

function LabelSelect({ value, onChange, inherit }) {
  return html`<select class="kba-sel" value=${value} onChange=${(/** @type {any} */ e) => onChange(e.currentTarget.value)}>
    ${inherit && html`<option value="">${inherit}</option>`}
    ${["normal", "ask", "never"].filter((l) => !(inherit && l === "normal")).map((l) => html`<option value=${l}>${labelName(l)}</option>`)}
  </select>`;
}

function Types({ types, reload }) {
  const set = (/** @type {string} */ type, /** @type {string} */ label) =>
    setTypeLabel(type, label).then(reload, (/** @type {any} */ e) => toast(e.message));
  if (!types.length) return html`<p class="muted">${t("kb.access.no_types")}</p>`;
  return html`<table class="kba-table"><thead><tr><th scope="col">${t("kb.session.col_kind")}</th><th scope="col">${t("kb.access.label")}</th><th scope="col"></th></tr></thead><tbody>
    ${types.map((/** @type {any} */ x) => html`<tr key=${x.type}><th scope="row">${recordTypeName(x.type) || x.title || x.type} <span class="muted">${x.type}</span></th>
      <td><${LabelSelect} value=${x.label} onChange=${(/** @type {string} */ l) => set(x.type, l)} /></td>
      <td>${x.stored ? html`<button type="button" class="kba-link" onClick=${() => set(x.type, "")}>${t("kb.access.reset", { label: labelName(x.default) })}</button>`
        : html`<span class="muted">${t("kb.access.default")}</span>`}</td></tr>`)}
  </tbody></table>`;
}

function Branches({ maps }) {
  const [map, setMap] = useState(maps.length ? maps[0].id : "");
  const [rows, setRows] = useState(/** @type {any[]|null} */ (null));
  const load = useCallback(() => { if (map) getBranches(map).then((r) => setRows(r.branches || []), (e) => toast(e.message)); }, [map]);
  useEffect(load, [load]);
  if (!maps.length) return html`<p class="muted">${t("kb.access.no_maps")}</p>`;
  const set = (/** @type {string} */ item, /** @type {string} */ label) =>
    setBranchLabel(map, item, label).then(load, (/** @type {any} */ e) => toast(e.message));
  return html`<div class="kba-branches">
    <label class="kba-pick">${t("kb.page.mapref")} <select value=${map} onChange=${(/** @type {any} */ e) => { setRows(null); setMap(e.currentTarget.value); }}>
      ${maps.map((/** @type {any} */ m) => html`<option value=${m.id}>${m.title_ja || m.id}</option>`)}</select></label>
    <p class="muted kba-note">${t("kb.access.branch_note")}</p>
    ${!rows ? html`<p class="muted">${t("kb.loading")}</p>` : html`<ul class="kba-tree">
      ${rows.map((/** @type {any} */ b) => html`<li key=${b.item} class=${"kba-node kba-" + b.effective}>
        <span class="kba-indent" aria-hidden="true">${"　".repeat(Math.min(b.depth, 8))}</span>
        <span class="kba-label">${b.ja || b.en || b.item}</span>
        ${b.effective !== "normal" && !b.own && html`<span class="kba-inh">${t("kb.access.inherited", { label: labelName(b.effective) })}</span>`}
        <${LabelSelect} value=${b.own} inherit="—" onChange=${(/** @type {string} */ l) => set(b.item, l)} />
      </li>`)}</ul>`}
  </div>`;
}

function Rules({ acc, reload }) {
  const providers = [{ id: "*", kind: "all", models: [], hosts: [] }, ...acc.providers];
  const rows = [{ kind: "label", subject: "ask", name: t("kb.access.labelled", { label: labelName("ask") }) }, { kind: "label", subject: "normal", name: t("kb.access.labelled", { label: labelName("normal") }) },
    ...acc.type_labels.map((/** @type {any} */ x) => ({ kind: "record_type", subject: x.type, name: t("kb.access.record", { type: recordTypeName(x.type) || x.title || x.type }) }))];
  const rule = (/** @type {string} */ p, /** @type {any} */ r) => (acc.provider_rules.find((/** @type {any} */ x) => x.provider === p && x.subject_kind === r.kind && x.subject === r.subject) || {}).effect || "";
  const set = (/** @type {string} */ provider, /** @type {any} */ r, /** @type {string} */ effect) =>
    setProviderRule({ provider, subject_kind: r.kind, subject: r.subject, effect }).then(reload, (/** @type {any} */ e) => toast(e.message));
  return html`<div class="kba-scroll"><table class="kba-table kba-matrix">
    <thead><tr><th scope="col">${t("kb.access.subject")}</th>${providers.map((p) => html`<th scope="col" title=${[...p.models, ...p.hosts].join("\n")}>
      ${p.id === "*" ? t("kb.home.all") : p.id}${p.models.length > 0 && html`<div class="muted kba-models">${p.models.join(", ")}</div>`}</th>`)}</tr></thead>
    <tbody>${rows.map((r) => html`<tr key=${r.kind + r.subject}><th scope="row">${r.name}</th>
      ${providers.map((p) => html`<td><select class=${"kba-sel kba-eff-" + (rule(p.id, r) || "none")} value=${rule(p.id, r)}
        onChange=${(/** @type {any} */ e) => set(p.id, r, e.currentTarget.value)}>
        <option value="">${t("kb.access.as_labelled")}</option><option value="ask">${labelName("ask")}</option><option value="never">${labelName("never")}</option></select></td>`)}</tr>`)}
    </tbody></table></div>`;
}

function Audit() {
  const [st, setSt] = useState(/** @type {any} */ (null));
  useEffect(() => { getAudit(50).then(setSt, (e) => toast(e.message)); }, []);
  if (!st) return html`<p class="muted">${t("kb.loading")}</p>`;
  if (!st.reads.length) return html`<p class="muted">${t("kb.access.no_reads")}</p>`;
  return html`<div class="kba-scroll"><table class="kba-table kba-audit"><thead><tr><th scope="col">${t("kb.access.col_when")}</th><th scope="col">${t("kb.page.title")}</th>
    <th scope="col">${t("kb.session.col_section")}</th><th scope="col">${t("kb.cite.session")}</th><th scope="col">${t("kb.access.col_model")}</th><th scope="col">${t("kb.access.col_provider")}</th></tr></thead><tbody>
    ${st.reads.map((/** @type {any} */ r) => html`<tr key=${r.id}><td class="kba-nowrap">${fmt(r.at)}</td>
      <td><a href=${"/kb/pages/" + encodeURIComponent(r.page_id)}>${r.title || r.page_id}</a></td>
      <td class="muted">${(r.sections || []).join(" ")}${r.summary && html`<div class="kba-sum">${eventSummary(r.summary)}</div>`}</td>
      <td>${r.session_id && html`<a href=${"/kb/sessions/" + encodeURIComponent(r.session_id)}>${st.sessions[r.session_id] || r.session_id.slice(0, 8)}</a>`}</td>
      <td>${r.model}</td><td>${r.provider}</td></tr>`)}
  </tbody></table></div>`;
}

export function KBAccessView({ app }) {
  const [acc, setAcc] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  const reload = useCallback(() => getAccess().then(setAcc, (e) => setErr(e.message)), []);
  useEffect(() => { reload(); }, [reload]);
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    const href = a && a.getAttribute("href");
    if (!a || !href || !href.startsWith("/") || e.button !== 0 || e.metaKey || e.ctrlKey) return;
    e.preventDefault();
    app.navigate(href);
  };
  return html`<${Page} app=${app} title=${t("kb.access.title")} wide=${true}>
    <div class="kba" onClick=${onClick}>
      ${err && html`<div class="kb-error">${err}</div>`}
      <section class="kba-sec"><h2>${t("kb.access.labels")}</h2>
        <dl class="kba-help">${labelHelp().map(([k, d]) => html`<div key=${k}><dt class=${"kba-chip kba-" + k}>${labelName(k)}</dt><dd>${d}</dd></div>`)}</dl>
        <p class="muted kba-note">${t("kb.access.order_note")}</p></section>
      ${acc && html`
        <section class="kba-sec"><h2>${t("kb.access.types")}</h2><${Types} types=${acc.type_labels} reload=${reload} /></section>
        <section class="kba-sec"><h2>${t("kb.access.branches")}</h2><${Branches} maps=${acc.maps} /></section>
        <section class="kba-sec"><h2>${t("kb.access.rules")}</h2>
          <p class="muted kba-note">${t("kb.access.rules_note")}</p>
          <${Rules} acc=${acc} reload=${reload} /></section>`}
      <section class="kba-sec"><h2>${t("kb.access.reads")}</h2><${Audit} /></section>
    </div>
  </${Page}>`;
}
