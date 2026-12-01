// A chat's knowledge scope (DESIGN §35): what the hub's knowledge tools may read and
// write in it. Used by the new-chat form and the details panel.
import { html, useState, useEffect } from "../lib.js";
import { api, get } from "../api.js";
import { toast } from "./toast.js";

export const scopeModes = [
  ["normal", "通常", "知識の道具はすべてを見られる（ラベルの範囲で）"],
  ["restricted", "範囲指定", "下に挙げた記録の種類，地図，フォルダだけ"],
  ["none", "参照なし", "この会話では知識の道具を使わない"],
  ["unrecorded", "記録しない", "知識の道具なし，要約なし，ほかの会話からも見つからない"],
];

/** "通常", "範囲指定：weight，地図 os", … */
export function scopeText(/** @type {any} */ sc) {
  if (!sc) return "通常";
  const m = scopeModes.find((x) => x[0] === sc.mode);
  const name = m ? m[1] : sc.mode;
  if (sc.mode !== "restricted") return name;
  const parts = [...(sc.record_types || []), ...(sc.maps || []).map((x) => "地図 " + x), ...(sc.paths || [])];
  return `${name}：${parts.length ? parts.join("，") : "なし"}`;
}

const list = (/** @type {string} */ v) => v.split(",").map((x) => x.trim()).filter(Boolean);

/**
 * The mode as radio rows, and for restricted the record types (checkboxes from the
 * user's types) and the maps and folder prefixes (comma lists, for the knowledge tools).
 */
export function ScopeFields({ scope, onChange, records }) {
  const [types, setTypes] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => {
    if (records && scope.mode === "restricted" && types === null) {
      get("/api/record-types").then((r) => setTypes(r.types || []), () => setTypes([]));
    }
  }, [scope.mode]);
  const set = (/** @type {any} */ patch) => onChange({ ...scope, ...patch });
  const chosen = scope.record_types || [];
  return html`<fieldset class="scope-fields">
    <legend>知識の範囲</legend>
    ${scopeModes.map(([v, label, help]) => html`<label key=${v} class=${"scope-opt" + (scope.mode === v ? " on" : "")}>
      <input type="radio" name="scope" value=${v} checked=${scope.mode === v} onChange=${() => set({ mode: v })} />
      <span><strong>${label}</strong> <span class="muted">${help}</span></span></label>`)}
    ${scope.mode === "restricted" && html`<div class="scope-lists">
      ${records && html`<div class="scope-types"><span class="muted small">記録の種類</span>
        ${types === null ? html`<span class="muted small"> 読み込み中…</span>` : types.map((t) => html`<label key=${t.name} class="scope-type">
          <input type="checkbox" checked=${chosen.includes(t.name)}
            onChange=${(e) => set({ record_types: e.currentTarget.checked ? [...chosen, t.name] : chosen.filter((x) => x !== t.name) })} />
          ${t.icon ? t.icon + " " : ""}${t.title || t.name}</label>`)}</div>`}
      <label>地図（id をカンマ区切りで）
        <input value=${(scope.maps || []).join(", ")} onChange=${(e) => set({ maps: list(e.currentTarget.value) })} /></label>
      <label>フォルダ（/notes/health のような場所の前方一致，カンマ区切り）
        <input value=${(scope.paths || []).join(", ")} onChange=${(e) => set({ paths: list(e.currentTarget.value) })} /></label>
    </div>`}
    ${scope.mode === "unrecorded" && html`<p class="notice unrecorded-note">記録しない会話は知識に跡を残さない：
      要約は作られず，ほかの会話からの検索にも出ない．会話そのものは消すまで mado に残る．</p>`}
  </fieldset>`;
}

/** The panel's scope row with an editor; saving PATCHes the session. */
export function ScopeSection({ s, records, onSaved }) {
  const [edit, setEdit] = useState(/** @type {any} */ (null));
  const save = async () => {
    try {
      const r = await api("PATCH", `/api/sessions/${s.id}`, { scope: edit });
      setEdit(null);
      onSaved(r.session);
      toast("知識の範囲：" + scopeText(r.session.scope), "info");
    } catch (e) { toast(e.message); }
  };
  return html`<section class="scope-panel">
    <h3>知識の範囲</h3>
    ${edit ? html`<${ScopeFields} scope=${edit} onChange=${setEdit} records=${records} />
        <div class="row-btns"><button type="button" onClick=${save}>保存</button>
          <button type="button" class="secondary" onClick=${() => setEdit(null)}>取消</button></div>`
      : html`<div class=${s.scope && s.scope.mode === "unrecorded" ? "scope-now unrec" : "scope-now"}>${scopeText(s.scope)}</div>
        <button type="button" class="secondary small-btn" onClick=${() => setEdit({ mode: "normal", ...(s.scope || {}) })}>変える</button>`}
  </section>`;
}
