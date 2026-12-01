// /kb/maps/<id>: one map, drawn from the server's grid positions (DESIGN §33.15, §33.17).
// The sheet is SVG with pan and zoom; a node opens the side view of its page; on desktops
// the person edits the structure here, model proposals are previewed and decided, and
// new editions are compared before adoption. Project maps colour nodes by their status.
import { html, useCallback, useEffect, useMemo, useRef, useState } from "../lib.js";
import { TopBar } from "./session.js";
import { toast } from "../components/toast.js";
import { getItem, getMarks, listItems, mapCounts, sharedItems } from "../kb/api.js";
import { pending as pendingMarks, setUnderstanding, subscribe as onMarks } from "../kb/marks.js";
import { hueClass, treeHues } from "../kb/colors.js";
import { getEdition, getMap, listEditions, listMaps, mapProposals, previewStructure, setStatus } from "../kb/maps_api.js";
import { blockBox, geometry, regionBase, regionBox } from "../kb/map_geom.js";
import { Sheet } from "../kb/map_svg.js";
import { panZoom } from "../kb/map_panzoom.js";
import { SideView } from "../kb/map_side.js";
import { Legend } from "../kb/map_legend.js";
import { CreateMapDialog, EditionDialog, EditPanel, EmptyMap, MapAdmin, ProposalBanner, splitRegion, useDrag } from "../kb/map_edit.js";
import { EditionCompare, withLayout } from "../kb/map_edition.js";
import { PinButton } from "../kb/offline_ui.js";
import { onFresh, isOffline } from "../kb/offline.js";

const PHONE = "(max-width: 899.98px)";
const NEAR = 0.8; // scale from which the zoomed-in marks show (a depth-3 label at ~10 px)

function pref(/** @type {string} */ k, /** @type {string} */ d) {
  try { return localStorage.getItem("mado.kb." + k) || d; } catch (e) { return d; }
}
function setPref(/** @type {string} */ k, /** @type {string} */ v) {
  try { localStorage.setItem("mado.kb." + k, v); } catch (e) { /* private mode */ }
}
function useMedia(/** @type {string} */ q) {
  const [m, setM] = useState(() => matchMedia(q).matches);
  useEffect(() => {
    const mq = matchMedia(q);
    const f = () => setM(mq.matches);
    mq.addEventListener("change", f);
    return () => mq.removeEventListener("change", f);
  }, [q]);
  return m;
}
const posList = (/** @type {any} */ tree) => tree.placements.filter((/** @type {any} */ p) => p.row != null)
  .map((/** @type {any} */ p) => ({ item_id: p.item_id, row: p.row, col: p.col, indent: p.indent }));

/** The layout the person last acknowledged, per map and edition (for the growth marks). */
function readSeen(/** @type {string} */ id) {
  try { return JSON.parse(localStorage.getItem("mado.kb.seen." + id) || "null"); } catch (e) { return null; }
}
function writeSeen(/** @type {string} */ id, /** @type {any} */ v) {
  try { localStorage.setItem("mado.kb.seen." + id, JSON.stringify(v)); } catch (e) { /* storage full */ }
}
/** The item the URL focuses (?focus=, also the older ?item=). */
const urlFocus = () => { const q = new URLSearchParams(location.search); return q.get("focus") || q.get("item") || ""; };
/** Keeps the selection in the URL so a map position can be linked and shared. */
function writeFocus(/** @type {string} */ item) {
  const q = new URLSearchParams(location.search);
  q.delete("item");
  if (item) q.set("focus", item); else q.delete("focus");
  const s = q.toString();
  history.replaceState(history.state, "", location.pathname + (s ? "?" + s : ""));
}

export function KBMapView({ app, id }) {
  const phone = useMedia(PHONE);
  const [tree, setTree] = useState(/** @type {any} */ (null));
  const [known, setKnown] = useState(/** @type {Record<string, any>|null} */ (null)); // every item, for editing
  const [counts, setCounts] = useState(/** @type {any} */ (null));
  const [maps, setMaps] = useState(/** @type {any[]} */ ([]));
  const [others, setOthers] = useState(/** @type {Record<string, any>} */ ({})); // other maps' views
  const [sharedList, setSharedList] = useState(/** @type {any[]} */ ([]));
  const [err, setErr] = useState("");
  const [lang, setLangS] = useState(() => pref("lang", "ja"));
  const [alt, setAltS] = useState(() => pref("alt", "dividers"));
  // open on a first visit (desktop); after that the person's last choice
  const [legend, setLegendState] = useState(() => { const v = localStorage.getItem("kb.map.legend"); return v ? v === "1" : !matchMedia(PHONE).matches; });
  const setLegend = (/** @type {boolean} */ b) => { localStorage.setItem("kb.map.legend", b ? "1" : "0"); setLegendState(b); };
  const [menu, setMenu] = useState(false);
  const [chips, setChips] = useState(false);
  const [moves, setMoves] = useState(false);
  const [sel, setSel] = useState("");
  const [last, setLast] = useState(() => urlFocus()); // the last selected node, for 現在地
  const [open, setOpen] = useState(false);
  const [linkOn, setLinkOn] = useState("");
  const [q, setQ] = useState("");
  const [hitIdx, setHitIdx] = useState(0);
  const [editing, setEditing] = useState(false);
  const off = isOffline(); // the app re-renders when the hub comes and goes
  useEffect(() => { if (off) { setEditing(false); setLinking(null); } }, [off]);
  const [seen, setSeen] = useState(/** @type {any} */ (null));
  const [feedback, setFeedback] = useState(/** @type {any} */ (null)); // the last edit's answer on a frozen map
  const [proposals, setProposals] = useState(/** @type {any[]} */ ([]));
  const [preview, setPreview] = useState(/** @type {any} */ (null)); // {approval, result, error}
  const [edition, setEdition] = useState(/** @type {any} */ (null)); // proposed edition being compared
  const [pending, setPending] = useState(/** @type {number} */ (0)); // a proposed edition not yet decided
  const [dialog, setDialog] = useState(() => new URLSearchParams(location.search).get("create") ? "create" : "");
  const [linking, setLinking] = useState(/** @type {any} */ (null)); // {from} while picking a link target
  const svgRef = useRef(/** @type {SVGSVGElement|null} */ (null));
  const gRef = useRef(/** @type {SVGGElement|null} */ (null));
  const pz = useRef(/** @type {any} */ (null));
  const fitted = useRef(false);
  const cursor = useRef(0);
  const tap = useRef({ t: 0, x: 0, y: 0 });

  const setLang = (/** @type {string} */ v) => { setLangS(v); setPref("lang", v); };
  const setAlt = (/** @type {string} */ v) => { setAltS(v); setPref("alt", v); };
  const items = (tree && tree.items) || {};
  const project = !!tree && tree.kind === "project";

  const reloadCounts = useCallback(() => {
    mapCounts(id).then(setCounts, () => setCounts({ counts: { regions: {} }, nodes: [] }));
  }, [id]);
  const reload = useCallback(async () => {
    const t = await getMap(id);
    setTree(t);
    setPending((t.proposed_editions || [])[0] || 0);
    return t;
  }, [id]);
  const reloadProposals = useCallback(() => mapProposals(id).then(setProposals, () => setProposals([])), [id]);
  const needKnown = useCallback(() => {
    if (!known) listItems().then((r) => { const m = /** @type {Record<string, any>} */ ({}); for (const x of r.items || []) m[x.id] = x; setKnown(m); }, () => setKnown({}));
  }, [known]);

  useEffect(() => {
    let gone = false;
    setErr("");
    Promise.all([getMap(id), listMaps().catch(() => ({ maps: [] })), sharedItems(2).catch(() => ({ items: [] }))])
      .then(([t, ms, sh]) => {
        if (gone) return;
        setMaps(ms.maps || []);
        setSharedList(sh.items || []);
        let s = readSeen(id);
        if (!s || s.edition !== t.map.edition) {
          s = { edition: t.map.edition, positions: posList(t) };
          writeSeen(id, s);
        }
        setSeen(s);
        setTree(t);
        setPending((t.proposed_editions || [])[0] || 0);
        const f = urlFocus();
        if (f && t.placements.some((/** @type {any} */ p) => p.item_id === f)) { setSel(f); setLast(f); setOpen(true); }
      }, (e) => { if (!gone) setErr(e.message); });
    reloadCounts();
    reloadProposals();
    return () => { gone = true; };
  }, [id]);
  useEffect(() => { if (dialog) needKnown(); }, [dialog]);
  useEffect(() => { if (editing) needKnown(); }, [editing]);

  // Other maps of shared items: their views give the hue and the path there.
  useEffect(() => {
    if (!tree) return;
    const mine = new Set(tree.placements.map((/** @type {any} */ p) => p.item_id));
    const need = new Set();
    for (const s of sharedList) if (mine.has(s.id)) for (const m of s.maps || []) if (m !== id && !others[m]) need.add(m);
    if (!need.size) return;
    Promise.all([...need].map((m) => getMap(/** @type {string} */ (m)).then((t) => [m, t], () => [m, null])))
      .then((rs) => setOthers((o) => { const n = { ...o }; for (const [m, t] of rs) n[/** @type {string} */ (m)] = t; return n; }));
  }, [tree, sharedList]);

  // Marks changed elsewhere (another tab, the phone, another map): poll the sync cursor.
  useEffect(() => {
    let stop = false;
    const tick = () => getMarks(cursor.current).then((r) => {
      const m = r.marks || {};
      const n = (m.read || []).length + (m.understanding || []).length;
      if (cursor.current && n && !stop) { reloadCounts(); reload().catch(() => {}); }
      cursor.current = r.cursor || cursor.current;
    }, () => {});
    tick();
    const t = setInterval(() => { if (!stop && document.visibilityState === "visible") tick(); }, 15000);
    const vis = () => { if (document.visibilityState === "visible") tick(); };
    document.addEventListener("visibilitychange", vis);
    // Marks set in this tab (the side view's page section): reload once the hub has them.
    let soon = 0;
    const off = onMarks(() => {
      clearTimeout(soon);
      soon = setTimeout(() => { if (!stop && !pendingMarks()) { reloadCounts(); reload().catch(() => {}); } }, 300);
    });
    return () => { stop = true; clearInterval(t); clearTimeout(soon); off(); document.removeEventListener("visibilitychange", vis); };
  }, [id]);
  // fresh data after a stored copy, and offline the queued understanding marks (DESIGN §33.22)
  useEffect(() => onFresh(["map", "counts"], () => { reloadCounts(); reload().catch(() => {}); }), [id]);
  useEffect(() => onMarks(() => { if (isOffline()) reload().catch(() => {}); }), [id]);

  // The adopted edition's regions: what lies outside them is the extension the sheet hatches.
  const [base, setBase] = useState(/** @type {Map<string, any>|null} */ (null));
  const edKey = tree ? tree.map.edition + "/" + tree.map.state : "";
  useEffect(() => {
    if (!tree || tree.map.state !== "frozen") { setBase(null); return; }
    let gone = false;
    listEditions(id).then((r) => {
      const e = (r.editions || []).find((/** @type {any} */ x) => x.edition === tree.map.edition && x.state === "adopted");
      if (!gone) setBase(e ? regionBase(e.snapshot.regions) : null);
    }, () => {});
    return () => { gone = true; };
  }, [edKey]);
  const hues = useMemo(() => (tree ? treeHues(tree) : {}), [tree]);
  const g = useMemo(() => (tree ? geometry(tree, items, { lang, base }) : null), [tree, lang, base]);
  const states = useMemo(() => new Map(Object.entries((tree && tree.nodes) || {})), [tree]);

  const shared = useMemo(() => {
    const out = new Map();
    if (!tree) return out;
    const mine = new Set(tree.placements.map((/** @type {any} */ p) => p.item_id));
    for (const s of sharedList) {
      if (!mine.has(s.id)) continue;
      const ms = (s.maps || []).filter((/** @type {string} */ m) => m !== id);
      if (!ms.length) continue;
      const myHue = hueOf(tree, hues, s.id);
      let hue = null, diff = false;
      for (const m of ms) {
        const ot = others[m];
        if (!ot) continue;
        const h = hueOf(ot, treeHues(ot), s.id);
        if (h != null && h !== myHue) { hue = h; diff = true; break; }
      }
      out.set(s.id, { hue, diff, maps: ms });
    }
    return out;
  }, [tree, sharedList, others, hues]);

  // Growth: nodes not in the acknowledged layout are new; moved ones get ghosts. After an
  // edit on a frozen map the ghosts show exactly that edit's answer.
  const growth = useMemo(() => {
    const newIds = new Set(), moved = new Map();
    if (!tree || !seen || !g) return { newIds, ghosts: null, moved };
    const old = new Map(seen.positions.map((/** @type {any} */ p) => [p.item_id, p]));
    const base = feedback ? feedback.before : old;
    for (const p of tree.placements) {
      if (p.row == null) continue;
      if (!old.has(p.item_id)) newIds.add(p.item_id);
      const o = base.get(p.item_id);
      if (o && (o.row !== p.row || o.col !== p.col || o.indent !== p.indent)) moved.set(p.item_id, o);
    }
    let ghosts = null;
    if (moved.size) {
      const og = geometry({ ...tree, placements: tree.placements.map((/** @type {any} */ p) => (moved.has(p.item_id) ? { ...p, ...moved.get(p.item_id) } : p)) }, items, { lang });
      ghosts = new Map();
      for (const idm of moved.keys()) { const n = og.nodes.get(idm); if (n) ghosts.set(idm, { x: n.x, y: n.y }); }
    }
    return { newIds, ghosts, moved };
  }, [tree, seen, g, feedback]);

  const hits = useMemo(() => {
    const s = new Set();
    const t = q.trim().toLowerCase();
    if (!t || !tree) return { set: s, list: /** @type {string[]} */ ([]) };
    const list = [];
    for (const p of tree.placements) {
      const it = items[p.item_id] || {};
      if ((it.ja || "").toLowerCase().includes(t) || (it.en || "").toLowerCase().includes(t) || p.item_id.includes(t)) { s.add(p.item_id); list.push(p.item_id); }
    }
    return { set: s, list };
  }, [q, tree]);

  // Pan and zoom live outside Preact's renders.
  useEffect(() => {
    if (!svgRef.current || !gRef.current || pz.current) return;
    const svg = svgRef.current;
    let near = false;
    pz.current = panZoom(svg, gRef.current, {
      onChange: (s) => { const n = s >= NEAR; if (n !== near) { near = n; svg.classList.toggle("kbm-near", n); } },
    });
    return () => { if (pz.current) pz.current.destroy(); pz.current = null; };
  }, [!!g]);
  // The open legend covers the sheet's left edge on desktops; the bottom sheet its lower half on phones.
  const insets = () => (phone ? (open ? { bottom: innerHeight * 0.5 } : { bottom: chips ? 44 : 0 }) : legend ? { left: 260 } : {});
  const fit = () => { if (pz.current && g) pz.current.fit(g.bounds, insets()); };
  const zoomTo = (/** @type {any} */ b) => { if (pz.current && b) pz.current.fit(b, insets()); };
  useEffect(() => {
    if (g && pz.current && !fitted.current && g.nodes.size) { // an empty sheet fits once it has its root
      fitted.current = true;
      fit();
      if (sel) requestAnimationFrame(() => reveal(sel, true));
      // On a phone the whole sheet is unreadable at fit: after one beat offer the regions.
      if (phone) setTimeout(() => setChips(true), 900);
    }
  }, [g]);
  useEffect(() => {
    const f = () => fit();
    addEventListener("resize", f);
    return () => removeEventListener("resize", f);
  }, [g, phone, open]);

  /** Brings a node into the free part of the viewport, zooming in when its label is tiny (or to its block). */
  const reveal = (/** @type {string} */ nid, block = false) => {
    const n = g && g.nodes.get(nid);
    const svg = svgRef.current;
    if (!n || !pz.current || !svg) return;
    if (block && phone) { zoomTo(blockBox(g, nid)); return; }
    const { s, tx, ty } = pz.current.get();
    const left = !phone && legend ? 260 : 0;
    const vw = svg.clientWidth, vh = svg.clientHeight - (phone && open ? innerHeight * 0.5 : 0);
    const ns = Math.max(s, 13 / n.fs);
    const x0 = n.x * s + tx, x1 = (n.x + n.w + 20) * s + tx, sy = n.y * s + ty;
    if (ns !== s || x0 < left + 30 || x1 > vw - 30 || sy < 50 || sy > vh - 30) pz.current.centre(n.x + n.w / 2, n.y - n.fs / 2, left + (vw - left) / 2, Math.max(80, vh * 0.45), ns);
  };

  const selRef = useRef("");
  selRef.current = sel;
  const select = (/** @type {string} */ nid, /** @type {boolean} */ show) => {
    selRef.current = nid;
    setSel(nid);
    if (nid) setLast(nid);
    writeFocus(nid);
    if (show) setOpen(true);
    if (nid) requestAnimationFrame(() => reveal(nid));
  };
  // a link to this map with another ?focus= (an item: link in the side view) moves the selection
  const qFocus = urlFocus();
  useEffect(() => {
    if (tree && qFocus && qFocus !== selRef.current && tree.placements.some((/** @type {any} */ p) => p.item_id === qFocus)) select(qFocus, true);
  }, [qFocus, !!tree]);
  useEffect(() => { if (sel && open && g) requestAnimationFrame(() => reveal(sel)); }, [open, phone]);
  // The understanding's date comes with the item (the map view carries the level only).
  const [uAt, setUAt] = useState(/** @type {any} */ (null));
  useEffect(() => {
    if (!open || !sel || project) { setUAt(null); return; }
    let gone = false;
    getItem(sel).then((r) => { if (!gone) setUAt(r.understanding || null); }, () => {});
    return () => { gone = true; };
  }, [sel, open, project]);

  const drag = useDrag({ g, svgRef, pz, enabled: editing && !phone, tree, id, onDone: (/** @type {any} */ r, /** @type {string} */ f) => afterEdit(r, f) });

  /**
   * After a structure edit: reload; on a frozen map show the answer's moves (one ghost
   * per position that changed), its metrics and the overflowing regions.
   */
  async function afterEdit(/** @type {any} */ change, focus = "") {
    const prev = tree ? new Map(posList(tree).map((/** @type {any} */ p) => [p.item_id, p])) : new Map();
    const t = await reload();
    if (t.map.state === "frozen" && change && change.metrics) {
      const before = new Map();
      for (const p of change.positions || []) if (prev.has(p.item_id)) before.set(p.item_id, prev.get(p.item_id));
      setFeedback({ m: change.metrics, over: change.overflow || [], before, events: change.events || [] });
      setMoves(true);
    } else setFeedback(null);
    if (focus && t.placements.some((/** @type {any} */ p) => p.item_id === focus)) select(focus, true);
    reloadCounts();
  }

  const onClick = (/** @type {MouseEvent} */ e) => {
    if (pz.current && pz.current.wasDrag()) return;
    if (drag.justDropped()) return;
    const t = /** @type {Element} */ (e.target);
    const node = t.closest("[data-id]");
    // A second tap within 350 ms zooms to the node's block (or in, on empty sheet).
    const now = Date.now(), tp = tap.current;
    const dbl = now - tp.t < 350 && Math.hypot(e.clientX - tp.x, e.clientY - tp.y) < 24;
    tap.current = { t: dbl ? 0 : now, x: e.clientX, y: e.clientY };
    if (dbl && g) {
      if (node) zoomTo(blockBox(g, /** @type {string} */ (node.getAttribute("data-id"))));
      else if (pz.current) { const r = /** @type {SVGSVGElement} */ (svgRef.current).getBoundingClientRect(); pz.current.zoomAt(e.clientX - r.left, e.clientY - r.top, 2); }
      return;
    }
    if (linking && node) {
      setLinking({ ...linking, to: node.getAttribute("data-id") });
      return;
    }
    if (node) { select(/** @type {string} */ (node.getAttribute("data-id")), true); return; }
    const l = t.closest("[data-link]");
    if (l) { const k = /** @type {string} */ (l.getAttribute("data-link")); setLinkOn(linkOn === k ? "" : k); return; }
    setOpen(false); setSel(""); writeFocus(""); setLinkOn(""); setMenu(false);
  };

  const onKey = (/** @type {KeyboardEvent} */ e) => {
    if (!g || !tree) return;
    if (/** @type {HTMLElement} */ (e.target).closest("input,textarea,select")) return;
    const sel = selRef.current; // keys may arrive faster than renders
    const cur = sel && g.byId.get(sel);
    let next = "";
    if (e.key === "Escape") { setOpen(false); setLinking(null); setMenu(false); return; }
    if (e.key === "Enter" && sel) { setOpen(true); e.preventDefault(); return; }
    if (e.key === "+" || e.key === "=") { pz.current.zoomBy(1.25); return; }
    if (e.key === "-") { pz.current.zoomBy(0.8); return; }
    if (e.key === "0") { fit(); return; }
    if (!cur) {
      if (e.key.startsWith("Arrow")) next = g.root ? g.root.item_id : "";
    } else if (e.key === "ArrowUp" || e.key === "ArrowDown") {
      const sibs = g.children(cur.parent);
      const i = sibs.findIndex((/** @type {any} */ p) => p.item_id === sel) + (e.key === "ArrowUp" ? -1 : 1);
      if (i >= 0 && i < sibs.length) next = sibs[i].item_id;
    } else if (e.key === "ArrowLeft") next = cur.parent;
    else if (e.key === "ArrowRight") { const k = g.children(sel); if (k.length) next = k[0].item_id; }
    if (next) { e.preventDefault(); select(next, open); }
  };

  const onSearchKey = (/** @type {KeyboardEvent} */ e) => {
    if (e.key === "Enter" && hits.list.length) {
      const i = hitIdx % hits.list.length;
      select(hits.list[i], false);
      setHitIdx(i + 1);
      e.preventDefault();
    } else if (e.key === "Escape") { setQ(""); /** @type {HTMLElement} */ (e.target).blur(); }
  };

  const patchNode = (/** @type {string} */ item, /** @type {any} */ patch) =>
    setTree((/** @type {any} */ t) => t && { ...t, nodes: { ...t.nodes, [item]: { ...(t.nodes[item] || {}), ...patch } } });
  const setLevel = (/** @type {string} */ level) => {
    if (!sel) return;
    setUnderstanding(sel, /** @type {any} */ (level));
    patchNode(sel, { level });
    setUAt({ item_id: sel, level, at: Date.now() });
    setTimeout(reloadCounts, 800);
  };
  const onStatus = async (/** @type {string} */ s) => {
    if (!sel) return;
    const item = sel;
    try {
      const r = await setStatus(id, item, s);
      patchNode(item, { status: r.status, status_at: r.at, status_by: r.model || r.actor_kind });
    } catch (e) { toast(/** @type {any} */ (e).message); }
  };

  // 「この領域を別の地図にする」: a new draft map with the selected region's subtree; this map stays as it is
  const [splitting, setSplitting] = useState(false);
  const splitP = tree && sel ? tree.placements.find((/** @type {any} */ p) => p.item_id === sel) : null;
  const splitFrom = splitP && tree && splitP.item_id !== tree.map.root_item ? (splitP.region || splitP.item_id) : "";
  const split = async () => {
    if (!splitFrom || !confirm("「" + labelOf(splitFrom) + "」とその下を，同じ項目で新しい下書きの地図にします．この地図は変わりません．")) return;
    setSplitting(true);
    try {
      const nid = await splitRegion(tree, splitFrom, labelOf(splitFrom));
      toast("新しい地図「" + labelOf(splitFrom) + "」を作りました", "info");
      app.navigate("/kb/maps/" + encodeURIComponent(nid));
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setSplitting(false); }
  };

  const ack = () => {
    if (!tree) return;
    const s = { edition: tree.map.edition, positions: posList(tree) };
    writeSeen(id, s);
    setSeen(s);
    setFeedback(null);
    setMoves(false);
  };

  // A pending model proposal's preview: the server lays it out without storing it.
  const showPreview = async (/** @type {any} */ a) => {
    if (!a) { setPreview(null); return; }
    try {
      const result = await previewStructure(id, a.changes);
      // items the model made earlier (kb_item) are not on this map yet: fetch their labels
      const known = new Set([...Object.keys(items), ...(result.created_items || []).map((/** @type {any} */ x) => x.id)]);
      const missing = (result.layout.positions || []).map((/** @type {any} */ p) => p.item_id).filter((/** @type {string} */ x) => !known.has(x));
      const got = await Promise.all(missing.map((/** @type {string} */ x) => getItem(x).then((r) => r.item, () => null)));
      result.created_items = [...(result.created_items || []), ...got.filter(Boolean)];
      setPreview({ approval: a, result });
    } catch (e) { setPreview({ approval: a, error: /** @type {any} */ (e).message }); }
  };
  const proposal = useMemo(() => {
    if (!preview || !preview.result || !g || !tree) return null;
    const res = preview.result;
    const labelsOf = { ...items };
    for (const it of res.created_items || []) labelsOf[it.id] = { ja: it.ja, en: it.en };
    const pt = withLayout(res.tree, res.layout, { grid: { ...(res.tree.map.layout || {}) } });
    const pg = geometry(pt, labelsOf, { lang });
    const mine = new Set(tree.placements.map((/** @type {any} */ p) => p.item_id));
    const added = new Set((res.layout.positions || []).map((/** @type {any} */ p) => p.item_id).filter((/** @type {string} */ x) => !mine.has(x)));
    const moved = new Map();
    for (const p of res.positions || []) {
      if (!mine.has(p.item_id)) continue;
      const n = pg.nodes.get(p.item_id);
      if (n) moved.set(p.item_id, { x: n.x, y: n.y });
    }
    return { g: pg, added, moved, count: added.size };
  }, [preview, g, lang]);

  if (err) return html`<div class="main"><${TopBar} app=${app} title="地図" /><div class="kbm-error">${err}</div></div>`;
  const map = tree && tree.map;
  const title = map ? (lang === "en" ? map.title_en || map.title_ja : map.title_ja) : "地図";
  const selP = sel && tree ? tree.placements.find((/** @type {any} */ p) => p.item_id === sel) : null;
  const selParent = selP && tree.placements.find((/** @type {any} */ p) => p.item_id === selP.parent);
  const otherLines = selP ? (shared.get(sel) || { maps: [] }).maps.map((/** @type {string} */ m) => {
    const ot = others[m];
    const mm = maps.find((x) => x.id === m) || (ot && ot.map) || { title_ja: m };
    let path = "";
    if (ot) {
      const by = new Map(ot.placements.map((/** @type {any} */ p) => [p.item_id, p]));
      const chain = [];
      let p = by.get(sel);
      while (p && p.parent) { p = by.get(p.parent); if (p && p.parent) chain.unshift(((ot.items || {})[p.item_id] || {}).ja || p.item_id); }
      path = chain.join(" › ");
    }
    return { map: m, title: mm.title_ja, path, hue: ot ? hueOf(ot, treeHues(ot), sel) : null };
  }) : [];
  const warnings = [...((tree && tree.warnings) || [])].filter((w) => /more than about 150/.test(w)).map(() => (tree.placements.length + " 項目：1 枚の目安 100〜150 を超えています"));
  const regionsList = g ? g.regions.slice().sort((a, b) => (a.r.side === b.r.side ? a.r.ord - b.r.ord : sideRank(a.r.side) - sideRank(b.r.side))) : [];
  const labelOf = (/** @type {string} */ x) => (items[x] || {}).ja || x;

  const langSeg = html`<span class="kbm-seg" role="group" aria-label="表示言語">
    ${[["ja", "JA"], ["en", "EN"], ["both", "両方"]].map(([v, t]) => html`<button type="button" key=${v} aria-pressed=${lang === v ? "true" : "false"} onClick=${() => setLang(v)}>${t}</button>`)}
  </span>`;
  const toolbar = html`<div class="kbm-tools">
    <select class="kbm-switch" aria-label="地図" value=${id} onChange=${(e) => {
      const v = e.currentTarget.value;
      if (v === "+") setDialog("create"); else app.navigate("/kb/maps/" + encodeURIComponent(v));
    }}>
      ${maps.map((m) => html`<option key=${m.id} value=${m.id}>${(lang === "en" ? m.title_en || m.title_ja : m.title_ja) + (m.kind === "project" ? "（プロジェクト）" : "")}</option>`)}
      ${!maps.some((m) => m.id === id) && html`<option value=${id}>${title}</option>`}
      ${!phone && !off && html`<option value="+">＋ 新しい地図…</option>`}
    </select>
    <span class="kbm-search"><input type="search" placeholder="地図内を検索" value=${q} aria-label="地図内を検索"
      onInput=${(e) => { setQ(e.currentTarget.value); setHitIdx(0); }} onKeyDown=${onSearchKey} />
      ${q && html`<span class="kbm-hits">${hits.list.length}</span>`}</span>
    ${!phone && langSeg}
    <button type="button" class="kbm-btn" onClick=${fit} title="全体を表示（0）">全体</button>
    <${PinButton} kind="map" id=${id} compact=${phone} />
    <button type="button" class="kbm-btn" disabled=${!last} onClick=${() => { if (last) { select(last, false); requestAnimationFrame(() => reveal(last, true)); } }} title="最後に選んだ項目へ">現在地</button>
    ${!phone && map && html`<button type="button" class="kbm-btn" aria-pressed=${editing ? "true" : "false"} disabled=${off}
      title=${off ? "オフライン：地図の変更にはハブが要る" : ""} onClick=${() => { setEditing(!editing); setLinking(null); }}>編集</button>`}
    <span class="kbm-menu-wrap"><button type="button" class="kbm-btn" aria-expanded=${menu ? "true" : "false"} aria-label="その他" onClick=${() => setMenu(!menu)}>⋯</button>
      ${menu && html`<div class="kbm-menu" role="menu">
        ${phone && html`<div class="kbm-menu-row">表示 ${langSeg}</div>`}
        <button type="button" role="menuitemcheckbox" aria-checked=${moves ? "true" : "false"} onClick=${() => { setMoves(!moves); setMenu(false); }}>${moves ? "✓ " : ""}前に確認した配置からの動き</button>
        <button type="button" role="menuitemcheckbox" aria-checked=${legend ? "true" : "false"} onClick=${() => { setLegend(!legend); setMenu(false); }}>${legend ? "✓ " : ""}凡例</button>
        ${phone && html`<button type="button" role="menuitemcheckbox" aria-checked=${chips ? "true" : "false"} onClick=${() => { setChips(!chips); setMenu(false); }}>${chips ? "✓ " : ""}領域の一覧</button>`}
        ${!phone && !off && html`<button type="button" role="menuitem" onClick=${() => { setDialog("create"); setMenu(false); }}>新しい地図…</button>`}
        <a role="menuitem" href="/kb/links">項目・地図・ページの対応</a>
      </div>`}</span>
  </div>`;

  const fb = feedback && feedback.m;
  return html`<div class=${"main kbm-main" + (open && sel ? " side-open" : "") + (phone ? " phone" : "")}>
    <${TopBar} app=${app} title=${title} />
    ${toolbar}
    ${off && html`<div class="kbm-banner status kbm-offline" role="status">オフライン：地図は読むだけ．変更，提案の判断，版の比較，状態の設定はハブにつながってから（理解の印は送信待ちに入る）</div>`}
    ${(pending || warnings.length > 0 || growth.newIds.size > 0 || growth.moved.size > 0 || feedback) && html`<div class="kbm-banner status">
      ${warnings.map((w) => html`<span class="kbm-pill warn" key=${w}>${w}</span>`)}
      ${warnings.length > 0 && html`<span class="kbm-advice">大きな領域を別の地図に分けると読みやすい${!off && !phone ? (splitFrom ? "：" : "（項目を選ぶと，その領域を別の地図にできる）") : ""}
        ${!off && !phone && splitFrom && html`<button type="button" class="kbm-btn small" disabled=${splitting} onClick=${split}>「${labelOf(splitFrom)}」の領域を別の地図にする</button>`}</span>`}
      ${growth.newIds.size > 0 && html`<span><span class="kbm-newdot"></span>新しい項目 ${growth.newIds.size}</span>`}
      ${growth.moved.size > 0 && !feedback && html`<span>動いた項目 ${growth.moved.size}</span>`}
      ${fb && html`<span class="kbm-metrics">この変更で動いた項目 <b>${fb.moved}</b> / ${fb.common}（最大 ${fb.max_rows} 行${fb.max_lanes ? "・" + fb.max_lanes + " 列" : ""}）・順序の逆転 <b class=${fb.order_violations ? "bad" : ""}>${fb.order_violations}</b>${feedback.over.length ? html`・<b class="bad">あふれた領域 ${feedback.over.map(labelOf).join("，")}</b>` : ""}</span>`}
      ${pending > 0 && !edition && !off && html`<span class="kbm-pill">提案中の版 ${pending} <button type="button" class="kbm-btn small" onClick=${async () => { try { setEdition(await getEdition(id, pending)); } catch (e) { toast(/** @type {any} */ (e).message); } }}>比べる</button></span>`}
      ${(growth.newIds.size > 0 || growth.moved.size > 0 || feedback) && html`<button type="button" class="kbm-btn small" onClick=${ack}>確認済みにする</button>`}
    </div>`}
    ${proposals.length > 0 && !off && html`<${ProposalBanner} proposals=${proposals} preview=${preview && { ...preview, added: proposal ? proposal.count : 0 }} onPreview=${showPreview}
      draft=${map && map.state !== "frozen"} label=${labelOf}
      onDecided=${async (/** @type {string} */ d) => { setPreview(null); await reloadProposals(); if (d === "approve") setTimeout(() => afterEdit(null), 400); }} />`}
    ${editing && !off && map && html`<${MapAdmin} tree=${tree} onChanged=${afterEdit} onEdition=${() => setDialog("edition")} />`}
    <div class="kbm-body">
      ${tree && !tree.placements.length && !off && html`<${EmptyMap} mapID=${id} title=${title} known=${known} onChanged=${afterEdit} />`}
      <div class="kbm-stage">
        <svg ref=${svgRef} class="kbm-svg" tabindex="0" role="application" aria-label=${title + "の地図"} onClick=${onClick} onKeyDown=${onKey}
          onPointerDown=${drag.down} onPointerMove=${drag.move} onPointerUp=${drag.up}>
          <g ref=${gRef}>
            ${g && html`<${Sheet} g=${g} hues=${hues} states=${states} tallies=${(counts && counts.counts && counts.counts.regions) || {}} project=${project}
              shared=${shared} sel=${sel} alt=${alt} newIds=${growth.newIds} ghosts=${moves ? growth.ghosts : null} hits=${hits.set}
              proposal=${proposal} dropTarget=${drag.target} linkOn=${linkOn} links=${tree.links} idp="m" />`}
            ${drag.preview}
          </g>
        </svg>
        ${!g && html`<div class="kbm-loading">読み込み中…</div>`}
        ${linking && html`<div class="kbm-banner pick">リンク先の項目をクリックしてください（Esc で中止）</div>`}
        <${Legend} open=${legend} setOpen=${setLegend} alt=${alt} setAlt=${setAlt} project=${project} />
        <div class="kbm-zoom"><button type="button" aria-label="拡大" onClick=${() => pz.current && pz.current.zoomBy(1.3)}>＋</button>
          <button type="button" aria-label="縮小" onClick=${() => pz.current && pz.current.zoomBy(1 / 1.3)}>−</button></div>
        ${chips && phone && !open && html`<div class="kbm-chips" role="toolbar" aria-label="領域">
          ${regionsList.map((r) => html`<button type="button" key=${r.id} class=${"kbm-rchip kb-c " + hueClass(hues[r.id])} data-d="1" data-u="known"
            onClick=${() => zoomTo(regionBox(g, r.id))}>${labelOf(r.id)}</button>`)}
          <button type="button" class="kbm-rchip all" onClick=${fit}>全体</button></div>`}
      </div>
      ${open && selP && html`<${SideView} item=${{ id: sel, ...(items[sel] || {}) }} state=${states.get(sel)} hue=${hueOf(tree, hues, sel)} lang=${lang} phone=${phone}
        others=${otherLines} understanding=${{ level: (states.get(sel) || {}).level || "unrated", at: uAt && uAt.level === (states.get(sel) || {}).level ? uAt.at : 0 }} onLevel=${setLevel} onClose=${() => setOpen(false)}
        project=${project} mapID=${id} step=${!!selParent && selParent.group === "sequence"} onStatus=${off ? undefined : onStatus}>
        ${editing && !off && !phone && html`<${EditPanel} key=${sel} tree=${tree} items=${items} known=${known || {}} sel=${sel} linking=${linking} setLinking=${setLinking}
          onChanged=${afterEdit} onSelect=${(/** @type {string} */ x) => select(x, true)} />`}
      </${SideView}>`}
    </div>
    ${dialog === "create" && html`<${CreateMapDialog} items=${known || {}} onClose=${() => setDialog("")}
      onCreated=${(/** @type {string} */ m) => { setDialog(""); app.navigate("/kb/maps/" + encodeURIComponent(m)); }} />`}
    ${dialog === "edition" && tree && html`<${EditionDialog} tree=${tree} onClose=${() => setDialog("")}
      onProposed=${(/** @type {any} */ e) => { setDialog(""); setEdition(e); setPending(e.edition); }} />`}
    ${edition && tree && html`<${EditionCompare} tree=${tree} items=${items} states=${states} edition=${edition} lang=${lang} alt=${alt} hues=${hues}
      phone=${phone} project=${project} onClose=${() => setEdition(null)}
      onDecided=${async (/** @type {string} */ d) => { setEdition(null); setPending(0); const t = await reload(); if (d === "adopt") { const s = { edition: t.map.edition, positions: posList(t) }; writeSeen(id, s); setSeen(s); setFeedback(null); fitted.current = false; } toast(d === "adopt" ? "新しい版を採用しました" : "新しい版を破棄しました", "info"); }} />`}
  </div>`;
}

const sideRank = (/** @type {string} */ s) => ({ top: 0, left: 1, right: 2, bottom: 3 })[/** @type {"top"} */ (s)] ?? 4;

/** Hue of an item's region on a map view. */
function hueOf(/** @type {any} */ tree, /** @type {Record<string, number>} */ hues, /** @type {string} */ item) {
  const p = tree.placements.find((/** @type {any} */ x) => x.item_id === item);
  if (!p || p.depth === 0) return null;
  return hues[p.depth === 1 ? p.item_id : p.region] ?? null;
}
