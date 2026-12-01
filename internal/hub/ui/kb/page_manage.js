// Creating and organising pages on desktops (DESIGN §33.18): a new page from a type's
// skeleton, the page menu (access label, path, delete) and the attachments of 出典.
// Thin forms over the pages routes of §33.11.
import { html, useState, useEffect, useRef } from "../lib.js";
import { toast } from "../components/toast.js";
import { pageTypes, createPage, pageMeta, deletePage, uploadAttachment, deleteAttachment, attachmentURL, itemIndex } from "./pages_api.js";
import { LABEL_JA, TYPE_JA, fmtDay } from "./page_util.js";

const ID_RE = /^[a-z0-9][a-z0-9-]{0,63}$/;

/** A page id proposed from a title or path: ASCII words, else empty. */
export function suggestID(/** @type {string} */ s) {
  return (s || "").toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 64);
}

/** The new-page form: type, path, title, id, optional item. `onCreated(id)`. */
export function NewPageDialog({ folder, onCreated, onClose, item: item0 = "", title: title0 = "" }) {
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
  const t = (types || []).find((x) => x.name === type);
  const submit = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setErr("");
    if (!ID_RE.test(effID)) { setErr("ID は英小文字・数字・ハイフン（例 tlb-miss）"); return; }
    setBusy(true);
    try {
      const r = await createPage({ id: effID, path: path.replace(/\/+$/, ""), type, title: effTitle, item: item || undefined, summary: "新しいページ" });
      onCreated(r.page.id);
    } catch (ex) {
      setErr(/** @type {any} */ (ex).message);
      setBusy(false);
    }
  };
  return html`<div class="pg-dialog" role="dialog" aria-label="新しいページ"><form class="pg-newpage" onSubmit=${submit}>
    <h2>新しいページ</h2>
    <label>種類 <select ref=${first} value=${type} onChange=${(/** @type {any} */ e) => setType(e.currentTarget.value)}>
      ${(types || []).map((x) => html`<option value=${x.name}>${x.title || TYPE_JA[x.name] || x.name}（${x.name}）</option>`)}</select></label>
    ${t && html`<p class="muted pg-np-skel">節（? は任意，* は繰り返し）：${t.skeleton.map((/** @type {any} */ s) => (s.heading || s.role) + (s.required ? "" : "?") + (s.repeat ? "*" : "")).join("・")}</p>`}
    <label>パス <input required value=${path} placeholder="講義/CS6290/仮想記憶/TLB" onInput=${(/** @type {any} */ e) => setPath(e.currentTarget.value)} /></label>
    <label>題名 <input value=${title} placeholder=${leaf || "パスの最後の部分"} onInput=${(/** @type {any} */ e) => setTitle(e.currentTarget.value)} /></label>
    <label>ID <input value=${effID} pattern="[a-z0-9][a-z0-9\\-]{0,63}" onInput=${(/** @type {any} */ e) => { setID(e.currentTarget.value); setIDTouched(true); }} />
      <small class="muted">変わらない識別子（page:ID のリンクに使う）</small></label>
    <label>項目 <input list="pg-np-items" value=${item} placeholder="（任意）このページが説明する項目の ID" onInput=${(/** @type {any} */ e) => setItem(e.currentTarget.value.trim())} /></label>
    <datalist id="pg-np-items">${items.slice(0, 400).map((it) => html`<option value=${it.id}>${it.ja || it.en}</option>`)}</datalist>
    ${err && html`<div class="pg-fix-err">${err}</div>`}
    <div class="pg-fix-bar"><button type="submit" disabled=${busy || !types}>作成して編集する</button>
      <button type="button" class="secondary" onClick=${onClose}>取消</button></div>
  </form></div>`;
}

/** The page header's menu: access label, move, delete. */
export function PageMenu({ app, page, label, onChanged }) {
  const [open, setOpen] = useState(false);
  const [moving, setMoving] = useState(false);
  const [path, setPath] = useState(page.path);
  const [err, setErr] = useState("");
  const setLabel = async (/** @type {string} */ l) => {
    setErr("");
    try { await pageMeta(page.id, { label: l }); toast("公開範囲：" + LABEL_JA[l], "info"); onChanged(); } catch (e) { setErr(/** @type {any} */ (e).message); }
  };
  const move = async (/** @type {Event} */ e) => {
    e.preventDefault();
    setErr("");
    try { await pageMeta(page.id, { path: path.trim() }); setMoving(false); toast("移動した：" + path.trim(), "info"); onChanged(); } catch (ex) { setErr(/** @type {any} */ (ex).message); }
  };
  const del = async () => {
    if (!confirm(`ページ「${page.title}」を削除する？版の履歴と添付ファイルも消える．`)) return;
    try { await deletePage(page.id); toast("削除した：" + page.title, "info"); app.navigate("/kb"); } catch (e) { setErr(/** @type {any} */ (e).message); }
  };
  const own = (label && label.own) || page.label || "normal";
  return html`<span class="pg-menu">
    <button type="button" class="pg-menu-btn" aria-expanded=${open ? "true" : "false"} onClick=${() => setOpen(!open)}>ページ ▾</button>
    ${open && html`<div class="pg-menu-pop" role="menu">
      <div class="pg-menu-sec"><b>AI に見せるか</b>
        ${["normal", "ask", "never"].map((l) => html`<label><input type="radio" name="pg-label" checked=${own === l} onChange=${() => setLabel(l)} /> ${LABEL_JA[l]}</label>`)}
        ${label && label.effective && label.effective !== own && html`<small class="muted">実際は「${LABEL_JA[label.effective] || label.effective}」：${label.reason_ja || label.reason || "地図の枝の指定"}</small>`}
      </div>
      <div class="pg-menu-sec"><b>パス</b> <code>${page.path}</code>
        ${moving ? html`<form onSubmit=${move}><input value=${path} onInput=${(/** @type {any} */ e) => setPath(e.currentTarget.value)} />
          <button type="submit">移動</button> <button type="button" class="secondary" onClick=${() => setMoving(false)}>取消</button></form>`
          : html` <button type="button" class="link" onClick=${() => setMoving(true)}>移動する</button>`}</div>
      <div class="pg-menu-sec"><button type="button" class="danger" onClick=${del}>ページを削除する</button></div>
      ${err && html`<div class="pg-fix-err">${err}</div>`}
    </div>`}
  </span>`;
}

const kb = (/** @type {number} */ n) => n < 1024 ? n + " B" : n < 1 << 20 ? Math.round(n / 1024) + " KB" : (n / (1 << 20)).toFixed(1) + " MB";

/** 添付ファイル at the end of 出典: links, and on desktops upload and delete. */
export function Attachments({ page, list, editable, onChanged }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const input = useRef(/** @type {HTMLInputElement|null} */ (null));
  if (!list.length && !editable) return null;
  const upload = async () => {
    const f = input.current && input.current.files && input.current.files[0];
    if (!f) return;
    setBusy(true); setErr("");
    try { const a = await uploadAttachment(page.id, f); toast("添付した：" + a.name, "info"); onChanged(); } catch (e) { setErr(/** @type {any} */ (e).message); }
    setBusy(false);
    if (input.current) input.current.value = "";
  };
  const del = async (/** @type {any} */ a) => {
    if (!confirm(`添付「${a.name}」を削除する？`)) return;
    try { await deleteAttachment(page.id, a.name); onChanged(); } catch (e) {
      const ex = /** @type {any} */ (e);
      setErr(ex.status === 409 ? "本文がまだこの添付にリンクしている．先にリンクを消す" : ex.message);
    }
  };
  const copy = (/** @type {any} */ a) => {
    const s = `<a href="attachment:${a.name}">${a.name}</a>`;
    navigator.clipboard.writeText(s).then(() => toast("リンクを写した：" + s, "info"), () => toast(s, "info"));
  };
  return html`<div class="pg-attachments"><b>添付ファイル</b>
    ${list.length ? html`<ul>${list.map((/** @type {any} */ a) => html`<li><a class="pg-attach" href=${attachmentURL(page.id, a.name)} target="_blank" rel="noopener">${a.name}</a>
      <small class="muted"> ${a.mime} · ${kb(a.size)} · ${fmtDay(a.created_at)}</small>
      ${editable && html` <button type="button" class="link" onClick=${() => copy(a)}>リンクを写す</button> <button type="button" class="link danger" onClick=${() => del(a)}>削除</button>`}</li>`)}</ul>`
      : html` <small class="muted">なし</small>`}
    ${editable && html`<div class="pg-att-up"><input type="file" ref=${input} onChange=${upload} disabled=${busy} aria-label="添付ファイルを追加" /></div>`}
    ${err && html`<div class="pg-fix-err">${err}</div>`}
  </div>`;
}
