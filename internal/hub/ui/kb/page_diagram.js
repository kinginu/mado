// draw.io diagrams of a page (<pre data-diagram="drawio">): the XML in the page is the
// source. The viewer and the editor are draw.io's own code, served by the hub from its
// host and run only in frames with an opaque origin; this module talks to them by message.
import { html, useRef, useEffect, useState } from "../lib.js";
import { t, locale } from "../i18n.js";
import { getSection, patchPage } from "./pages_api.js";
import { parseSection } from "./page_render.js";

export const HOST_PATH = "/kb/diagram-host";
export const VIEWER_PATH = "/drawio/js/viewer-static.min.js";
const UI_VER = (/\/ui\/([^/]+)\//.exec(import.meta.url) || [])[1] || "";
const HOST_SRC = UI_VER ? HOST_PATH + "?v=" + UI_VER : HOST_PATH;
const KEY = "mado.drawio";
// The editor's switches: embed protocol as JSON, no storage services, no service worker,
// one page, and the buttons of this module instead of its own.
const EDITOR_SRC = "/drawio/?embed=1&proto=json&spin=1&configure=1&offline=1&stealth=1&lockdown=1&pwa=0&pages=0&noSaveBtn=1&noExitBtn=1";

/** What the frames' policy refused to load, newest last (the viewer needs nothing). */
export const blocked = /** @type {{uri: string, directive: string}[]} */ ([]);

/** @type {Promise<string>|null} */
let version = null;
/** The installed draw.io's version ("" = none); the last answer serves offline. */
export function drawioVersion() {
  if (!version) {
    version = fetch("/api/kb/drawio", { signal: AbortSignal.timeout(5000) })
      .then((r) => { if (!r.ok) throw new Error(String(r.status)); return r.json(); })
      .then((d) => { const v = String(d.version || ""); try { localStorage.setItem(KEY, v); } catch (e) { /* private mode */ } return v; })
      .catch(() => { version = null; try { return localStorage.getItem(KEY) || ""; } catch (e) { return ""; } });
  }
  return version;
}

/** @type {Promise<string>|null} */
let viewer = null;
/** The viewer script as text; the service worker keeps this one file for offline reading. */
function viewerScript() {
  if (!viewer) {
    viewer = drawioVersion().then((v) => {
      if (!v) throw new Error("draw.io is not installed");
      return fetch(VIEWER_PATH + "?v=" + v, { credentials: "omit" });
    }).then((r) => { if (!r.ok) throw new Error(String(r.status)); return r.text(); });
    viewer.catch(() => { viewer = null; });
  }
  return viewer;
}

/** A frame's own message: its window and the opaque origin the sandbox gives it. */
const from = (/** @type {MessageEvent} */ e, /** @type {HTMLIFrameElement} */ f) => e.source === f.contentWindow && e.origin === "null";

/**
 * The diagram as a static light SVG (serialised markup), drawn by the viewer in a hidden
 * frame of its own that is removed afterwards. Rejects after `ms` or when it cannot draw.
 */
export function diagramSVG(/** @type {string} */ xml, ms = 10000) {
  return new Promise((resolve, reject) => {
    const f = document.createElement("iframe");
    f.setAttribute("sandbox", "allow-scripts");
    f.setAttribute("referrerpolicy", "no-referrer");
    f.setAttribute("aria-hidden", "true");
    f.setAttribute("tabindex", "-1");
    f.className = "pg-dgm-offscreen";
    let gone = false;
    const end = (/** @type {any} */ err, /** @type {string} */ svg) => {
      if (gone) return;
      gone = true;
      clearTimeout(timer);
      window.removeEventListener("message", onMsg);
      f.remove();
      if (err) reject(err instanceof Error ? err : new Error(String(err))); else resolve(svg);
    };
    const timer = setTimeout(() => end(new Error("timeout"), ""), ms);
    const onMsg = (/** @type {MessageEvent} */ e) => {
      if (!from(e, f)) return;
      const d = e.data || {};
      if (d.type === "mado-diagram-ready") {
        viewerScript().then((js) => { if (!gone && f.contentWindow) f.contentWindow.postMessage({ type: "mado-diagram-load", js, xml, dark: false }, "*"); },
          (err) => end(err, ""));
      } else if (d.type === "mado-diagram-drawn") {
        if (!d.ok) end(new Error(d.error || "not drawn"), "");
        else if (f.contentWindow) f.contentWindow.postMessage({ type: "mado-diagram-svg", theme: "light" }, "*");
      } else if (d.type === "mado-diagram-svg-result") {
        if (d.ok && typeof d.svg === "string") end(null, d.svg); else end(new Error(d.error || "no svg"), "");
      } else if (d.type === "mado-diagram-blocked") blocked.push({ uri: String(d.uri), directive: String(d.directive) });
    };
    window.addEventListener("message", onMsg);
    f.src = HOST_SRC;
    document.body.appendChild(f);
  });
}

/** The one mxGraphModel of what the editor saves (an mxfile of uncompressed pages). */
export function modelOf(/** @type {string} */ fileXML) {
  const doc = new DOMParser().parseFromString(fileXML, "application/xml");
  const root = doc.documentElement;
  if (!root || doc.getElementsByTagName("parsererror").length) return null;
  let m = null, pages = 1;
  if (root.nodeName === "mxGraphModel") m = root;
  else if (root.nodeName === "mxfile") {
    const ds = [...root.children].filter((c) => c.nodeName === "diagram");
    pages = ds.length;
    m = (ds[0] && [...ds[0].children].find((c) => c.nodeName === "mxGraphModel")) || null;
  }
  return m ? { xml: new XMLSerializer().serializeToString(m), pages } : null;
}

/** The index-th diagram of a section's own content (nested sections have their own). */
function diagramCode(/** @type {string} */ sectionHTML, /** @type {number} */ index) {
  const sec = parseSection(sectionHTML);
  if (!sec) return null;
  const pres = [...sec.querySelectorAll("figure > pre[data-diagram]")].filter((p) => p.closest("section") === sec);
  const code = pres[index] && pres[index].querySelector(":scope > code");
  return code ? { sec, code } : null;
}

/** A section's source with its index-th diagram replaced. */
export function withDiagram(/** @type {string} */ sectionHTML, /** @type {number} */ index, /** @type {string} */ xml) {
  const d = diagramCode(sectionHTML, index);
  if (!d) return "";
  d.code.textContent = xml;
  return d.sec.outerHTML;
}

/** @param {{xml: string, caption: string, descID: string, edit: null|{pageID: string, sid: string, index: number, onSaved: (r: any) => void}}} p */
export function Diagram({ xml, caption, descID, edit }) {
  const ref = useRef(/** @type {HTMLDivElement|null} */ (null));
  const [state, setState] = useState("loading");
  const [editing, setEditing] = useState(false);
  const [canEdit, setCanEdit] = useState(false);
  useEffect(() => { drawioVersion().then((v) => setCanEdit(!!v)); }, []);
  useEffect(() => {
    const box = ref.current;
    if (!box) return;
    let gone = false;
    setState("loading");
    const f = document.createElement("iframe");
    f.setAttribute("sandbox", "allow-scripts");
    f.setAttribute("referrerpolicy", "no-referrer");
    f.setAttribute("title", caption || t("kb.diagram.title"));
    if (descID) f.setAttribute("aria-describedby", descID);
    f.height = "120";
    const onMsg = (/** @type {MessageEvent} */ e) => {
      if (!from(e, f)) return;
      const d = e.data || {};
      if (d.type === "mado-diagram-ready") {
        viewerScript().then((js) => { if (!gone && f.contentWindow) f.contentWindow.postMessage({ type: "mado-diagram-load", js, xml }, "*"); },
          () => { if (!gone) setState("none"); });
      } else if (d.type === "mado-diagram-height" && d.h > 20) f.height = String(Math.min(2400, Math.ceil(d.h)));
      else if (d.type === "mado-diagram-drawn") setState(d.ok ? "ok" : "none");
      else if (d.type === "mado-diagram-blocked") blocked.push({ uri: String(d.uri), directive: String(d.directive) });
    };
    window.addEventListener("message", onMsg);
    f.src = HOST_SRC;
    box.appendChild(f);
    return () => { gone = true; window.removeEventListener("message", onMsg); f.remove(); };
  }, [xml]);
  return html`<div class="pg-dgm" data-state=${state}>
    <div class="pg-dgm-box" ref=${ref}></div>
    ${state === "none" && html`<p class="pg-dgm-none muted">${t("kb.diagram.none")}</p>`}
    ${edit && canEdit && html`<button type="button" class="pg-dgm-edit pg-deskonly" onClick=${() => setEditing(true)}>${t("kb.diagram.edit")}</button>`}
    ${editing && edit && html`<${DiagramEditor} ...${edit} caption=${caption} onClose=${() => setEditing(false)} />`}
  </div>`;
}

/**
 * draw.io in embed mode over the page. It loads the diagram of the section as the hub has
 * it now and saves against that version; a section that changed meanwhile refuses the save.
 * @param {{pageID: string, sid: string, index: number, caption: string, onSaved: (r: any) => void, onClose: () => void}} p
 */
export function DiagramEditor({ pageID, sid, index, caption, onSaved, onClose }) {
  const ref = useRef(/** @type {HTMLDivElement|null} */ (null));
  const st = useRef({ base: { html: "", version: 0 }, dirty: false, saved: /** @type {any} */ (null), frame: /** @type {HTMLIFrameElement|null} */ (null), mine: "" });
  const [note, setNote] = useState({ text: t("kb.loading"), bad: false });
  const [conflict, setConflict] = useState(0);
  const [busy, setBusy] = useState(true);
  const post = (/** @type {any} */ m) => { const f = st.current.frame; if (f && f.contentWindow) f.contentWindow.postMessage(JSON.stringify(m), "*"); };

  const write = async (/** @type {string} */ xml, /** @type {{html: string, version: number}} */ base) => {
    const next = withDiagram(base.html, index, xml);
    if (!next) throw new Error(t("kb.diagram.gone"));
    const r = await patchPage(pageID, [{ op: "replace", id: sid, version: base.version, html: next }], t("kb.diagram.sum"));
    const cur = await getSection(pageID, sid);
    st.current.base = { html: cur.html, version: cur.version };
    st.current.dirty = false;
    st.current.saved = r;
    setConflict(0);
    setNote({ text: t("kb.diagram.saved", { n: cur.version }), bad: false });
    post({ action: "status", modified: false });
  };
  const save = async (/** @type {string} */ fileXML) => {
    const m = modelOf(fileXML);
    if (!m) { setNote({ text: t("kb.diagram.bad_xml"), bad: true }); return; }
    st.current.mine = m.xml;
    setBusy(true);
    try {
      await write(m.xml, st.current.base);
      if (m.pages > 1) setNote({ text: t("kb.diagram.one_page"), bad: true });
    } catch (e) {
      const ex = /** @type {any} */ (e);
      if (ex.status === 409) {
        const cur = await getSection(pageID, sid).catch(() => null);
        setConflict(cur ? cur.version : -1);
        setNote({ text: t("kb.diagram.stale", { from: st.current.base.version, to: cur ? cur.version : "?" }), bad: true });
      } else if (ex.status === 422) {
        const ps = (ex.data && ex.data.problems) || [];
        setNote({ text: t("kb.diagram.refused", { why: ps.map((/** @type {any} */ p) => p.message).join(" / ") || ex.message }), bad: true });
      } else setNote({ text: t("kb.diagram.failed", { why: ex.message || "" }), bad: true });
    }
    setBusy(false);
  };
  /** The person's choice after a refused save: their drawing replaces the newer one. */
  const overwrite = async () => {
    setBusy(true);
    try {
      const cur = await getSection(pageID, sid);
      await write(st.current.mine, { html: cur.html, version: cur.version });
    } catch (e) { setNote({ text: t("kb.diagram.failed", { why: /** @type {any} */ (e).message || "" }), bad: true }); }
    setBusy(false);
  };
  const close = () => {
    if (st.current.dirty && !window.confirm(t("kb.diagram.discard"))) return;
    const r = st.current.saved;
    onClose();
    if (r) onSaved(r);
  };

  useEffect(() => {
    const box = ref.current;
    if (!box) return;
    let gone = false;
    const f = document.createElement("iframe");
    f.setAttribute("sandbox", "allow-scripts allow-modals allow-downloads");
    f.setAttribute("referrerpolicy", "no-referrer");
    f.setAttribute("title", t("kb.diagram.editor"));
    st.current.frame = f;
    const onMsg = (/** @type {MessageEvent} */ e) => {
      if (!from(e, f) || typeof e.data !== "string") return;
      let m;
      try { m = JSON.parse(e.data); } catch (err) { return; }
      if (!m || typeof m !== "object") return;
      if (m.event === "configure") post({ action: "configure", config: { compressXml: false } });
      else if (m.event === "init") {
        const d = diagramCode(st.current.base.html, index);
        if (!d) { setNote({ text: t("kb.diagram.gone"), bad: true }); return; }
        post({ action: "load", xml: d.code.textContent || "", autosave: 1, title: caption });
      } else if (m.event === "load") { setBusy(false); setNote({ text: t("kb.edit.version", { n: st.current.base.version }), bad: false }); }
      else if (m.event === "autosave") st.current.dirty = true;
      else if ((m.event === "save" || m.event === "export") && typeof m.xml === "string") save(m.xml);
      else if (m.event === "exit") close();
    };
    window.addEventListener("message", onMsg);
    getSection(pageID, sid).then((s) => {
      if (gone) return;
      st.current.base = { html: s.html, version: s.version };
      f.src = EDITOR_SRC + "&lang=" + (locale() === "ja" ? "ja" : "en");
      box.appendChild(f);
    }, (e) => setNote({ text: t("kb.diagram.failed", { why: e.message || "" }), bad: true }));
    return () => { gone = true; window.removeEventListener("message", onMsg); f.remove(); };
  }, []);

  return html`<div class="pg-dgm-ed" role="dialog" aria-label=${t("kb.diagram.editor")}>
    <div class="pg-dgm-bar"><b>${caption || t("kb.diagram.title")}</b> <code>#${sid}</code>
      <span class=${"pg-dgm-note" + (note.bad ? " bad" : "")} role="status">${note.text}</span><span class="sp"></span>
      ${conflict !== 0 && html`<button type="button" disabled=${busy} onClick=${overwrite}>${t("kb.diagram.overwrite")}</button>`}
      <button type="button" class="primary" disabled=${busy} onClick=${() => post({ action: "export", format: "xml" })}>${t("kb.diagram.save")}</button>
      <button type="button" onClick=${close}>${t("kb.close")}</button></div>
    <div class="pg-dgm-frame" ref=${ref}></div>
  </div>`;
}
