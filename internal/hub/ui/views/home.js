// "/": the home (DESIGN §37.6): one search over pages, folders and projects, the project
// cards, where reading stopped, and the folder tree in short. The new-chat form is /new.
import { html, useState, useEffect, useRef } from "../lib.js";
import { api } from "../api.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import * as marks from "../kb/marks.js";
import { listPages, listFolders, unreadCounts } from "../kb/pages_api.js";
import { listProjects, startProjectChat, getProject, projectHref, listArchives, restoreArchive, forgetLists } from "../kb/projects_api.js";
import { buildTree, findFolder } from "../kb/tree_model.js";
import { TypeGlyph, folderHref, startPlainChat } from "../kb/nav_parts.js";
import { onFresh } from "../kb/offline.js";
import { t, fmtAgo, fmtDate } from "../i18n.js";
import { cx, fmtBytes } from "../util.js";

const MAX_HITS = 12;

/** Search rows: projects, then folders, then pages whose title or name holds q, then archived projects. */
export function searchAll(/** @type {string} */ q, /** @type {any[]} */ projects, /** @type {any[]} */ folders, /** @type {any[]} */ pages, /** @type {any[]} */ archived = []) {
  const n = q.trim().toLowerCase();
  if (!n) return [];
  const has = (/** @type {string} */ s) => (s || "").toLowerCase().includes(n);
  const out = [];
  for (const p of projects) if (has(p.title)) out.push({ kind: "project", key: "j:" + p.id, title: p.title, sub: p.status || "", href: projectHref(p.id) });
  for (const f of folders) if (has(f.path.split("/").pop())) out.push({ kind: "folder", key: "f:" + f.path, title: f.path.split("/").pop(), sub: f.path, href: folderHref(f.path) });
  for (const p of pages) {
    if (p.type === "project" && projects.some((x) => x.id === p.id)) continue;
    if (has(p.title)) out.push({ kind: "page", key: "p:" + p.id, title: p.title, sub: p.path.split("/").slice(0, -1).join(" / "), href: "/kb/pages/" + encodeURIComponent(p.id), type: p.type });
  }
  for (const a of archived) if (has(a.title)) out.push({ kind: "archived", key: "a:" + a.id, title: a.title, sub: fmtDate(a.created_at), href: "#hm-arch-" + a.id });
  return out.slice(0, MAX_HITS);
}

function Hl({ text, q }) {
  const i = q ? text.toLowerCase().indexOf(q.trim().toLowerCase()) : -1;
  if (i < 0 || !q.trim()) return text;
  const n = q.trim().length;
  return html`${text.slice(0, i)}<mark>${text.slice(i, i + n)}</mark>${text.slice(i + n)}`;
}

function Search({ app, projects, folders, pages, archived }) {
  const [q, setQ] = useState("");
  const [sel, setSel] = useState(0);
  const [open, setOpen] = useState(false);
  const box = useRef(/** @type {HTMLDivElement|null} */ (null));
  const hits = searchAll(q, projects, folders, pages, archived);
  const n = hits.length + (q.trim() ? 1 : 0); // the last row starts a chat
  useEffect(() => {
    const off = (/** @type {MouseEvent} */ e) => { if (box.current && !box.current.contains(/** @type {Node} */ (e.target))) setOpen(false); };
    document.addEventListener("click", off);
    return () => document.removeEventListener("click", off);
  }, []);
  const chat = async () => {
    try {
      const id = await startPlainChat(app.me);
      await api("POST", `/api/sessions/${id}/send`, { text: q.trim() });
      app.refreshSessions();
      app.navigate("/s/" + id);
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const go = (/** @type {number} */ i) => {
    if (i < hits.length && hits[i].kind === "archived") { setOpen(false); showArchived(hits[i].href.slice(1)); } else if (i < hits.length) app.navigate(hits[i].href); else if (q.trim()) chat();
  };
  const onKey = (/** @type {KeyboardEvent} */ e) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      if (n) setSel((s) => (s + (e.key === "ArrowDown" ? 1 : n - 1)) % n);
      setOpen(true);
    } else if (e.key === "Enter") { e.preventDefault(); go(sel); } else if (e.key === "Escape") setOpen(false);
  };
  const kindLabel = (/** @type {string} */ k) => (k === "project" ? t("home.kind_project") : k === "folder" ? t("home.kind_folder") : k === "archived" ? t("home.kind_archived") : t("home.kind_page"));
  return html`<div class="hm-ask" ref=${box}>
    <input type="search" class="hm-input" placeholder=${t("home.search")} aria-label=${t("home.search")} value=${q} autocomplete="off"
      role="combobox" aria-expanded=${open && n ? "true" : "false"} aria-controls="hm-res"
      onInput=${(/** @type {any} */ e) => { setQ(e.currentTarget.value); setSel(0); setOpen(true); }} onFocus=${() => setOpen(true)} onKeyDown=${onKey} />
    ${open && q.trim() && html`<div class="hm-res" id="hm-res" role="listbox">
      ${hits.map((r, i) => html`<a key=${r.key} href=${r.href} role="option" aria-selected=${i === sel ? "true" : "false"} class=${cx(i === sel && "sel")}
        onMouseEnter=${() => setSel(i)} onClick=${r.kind === "archived" ? (/** @type {Event} */ e) => { e.preventDefault(); go(i); } : undefined}><span class="hm-rk">${kindLabel(r.kind)}</span>
        ${r.kind === "folder" ? html`<span class="nv-g nv-g-folder" aria-hidden="true">▤</span>` : html`<${TypeGlyph} type=${r.kind === "project" ? "project" : r.type} />`}
        <span class="hm-rt"><${Hl} text=${r.title} q=${q} /></span><span class="hm-rf">${r.sub}</span></a>`)}
      ${!hits.length && html`<div class="muted hm-none">${t("home.no_hits", { q: q.trim() })}</div>`}
      <button type="button" class=${cx("hm-talk", sel === hits.length && "sel")} onMouseEnter=${() => setSel(hits.length)} onClick=${chat}>
        <span class="hm-rk">${t("home.kind_chat")}</span>${t("home.chat_about", { q: q.trim() })}</button>
    </div>`}
  </div>`;
}

/** Scrolls to an archived project's row and marks it. */
function showArchived(/** @type {string} */ id) {
  const el = document.getElementById(id);
  if (!el) return;
  el.scrollIntoView({ block: "center" });
  el.classList.add("sel");
  setTimeout(() => el.classList.remove("sel"), 1500);
}

/** An archived project (DESIGN §38.5): dates, what it holds, the bundle, Restore. */
export function ArchivedRow({ a, onRestored }) {
  const [busy, setBusy] = useState(false);
  const c = a.counts || {};
  const restore = async () => {
    setBusy(true);
    try { await restoreArchive(a.id); await forgetLists(); toast(t("arch.restored", { title: a.title }), "info"); onRestored(); } catch (e) { toast(/** @type {any} */ (e).message); setBusy(false); }
  };
  const what = [t("arch.n_chats", { n: c.sessions || 0 })];
  if (a.scope === "all") what.push(t("arch.n_pages", { n: c.kb_pages || 0 }), t("arch.n_records", { n: c.records || 0 }));
  return html`<div class="hm-arow" id=${"hm-arch-" + a.id}>
    <${TypeGlyph} type="project" /><span class="hm-at">${a.title}</span>
    <span class="hm-am">${t("arch.when", { at: fmtDate(a.created_at) })}${a.first_at ? " · " + fmtDate(a.first_at) + " – " + fmtDate(a.last_at) : ""} · ${what.join(", ")} · ${fmtBytes(a.size)}</span>
    ${!a.bundle_found && html`<span class="hm-miss" title=${a.bundle}>${t("arch.missing")}</span>`}
    <button type="button" class="small secondary" disabled=${busy || !a.bundle_found} onClick=${restore}>${t("arch.restore")}</button>
  </div>`;
}

function ProjectCard({ app, p }) {
  const [busy, setBusy] = useState(false);
  const chat = async () => {
    setBusy(true);
    try {
      const d = await getProject(p.id);
      const sid = await startProjectChat(app.me, p.id, d.settings || {});
      app.refreshSessions();
      app.navigate(projectHref(p.id, sid));
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  return html`<div class="hm-card">
    <div class="hm-ph"><${TypeGlyph} type="project" /><a class="hm-pt" href=${projectHref(p.id)}>${p.title}</a>
      ${p.status && html`<span class="nv-state">${p.status}</span>`}</div>
    ${p.goal && html`<div class="hm-pg"><span class="hm-pgl">${t("home.goal")}</span>${p.goal}</div>`}
    <div class="hm-pm"><span>${t("home.last", { when: fmtAgo(p.last_at) })}</span>
      <span>${t("home.sessions", { n: p.sessions })}</span>
      ${p.running > 0 && html`<span><i class="nv-run" aria-hidden="true"></i>${t("home.running", { n: p.running })}</span>`}</div>
    <div class="hm-pb"><a class="button secondary small" href=${projectHref(p.id)}>${t("home.open")}</a>
      <button type="button" class="small" disabled=${busy} onClick=${chat}>${t("home.chat")}</button></div>
  </div>`;
}

export function HomeView({ app }) {
  const [projects, setProjects] = useState(/** @type {any[]|null} */ (null));
  const [pages, setPages] = useState(/** @type {any[]} */ ([]));
  const [folders, setFolders] = useState(/** @type {any[]} */ ([]));
  const [unread, setUnread] = useState(/** @type {Record<string, any>} */ ({}));
  const [err, setErr] = useState("");
  const [archived, setArchived] = useState(/** @type {any[]} */ ([]));
  const [, setTick] = useState(0);
  const load = () => {
    listProjects().then((r) => setProjects(r.projects || []), (e) => { setProjects([]); setErr(e.message); });
    listArchives().then((r) => setArchived(r.archives || []), () => setArchived([]));
    Promise.all([listPages(), listFolders()]).then(([p, f]) => { setPages(p.pages || []); setFolders(f.folders || []); }, () => {});
    unreadCounts("", true).then((r) => setUnread(Object.fromEntries((r.pages || []).map((/** @type {any} */ x) => [x.page_id, x]))), () => {});
  };
  useEffect(() => { document.title = "mado"; load(); marks.sync(); }, []);
  useEffect(() => onFresh(["pages", "folders", "unread"], load), []);
  useEffect(() => { if (archived.length && location.hash.startsWith("#hm-arch-")) showArchived(location.hash.slice(1)); }, [archived.length]);
  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);

  const byID = Object.fromEntries(pages.map((p) => [p.id, p]));
  const resume = marks.positions().filter((p) => byID[p.page_id]).slice(0, 6);
  const tree = buildTree(folders, pages, unread);
  const heading = (/** @type {string} */ pid, /** @type {string} */ sid) => {
    const s = ((unread[pid] || {}).sections || []).find((/** @type {any} */ x) => x.id === sid);
    return s ? s.heading : "";
  };
  const frac = (/** @type {string} */ pid) => {
    const u = unread[pid];
    return u && u.total ? (u.total - u.unread) / u.total : 0;
  };

  return html`<${Page} app=${app} title=${t("nav.home")} wide=${true}>
    <div class="hm">
      <${Search} app=${app} projects=${projects || []} folders=${folders} pages=${pages} archived=${archived} />

      <h2 class="hm-h">${t("home.projects")}</h2>
      ${err && html`<p class="kb-error">${err}</p>`}
      ${!projects ? html`<p class="muted">${t("common.loading")}</p>`
        : !projects.length ? html`<p class="muted">${t("home.no_projects")}</p>`
        : html`<div class="hm-grid">${projects.map((p) => html`<${ProjectCard} key=${p.id} app=${app} p=${p} />`)}</div>`}

      <h2 class="hm-h">${t("home.continue")} <a class="hm-more" href="/kb/reading">${t("home.all_unread")}</a></h2>
      ${resume.length > 0 && html`<div class="hm-cont">${resume.map((r) => {
          const p = byID[r.page_id], h = heading(r.page_id, r.section_id);
          return html`<a key=${r.page_id} href=${"/kb/pages/" + encodeURIComponent(r.page_id) + "?resume=1"}>
            <span class="hm-ct"><${TypeGlyph} type=${p.type} />${p.title}</span>
            <span class="hm-cs">${p.path.split("/").slice(0, -1).join(" / ")}${h ? html` · § ${h}` : ""}</span>
            <span class="hm-bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow=${Math.round(frac(r.page_id) * 100)}>
              <i class=${"w" + Math.round(frac(r.page_id) * 20) * 5}></i></span></a>`;
        })}</div>`}

      <h2 class="hm-h">${t("nav.pages")} <a class="hm-more" href="/kb">${t("home.open_explorer")}</a></h2>
      <div class="hm-tree">${tree.folders.map((f) => html`<div class="hm-tb" key=${f.path}>
        <a class="hm-th" href=${folderHref(f.path)}>${f.title || f.name}<span class="nv-n">${t("home.n_pages", { n: f.total })}</span></a>
        ${f.folders.length ? f.folders.map((c) => html`<a class="hm-rw" key=${c.path} href=${folderHref(c.path)}><span class="hm-rn">${c.title || c.name}</span>
            ${c.unread > 0 && html`<span class="hm-ru" title=${t("home.unread_title")}>${t("home.unread_n", { n: c.unread })}</span>`}<span class="nv-n">${c.total}</span></a>`)
          : f.pages.slice(0, 3).map((p) => html`<a class="hm-rw" key=${p.id} href=${"/kb/pages/" + encodeURIComponent(p.id)}><${TypeGlyph} type=${p.type} />
            <span class="hm-rn">${p.title}</span>${(unread[p.id] || {}).unread > 0 && html`<span class="nv-dot" title=${t("home.unread_title")}></span>`}</a>`)}
        ${!f.folders.length && f.pages.length > 3 && html`<a class="hm-rw" href=${folderHref(f.path)}><span class="hm-rn nv-n">${t("home.more_pages", { n: f.pages.length - 3 })}</span></a>`}
      </div>`)}
      ${tree.pages.length > 0 && html`<div class="hm-tb"><span class="hm-th">${t("explorer.loose")}</span>
        ${tree.pages.slice(0, 5).map((p) => html`<a class="hm-rw" key=${p.id} href=${"/kb/pages/" + encodeURIComponent(p.id)}><${TypeGlyph} type=${p.type} /><span class="hm-rn">${p.title}</span></a>`)}</div>`}
      </div>
      ${archived.length > 0 && html`<h2 class="hm-h">${t("home.archived")}</h2>
        <div class="hm-arch">${archived.map((a) => html`<${ArchivedRow} key=${a.id} a=${a} onRestored=${() => { load(); app.refreshSessions(); }} />`)}</div>`}
    </div>
  </${Page}>`;
}

/** The folder node for a path in the home's tree (exported for the explorer's listing). */
export { findFolder };
