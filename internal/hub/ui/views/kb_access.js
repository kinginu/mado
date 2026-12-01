// /kb/access: what models may read (DESIGN §33.9, §33.19): record type labels, map
// branch labels, provider rules and the read audit. Owned by the ai-tools track.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import { getAccess, setTypeLabel, getBranches, setBranchLabel, setProviderRule, getAudit } from "../kb/access_api.js";

import { LABEL_JA, RECORD_TYPE_JA, eventSummary } from "../kb/page_util.js";
const LABEL_HELP = [
  ["normal", "通常", "モデルはそのまま読める．読んだことは記録に残る．"],
  ["ask", "要承認", "モデルが読もうとすると承認カードが出る．許可は 1 回かこのセッションの間．"],
  ["never", "AI 不可", "どのモデルにも渡さない．検索にも一覧にも出ず，モデルからは存在しないのと同じに見える．"],
];

const fmt = (/** @type {number} */ ms) => new Date(ms).toLocaleString("ja-JP", { month: "numeric", day: "numeric", hour: "2-digit", minute: "2-digit" });

function LabelSelect({ value, onChange, inherit }) {
  return html`<select class="kba-sel" value=${value} onChange=${(/** @type {any} */ e) => onChange(e.currentTarget.value)}>
    ${inherit && html`<option value="">${inherit}</option>`}
    ${["normal", "ask", "never"].filter((l) => !(inherit && l === "normal")).map((l) => html`<option value=${l}>${LABEL_JA[l]}</option>`)}
  </select>`;
}

function Types({ types, reload }) {
  const set = (/** @type {string} */ type, /** @type {string} */ label) =>
    setTypeLabel(type, label).then(reload, (/** @type {any} */ e) => toast(e.message));
  if (!types.length) return html`<p class="muted">記録の種類はまだない．</p>`;
  return html`<table class="kba-table"><thead><tr><th scope="col">種類</th><th scope="col">ラベル</th><th scope="col"></th></tr></thead><tbody>
    ${types.map((/** @type {any} */ t) => html`<tr key=${t.type}><th scope="row">${RECORD_TYPE_JA[t.type] || t.title || t.type} <span class="muted">${t.type}</span></th>
      <td><${LabelSelect} value=${t.label} onChange=${(/** @type {string} */ l) => set(t.type, l)} /></td>
      <td>${t.stored ? html`<button type="button" class="kba-link" onClick=${() => set(t.type, "")}>既定（${LABEL_JA[t.default]}）に戻す</button>`
        : html`<span class="muted">既定</span>`}</td></tr>`)}
  </tbody></table>`;
}

function Branches({ maps }) {
  const [map, setMap] = useState(maps.length ? maps[0].id : "");
  const [rows, setRows] = useState(/** @type {any[]|null} */ (null));
  const load = useCallback(() => { if (map) getBranches(map).then((r) => setRows(r.branches || []), (e) => toast(e.message)); }, [map]);
  useEffect(load, [load]);
  if (!maps.length) return html`<p class="muted">地図はまだない．</p>`;
  const set = (/** @type {string} */ item, /** @type {string} */ label) =>
    setBranchLabel(map, item, label).then(load, (/** @type {any} */ e) => toast(e.message));
  return html`<div class="kba-branches">
    <label class="kba-pick">地図 <select value=${map} onChange=${(/** @type {any} */ e) => { setRows(null); setMap(e.currentTarget.value); }}>
      ${maps.map((/** @type {any} */ m) => html`<option value=${m.id}>${m.title_ja || m.id}</option>`)}</select></label>
    <p class="muted kba-note">枝に付けたラベルはその下のすべての項目に及び，下で緩めることはできない．ページのラベルは，それが説明する項目のどこかの枝で一番厳しいものになる．</p>
    ${!rows ? html`<p class="muted">読み込み中…</p>` : html`<ul class="kba-tree">
      ${rows.map((/** @type {any} */ b) => html`<li key=${b.item} class=${"kba-node kba-" + b.effective}>
        <span class="kba-indent" aria-hidden="true">${"　".repeat(Math.min(b.depth, 8))}</span>
        <span class="kba-label">${b.ja || b.en || b.item}</span>
        ${b.effective !== "normal" && !b.own && html`<span class="kba-inh">${LABEL_JA[b.effective]}（上から）</span>`}
        <${LabelSelect} value=${b.own} inherit="—" onChange=${(/** @type {string} */ l) => set(b.item, l)} />
      </li>`)}</ul>`}
  </div>`;
}

function Rules({ acc, reload }) {
  const providers = [{ id: "*", kind: "all", models: [], hosts: [] }, ...acc.providers];
  const rows = [{ kind: "label", subject: "ask", name: "「要承認」のもの" }, { kind: "label", subject: "normal", name: "「通常」のもの" },
    ...acc.type_labels.map((/** @type {any} */ t) => ({ kind: "record_type", subject: t.type, name: "記録: " + (RECORD_TYPE_JA[t.type] || t.title || t.type) }))];
  const rule = (/** @type {string} */ p, /** @type {any} */ r) => (acc.provider_rules.find((/** @type {any} */ x) => x.provider === p && x.subject_kind === r.kind && x.subject === r.subject) || {}).effect || "";
  const set = (/** @type {string} */ provider, /** @type {any} */ r, /** @type {string} */ effect) =>
    setProviderRule({ provider, subject_kind: r.kind, subject: r.subject, effect }).then(reload, (/** @type {any} */ e) => toast(e.message));
  return html`<div class="kba-scroll"><table class="kba-table kba-matrix">
    <thead><tr><th scope="col">対象</th>${providers.map((p) => html`<th scope="col" title=${[...p.models, ...p.hosts].join("\n")}>
      ${p.id === "*" ? "すべて" : p.id}${p.models.length > 0 && html`<div class="muted kba-models">${p.models.join(", ")}</div>`}</th>`)}</tr></thead>
    <tbody>${rows.map((r) => html`<tr key=${r.kind + r.subject}><th scope="row">${r.name}</th>
      ${providers.map((p) => html`<td><select class=${"kba-sel kba-eff-" + (rule(p.id, r) || "none")} value=${rule(p.id, r)}
        onChange=${(/** @type {any} */ e) => set(p.id, r, e.currentTarget.value)}>
        <option value="">ラベルどおり</option><option value="ask">要承認</option><option value="never">AI 不可</option></select></td>`)}</tr>`)}
    </tbody></table></div>`;
}

function Audit() {
  const [st, setSt] = useState(/** @type {any} */ (null));
  useEffect(() => { getAudit(50).then(setSt, (e) => toast(e.message)); }, []);
  if (!st) return html`<p class="muted">読み込み中…</p>`;
  if (!st.reads.length) return html`<p class="muted">モデルはまだ何も読んでいない．</p>`;
  return html`<div class="kba-scroll"><table class="kba-table kba-audit"><thead><tr><th scope="col">日時</th><th scope="col">ページ</th>
    <th scope="col">節</th><th scope="col">セッション</th><th scope="col">モデル</th><th scope="col">プロバイダ</th></tr></thead><tbody>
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
  return html`<${Page} app=${app} title="モデルに渡すもの" wide=${true}>
    <div class="kba" onClick=${onClick}>
      ${err && html`<div class="kb-error">${err}</div>`}
      <section class="kba-sec"><h2>ラベル</h2>
        <dl class="kba-help">${LABEL_HELP.map(([k, ja, d]) => html`<div key=${k}><dt class=${"kba-chip kba-" + k}>${ja}</dt><dd>${d}</dd></div>`)}</dl>
        <p class="muted kba-note">判断の順は，セッションの範囲 → ラベル → プロバイダの規則．規則は締めるだけで，ラベルを緩めることはない．
          ページのラベルはページ側で，セッションの範囲は各セッションのパネル（範囲を変える）で変える．</p></section>
      ${acc && html`
        <section class="kba-sec"><h2>記録の種類</h2><${Types} types=${acc.type_labels} reload=${reload} /></section>
        <section class="kba-sec"><h2>地図の枝</h2><${Branches} maps=${acc.maps} /></section>
        <section class="kba-sec"><h2>プロバイダの規則</h2>
          <p class="muted kba-note">セッションのモデルを動かす相手ごとに，ラベルや記録の種類を締める．たとえば外部の open-weight の相手に「要承認」のものを渡さない．</p>
          <${Rules} acc=${acc} reload=${reload} /></section>`}
      <section class="kba-sec"><h2>モデルが読んだもの</h2><${Audit} /></section>
    </div>
  </${Page}>`;
}
