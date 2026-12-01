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

const MB = (/** @type {number} */ b) => (b / 1048576).toFixed(b < 10485760 ? 1 : 0) + " MB";
const KIND_JA = /** @type {Record<string, string>} */ ({
  page: "ページ", records: "記録の表", prov: "履歴", item: "項目", map: "地図", counts: "地図の集計", pages: "ページ一覧", folders: "フォルダ",
  maps: "地図一覧", unread: "未読数", items: "項目一覧", shared: "共有項目", ksessions: "セッション一覧", ksession: "セッション", sum: "会話の概要",
  transcript: "会話", attachment: "添付",
});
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
    const msg = n > 0 ? `未送信の印 ${n} 件も消える．この端末の知識ベースのデータをすべて消す？` : "この端末に保存した知識ベースのデータ（ページ・地図・会話・印）をすべて消す？";
    if (!confirm(msg)) return;
    const sub = off.currentUser(), me = off.storedMe();
    marks.clearLocal();
    await off.wipe();
    // the app keeps running for this user: an empty store, the identity kept for an offline start
    if (sub) { await off.bindUser(sub, false); if (me) localStorage.setItem("mado.offline.me", JSON.stringify(me)); marks.bindUser(sub); }
    toast("この端末のデータを消した", "info");
  };
  const askPersist = async () => {
    const r = await off.persist();
    setPersist(r);
    toast(r === null ? "このブラウザは永続化を扱えない" : r ? "消されにくい保存が認められた" : "ブラウザが認めなかった（ホーム画面に追加すると認められやすい）", "info");
  };
  const name = (/** @type {string} */ what, /** @type {string} */ id) => (what === "maps" ? names.maps[id] : what === "pages" ? names.pages[id] : what === "sessions" ? names.sessions[id] : "") || id;
  const href = (/** @type {string} */ what, /** @type {string} */ id) => what === "maps" ? "/kb/maps/" + encodeURIComponent(id) : what === "pages" ? "/kb/pages/" + encodeURIComponent(id)
    : what === "sessions" ? "/s/" + encodeURIComponent(id) : "/kb";

  return html`<${Page} app=${app} title="オフライン">
    <div class="kbo">
      <p class="muted">iPhone ではオフラインのとき，ここに保存したページ・地図・読む順・会話を読み，印・しおり・理解をつけられる（あとで送られる）．
        開いたページは自動で保存され，「この端末に保存」にした地図・フォルダ・ページ・会話はアプリを開いている間に背景で同期される．</p>
      ${off.storeWasLost() && html`<p class="kbo-warn">この端末の保存データはシステムに消されていた．オンラインになると同期し直す．</p>`}

      <section><h2>状態</h2>
        <dl class="kbo-dl">
          <div><dt>ハブ</dt><dd>${offline ? `オフライン${off.offlineSince() ? "（" + fmtSync(off.offlineSince()) + " から）" : ""}` : "接続中"}
            ${offline && html` <button type="button" class="secondary" onClick=${() => off.retryNow().then((ok) => toast(ok ? "ハブに接続した" : "まだハブに届かない", "info"))}>再接続</button>`}</dd></div>
          <div><dt>最終同期</dt><dd>${fmtSync(pr.last)}${pr.error ? html` <span class="kbo-warn">（失敗：${pr.error}）</span>` : ""}</dd></div>
          <div><dt>同期</dt><dd>${pr.running ? html`${pr.phase} ${pr.total ? `${pr.done}/${pr.total}` : ""} <progress max=${pr.total || 1} value=${pr.done}></progress>
              <button type="button" class="secondary" onClick=${() => sync.stopSync()}>中止</button>`
            : html`<button type="button" disabled=${offline} onClick=${() => sync.runSync()}>今すぐ同期</button>`}</dd></div>
          <div><dt>未送信の印</dt><dd>${n} 件 ${n > 0 && !offline && html`<button type="button" class="secondary" onClick=${() => marks.flush().then(() => toast("送った", "info"), (e) => toast(e.message))}>送る</button>`}
            ${marks.syncError() && n > 0 && html` <small class="muted">（${offline ? "ハブに届かない" : marks.syncError()}）</small>`}</dd></div>
        </dl></section>

      <section><h2>容量</h2>
        ${u && html`<p><b>${MB(u.total)}</b> / 上限 ${MB(u.budget)}
          <meter min="0" max=${u.budget} value=${u.total}></meter>
          <select aria-label="上限" value=${String(u.budget / 1048576)} onChange=${(/** @type {any} */ e) => off.setMeta("budget", Number(e.currentTarget.value) * 1048576).then(() => off.evict())}>
            ${BUDGETS.map((b) => html`<option value=${String(b)}>${b} MB</option>`)}</select></p>
          <p class="muted">上限を超えると，しばらく開いていないものから消える（保存の指定をしたものは消えない）．
            ${u.estimate && u.estimate.quota ? `ブラウザの見積もり：このサイト全体で ${MB(u.estimate.usage || 0)} / 使える量 ${MB(u.estimate.quota)}．` : ""}</p>
          <table class="kbo-table"><tbody>${Object.entries(u.by).sort((a, b) => b[1].bytes - a[1].bytes).map(([k, v]) => html`<tr><th scope="row">${KIND_JA[k] || k}</th><td>${v.n}</td><td>${MB(v.bytes)}</td></tr>`)}</tbody></table>`}
        <p>消されにくい保存：${persist === undefined ? "…" : persist === null ? "このブラウザは扱えない" : persist ? "認められている" : "認められていない"}
          ${persist === false && html` <button type="button" class="secondary" onClick=${askPersist}>求める</button>`}</p>
      </section>

      <section><h2>この端末に保存</h2>
        ${pins && (pins.maps.length + pins.folders.length + pins.pages.length + pins.sessions.length === 0)
          && html`<p class="muted">まだない．地図・フォルダ・ページの「この端末に保存」，会話の「この会話を端末に保存」で加わる．</p>`}
        ${pins && html`<ul class="kbo-list">${["maps", "folders", "pages", "sessions"].flatMap((w) => pins[w].map((/** @type {string} */ id) => html`<li>
          <span class="kbo-kind">${{ maps: "地図", folders: "フォルダ", pages: "ページ", sessions: "会話" }[w]}</span>
          ${w === "folders" ? html`<span>${id}/</span>` : html`<a href=${href(w, id)}>${name(w, id)}</a>`}
          <button type="button" class="link" onClick=${() => unpin(w, id)}>外す</button></li>`))}</ul>`}
      </section>

      <section><h2>この端末に残さない</h2>
        <p class="muted">ここに挙げたページとフォルダは，開いても保存しない（保存済みの分は消す）．AI 不可のラベルは AI が読むことについての指定で，この端末への保存とは別．</p>
        <ul class="kbo-list">${ex.prefixes.map((p) => html`<li><span class="kbo-kind">フォルダ</span>${p}/ <button type="button" class="link" onClick=${() => off.setExcluded("prefixes", p, false)}>戻す</button></li>`)}
          ${ex.pages.map((p) => html`<li><span class="kbo-kind">ページ</span>${name("pages", p)} <button type="button" class="link" onClick=${() => off.setExcluded("pages", p, false)}>戻す</button></li>`)}</ul>
        <form class="kbo-add" onSubmit=${(/** @type {Event} */ e) => {
          e.preventDefault();
          const v = exAdd.trim();
          if (!v) return;
          off.setExcluded(names.folders.includes(v) ? "prefixes" : names.pages[v] ? "pages" : v.includes("/") ? "prefixes" : "pages", v, true);
          setExAdd("");
        }}><input list="kbo-ex-list" placeholder="フォルダのパスかページ ID" value=${exAdd} onInput=${(/** @type {any} */ e) => setExAdd(e.currentTarget.value)} aria-label="残さないフォルダかページ" />
          <datalist id="kbo-ex-list">${names.folders.map((/** @type {string} */ f) => html`<option value=${f} />`)}</datalist>
          <button type="submit" class="secondary">加える</button></form>
      </section>

      <section><h2>保存しているページと会話 <small class="muted">${stored.length}</small></h2>
        <details><summary>一覧</summary><table class="kbo-table"><thead><tr><th scope="col">ページ</th><th scope="col">同期</th><th scope="col">大きさ</th></tr></thead>
          <tbody>${stored.map((e) => html`<tr><th scope="row"><a href=${e.kind === "page" ? "/kb/pages/" + encodeURIComponent(e.key) : "/s/" + encodeURIComponent(e.key)}>${e.kind === "page" ? name("pages", e.key) : "会話 " + name("sessions", e.key)}</a>${e.pin ? html` <small class="muted">保存指定</small>` : ""}</th>
            <td>${fmtSync(e.synced)}</td><td>${MB(e.size)}</td></tr>`)}</tbody></table></details></section>

      <section><h2>この端末のデータ</h2>
        <p class="muted">ログアウトすると，この端末の保存データと未送信の印は消える（未送信があれば先に送るか確かめる）．</p>
        <button type="button" class="danger" onClick=${wipe}>この端末のデータを消す</button></section>
    </div>
  </${Page}>`;
}

/** /s/{id} while offline: the stored transcript of a pinned session, read-only. */
export function KBOfflineTranscript({ app, id }) {
  useOffline();
  const [st, setSt] = useState(/** @type {any} */ (undefined));
  const gen = off.generation();
  useEffect(() => { off.getEntry("transcript", id).then(setSt, () => setSt(null)); }, [id, gen]);
  if (st === undefined) return html`<${Page} app=${app} title="会話"><p class="muted">読み込み中…</p></${Page}>`;
  if (!st) return html`<${Page} app=${app} title="会話"><div class="kb-error">${off.NOT_HERE}</div></${Page}>`;
  const s = st.data.session || {};
  return html`<${Page} app=${app} title=${s.title || "会話"} wide=${true}>
    <p class="muted kbo-trnote">この端末に保存した会話（${fmtSync(st.synced)} に同期，読み取りのみ）</p>
    <${Transcript} sessionID=${id} blocks=${st.data.blocks || []} approvals=${[]} drafts=${{}} running=${false} showNoise=${false} onDecided=${() => {}} />
  </${Page}>`;
}

/** Any view that needs the hub, while offline. */
export function OfflineElsewhere({ app }) {
  return html`<${Page} app=${app} title="オフライン">
    <div class="kbo"><p>オフライン：この画面はハブにつながっているときだけ使える（チャット・セッション・設定など）．</p>
      <p><a href="/kb">知識ベース</a>はこの端末に保存した分を読める．<a href="/kb/offline">オフラインの設定</a></p></div>
  </${Page}>`;
}
