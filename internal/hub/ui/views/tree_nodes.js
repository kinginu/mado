// The tree's view nodes (DESIGN §41.3): rows that open an existing view in the explorer's
// centre (a folder's sessions, a project's work, a map, a mount's views), and the lists a
// mounted folder shows above its pages (people, archived projects, every map).
import { html, useState, useEffect } from "../lib.js";
import { get } from "../api.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import { SessionsView } from "./sessions.js";
import { WorkBlock } from "./work.js";
import { KBMapView } from "./kb_map.js";
import { DayView } from "./day.js";
import { TypesIndexView } from "./records.js";
import { LocationView } from "./location.js";
import { InboxView } from "./inbox.js";
import { ArchivedRow } from "./home.js";
import { LinkedPages } from "../kb/linked_pages.js";
import { Tally, pool } from "./kb_home.js";
import { listMaps, mapCounts } from "../kb/pages_api.js";
import { getProject, startProjectChat, projectHref, listArchives } from "../kb/projects_api.js";
import { isOffline } from "../kb/offline.js";
import { todayIn } from "../recutil.js";
import { t, fmtAgo } from "../i18n.js";
import { cx, baseState } from "../util.js";

/** The explorer's address of a view node. */
export function nodeHref(/** @type {string} */ path, /** @type {string} */ view, id = "") {
  const q = new URLSearchParams();
  if (path) q.set("folder", path);
  q.set("view", view);
  if (id) q.set("id", id);
  return "/kb?" + q.toString();
}

/** A view node's label and glyph. */
export function nodeLabel(/** @type {any} */ r) {
  switch (r.view) {
    case "sessions": return r.path ? t("tree.sessions") : t("tree.all_sessions");
    case "work": return r.id ? t("tree.work") : t("tree.inbox_work");
    case "map": return r.title || t("tree.map");
    case "today": return t("nav.today");
    case "records": return t("nav.records");
    case "location": return t("tree.location");
    case "inbox": return t("tree.inbox_items");
    case "unfiled": return t("tree.unfiled");
  }
  return r.view;
}
const glyphs = /** @type {Record<string, string>} */ ({ sessions: "◔", unfiled: "◌", work: "☰", map: "◇", today: "◷", records: "▦", location: "⌖", inbox: "✉" });
export function NodeGlyph({ view }) {
  return html`<span class="nv-g nv-v" aria-hidden="true">${glyphs[view] || "·"}</span>`;
}
/** Map nodes draw from the offline store; the rest need the hub. */
export const nodeOffline = (/** @type {string} */ view) => view === "map";

/** The centre for a view node. `project` is the folder's project page, if any. */
export function NodeView({ app, folder, view, id, project }) {
  if (isOffline() && !nodeOffline(view)) return html`<${Page} app=${app} title=${nodeLabel({ view, path: folder, id })}><p class="muted">${t("tree.needs_hub")}</p><//>`;
  // the views' own moves (another day, another inbox tab) stay in the tree
  const inTree = { ...app, navigate: (/** @type {string} */ to, /** @type {boolean} */ replace = false) => {
    const d = /^\/day(?:\/([^/?#]+))?$/.exec(to), ib = /^\/inbox(?:\?tab=([^&#]+))?$/.exec(to);
    if (d && view === "today") return app.navigate(nodeHref(folder, "today", d[1] || ""), replace);
    if (ib && view === "inbox") return app.navigate(nodeHref(folder, "inbox", ib[1] || ""), replace);
    return app.navigate(to, replace);
  } };
  switch (view) {
    case "sessions": return folder ? html`<${FolderSessions} app=${app} folder=${folder} project=${project} />` : html`<${SessionsView} app=${app} search="" />`;
    case "unfiled": return html`<${FolderSessions} app=${app} folder="" project="" />`;
    case "work": return html`<${Page} app=${app} title=${id ? t("tree.work") : t("tree.inbox_work")} wide=${true}><${WorkBlock} app=${app} project=${id || ""} /><//>`;
    case "map": return html`<${KBMapView} key=${id} app=${app} id=${id} />`;
    case "today": return html`<${DayView} app=${inTree} date=${id || todayIn(app.me.timezone)} />`;
    case "records": return html`<${TypesIndexView} app=${app} />`;
    case "location": return html`<${LocationView} app=${app} />`;
    case "inbox": return html`<${InboxView} app=${inTree} search=${id ? "?tab=" + id : ""} />`;
  }
  return html`<${Page} app=${app} title=${view}><p class="muted">${t("explorer.no_folder")}</p><//>`;
}

const sessionLink = (/** @type {any} */ s) => (s.project ? projectHref(s.project, s.id) : "/s/" + encodeURIComponent(s.id));
const kindOf = (/** @type {any} */ s) => (s.kind === "code" ? "code" : "chat");

/** The sessions whose home is a folder ("" = unfiled), with New chat and New code session there. */
function FolderSessions({ app, folder, project }) {
  const [busy, setBusy] = useState(false);
  const all = app.sessions || [];
  const list = all.filter((/** @type {any} */ s) => (folder ? s.home === folder : !s.home && s.kind !== "digest"));
  const name = folder ? folder.split("/").pop() : t("tree.unfiled");
  useEffect(() => { document.title = name + " · mado"; }, [name]);
  const newChat = async () => {
    setBusy(true);
    try {
      const st = project ? (await getProject(project)).settings || {} : {};
      const sid = await startProjectChat(app.me, project || "", st, null, project ? "" : folder);
      app.refreshSessions();
      app.navigate(project ? projectHref(project, sid) : "/s/" + sid);
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(false); }
  };
  const codeHref = "/new?kind=code" + (folder ? "&home=" + encodeURIComponent(folder) : "");
  return html`<${Page} app=${app} title=${t("tree.sessions_in", { name })} wide=${true}>
    <div class="tn-sessions">
      <div class="tn-new">
        ${app.me.chat_enabled && html`<button type="button" disabled=${busy} onClick=${newChat}>＋ ${t("nav.new_chat")}</button>`}
        <a class="button secondary" href=${codeHref}>＋ ${t("nav.new_code")}</a></div>
      ${!list.length ? html`<p class="muted">${t("tree.no_sessions")}</p>` : html`<ul class="tn-list">${list.map((/** @type {any} */ s) => html`<li key=${s.id}>
        <a href=${sessionLink(s)}>${s.running ? html`<i class="nv-run" title=${t("dock.running")}></i>` : html`<i class="nv-idle"></i>`}
          <span class="st">${s.title || t("nav.untitled")}</span><span class=${"kind-chip k-" + kindOf(s)}>${kindOf(s) === "code" ? t("dock.code") : t("dock.chat")}</span>
          <span class="muted small">${[s.machine, fmtAgo(s.last_activity || Date.parse(s.ended_at || s.created_at)), s.running ? baseState(s.state) : ""].filter(Boolean).join(" · ")}</span></a></li>`)}</ul>`}
    </div><//>`;
}

/** The view nodes of a folder as links above its listing. */
export function NodeChips({ path, nodes }) {
  if (!nodes || !nodes.length) return null;
  return html`<nav class="tn-chips" aria-label=${t("tree.views")}>${nodes.map((/** @type {any} */ v) => html`<a key=${v.view + (v.id || "")}
    class=${cx("tn-chip", isOffline() && !nodeOffline(v.view) && "off")} href=${nodeHref(path, v.view, v.id)}>
    <${NodeGlyph} view=${v.view} />${nodeLabel({ ...v, path })}</a>`)}</nav>`;
}

/** What a mounted folder shows above its pages. */
export function MountBlock({ app, view, path }) {
  if (isOffline()) return html`<p class="muted">${t("tree.needs_hub")}</p>`;
  if (view === "people") return html`<${PeopleList} />`;
  if (view === "archive") return html`<${ArchivedList} app=${app} />`;
  if (view === "maps") return html`<${MapsList} base=${path} />`;
  return null;
}

const field = (/** @type {any} */ d, /** @type {string} */ k) => (d && typeof d[k] === "string" ? d[k] : "");

function PeopleList() {
  const [people, setPeople] = useState(/** @type {any[]|null} */ (null));
  const [open, setOpen] = useState(0);
  const [err, setErr] = useState("");
  useEffect(() => { get("/api/kb/people").then((r) => setPeople(r.people || []), (e) => { setPeople([]); setErr(e.message); }); }, []);
  return html`<section class="tn-people"><h2>${t("tree.people")} <a class="hm-more" href="/records/person">${t("tree.add_person")}</a></h2>
    ${err && html`<p class="kb-error">${err}</p>`}
    ${!people ? html`<p class="muted">${t("common.loading")}</p>` : !people.length ? html`<p class="muted">${t("tree.no_people")}</p>`
      : html`<table class="data tn-ptable"><thead><tr><th>${t("tree.person")}</th><th>${t("tree.organisation")}</th><th>${t("tree.last_meeting")}</th><th>${t("tree.meetings")}</th></tr></thead>
        <tbody>${people.map((p) => html`<tr key=${p.id} class=${cx(open === p.id && "on")}>
          <td><a href=${"/records/id/" + p.id}>${field(p.data, "name") || p.summary}</a>
            ${field(p.data, "reading") && html`<span class="muted small"> ${field(p.data, "reading")}</span>`}
            ${open === p.id && html`<${LinkedPages} id=${p.id} />`}</td>
          <td>${field(p.data, "organisation")}${field(p.data, "title") && html`<span class="muted small"> · ${field(p.data, "title")}</span>`}</td>
          <td>${p.last_meeting || html`<span class="muted">-</span>`}</td><td>${p.meetings ? html`<button type="button" class="link" aria-expanded=${open === p.id ? "true" : "false"} onClick=${() => setOpen(open === p.id ? 0 : p.id)}>${p.meetings}</button>` : 0}</td></tr>`)}</tbody></table>`}
  </section>`;
}

function ArchivedList({ app }) {
  const [list, setList] = useState(/** @type {any[]|null} */ (null));
  const load = () => listArchives().then((r) => setList(r.archives || []), () => setList([]));
  useEffect(() => { load(); }, []);
  return html`<section><h2>${t("home.archived")}</h2>
    ${!list ? html`<p class="muted">${t("common.loading")}</p>` : !list.length ? html`<p class="muted">${t("tree.no_archives")}</p>`
      : html`<div class="hm-arch">${list.map((a) => html`<${ArchivedRow} key=${a.id} a=${a} onRestored=${() => { load(); app.refreshSessions(); }} />`)}</div>`}</section>`;
}

function MapsList({ base }) {
  const [maps, setMaps] = useState(/** @type {any[]|null} */ (null));
  useEffect(() => {
    listMaps().then(async (r) => {
      const ms = r.maps || [];
      setMaps(ms);
      const cs = await pool(ms, 4, (m) => mapCounts(m.id));
      setMaps(ms.map((/** @type {any} */ m, /** @type {number} */ i) => ({ ...m, counts: cs[i] && cs[i].counts })));
    }, () => setMaps([]));
  }, []);
  return html`<section class="tn-maps"><h2>${t("nav.maps")}</h2>
    ${!maps ? html`<p class="muted">${t("common.loading")}</p>` : html`<ul>${maps.map((m) => html`<li key=${m.id}>
      <a href=${nodeHref(m.folder || base, "map", m.id)}><b>${m.title_ja || m.title_en || m.id}</b></a>
      <span class="muted small"> ${m.folder || t("tree.no_folder")} · ${t("tree.n_nodes", { n: m.nodes || 0 })}</span>
      <${Tally} t=${m.counts && m.counts.all} /></li>`)}</ul>`}</section>`;
}
