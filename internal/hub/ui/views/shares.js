// /shares: the published links, newest first, with copy, revoke, a check of the host and
// the revoked ones as history.
import { html, useState, useEffect, useCallback } from "../lib.js";
import { toast } from "../components/toast.js";
import { Page } from "./page.js";
import { t, fmtDate } from "../i18n.js";
import { listShares, revokeShare, checkShares, sourceHref, fmtSize, stateName, copyText } from "../kb/shares_api.js";

export function SharesView({ app }) {
  const [d, setD] = useState(/** @type {any} */ (null));
  const [err, setErr] = useState("");
  const [check, setCheck] = useState(/** @type {any} */ (null));
  const [busy, setBusy] = useState("");
  const load = useCallback(() => listShares().then((r) => { setD(r); setErr(""); }, (e) => setErr(e.message)), []);
  useEffect(() => { load(); }, [load]);
  // an upload in progress is followed until it settles
  useEffect(() => {
    if (!d || !(d.items || []).some((/** @type {any} */ s) => s.state === "uploading")) return;
    const id = setTimeout(load, 2000);
    return () => clearTimeout(id);
  }, [d]);

  const revoke = async (/** @type {any} */ s) => {
    if (!confirm(t("shares.revoke_confirm", { title: s.title }))) return;
    setBusy(s.id);
    try {
      await revokeShare(s.id);
      toast(t("shares.revoked"), "info");
    } catch (e) {
      const ex = /** @type {any} */ (e);
      toast(ex.data && ex.data.state === "revoke_failed" ? t("shares.revoke_failed_toast") : ex.message);
    }
    setBusy("");
    load();
  };
  const runCheck = async () => {
    setBusy("check");
    try { setCheck(await checkShares()); } catch (e) { toast(/** @type {any} */ (e).message); }
    setBusy("");
  };
  const copy = async (/** @type {string} */ url) => { toast((await copyText(url)) ? t("share.copied") : url, "info"); };

  const title = t("shares.title");
  if (err) return html`<${Page} app=${app} title=${title}><p class="notice bad">${err}</p><//>`;
  if (!d) return html`<${Page} app=${app} title=${title}><div class="muted">${t("kb.loading")}</div><//>`;
  const items = (d.items || []).slice().sort((/** @type {any} */ a, /** @type {any} */ b) => new Date(b.created_at).getTime() - new Date(a.created_at).getTime());
  const current = items.filter((/** @type {any} */ s) => s.state !== "revoked");
  const history = items.filter((/** @type {any} */ s) => s.state === "revoked");
  const byID = new Map(items.map((/** @type {any} */ s) => [s.id, s]));
  const when = (/** @type {any} */ v) => (v ? fmtDate(v, { year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" }) : "");

  const row = (/** @type {any} */ s) => html`<tr key=${s.id} class=${"sh-row sh-" + s.state}>
    <td><a href=${sourceHref(s)}>${s.title || s.ref}</a></td>
    <td>${s.kind === "session" ? t("share.kind.session") : t("share.kind.page")}</td>
    <td class="sh-nowrap">${when(s.created_at)}${s.revoked_at ? html`<div class="muted sh-small">${t("shares.revoked_at", { at: when(s.revoked_at) })}</div>` : ""}</td>
    <td class="num">${fmtSize(s.size || 0)}</td>
    <td>${s.has_password ? t("shares.yes") : ""}</td>
    <td class="sh-urlcell">${s.url && s.state !== "revoked" ? html`<code>${s.url}</code> <button type="button" class="link" onClick=${() => copy(s.url)}>${t("share.copy")}</button>` : html`<span class="muted">${s.url || ""}</span>`}</td>
    <td class="sh-state"><span class=${"pill sh-st-" + s.state}>${stateName(s.state)}</span>
      ${s.state === "revoke_failed" && html`<div class="sh-strong sh-small">${t("shares.may_be_public")}</div>`}
      ${s.last_error && html`<div class="muted sh-small">${s.last_error}</div>`}</td>
    <td>${s.state !== "revoked" && s.state !== "uploading" && html`<button type="button" class="secondary danger" disabled=${busy === s.id} onClick=${() => revoke(s)}>
      ${s.state === "revoke_failed" ? t("shares.revoke_retry") : t("shares.revoke")}</button>`}</td></tr>`;
  const head = html`<thead><tr><th>${t("shares.col.title")}</th><th>${t("shares.col.kind")}</th><th>${t("shares.col.created")}</th><th class="num">${t("shares.col.size")}</th>
    <th>${t("shares.col.password")}</th><th>${t("shares.col.url")}</th><th>${t("shares.col.state")}</th><th></th></tr></thead>`;

  return html`<${Page} app=${app} title=${title} wide>
    <div class="sh-list">
      <p class="muted">${t("shares.intro")}${d.base_url ? html` <code>${d.base_url}</code>` : ""}</p>
      ${!d.enabled && html`<p class="notice">${t("share.disabled")}</p>`}
      <div class="sh-bar"><button type="button" class="secondary" disabled=${busy === "check" || !d.enabled} onClick=${runCheck}>${t("shares.check")}</button>
        ${check && html`<span class="sh-check" role="status">${(check.missing || []).length === 0 && (check.orphans || []).length === 0 ? t("shares.check_ok")
          : html`${(check.missing || []).length > 0 && html`<span class="sh-strong">${t("shares.check_missing", { list: check.missing.map((/** @type {string} */ id) => (byID.get(id) || {}).title || id).join(", ") })}</span> `}
            ${(check.orphans || []).length > 0 && html`<span>${t("shares.check_orphans", { list: check.orphans.join(", ") })}</span>`}`}</span>`}</div>
      ${current.length ? html`<div class="table-wrap"><table class="data sh-table">${head}<tbody>${current.map(row)}</tbody></table></div>`
        : html`<p class="muted">${t("shares.none")}</p>`}
      ${history.length > 0 && html`<details class="sh-history"><summary>${t("shares.history", { n: history.length })}</summary>
        <div class="table-wrap"><table class="data sh-table">${head}<tbody>${history.map(row)}</tbody></table></div></details>`}
    </div>
  <//>`;
}
