// The title row of the Details panel (DESIGN §41.8): edit and save the title, or ask the
// digest model for a suggestion that fills the field; nothing is saved without Save.
import { html, useState, useEffect } from "../lib.js";
import { api } from "../api.js";
import { t } from "../i18n.js";

/** @param {{s:any, canSuggest:boolean, onSave:(title:string)=>any}} p */
export function TitleRow({ s, canSuggest, onSave }) {
  const [draft, setDraft] = useState(s.title || "");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  // a title changed elsewhere (top bar, another tab) replaces an untouched field
  const [base, setBase] = useState(s.title || "");
  useEffect(() => {
    if (draft === base) setDraft(s.title || "");
    setBase(s.title || "");
  }, [s.id, s.title]);
  const dirty = draft.trim() !== (s.title || "");
  const suggest = async () => {
    setBusy(true);
    setErr("");
    try {
      const r = await api("POST", `/api/sessions/${encodeURIComponent(s.id)}/title/suggest`);
      setDraft(r.title || "");
    } catch (e) { setErr(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const save = async (/** @type {Event} */ e) => {
    e.preventDefault();
    if (!dirty || !draft.trim()) return;
    setErr("");
    await onSave(draft.trim());
  };
  return html`<form class="title-row" onSubmit=${save}>
    <label class="k" for=${"title-" + s.id}>${t("session.title")}</label>
    <input id=${"title-" + s.id} class="title-field" maxlength="120" value=${draft} disabled=${busy}
      onInput=${(/** @type {any} */ e) => setDraft(e.currentTarget.value)} />
    <div class="title-buttons">
      ${dirty && html`<button type="submit" class="small-btn" disabled=${busy || !draft.trim()}>${t("session.title_save")}</button>
        <button type="button" class="secondary small-btn" disabled=${busy} onClick=${() => { setDraft(s.title || ""); setErr(""); }}>${t("session.title_discard")}</button>`}
      ${canSuggest && html`<button type="button" class="secondary small-btn title-suggest" disabled=${busy} title=${t("session.title_suggest_title")}
        onClick=${suggest}>${busy ? t("session.title_suggesting") : t("session.title_suggest")}</button>`}
    </div>
    ${err && html`<div class="err-text small">${err}</div>`}
  </form>`;
}
