// A chat's knowledge scope (DESIGN §35): what the hub's knowledge tools may read and
// write in it. Used by the new-chat form and the details panel.
import { html, useState, useEffect } from "../lib.js";
import { api, get } from "../api.js";
import { toast } from "./toast.js";
import { t, fmtList } from "../i18n.js";

/** The modes as [id, name, help], in the current locale. */
export const scopeModes = () => [
  ["normal", t("scope.normal"), t("scope.normal_help")],
  ["restricted", t("scope.restricted"), t("scope.restricted_help")],
  ["none", t("scope.none"), t("scope.none_help")],
  ["unrecorded", t("scope.unrecorded"), t("scope.unrecorded_help")],
];

/** "Normal", "Restricted: weight, map os", … */
export function scopeText(/** @type {any} */ sc) {
  if (!sc) return t("scope.normal");
  const m = scopeModes().find((x) => x[0] === sc.mode);
  const name = m ? m[1] : sc.mode;
  if (sc.mode !== "restricted") return name;
  const parts = [...(sc.record_types || []), ...(sc.maps || []).map((x) => t("scope.map", { id: x })), ...(sc.paths || [])];
  return t("scope.restricted_list", { name, list: parts.length ? fmtList(parts) : t("scope.empty") });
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
    <legend>${t("scope.title")}</legend>
    ${scopeModes().map(([v, label, help]) => html`<label key=${v} class=${"scope-opt" + (scope.mode === v ? " on" : "")}>
      <input type="radio" name="scope" value=${v} checked=${scope.mode === v} onChange=${() => set({ mode: v })} />
      <span><strong>${label}</strong> <span class="muted">${help}</span></span></label>`)}
    ${scope.mode === "restricted" && html`<div class="scope-lists">
      ${records && html`<div class="scope-types"><span class="muted small">${t("scope.types")}</span>
        ${types === null ? html`<span class="muted small"> ${t("kb.loading")}</span>` : types.map((ty) => html`<label key=${ty.name} class="scope-type">
          <input type="checkbox" checked=${chosen.includes(ty.name)}
            onChange=${(e) => set({ record_types: e.currentTarget.checked ? [...chosen, ty.name] : chosen.filter((x) => x !== ty.name) })} />
          ${ty.icon ? ty.icon + " " : ""}${ty.title || ty.name}</label>`)}</div>`}
      <label title=${t("scope.maps_title")}>${t("scope.maps")}
        <input value=${(scope.maps || []).join(", ")} onChange=${(e) => set({ maps: list(e.currentTarget.value) })} /></label>
      <label title=${t("scope.folders_title")}>${t("scope.folders")}
        <input value=${(scope.paths || []).join(", ")} placeholder="/notes/health" onChange=${(e) => set({ paths: list(e.currentTarget.value) })} /></label>
    </div>`}
    ${scope.mode === "unrecorded" && html`<p class="notice unrecorded-note">${t("scope.unrecorded_note")}</p>`}
  </fieldset>`;
}

/** The panel's scope row with an editor (inside a panel section); saving PATCHes the session. */
export function ScopeSection({ s, records, onSaved }) {
  const [edit, setEdit] = useState(/** @type {any} */ (null));
  const save = async () => {
    try {
      const r = await api("PATCH", `/api/sessions/${s.id}`, { scope: edit });
      setEdit(null);
      onSaved(r.session);
      toast(t("scope.saved", { scope: scopeText(r.session.scope) }), "info");
    } catch (e) { toast(e.message); }
  };
  const body = html`${edit ? html`<${ScopeFields} scope=${edit} onChange=${setEdit} records=${records} />
        <div class="row-btns"><button type="button" onClick=${save}>${t("kb.edit.save")}</button>
          <button type="button" class="secondary" onClick=${() => setEdit(null)}>${t("kb.edit.cancel")}</button></div>`
      : html`<div class=${s.scope && s.scope.mode === "unrecorded" ? "scope-now unrec" : "scope-now"}>${scopeText(s.scope)}</div>
        <button type="button" class="secondary small-btn" onClick=${() => setEdit({ mode: "normal", ...(s.scope || {}) })}>${t("scope.change")}</button>`}`;
  return html`<div class="scope-panel">${body}</div>`;
}
