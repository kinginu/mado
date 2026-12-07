// /kb/offline: what this device keeps for reading offline (DESIGN §33.22): pins, storage
// against the budget, the last sync, unsent marks, exclusions, persistent storage, and
// the buttons to sync now and to delete this device's data. Also the read-only transcript
// of a pinned session and the notice for views that need the hub while offline.
import { html, useState, useEffect } from "../lib.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import { Transcript } from "../components/transcript.js";
import * as off from "../kb/offline.js";
import * as sync from "../kb/offline_sync.js";
import * as marks from "../kb/marks.js";
import { useOffline, fmtSync } from "../kb/offline_ui.js";
import { t } from "../i18n.js";

const MB = (/** @type {number} */ b) => (b / 1048576).toFixed(b < 10485760 ? 1 : 0) + " MB";
const kindName = (/** @type {string} */ k) => ({
  page: t("kb.page.title"), records: t("kb.ostore.records"), prov: t("kb.ostore.prov"), item: t("kb.ostore.item"), map: t("kb.page.mapref"),
  counts: t("kb.ostore.counts"), pages: t("kb.ostore.pages"), folders: t("kb.ostore.folders"), maps: t("kb.ostore.maps"), unread: t("kb.ostore.unread"),
  items: t("kb.ostore.items"), shared: t("kb.ostore.shared"), ksessions: t("kb.ostore.ksessions"), ksession: t("kb.cite.session"), sum: t("kb.ostore.sum"),
  transcript: t("kb.ostore.chat"), attachment: t("kb.ostore.attachment"),
})[k] || k;
const BUDGETS = [50, 100, 250, 500, 1000];

export function KBOfflineView({ app }) {
  useOffline();
  const [u, setU] = useState(/** @type {any} */ (null));
  const [pins, setPins] = useState(/** @type {any} */ (null));
  const [names, setNames] = useState(/** @type {any} */ ({ maps: {}, pages: {}, folders: [], sessions: {} }));
  const [stored, setStored] = useState(/** @type {any[]} */ ([]));
  const [persist, setPersist] = useState(/** @type {boolean|null|undefined} */ (undefined));
  const [exAdd, setExAdd] = useState("");
  const gen = off.generation();
  useEffect(() => {
    let gone = false;
    (async () => {
      const [usage, p, es, ps] = await Promise.all([off.usage(), off.pins(), off.listEntries(), off.persisted()]);
      const get = async (/** @type {string} */ k, /** @type {string} */ key) => { const e = await off.getEntry(k, key); return e ? e.data : null; };
      const [pl, ml, fl, sl] = await Promise.all([get("pages", ""), get("maps", ""), get("folders", ""), get("ksessions", "")]);
      // pinned chats are named by their stored transcript (the knowledge registry may not list them)
      const trs = await Promise.all(p.sessions.map((/** @type {string} */ s) => get("transcript", s)));
      if (gone) return;
      const pinnedNames = p.sessions.map((/** @type {string} */ s, /** @type {number} */ i) => ({ session_id: s, title: trs[i] && trs[i].session && trs[i].session.title }));
      const sl2 = { sessions: [...((sl && sl.sessions) || []), ...pinnedNames.filter((x) => x.title)] };
      setU(usage); setPins(p); setPersist(ps);
      const pageNames = Object.fromEntries(((pl && pl.pages) || []).map((/** @type {any} */ x) => [x.id, x.title || x.id]));
      setNames({ pages: pageNames, maps: Object.fromEntries(((ml && ml.maps) || []).map((/** @type {any} */ x) => [x.id, x.title_ja || x.id])),
        folders: ((fl && fl.folders) || []).map((/** @type {any} */ f) => f.path),
        sessions: Object.fromEntries(sl2.sessions.map((/** @type {any} */ s) => [s.session_id, s.title || s.session_id])) });
      setStored(es.filter((e) => e.kind === "page" || e.kind === "transcript").sort((a, b) => (b.used || 0) - (a.used || 0)));
    })();
    return () => { gone = true; };
  }, [gen]);

  const pr = sync.progress();
  const offline = off.isOffline();
  const n = marks.pending();
  const ex = off.exclusions();
  const unpin = (/** @type {any} */ what, /** @type {string} */ id) => off.setPin(what, id, false);
  const wipe = async () => {
    const msg = n > 0 ? t("kb.offline.wipe_confirm_n", { n }) : t("kb.offline.wipe_confirm");
    if (!confirm(msg)) return;
    const sub = off.currentUser(), me = off.storedMe();
    marks.clearLocal();
    await off.wipe();
    // the app keeps running for this user: an empty store, the identity kept for an offline start
    if (sub) { await off.bindUser(sub, false); if (me) localStorage.setItem("mado.offline.me", JSON.stringify(me)); marks.bindUser(sub); }
    toast(t("kb.offline.wiped"), "info");
  };
  const askPersist = async () => {
    const r = await off.persist();
    setPersist(r);
    toast(r === null ? t("kb.offline.persist_unsupported") : r ? t("kb.offline.persist_granted") : t("kb.offline.persist_denied"), "info");
  };
  const name = (/** @type {string} */ what, /** @type {string} */ id) => (what === "maps" ? names.maps[id] : what === "pages" ? names.pages[id] : what === "sessions" ? names.sessions[id] : "") || id;
  const href = (/** @type {string} */ what, /** @type {string} */ id) => what === "maps" ? "/kb/maps/" + encodeURIComponent(id) : what === "pages" ? "/kb/pages/" + encodeURIComponent(id)
    : what === "sessions" ? "/s/" + encodeURIComponent(id) : "/kb";

  return html`<${Page} app=${app} title=${t("kb.offline")}>
    <div class="kbo">
      <p class="muted">${t("kb.offline.intro")}</p>
      ${off.storeWasLost() && html`<p class="kbo-warn">${t("kb.offline.store_lost")}</p>`}

      <section><h2>${t("kb.offline.state")}</h2>
        <dl class="kbo-dl">
          <div><dt>${t("kb.offline.hub")}</dt><dd>${offline ? (off.offlineSince() ? t("kb.offline.offline_since", { at: fmtSync(off.offlineSince()) }) : t("kb.offline")) : t("kb.offline.connected")}
            ${offline && html` <button type="button" class="secondary" onClick=${() => off.retryNow().then((ok) => toast(ok ? t("kb.offline.reconnected") : t("kb.offline.still_off"), "info"))}>${t("kb.offline.reconnect")}</button>`}</dd></div>
          <div><dt>${t("kb.offline.last_sync")}</dt><dd>${fmtSync(pr.last)}${pr.error ? html` <span class="kbo-warn">${t("kb.offline.sync_failed", { error: pr.error })}</span>` : ""}</dd></div>
          <div><dt>${t("kb.offline.sync")}</dt><dd>${pr.running ? html`${sync.phaseName(pr.phase)} ${pr.total ? `${pr.done}/${pr.total}` : ""} <progress max=${pr.total || 1} value=${pr.done}></progress>
              <button type="button" class="secondary" onClick=${() => sync.stopSync()}>${t("kb.offline.stop")}</button>`
            : html`<button type="button" disabled=${offline} onClick=${() => sync.runSync()}>${t("kb.offline.sync_now")}</button>`}</dd></div>
          <div><dt>${t("kb.offline.unsent")}</dt><dd>${t("kb.offline.n_marks", { n })} ${n > 0 && !offline && html`<button type="button" class="secondary" onClick=${() => marks.flush().then(() => toast(t("kb.offline.sent"), "info"), (e) => toast(e.message))}>${t("kb.offline.send")}</button>`}
            ${marks.syncError() && n > 0 && html` <small class="muted">${t("kb.paren", { x: offline ? t("kb.offline.unreachable") : marks.syncError() })}</small>`}</dd></div>
        </dl></section>

      <section><h2>${t("kb.offline.storage")}</h2>
        ${u && html`<p><b>${MB(u.total)}</b> / ${t("kb.offline.limit")} ${MB(u.budget)}
          <meter min="0" max=${u.budget} value=${u.total}></meter>
          <select aria-label=${t("kb.offline.limit")} value=${String(u.budget / 1048576)} onChange=${(/** @type {any} */ e) => off.setMeta("budget", Number(e.currentTarget.value) * 1048576).then(() => off.evict())}>
            ${BUDGETS.map((b) => html`<option value=${String(b)}>${b} MB</option>`)}</select></p>
          <p class="muted">${t("kb.offline.evict_note")}
            ${u.estimate && u.estimate.quota ? t("kb.offline.estimate", { used: MB(u.estimate.usage || 0), quota: MB(u.estimate.quota) }) : ""}</p>
          <table class="kbo-table"><tbody>${Object.entries(u.by).sort((a, b) => b[1].bytes - a[1].bytes).map(([k, v]) => html`<tr><th scope="row">${kindName(k)}</th><td>${v.n}</td><td>${MB(v.bytes)}</td></tr>`)}</tbody></table>`}
        <p>${t("kb.offline.persist")}${persist === undefined ? "…" : persist === null ? t("kb.offline.persist_na") : persist ? t("kb.offline.persist_yes") : t("kb.offline.persist_no")}
          ${persist === false && html` <button type="button" class="secondary" onClick=${askPersist}>${t("kb.offline.persist_ask")}</button>`}</p>
      </section>

      <section><h2>${t("kb.offline.pins")}</h2>
        ${pins && (pins.maps.length + pins.folders.length + pins.pages.length + pins.sessions.length === 0)
          && html`<p class="muted">${t("kb.offline.no_pins")}</p>`}
        ${pins && html`<ul class="kbo-list">${["maps", "folders", "pages", "sessions"].flatMap((w) => pins[w].map((/** @type {string} */ id) => html`<li>
          <span class="kbo-kind">${{ maps: t("kb.page.mapref"), folders: t("kb.offline.folder"), pages: t("kb.page.title"), sessions: t("kb.ostore.chat") }[w]}</span>
          ${w === "folders" ? html`<span>${id}/</span>` : html`<a href=${href(w, id)}>${name(w, id)}</a>`}
          <button type="button" class="link" onClick=${() => unpin(w, id)}>${t("kb.offline.unpin")}</button></li>`))}</ul>`}
      </section>

      <section><h2>${t("kb.offline.excluded")}</h2>
        <p class="muted">${t("kb.offline.excluded_note")}</p>
        <ul class="kbo-list">${ex.prefixes.map((p) => html`<li><span class="kbo-kind">${t("kb.offline.folder")}</span>${p}/ <button type="button" class="link" onClick=${() => off.setExcluded("prefixes", p, false)}>${t("kb.offline.restore")}</button></li>`)}
          ${ex.pages.map((p) => html`<li><span class="kbo-kind">${t("kb.page.title")}</span>${name("pages", p)} <button type="button" class="link" onClick=${() => off.setExcluded("pages", p, false)}>${t("kb.offline.restore")}</button></li>`)}</ul>
        <form class="kbo-add" onSubmit=${(/** @type {Event} */ e) => {
          e.preventDefault();
          const v = exAdd.trim();
          if (!v) return;
          off.setExcluded(names.folders.includes(v) ? "prefixes" : names.pages[v] ? "pages" : v.includes("/") ? "prefixes" : "pages", v, true);
          setExAdd("");
        }}><input list="kbo-ex-list" placeholder=${t("kb.offline.ex_ph")} value=${exAdd} onInput=${(/** @type {any} */ e) => setExAdd(e.currentTarget.value)} aria-label=${t("kb.offline.ex_label")} />
          <datalist id="kbo-ex-list">${names.folders.map((/** @type {string} */ f) => html`<option value=${f} />`)}</datalist>
          <button type="submit" class="secondary">${t("kb.offline.add")}</button></form>
      </section>

      <section><h2>${t("kb.offline.stored")} <small class="muted">${stored.length}</small></h2>
        <details><summary>${t("kb.offline.list")}</summary><table class="kbo-table"><thead><tr><th scope="col">${t("kb.page.title")}</th><th scope="col">${t("kb.offline.sync")}</th><th scope="col">${t("kb.offline.size")}</th></tr></thead>
          <tbody>${stored.map((e) => html`<tr><th scope="row"><a href=${e.kind === "page" ? "/kb/pages/" + encodeURIComponent(e.key) : "/s/" + encodeURIComponent(e.key)}>${e.kind === "page" ? name("pages", e.key) : t("kb.offline.chat_named", { name: name("sessions", e.key) })}</a>${e.pin ? html` <small class="muted">${t("kb.offline.pinned")}</small>` : ""}</th>
            <td>${fmtSync(e.synced)}</td><td>${MB(e.size)}</td></tr>`)}</tbody></table></details></section>

      <section><h2>${t("kb.offline.data")}</h2>
        <p class="muted">${t("kb.offline.data_note")}</p>
        <button type="button" class="danger" onClick=${wipe}>${t("kb.offline.wipe")}</button></section>
    </div>
  </${Page}>`;
}

/** /s/{id} while offline: the stored transcript of a pinned session, read-only. */
export function KBOfflineTranscript({ app, id }) {
  useOffline();
  const [st, setSt] = useState(/** @type {any} */ (undefined));
  const gen = off.generation();
  useEffect(() => { off.getEntry("transcript", id).then(setSt, () => setSt(null)); }, [id, gen]);
  if (st === undefined) return html`<${Page} app=${app} title=${t("kb.ostore.chat")}><p class="muted">${t("kb.loading")}</p></${Page}>`;
  if (!st) return html`<${Page} app=${app} title=${t("kb.ostore.chat")}><div class="kb-error">${off.notHereText()}</div></${Page}>`;
  const s = st.data.session || {};
  return html`<${Page} app=${app} title=${s.title || t("kb.ostore.chat")} wide=${true}>
    <p class="muted kbo-trnote">${t("kb.offline.tr_note", { at: fmtSync(st.synced) })}</p>
    <${Transcript} sessionID=${id} blocks=${st.data.blocks || []} approvals=${[]} drafts=${{}} running=${false} showNoise=${false} onDecided=${() => {}} />
  </${Page}>`;
}

/** Any view that needs the hub, while offline. */
export function OfflineElsewhere({ app }) {
  return html`<${Page} app=${app} title=${t("kb.offline")}>
    <div class="kbo"><p>${t("kb.offline.elsewhere")}</p>
      <p><a href="/kb">${t("kb.offline.kb_link")}</a>${t("kb.offline.elsewhere_kb")}<a href="/kb/offline">${t("kb.offline.settings")}</a></p></div>
  </${Page}>`;
}
