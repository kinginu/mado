// The Files tab of a code session (DESIGN §40.2): the working directory as a lazy tree
// on the left, the file viewer (DESIGN §27) on the right; one of them at a time on
// narrow screens. Uploads go into a folder of the tree; an existing name is refused.
import { html, useState, useEffect, useRef, useCallback } from "../lib.js";
import { get, getCSRF } from "../api.js";
import { Markdown } from "./transcript.js";
import { toast } from "./toast.js";
import { ResizeHandle } from "./resize.js";
import { cx, fmtBytes } from "../util.js";
import { t } from "../i18n.js";

/** Directories shown greyed and closed (they open on request). */
const IGNORED = new Set([".git", "node_modules", "build", "dist", "target", "out", "__pycache__", ".venv", "venv",
  ".cache", ".next", ".tox", ".mypy_cache", ".pytest_cache", "_build", "vendor"]);

const base = (/** @type {string} */ p) => p.slice(p.lastIndexOf("/") + 1) || p;
const parent = (/** @type {string} */ p) => p.slice(0, p.lastIndexOf("/")) || "/";

/** A relative path inside a Markdown file, joined to the file's directory. */
export function besideFile(/** @type {string} */ file, /** @type {string} */ p) {
  if (p.startsWith("/") || p.startsWith("~")) return p;
  const out = file.split("/").slice(0, -1);
  for (const seg of p.split("/")) {
    if (seg === "" || seg === ".") continue;
    if (seg === "..") { if (out.length > 1) out.pop(); } else out.push(seg);
  }
  return out.join("/") || "/";
}

/** The refusal of an upload in words (409 exists, 413 too large, 403 outside). */
export function refusal(/** @type {any} */ e, /** @type {string} */ name, /** @type {number} */ max) {
  if (e.status === 409) return t("files.refused_exists", { name });
  if (e.status === 413 && max) return t("files.refused_large", { name, max: Math.round(max / 1048576) });
  if (e.status === 403) return t("files.refused_outside", { name });
  return `${name}: ${e.message}`;
}

/**
 * Uploads one file as the request body; onProgress gets 0..1 of the bytes sent to the hub.
 * @returns {Promise<any>} the hub's answer, or an error with status and message
 */
export function uploadFile(/** @type {string} */ sid, /** @type {string} */ query, /** @type {File} */ file, /** @type {(f: number) => void} */ onProgress) {
  return new Promise((ok, fail) => {
    const x = new XMLHttpRequest();
    x.open("POST", `/api/sessions/${encodeURIComponent(sid)}/files/upload?${query}`);
    x.setRequestHeader("X-CSRF-Token", getCSRF());
    x.upload.onprogress = (e) => { if (e.lengthComputable) onProgress(e.loaded / e.total); };
    x.onload = () => {
      let body = /** @type {any} */ ({});
      try { body = JSON.parse(x.responseText); } catch (e) { /* not JSON */ }
      if (x.status >= 200 && x.status < 300) ok(body);
      else fail(Object.assign(new Error(body.error || x.statusText || "upload failed"), { status: x.status }));
    };
    x.onerror = () => fail(Object.assign(new Error(t("files.unreachable")), { status: 0 }));
    x.send(file);
  });
}

/** A drop that holds a folder (webkitGetAsEntry), which cannot be uploaded. */
export function droppedFolder(/** @type {DataTransfer} */ dt) {
  return [...(dt.items || [])].some((it) => { const e = it.webkitGetAsEntry && it.webkitGetAsEntry(); return !!(e && e.isDirectory); });
}

const hasFiles = (/** @type {DragEvent} */ e) => !!e.dataTransfer && [...e.dataTransfer.types].includes("Files");

/**
 * @param {{s: any, path: string, onPath: (p: string) => void}} p
 * path is the file to show (from the tree or a transcript link), "" for none.
 */
export function FilesTab({ s, path, onPath }) {
  const root = s.cwd;
  const [dirs, setDirs] = useState(/** @type {Record<string, any>} */ ({}));
  const [open, setOpen] = useState(/** @type {Set<string>} */ (new Set([root])));
  const [sel, setSel] = useState(root);
  const [filter, setFilter] = useState("");
  const [over, setOver] = useState("");
  const [ups, setUps] = useState(/** @type {any[]} */ ([]));
  const [meta, setMeta] = useState({ max: 0, writable: false });
  const tree = useRef(/** @type {HTMLDivElement|null} */ (null));
  const fileInput = useRef(/** @type {HTMLInputElement|null} */ (null));
  const target = useRef(root); // the folder the file input uploads into

  const load = useCallback((/** @type {string} */ p) => {
    setDirs((d) => ({ ...d, [p]: { ...(d[p] || {}), loading: true } }));
    get(`/api/sessions/${encodeURIComponent(s.id)}/files/list?path=${encodeURIComponent(p)}`).then(
      (r) => { setDirs((d) => ({ ...d, [p]: { entries: r.entries || [], truncated: r.truncated } })); setMeta({ max: r.upload_max, writable: r.writable }); },
      (e) => setDirs((d) => ({ ...d, [p]: { err: e.message } })));
  }, [s.id]);
  useEffect(() => { setDirs({}); setOpen(new Set([root])); setSel(root); load(root); }, [s.id, root]);

  // A file opened from the transcript: open its folders when it lies below the cwd.
  const abs = path && !path.startsWith("~") ? besideFile(root + "/.", path) : "";
  useEffect(() => {
    if (!abs.startsWith(root + "/")) return;
    setSel(abs);
    const want = [];
    for (let p = parent(abs); p.length > root.length; p = parent(p)) want.push(p);
    setOpen((o) => new Set([...o, ...want]));
    for (const p of want) if (!dirs[p]) load(p);
  }, [abs]);

  const toggle = (/** @type {string} */ p) => {
    const o = new Set(open);
    if (o.has(p)) o.delete(p); else { o.add(p); if (!dirs[p] || dirs[p].err) load(p); }
    setOpen(o);
  };
  const choose = (/** @type {any} */ r) => {
    setSel(r.path);
    if (r.dir) toggle(r.path);
    else if (r.e.kind === "file" || r.e.target === "file") onPath(r.path);
  };

  // The visible rows: depth-first over the loaded folders; a filter shows the matches
  // among everything loaded, with their folders.
  const q = filter.trim().toLowerCase();
  const rows = /** @type {any[]} */ ([]);
  const walk = (/** @type {string} */ dir, /** @type {number} */ depth) => {
    const d = dirs[dir];
    if (!d || !d.entries) return false;
    let any = false;
    for (const e of d.entries) {
      const p = dir + "/" + e.name;
      const isDir = e.kind === "dir" || e.target === "dir";
      const row = { e, path: p, depth, dir: isDir, ign: isDir && IGNORED.has(e.name) };
      const at = rows.length;
      rows.push(row);
      const kids = isDir && (q ? walk(p, depth + 1) : open.has(p) && (walk(p, depth + 1), true));
      if (q && !kids && !e.name.toLowerCase().includes(q)) rows.length = at; // neither it nor below it matches
      else any = true;
    }
    if (!q && d.truncated) rows.push({ more: true, depth, path: dir + "/…" });
    return any;
  };
  walk(root, 0);

  const upload = async (/** @type {string} */ dir, /** @type {File[]} */ files) => {
    for (const f of files) {
      const id = Math.random().toString(36).slice(2);
      const row = (/** @type {any} */ v) => setUps((u) => u.map((x) => (x.id === id ? { ...x, ...v } : x)));
      setUps((u) => [...u, { id, name: f.name, pct: 0 }]);
      if (meta.max && f.size > meta.max) { row({ refused: refusal({ status: 413 }, f.name, meta.max) }); continue; }
      try {
        await uploadFile(s.id, `dir=${encodeURIComponent(dir)}&name=${encodeURIComponent(f.name)}`, f, (x) => row({ pct: x }));
        setUps((u) => u.filter((x) => x.id !== id));
        toast(t("files.uploaded", { name: f.name }), "info");
      } catch (e) { row({ refused: refusal(e, f.name, meta.max) }); }
    }
    load(dir);
    setOpen((o) => new Set([...o, dir]));
  };
  const pick = (/** @type {string} */ dir) => { target.current = dir; if (fileInput.current) fileInput.current.click(); };
  const dropProps = (/** @type {string} */ dir) => ({
    onDragOver: (/** @type {DragEvent} */ e) => { if (hasFiles(e) && meta.writable) { e.preventDefault(); e.stopPropagation(); setOver(dir); } },
    onDragLeave: (/** @type {DragEvent} */ e) => { if (e.currentTarget === e.target) setOver(""); },
    onDrop: (/** @type {DragEvent} */ e) => {
      if (!e.dataTransfer) return;
      e.preventDefault(); e.stopPropagation(); setOver("");
      if (droppedFolder(e.dataTransfer)) { setUps((u) => [...u, { id: String(Date.now()), name: "", refused: t("files.refused_folder") }]); return; }
      upload(dir, [...e.dataTransfer.files]);
    },
  });

  // Arrows move, Right opens, Left closes or goes to the folder, Enter opens.
  const onKey = (/** @type {KeyboardEvent} */ e) => {
    const vis = rows.filter((r) => !r.more);
    const i = vis.findIndex((r) => r.path === sel);
    const r = vis[i];
    const go = (/** @type {number} */ j) => { const n = vis[Math.max(0, Math.min(vis.length - 1, j))]; if (n) setSel(n.path); };
    if (e.key === "ArrowDown") go(i + 1);
    else if (e.key === "ArrowUp") go(i - 1);
    else if (e.key === "ArrowRight" && r && r.dir && !open.has(r.path)) toggle(r.path);
    else if (e.key === "ArrowLeft" && r) { if (r.dir && open.has(r.path)) toggle(r.path); else if (parent(r.path) !== root) setSel(parent(r.path)); }
    else if (e.key === "Enter" && r) choose(r);
    else return;
    e.preventDefault();
  };
  useEffect(() => {
    const el = tree.current && tree.current.querySelector(".fr.sel");
    if (el) el.scrollIntoView({ block: "nearest" });
  }, [sel]);

  const rel = sel.startsWith(root) ? sel.slice(root.length).split("/").filter(Boolean) : [];
  const crumb = html`<nav class="ft-crumb" aria-label=${t("files.breadcrumb")}>
    <button type="button" onClick=${() => setSel(root)}>${base(root)}</button>
    ${rel.map((seg, i) => html`<i>/</i><button type="button" onClick=${() => setSel(root + "/" + rel.slice(0, i + 1).join("/"))}>${seg}</button>`)}</nav>`;
  const rootDir = dirs[root];

  return html`<div class=${cx("files", path && "viewing")}>
    <div class="ft">
      <${ResizeHandle} name="files" cssVar="--ft-w" min=${180} max=${560} side="end" grow=${1} label=${t("resize.files")} />
      <div class="ft-head">
        <div class="ft-root"><b>${base(root)}/</b><span class="muted small">${t("files.cwd")}</span><span class="spacer"></span>
          ${meta.writable && html`<button type="button" class="link small" onClick=${() => pick(root)}>↑ ${t("files.upload")}</button>`}
          <button type="button" class="link small" title=${t("files.refresh")} aria-label=${t("files.refresh")}
            onClick=${() => { setDirs({}); setOpen(new Set([root])); load(root); }}>⟳</button></div>
        <input type="search" class="ft-filter" placeholder=${t("files.filter")} aria-label=${t("files.filter")} value=${filter}
          onInput=${(/** @type {any} */ e) => setFilter(e.currentTarget.value)} />
        ${crumb}
      </div>
      <div class=${cx("ft-rows", over === root && "over")} ref=${tree} role="tree" tabIndex="0" aria-label=${t("files.tree")}
        onKeyDown=${onKey} ...${dropProps(root)}>
        ${rootDir && rootDir.loading && !rootDir.entries && html`<div class="muted small ft-note">${t("files.loading")}</div>`}
        ${rootDir && rootDir.err && html`<div class="notice bad">${rootDir.err}</div>`}
        ${q && rootDir && rootDir.entries && rows.length === 0 && html`<div class="muted small ft-note">${t("files.no_match")}</div>`}
        ${rows.map((r) => r.more ? html`<div class=${"fr more d" + Math.min(r.depth, 12)}>${t("files.truncated")}</div>`
          : html`<div key=${r.path} role="treeitem" aria-expanded=${r.dir ? String(open.has(r.path)) : undefined}
            aria-selected=${String(sel === r.path)} title=${r.e.kind === "link" && !r.e.target ? t("files.link_outside") : r.path}
            class=${cx("fr", "d" + Math.min(r.depth, 12), r.dir && "dir", r.dir && open.has(r.path) && "open", r.ign && "ign",
              r.e.kind === "link" && "link", sel === r.path && "sel", over === r.path && "over", abs === r.path && "viewed")}
            onClick=${() => choose(r)} ...${r.dir ? dropProps(r.path) : {}}>
            <span class="cr">${r.dir ? "▸" : ""}</span>
            <span class="nm">${r.e.name}</span>
            ${r.ign && html`<span class="tag">${t("files.ignored")}</span>`}
            ${r.e.kind === "link" && !r.e.target && html`<span class="tag">${t("files.outside")}</span>`}
            ${r.dir && dirs[r.path] && dirs[r.path].loading && html`<span class="muted small">…</span>`}
            <span class="spacer"></span>
            ${!r.dir && r.e.size !== undefined && html`<span class="sz">${fmtBytes(r.e.size || 0)}</span>`}
            ${r.dir && meta.writable && html`<button type="button" class="link small ft-up" title=${t("files.upload_into", { name: r.e.name })}
              onClick=${(/** @type {Event} */ ev) => { ev.stopPropagation(); pick(r.path); }}>↑</button>`}
            ${r.dir && dirs[r.path] && dirs[r.path].err && open.has(r.path) && html`<span class="err-text small">${dirs[r.path].err}</span>`}
          </div>`)}
      </div>
      ${ups.length > 0 && html`<div class="ft-ups">${ups.map((u) => html`<div key=${u.id} class=${cx("up", u.refused && "refused")} role="status">
        ${u.refused ? html`<span class="up-msg">${u.refused}</span>`
          : html`<span class="up-nm">${u.name}</span><progress class="up-bar" max="1" value=${u.pct || 0}></progress>
            <span class="muted small">${u.pct >= 1 ? t("files.sending") : Math.round((u.pct || 0) * 100) + " %"}</span>`}
        ${u.refused && html`<button type="button" class="link" aria-label=${t("files.dismiss")} onClick=${() => setUps((x) => x.filter((y) => y.id !== u.id))}>×</button>`}
      </div>`)}</div>`}
      <div class="ft-foot muted small">${meta.writable ? t("files.foot", { max: Math.round(meta.max / 1048576) }) : meta.max ? t("files.read_only") : ""}</div>
      <input ref=${fileInput} type="file" multiple class="hidden-input"
        onChange=${(/** @type {any} */ e) => { upload(target.current, [...e.currentTarget.files]); e.currentTarget.value = ""; }} />
    </div>
    <div class="fv-host">${path ? html`<${FileViewer} key=${path} s=${s} path=${path} onPath=${onPath} onClose=${() => onPath("")} />`
      : html`<div class="fv-empty muted">${t("files.none_open")}</div>`}</div>
  </div>`;
}

/** The file viewer (DESIGN §27.3): Markdown rendered, text with line numbers, else a download. */
export function FileViewer({ s, path, onPath, onClose }) {
  const [st, setSt] = useState(/** @type {{loading:boolean, data?:any, err?:any}} */ ({ loading: true }));
  useEffect(() => {
    let live = true;
    setSt({ loading: true });
    get(`/api/sessions/${encodeURIComponent(s.id)}/file?path=${encodeURIComponent(path)}`).then(
      (data) => { if (live) setSt({ loading: false, data }); },
      (err) => { if (live) setSt({ loading: false, err }); });
    return () => { live = false; };
  }, [s.id, path]);
  const dl = `/api/sessions/${encodeURIComponent(s.id)}/file/download?path=${encodeURIComponent(path)}`;
  const d = st.data;
  const full = d ? d.path : path;
  const relative = !path.startsWith("/") && !path.startsWith("~");
  const download = html`<a class="button secondary" href=${dl} download>${t("files.download")}</a>`;
  const copy = () => navigator.clipboard.writeText(full).then(() => toast(t("files.copied"), "info"), () => toast(t("files.copy_failed")));
  let body;
  if (st.loading) body = html`<div class="muted fv-pad">${t("files.loading")}</div>`;
  else if (st.err && st.err.status === 413) body = html`<div class="notice fv-pad">${st.err.message}<div class="file-dl">${download}</div></div>`;
  else if (st.err) body = html`<div class="notice bad fv-pad">${st.err.message}</div>`;
  else if (d.kind === "markdown") body = html`<div class="fv-pad"><${Markdown} html=${d.html} onPath=${(/** @type {string} */ p) => onPath(besideFile(d.path, p))} /></div>`;
  else if (d.kind === "text") {
    const n = d.text.split("\n").length - (d.text.endsWith("\n") ? 1 : 0);
    body = html`<div class="fv-code"><pre class="fv-ln" aria-hidden="true">${Array.from({ length: Math.max(1, n) }, (_, i) => i + 1).join("\n")}</pre><pre class="fv-text">${d.text}</pre></div>`;
  } else body = html`<div class="notice fv-pad">${t("files.binary", { mime: d.mime || "?" })}<div class="file-dl">${download}</div></div>`;
  return html`<section class="fv" aria-label=${t("files.viewer")}>
    <div class="fv-head">
      <div class="fv-row">
        <button type="button" class="link fv-back" onClick=${onClose}>‹ ${t("files.tab")}</button>
        <strong class="fv-name">${base(full)}</strong><span class="spacer"></span>
        <button type="button" class="secondary small-btn" onClick=${copy}>${t("files.copy_path")}</button>
        ${!st.err && html`<a class="button secondary small-btn" href=${dl} download>${t("files.download")}</a>`}
        <button type="button" class="icon-btn" aria-label=${t("files.close")} onClick=${onClose}>×</button>
      </div>
      <div class="fv-path"><code>${full}</code></div>
      ${d && html`<div class="muted small">${fmtBytes(d.size)}${d.modified ? " · " + new Date(d.modified).toLocaleString() : ""}</div>`}
      ${relative && html`<div class="muted small">${t("files.relative", { path, machine: s.machine, cwd: s.cwd })}</div>`}
    </div>
    <div class="fv-body">${body}</div>
  </section>`;
}
