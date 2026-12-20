// Creating and organising pages on desktops (DESIGN §33.18): a new page from a type's
// skeleton, the page menu (access label, path, delete) and the attachments of the sources section.
// Thin forms over the pages routes of §33.11.
import { html, useState, useEffect, useRef } from "../lib.js";
import { toast } from "../components/toast.js";
import { pageTypes, createPage, pageMeta, deletePage, uploadAttachment, deleteAttachment, attachmentURL, itemIndex } from "./pages_api.js";
import { labelName, typeName, fmtDay } from "./page_util.js";
import { t } from "../i18n.js";
import { FolderDatalist, useFolderRows, folderExtras } from "../components/folderselect.js";

const ID_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;

/** A page id proposed from a title or path: ASCII words, else empty. */
export function suggestID(/** @type {string} */ s) {
  return (s || "").toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 64);
}

/** The new-page form: type, path, title, id, optional item. `onCreated(id)`; extra: folders known from sessions and mounts. */
export function NewPageDialog({ folder, onCreated, onClose, item: item0 = "", title: title0 = "", extra = /** @type {string[]} */ ([]) }) {
  const folders = useFolderRows(extra);
  const [types, setTypes] = useState(/** @type {any[]|null} */ (null));
  const [type, setType] = useState("concept");
  const [path, setPath] = useState(folder ? folder + "/" + title0 : title0);
  const [title, setTitle] = useState(title0);
  const [id, setID] = useState("");
  const [idTouched, setIDTouched] = useState(false);
  const [item, setItem] = useState(item0);
  const [items, setItems] = useState(/** @type {any[]} */ ([]));
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const first = useRef(/** @type {HTMLSelectElement|null} */ (null));
  useEffect(() => {
    pageTypes().then((r) => setTypes(r.types || []), (e) => setErr(e.message));
    itemIndex().then((m) => setItems([...m.values()]), () => {});
    if (first.current) first.current.focus();
  }, []);
  const leaf = path.split("/").filter(Boolean).pop() || "";
  const effTitle = title || leaf;
  const effID = idTouched ? id : id || suggestID(item || effTitle);
  const ty = (types || []).find((x) => x.name === type);
  const submit = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setErr("");
    if (!ID_RE.test(effID)) { setErr(t("kb.manage.bad_id")); return; }
    setBusy(true);
    try {
      const r = await createPage({ id: effID, path: path.replace(/\/+$/, ""), type, title: effTitle, item: item || undefined, summary: t("kb.home.new_page") });
      onCreated(r.page.id);
    } catch (ex) {
      setErr(/** @type {any} */ (ex).message);
      setBusy(false);
    }
  };
  return html`<div class="pg-dialog" role="dialog" aria-label=${t("kb.home.new_page")}><form class="pg-newpage" onSubmit=${submit}>
    <h2>${t("kb.home.new_page")}</h2>
    <label>${t("kb.session.col_kind")} <select ref=${first} value=${type} onChange=${(/** @type {any} */ e) => setType(e.currentTarget.value)}>
      ${(types || []).map((x) => html`<option value=${x.name}>${x.title || typeName(x.name)}${t("kb.paren", { x: x.name })}</option>`)}</select></label>
    ${ty && html`<p class="muted pg-np-skel">${t("kb.manage.skeleton")}${ty.skeleton.map((/** @type {any} */ s) => (s.heading || s.role) + (s.required ? "" : "?") + (s.repeat ? "*" : "")).join(t("kb.home.event_sep"))}</p>`}
    <label>${t("kb.manage.path")} <input required list="pg-np-folders" value=${path} placeholder=${t("kb.manage.path_ph")} onInput=${(/** @type {any} */ e) => setPath(e.currentTarget.value)} /></label>
    <${FolderDatalist} id="pg-np-folders" rows=${folders} />
    <label>${t("kb.manage.title")} <input value=${title} placeholder=${leaf || t("kb.manage.title_ph")} onInput=${(/** @type {any} */ e) => setTitle(e.currentTarget.value)} /></label>
    <label>ID <input value=${effID} pattern="[a-z0-9][a-z0-9\\-]{0,63}" onInput=${(/** @type {any} */ e) => { setID(e.currentTarget.value); setIDTouched(true); }} />
      <small class="muted">${t("kb.manage.id_note")}</small></label>
    <label>${t("kb.ostore.item")} <input list="pg-np-items" value=${item} placeholder=${t("kb.manage.item_ph")} onInput=${(/** @type {any} */ e) => setItem(e.currentTarget.value.trim())} /></label>
    <datalist id="pg-np-items">${items.slice(0, 400).map((it) => html`<option value=${it.id}>${it.ja || it.en}</option>`)}</datalist>
    ${err && html`<div class="pg-fix-err">${err}</div>`}
    <div class="pg-fix-bar"><button type="submit" disabled=${busy || !types}>${t("kb.manage.create")}</button>
      <button type="button" class="secondary" onClick=${onClose}>${t("kb.edit.cancel")}</button></div>
  </form></div>`;
}

/** The page header's menu: access label, move, delete. */
export function PageMenu({ app, page, label, onChanged }) {
  const [open, setOpen] = useState(false);
  const [moving, setMoving] = useState(false);
  const [path, setPath] = useState(page.path);
  const [err, setErr] = useState("");
  const folders = useFolderRows(folderExtras(app));
  const setLabel = async (/** @type {string} */ l) => {
    setErr("");
    try { await pageMeta(page.id, { label: l }); toast(t("kb.manage.label_set", { label: labelName(l) }), "info"); onChanged(); } catch (e) { setErr(/** @type {any} */ (e).message); }
  };
  const move = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setErr("");
    try { await pageMeta(page.id, { path: path.trim() }); setMoving(false); toast(t("kb.manage.moved", { path: path.trim() }), "info"); onChanged(); } catch (ex) { setErr(/** @type {any} */ (ex).message); }
  };
  const del = async () => {
    if (!confirm(t("kb.manage.delete_confirm", { title: page.title }))) return;
    try { await deletePage(page.id); toast(t("kb.manage.deleted", { name: page.title }), "info"); app.navigate("/kb"); } catch (e) { setErr(/** @type {any} */ (e).message); }
  };
  const own = (label && label.own) || page.label || "normal";
  return html`<span class="pg-menu">
    <button type="button" class="pg-menu-btn" aria-expanded=${open ? "true" : "false"} onClick=${() => setOpen(!open)}>${t("kb.page.title")} ▾</button>
    ${open && html`<div class="pg-menu-pop" role="menu">
      <div class="pg-menu-sec"><b>${t("kb.manage.ai_access")}</b>
        ${["normal", "ask", "never"].map((l) => html`<label><input type="radio" name="pg-label" checked=${own === l} onChange=${() => setLabel(l)} /> ${labelName(l)}</label>`)}
        ${label && label.effective && label.effective !== own && html`<small class="muted">${t("kb.manage.effective", { label: labelName(label.effective), reason: label.reason_ja || label.reason || t("kb.manage.by_branch") })}</small>`}
      </div>
      <div class="pg-menu-sec"><b>${t("kb.manage.path")}</b> <code>${page.path}</code>
        ${moving ? html`<form onSubmit=${move}><input list="pg-move-folders" value=${path} onInput=${(/** @type {any} */ e) => setPath(e.currentTarget.value)} />
          <${FolderDatalist} id="pg-move-folders" rows=${folders} />
          <button type="submit">${t("kb.manage.move")}</button> <button type="button" class="secondary" onClick=${() => setMoving(false)}>${t("kb.edit.cancel")}</button></form>`
          : html` <button type="button" class="link" onClick=${() => setMoving(true)}>${t("kb.manage.move_open")}</button>`}</div>
      <div class="pg-menu-sec"><button type="button" class="danger" onClick=${del}>${t("kb.manage.delete")}</button></div>
      ${err && html`<div class="pg-fix-err">${err}</div>`}
    </div>`}
  </span>`;
}

const kb = (/** @type {number} */ n) => n < 1024 ? n + " B" : n < 1 << 20 ? Math.round(n / 1024) + " KB" : (n / (1 << 20)).toFixed(1) + " MB";

/** Attachments at the end of the sources section: links, and on desktops upload and delete. */
export function Attachments({ page, list, editable, onChanged }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const input = useRef(/** @type {HTMLInputElement|null} */ (null));
  if (!list.length && !editable) return null;
  const upload = async () => {
    const f = input.current && input.current.files && input.current.files[0];
    if (!f) return;
    setBusy(true); setErr("");
    try { const a = await uploadAttachment(page.id, f); toast(t("kb.manage.attached", { name: a.name }), "info"); onChanged(); } catch (e) { setErr(/** @type {any} */ (e).message); }
    setBusy(false);
    if (input.current) input.current.value = "";
  };
  const del = async (/** @type {any} */ a) => {
    if (!confirm(t("kb.manage.att_delete_confirm", { name: a.name }))) return;
    try { await deleteAttachment(page.id, a.name); onChanged(); } catch (e) {
      const ex = /** @type {any} */ (e);
      setErr(ex.status === 409 ? t("kb.manage.att_linked") : ex.message);
    }
  };
  const copy = (/** @type {any} */ a) => {
    const s = `<a href="attachment:${a.name}">${a.name}</a>`;
    navigator.clipboard.writeText(s).then(() => toast(t("kb.manage.copied", { s }), "info"), () => toast(s, "info"));
  };
  return html`<div class="pg-attachments"><b>${t("kb.manage.attachments")}</b>
    ${list.length ? html`<ul>${list.map((/** @type {any} */ a) => html`<li><a class="pg-attach" href=${attachmentURL(page.id, a.name)} target="_blank" rel="noopener">${a.name}</a>
      <small class="muted"> ${a.mime} · ${kb(a.size)} · ${fmtDay(a.created_at)}</small>
      ${editable && html` <button type="button" class="link" onClick=${() => copy(a)}>${t("kb.manage.copy_link")}</button> <button type="button" class="link danger" onClick=${() => del(a)}>${t("kb.manage.att_delete")}</button>`}</li>`)}</ul>`
      : html` <small class="muted">${t("kb.none")}</small>`}
    ${editable && html`<div class="pg-att-up"><input type="file" ref=${input} onChange=${upload} disabled=${busy} aria-label=${t("kb.manage.att_add")} /></div>`}
    ${err && html`<div class="pg-fix-err">${err}</div>`}
  </div>`;
}
