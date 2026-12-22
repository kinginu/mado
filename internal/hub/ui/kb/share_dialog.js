// "Share / export" of a page or a session: a frozen snapshot to preview, print, download
// and, when the hub has a share host, publish as a new link.
import { html, useState, useEffect, useRef } from "../lib.js";
import { toast } from "../components/toast.js";
import { Portal } from "../views/work.js";
import { t } from "../i18n.js";
import { listShares, previewShare, publishShare, previewHref, fmtSize, stateName, warningText, STRONG, copyText } from "./shares_api.js";

const POLL_MS = 1500;
const POLL_MAX = 200; // five minutes of polling, then the list of shares tells the rest

/**
 * The button and, once pressed, the dialog. `renderPage` (pages) makes the static fragment:
 * () → Promise<{html, warnings}>; sessions are rendered by the hub.
 * @param {{kind: "page"|"session", refID: string, title: string, renderPage?: () => Promise<{html: string, warnings: any[]}>, className?: string}} p
 */
export function ShareButton({ kind, refID, title, renderPage, className = "" }) {
  const [open, setOpen] = useState(false);
  return html`<button type="button" class=${className + " pg-deskonly"} title=${t("share.button_title")} onClick=${() => setOpen(true)}>${t("share.button")}</button>
    ${open && html`<${Portal}><${ShareDialog} kind=${kind} refID=${refID} title=${title} renderPage=${renderPage} onClose=${() => setOpen(false)} /></${Portal}>`}`;
}

/** @param {{kind: "page"|"session", refID: string, title: string, renderPage?: () => Promise<{html: string, warnings: any[]}>, onClose: () => void}} p */
export function ShareDialog({ kind, refID, title, renderPage, onClose }) {
  const [phase, setPhase] = useState(/** @type {"render"|"preview"|"ready"|"error"} */ ("render"));
  const [err, setErr] = useState("");
  const [prev, setPrev] = useState(/** @type {any} */ (null));
  const [renderWarn, setRenderWarn] = useState(/** @type {any[]} */ ([]));
  const [tools, setTools] = useState(false);
  const [sure, setSure] = useState(false);
  const [password, setPassword] = useState("");
  const [list, setList] = useState(/** @type {any} */ (null));
  const [pub, setPub] = useState(/** @type {any} */ (null));
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState("");
  const fragment = useRef(/** @type {string|null} */ (null));
  const alive = useRef(true);
  useEffect(() => () => { alive.current = false; }, []);

  const loadList = () => listShares().then((r) => { if (alive.current) setList(r); return r; }, () => null);
  useEffect(() => { loadList(); }, []);
  useEffect(() => {
    const onKey = (/** @type {KeyboardEvent} */ e) => { if (e.key === "Escape") onClose(); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  /** Makes the snapshot (rendering a page once) and asks the hub for a preview. */
  const make = async () => {
    setErr(""); setNote(""); setSure(false);
    try {
      if (kind === "page" && fragment.current === null) {
        setPhase("render");
        if (!renderPage) throw new Error("no renderer");
        const r = await renderPage();
        fragment.current = r.html;
        if (alive.current) setRenderWarn(r.warnings || []);
      }
      if (!alive.current) return null;
      setPhase("preview");
      const body = kind === "page" ? { kind, ref: refID, title, html: fragment.current, options: {} } : { kind, ref: refID, title, options: { tools } };
      const p = await previewShare(body);
      if (!alive.current) return null;
      setPrev(p);
      setPhase("ready");
      return p;
    } catch (e) {
      if (alive.current) { setErr(/** @type {any} */ (e).message || String(e)); setPhase("error"); }
      return null;
    }
  };
  useEffect(() => { make(); }, [tools]);

  /** Follows an upload until it leaves "uploading". */
  const follow = async (/** @type {string} */ id) => {
    for (let i = 0; i < POLL_MAX && alive.current; i++) {
      await new Promise((r) => setTimeout(r, POLL_MS));
      const r = await loadList();
      const row = r && (r.items || []).find((/** @type {any} */ s) => s.id === id);
      if (row && alive.current) setPub(row);
      if (row && row.state !== "uploading") return;
    }
  };

  const publish = async () => {
    if (!prev) return;
    setBusy(true); setNote("");
    try {
      const r = await publishShare(prev.token, password);
      setPub({ ...r, has_password: !!password });
      if (r.state === "uploading") await follow(r.id);
      else loadList();
    } catch (e) {
      const ex = /** @type {any} */ (e);
      if (ex.status === 409) {
        // the preview's token expired: a new preview, and the person presses again
        await make();
        if (alive.current) setNote(t("share.expired"));
      } else if (alive.current) setNote(ex.message || String(ex));
    }
    if (alive.current) setBusy(false);
  };

  const enabled = !!(list && list.enabled);
  const warnings = [...((prev && prev.warnings) || []), ...renderWarn];
  const strong = warnings.some((w) => STRONG.has(w.code));
  const live = list ? (list.items || []).filter((/** @type {any} */ s) => s.kind === kind && s.ref === refID && s.state === "live" && (!pub || s.id !== pub.id)).length : 0;
  const canPublish = enabled && phase === "ready" && !busy && !pub && (!strong || sure);

  return html`<div class="pg-dialog sh-overlay" onClick=${(/** @type {Event} */ e) => { if (e.target === e.currentTarget) onClose(); }}>
    <div class="sh-dlg" role="dialog" aria-modal="true" aria-label=${t("share.title")}>
      <div class="sh-head"><h2>${t("share.title")}</h2><button type="button" class="link sh-x" aria-label=${t("kb.close")} onClick=${onClose}>×</button></div>
      <p class="sh-what"><b>${(prev && prev.title) || title}</b> <span class="muted">${kind === "page" ? t("share.kind.page") : t("share.kind.session")}</span>
        ${prev && html` <span class="muted">· ${fmtSize(prev.size)}</span>`}</p>
      ${kind === "session" && html`<label class="sh-opt"><input type="checkbox" checked=${tools} disabled=${phase === "render" || phase === "preview" || !!pub}
        onChange=${(/** @type {any} */ e) => setTools(e.currentTarget.checked)} /> ${t("share.opt.tools")}</label>
        <p class="muted sh-small">${t("share.opt.tools_note")}</p>
        <p class="muted sh-small">${t("share.session_masking")}</p>`}
      ${phase === "render" && html`<p class="muted" role="status">${t("share.rendering")}</p>`}
      ${phase === "preview" && html`<p class="muted" role="status">${t("share.previewing")}</p>`}
      ${phase === "error" && html`<div class="sh-err" role="alert">${t("share.failed", { why: err })}
        <button type="button" class="secondary" onClick=${() => { fragment.current = null; make(); }}>${t("share.retry")}</button></div>`}
      ${warnings.length > 0 && html`<ul class="sh-warn">${warnings.map((w) => html`<li class=${STRONG.has(w.code) ? "sh-strong" : ""}>${warningText(w)}</li>`)}</ul>`}
      ${strong && !pub && html`<label class="sh-opt sh-sure"><input type="checkbox" checked=${sure} onChange=${(/** @type {any} */ e) => setSure(e.currentTarget.checked)} /> ${t("share.confirm_strong")}</label>`}
      ${prev && phase === "ready" && html`<div class="sh-export">
        <a class="button secondary" href=${previewHref(prev.token)} target="_blank" rel="noopener">${t("share.open_preview")}</a>
        <a class="button secondary" href=${previewHref(prev.token, true)} download>${t("share.download")}</a>
        <p class="muted sh-small">${t("share.print_hint")}</p></div>`}
      <div class="sh-publish">
        <h3>${t("share.publish_head")}</h3>
        ${live > 0 && html`<p class="muted sh-small">${t("share.live_count", { n: live })} <a href="/shares" onClick=${onClose}>${t("share.list_link")}</a></p>`}
        ${list && !enabled && html`<p class="muted sh-small">${t("share.disabled")}</p>`}
        ${enabled && !pub && html`<label class="sh-pw">${t("share.password")} <input type="password" autocomplete="new-password" value=${password}
          onInput=${(/** @type {any} */ e) => setPassword(e.currentTarget.value)} placeholder=${t("share.password_ph")} /></label>`}
        ${!pub && html`<button type="button" class="primary" disabled=${!canPublish} onClick=${publish}>${busy ? t("share.publishing") : t("share.publish")}</button>`}
        ${note && html`<p class="sh-note" role="status">${note}</p>`}
        ${pub && html`<${Published} pub=${pub} />`}
      </div>
    </div>
  </div>`;
}

/** The outcome of a publish: the link with a copy button, or why it failed. */
export function Published({ pub }) {
  if (pub.state === "uploading") return html`<p class="muted" role="status">${t("share.uploading")}</p>`;
  if (pub.state === "failed") return html`<p class="sh-err" role="alert">${t("share.upload_failed", { why: pub.last_error || "" })}</p>`;
  const copy = async () => { toast((await copyText(pub.url)) ? t("share.copied") : pub.url, "info"); };
  return html`<div class="sh-done">
    <p>${stateName(pub.state)}</p>
    <div class="sh-url"><input readonly value=${pub.url} aria-label=${t("share.url")} onFocus=${(/** @type {any} */ e) => e.currentTarget.select()} />
      <button type="button" class="secondary" onClick=${copy}>${t("share.copy")}</button></div>
    ${pub.has_password && html`<p class="sh-small">${t("share.password_separately")}</p>`}
  </div>`;
}
