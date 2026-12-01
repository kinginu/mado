// /kb/pages/<id>: one page with its outline, mini-maps, marks, recall mode, history,
// the reader view and the person's editing (DESIGN §33.18). Owned by the page-ui track.
import { html, h, useState, useEffect, useMemo, useRef, useCallback } from "../lib.js";
import { Page } from "./page.js";
import { toast } from "../components/toast.js";
import * as marks from "../kb/marks.js";
import { getPage, getMap, getItem, pageProvenance, pageRecords, pageHead, sessionSummary, itemIndex, mapHref } from "../kb/pages_api.js";
import { parseArticle, renderBody, outlineOf, headerOf, ownChars, textBlocks } from "../kb/page_render.js";
import { Related } from "../kb/page_related.js";
import { MiniMap } from "../kb/page_minimap.js";
import { History, updatedSections, createdEvent, actor } from "../kb/page_history.js";
import { TextFixEditor, SourceEditor, VersionsPanel, Diff, blockSegments, segText, spliceLocal, sectionSource, sendFixRequest, textFixRequest, textFixError } from "../kb/page_edit.js";
import { ItemChip, Ask, Outline, ResumeBar, ReaderPane } from "../kb/page_parts.js";
import { contentContext, itemTargets, ReadToggle } from "../kb/page_body.js";
import { PageMenu, Attachments } from "../kb/page_manage.js";
import { tick, tracker, TICK_MS, IDLE_MS } from "../kb/page_autoread.js";
import { PinButton } from "../kb/offline_ui.js";
import { isOffline } from "../kb/offline.js";
import { TYPE_JA, LABEL_JA, hueClass, itemLabel, fmtDay, fmtMin, canEdit, treeIndex, goTo } from "../kb/page_util.js";

const POLL_MS = 20000;

/** Loads everything the page view needs; reload() refetches. */
function usePageData(/** @type {string} */ id) {
  const [st, setSt] = useState(/** @type {any} */ ({ loading: true }));
  const load = useCallback(async () => {
    try {
      const [d, items] = await Promise.all([getPage(id), itemIndex().catch(() => new Map())]);
      // the shared index may predate items made since (on a map); the page's own are fresh
      for (const it of d.items || []) items.set(it.id, it);
      const art = parseArticle(d.page.html);
      if (!art) throw new Error("ページのソースに article がない");
      const head = headerOf(art);
      const item = d.page.item || head.item;
      const outline = outlineOf(art);
      const bodyRefs = [...new Set([...art.querySelectorAll("a[href^='item:']")].map((a) => (a.getAttribute("href") || "").slice(5)))];
      // The maps of the page's item, as the map route gives them, and the item's contexts there.
      const mapIDs = [...new Set((d.placements || []).filter((/** @type {any} */ p) => p.item_id === item).map((/** @type {any} */ p) => p.map_id))];
      const [views, info, records, prov] = await Promise.all([
        Promise.all(mapIDs.map((m) => getMap(m).catch(() => null))).then((vs) => vs.filter(Boolean)),
        item ? getItem(item).catch(() => null) : Promise.resolve(null),
        /data-record=/.test(d.page.html) ? pageRecords(id).then((r) => r.records || {}, () => ({})) : Promise.resolve({}),
        pageProvenance(id).catch(() => ({ events: [], sessions: {} })),
      ]);
      const sectionItems = outline.flatMap((/** @type {any} */ s) => s.items);
      const targets = await itemTargets(views, d.links, [...bodyRefs, ...sectionItems]);
      const sids = [...new Set((prov.events || []).map((/** @type {any} */ e) => e.session_id).filter(Boolean))];
      const sums = await Promise.all(sids.map((s) => sessionSummary(s)));
      const summaries = Object.fromEntries(sids.map((s, i) => [s, sums[i]]));
      const contexts = (info && info.contexts) || [];
      const home = (items.get(item) || {}).home_map;
      views.sort((/** @type {any} */ a, /** @type {any} */ b) => (b.map.id === home ? 1 : 0) - (a.map.id === home ? 1 : 0));
      const maps = views.map((/** @type {any} */ v) => ({ tree: v, ix: treeIndex(v), ctx: contexts.find((/** @type {any} */ c) => c.map_id === v.map.id) || null }));
      setSt({ d, items, head, item, outline, bodyRefs, maps, targets, records, prov, summaries, html: d.page.html });
    } catch (e) {
      setSt({ error: /** @type {any} */ (e).status === 404 ? "このページはない（削除されたか，ID が違う）" : /** @type {any} */ (e).message });
    }
  }, [id]);
  useEffect(() => { load(); }, [load]);
  return { st, setSt, reload: load };
}

export function KBPageView({ app, id }) {
  const { st, setSt, reload } = usePageData(id);
  const [, setTick] = useState(0);
  const [cp, setCp] = useState(() => { try { return localStorage.getItem("mado.kb.cp") || "top"; } catch (e) { return "top"; } });
  const query = new URLSearchParams(location.search);
  const qRecall = query.get("recall") === "1";
  const qEdit = query.get("edit") || "";
  const [recall, setRecall] = useState(qRecall ? 0 : -1); // -1 off, 0 headings, 1 要点
  const [opened, setOpened] = useState(/** @type {Set<string>} */ (new Set()));
  const [ai, setAi] = useState(false);
  const [current, setCurrent] = useState("");
  const [resume, setResume] = useState(/** @type {any} */ (null));
  const [fix, setFix] = useState(/** @type {any} */ (null));
  const [srcEd, setSrcEd] = useState("");
  const [versions, setVersions] = useState(false);
  const [conflict, setConflict] = useState(/** @type {any} */ (null));
  const [newer, setNewer] = useState(0);
  const root = useRef(/** @type {HTMLDivElement|null} */ (null));
  const armed = useRef({ on: !location.hash, last: Date.now() });
  const trk = useRef(tracker());
  const off = isOffline(); // the app re-renders when the hub comes and goes
  const editable = canEdit() && !off;

  useEffect(() => marks.subscribe(() => setTick((n) => n + 1)), []);
  useEffect(() => { marks.sync(); }, [id]);
  useEffect(() => { document.title = st.head ? `${st.head.title} · mado` : "mado"; }, [st.head]);
  // a changed ?recall= on the open page switches the mode
  const firstRecall = useRef(true);
  useEffect(() => {
    if (firstRecall.current) { firstRecall.current = false; return; }
    setRecall(qRecall ? 0 : -1); setOpened(new Set()); setResume(null);
  }, [qRecall]);
  // ?edit=1 (a new page) opens the first section's source, ?edit=<id> that section
  useEffect(() => {
    if (!editable || !qEdit || !st.outline) return;
    setSrcEd(qEdit === "1" ? (st.outline[0] || {}).id || "" : qEdit);
  }, [qEdit, !!st.outline]);
  // another client's change: poll the page's head while the tab is visible
  const loaded = st.d ? st.d.page.version : 0;
  useEffect(() => {
    if (!loaded) return;
    setNewer(0);
    const check = () => {
      if (document.hidden) return;
      pageHead(id).then((hd) => { if (hd.version > loaded) setNewer(hd.version); }, () => {});
    };
    const t = setInterval(check, POLL_MS);
    document.addEventListener("visibilitychange", check);
    return () => { clearInterval(t); document.removeEventListener("visibilitychange", check); };
  }, [id, loaded]);

  const art = useMemo(() => {
    if (!st.html) return null;
    const a = parseArticle(st.html);
    if (a && cp === "bottom") {
      const c = a.querySelector(':scope > section[data-role="checkpoints"]'), s = a.querySelector(':scope > section[data-role="sources"]');
      if (c && s) s.before(c);
    }
    return a;
  }, [st.html, cp]);
  const versionOf = useMemo(() => {
    /** @type {Record<string, number>} */
    const v = {};
    for (const s of (st.d && st.d.sections) || []) v[s.id] = s.version;
    return v;
  }, [st.d]);
  const chars = useMemo(() => {
    /** @type {Record<string, number>} */
    const c = {};
    if (art) for (const s of art.querySelectorAll("section[id]")) c[s.id] = ownChars(s);
    return c;
  }, [art]);

  const scroller = () => /** @type {HTMLElement|null} */ (root.current && root.current.closest(".scroller"));
  const sectionEl = (/** @type {string} */ sid) => document.getElementById("kbs-" + sid);
  const jump = useCallback((/** @type {string} */ sid, offset = 0, flash = true) => {
    const el = sectionEl(sid), sc = scroller();
    if (!el || !sc) return;
    armed.current.on = false; // a jump is not reading
    const r = el.getBoundingClientRect(), top = sc.getBoundingClientRect().top;
    sc.scrollTop += r.top - top + offset * r.height - 12;
    if (flash) { el.classList.remove("pg-target"); void el.offsetWidth; el.classList.add("pg-target"); }
    history.replaceState(null, "", location.pathname + location.search + "#" + sid);
  }, []);

  useEffect(() => {
    const onHash = () => { const h = decodeURIComponent(location.hash.slice(1)); if (h && sectionEl(h)) jump(h); };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [jump]);

  // first paint: anchor, ?resume=1, or offer the resume bar
  const started = useRef(false);
  useEffect(() => {
    if (!art || started.current) return;
    started.current = true;
    requestAnimationFrame(() => {
      const hash = decodeURIComponent(location.hash.slice(1));
      const pos = marks.position(id);
      if (hash && sectionEl(hash)) jump(hash);
      else if (query.get("resume") === "1" && pos && sectionEl(pos.section_id)) jump(pos.section_id, pos.offset, false);
      else if (recall < 0 && pos && !["summary", "checkpoints"].includes(pos.section_id) && sectionEl(pos.section_id)) {
        const s = st.outline.find((/** @type {any} */ o) => o.id === pos.section_id);
        setResume({ ...pos, heading: s ? s.heading : pos.section_id });
      }
    });
  }, [art]);

  // input arms the reader; the scroll tracks the current section and the reading position
  useEffect(() => {
    const sc = scroller();
    if (!sc || !art) return;
    const arm = () => { armed.current.on = true; armed.current.last = Date.now(); };
    const opts = { passive: true };
    sc.addEventListener("wheel", arm, opts); sc.addEventListener("touchmove", arm, opts); sc.addEventListener("pointerdown", arm, opts);
    window.addEventListener("keydown", arm);
    let lastPos = 0;
    const onScroll = () => {
      const top = sc.getBoundingClientRect().top + 90;
      let cur = "", curEl = null;
      for (const s of st.outline) { const el = sectionEl(s.id); if (el && el.getBoundingClientRect().top <= top) { cur = s.id; curEl = el; } }
      setCurrent(cur);
      if (recall >= 0 || !armed.current.on || !curEl || Date.now() - lastPos < 2000) return;
      lastPos = Date.now();
      const r = curEl.getBoundingClientRect();
      const off = Math.round(Math.max(0, Math.min(1, (top - r.top) / Math.max(1, r.height))) * 100) / 100;
      const p = marks.position(id);
      if (!p || p.section_id !== cur || Math.abs(p.offset - off) >= 0.05) marks.setPosition(id, cur, off);
    };
    sc.addEventListener("scroll", onScroll, opts);
    onScroll();
    return () => {
      sc.removeEventListener("wheel", arm); sc.removeEventListener("touchmove", arm); sc.removeEventListener("pointerdown", arm);
      window.removeEventListener("keydown", arm); sc.removeEventListener("scroll", onScroll);
    };
  }, [art, recall, st.outline]);

  // the auto-read tick (kb/page_autoread.js)
  useEffect(() => {
    if (!art) return;
    const t = setInterval(() => {
      const sc = scroller();
      if (!sc) return;
      const counting = !document.hidden && recall < 0 && armed.current.on && Date.now() - armed.current.last < IDLE_MS;
      const box = sc.getBoundingClientRect();
      const geo = [];
      for (const s of st.outline) {
        const el = sectionEl(s.id);
        if (!el) continue;
        const r = el.getBoundingClientRect();
        const nested = el.querySelector(":scope > section");
        const bottom = nested ? nested.getBoundingClientRect().top : r.bottom;
        geo.push({ id: s.id, top: r.top - box.top, bottom: bottom - box.top, chars: chars[s.id] || 0 });
      }
      const view = { top: 0, bottom: sc.clientHeight, atTop: sc.scrollTop <= 2, atBottom: sc.scrollTop + sc.clientHeight >= sc.scrollHeight - 2, counting };
      const done = tick(trk.current, geo, view, (sid) => marks.readState(id, sid, versionOf[sid] || 1) === "read");
      for (const sid of done) marks.setRead(id, sid, versionOf[sid] || 1);
    }, TICK_MS);
    // the tracker's state for checks in a browser (start, end, dwell and need per section)
    /** @type {any} */ (window).__kbReading = () => JSON.parse(JSON.stringify(trk.current));
    return () => clearInterval(t);
  }, [art, recall, versionOf, chars, st.outline]);

  if (st.error) return html`<${Page} app=${app} title="ページ"><div class="kb-error">${st.error}</div></${Page}>`;
  if (st.loading || !art) return html`<${Page} app=${app} title="ページ"><div class="muted kb-loading">読み込み中…</div></${Page}>`;

  const { d, items, head, item, outline, maps, targets, records, prov, summaries } = st;
  const firstCtx = maps.length ? maps[0].ctx : null;
  const regionHue = firstCtx && firstCtx.hue != null ? firstCtx.hue : maps.length ? maps[0].ix.hues[(maps[0].ix.by.get(item) || {}).region || item] : null;
  const stateOf = (/** @type {string} */ sid) => marks.readState(id, sid, versionOf[sid] || 1);
  const unread = new Set(outline.filter((/** @type {any} */ s) => stateOf(s.id) !== "read").map((/** @type {any} */ s) => s.id));
  const bms = new Set(outline.filter((/** @type {any} */ s) => marks.bookmarked(id, s.id)).map((/** @type {any} */ s) => s.id));
  const upd = updatedSections(prov.events || []);
  const created = createdEvent(prov.events || []);
  const headings = Object.fromEntries(outline.map((/** @type {any} */ s) => [s.id, s.heading]));
  const mapTitle = (/** @type {string} */ m) => { const v = maps.find((/** @type {any} */ x) => x.tree.map.id === m); return v ? v.tree.map.title_ja || m : m; };
  /** The maps an item is placed on (from the page route's placements). */
  const mapsOf = (/** @type {string} */ it) => [...new Set((d.placements || []).filter((/** @type {any} */ p) => p.item_id === it).map((/** @type {any} */ p) => p.map_id))];

  const markAll = () => { for (const s of outline) if (stateOf(s.id) !== "read") marks.setRead(id, s.id, versionOf[s.id] || 1); };
  const recallOn = recall >= 0;
  const reveal = (/** @type {string} */ sid) => setOpened((o) => { const n = new Set(o); if (n.has(sid)) n.delete(sid); else n.add(sid); return n; });

  /** After a save by the person: refresh, and the changed sections count as read. */
  const onSaved = async (/** @type {any} */ r) => {
    const changed = (r && r.changed) || [];
    for (const sid of changed) if (r.sections && r.sections[sid]) marks.setRead(id, sid, r.sections[sid]);
    toast(changed.length ? `保存した（${changed.map((/** @type {string} */ c) => headings[c] || c).join("，")}）` : "変更なし", "info");
    await reload();
  };
  const fixCtx = {
    page: d.page,
    version: (/** @type {string} */ sid) => versionOf[sid],
    sectionHTML: (/** @type {string} */ sid) => sectionSource(st.html, sid),
    optimistic: (/** @type {string} */ sid, /** @type {string} */ secHTML) => {
      const before = st.html;
      setSt((/** @type {any} */ s) => ({ ...s, html: spliceLocal(s.html, sid, secHTML) }));
      return () => setSt((/** @type {any} */ s) => ({ ...s, html: before }));
    },
    onSaved,
    onConflict: async (/** @type {string} */ sid, /** @type {any} */ mine) => {
      await reload();
      setConflict({ sid, ...mine });
    },
  };

  const heading = (/** @type {Element} */ sec, /** @type {string} */ tag, /** @type {any[]} */ kids) => {
    const sid = sec.id, its = (sec.getAttribute("data-item") || "").split(/\s+/).filter(Boolean);
    const ms = its.length ? mapsOf(its[0]) : [];
    return h(tag, { onClick: recallOn ? () => reveal(sid) : undefined }, [
      ...kids,
      ms.map((m) => html`<a class="pg-mapref" href=${mapHref(m, its[0])}
        title=${mapTitle(m) + " の項目：" + its.map((x) => itemLabel(items, x)).join("，")}>${ms.length > 1 ? "地図：" + mapTitle(m).slice(0, 6) : "地図"}</a>`),
      upd.ids.has(sid) && html`<span class="pg-mark pg-mark-new" title=${"最終編集 " + fmtMin(upd.last.at) + "（" + actor(upd.last) + "）で変更"}>更新</span>`,
      html`<span class="pg-tools">
        <${ReadToggle} page=${id} sid=${sid} version=${versionOf[sid]} />
        <button type="button" class="pg-bm" title="しおり" aria-pressed=${bms.has(sid) ? "true" : "false"}
          onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); marks.setBookmark(id, sid, !bms.has(sid)); }}><svg viewBox="0 0 10 13" aria-hidden="true"><path d="M1 1h8v11l-4-3-4 3z" /></svg></button>
        ${editable && html`<button type="button" class="pg-edbtn" title="この節のソースを編集" onClick=${(/** @type {Event} */ e) => { e.stopPropagation(); setSrcEd(sid); }}>ソース</button>`}
      </span>`,
      ...its.map((it) => html`<${ItemChip} d=${d} item=${it} prefix=${its.length > 1 ? itemLabel(items, it) : ""} />`),
    ]);
  };
  const nextSection = (/** @type {string} */ sid) => {
    const i = outline.findIndex((/** @type {any} */ s) => s.id === sid);
    return i >= 0 && i + 1 < outline.length ? outline[i + 1].id : "";
  };

  const ctx = {
    ...contentContext({ id, items, targets, records }),
    heading,
    sectionClass: (/** @type {Element} */ sec) => [unread.has(sec.id) && "pg-unread", stateOf(sec.id) === "changed" && "pg-changed",
      bms.has(sec.id) && "pg-bookmarked", (opened.has(sec.id) || (recall >= 1 && sec.getAttribute("data-role") === "checkpoints")) && "pg-open"].filter(Boolean).join(" "),
    after: (/** @type {Element} */ sec) => {
      const sid = sec.id, role = sec.getAttribute("data-role") || "";
      const its = (sec.getAttribute("data-item") || "").split(/\s+/).filter(Boolean);
      const out = [];
      if (recallOn && role === "checkpoints" && (recall >= 1 || opened.has(sid)) && item) out.push(html`<${Ask} item=${item} />`);
      if (recallOn && opened.has(sid)) for (const it of its) out.push(html`<${Ask} item=${it} label=${itemLabel(items, it)} />`);
      if ((role === "sources" || role === "references") && !sec.parentElement?.closest("section")) {
        out.push(html`<${Attachments} page=${d.page} list=${d.attachments || []} editable=${editable} onChanged=${reload} />`);
      }
      if (srcEd === sid) {
        const nx = nextSection(sid);
        out.push(html`<${SourceEditor} key=${sid} page=${d.page} pageHTML=${st.html} sid=${sid} version=${versionOf[sid]} onSaved=${onSaved}
          onClose=${() => setSrcEd("")} onNext=${nx ? () => { setSrcEd(nx); requestAnimationFrame(() => jump(nx, 0, false)); } : null} />`);
      }
      if (conflict && conflict.sid === sid) out.push(html`<${ConflictBox} c=${conflict} page=${d.page} html=${st.html} version=${versionOf[sid]} onSaved=${onSaved} onClose=${() => setConflict(null)} />`);
      return out;
    },
    block: (/** @type {string} */ sid, /** @type {number} */ n) => {
      if (!editable) return null;
      const on = fix && fix.sid === sid && fix.n === n;
      return {
        props: { "data-kb-blk": sid + ":" + n, class: on ? "pg-fixing" : undefined },
        extra: on ? html`<${TextFixEditor} sid=${sid} index=${n} text=${fix.text} ctx=${fixCtx} onClose=${() => setFix(null)} />` : null,
      };
    },
  };
  const body = renderBody(art, ctx);

  // links inside the article: in-page anchors scroll, page links keep their #section
  const onClick = (/** @type {MouseEvent} */ e) => {
    const a = /** @type {HTMLElement} */ (e.target).closest("a");
    if (!a || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || a.target) return;
    const href = a.getAttribute("href") || "";
    if (href.startsWith("#")) { e.preventDefault(); jump(href.slice(1)); return; }
    if (href.startsWith("/kb/pages/" + encodeURIComponent(id) + "#")) { e.preventDefault(); jump(href.split("#")[1]); return; }
    if (href.startsWith("/kb/")) { e.preventDefault(); goTo(app, href); }
  };
  const onDbl = (/** @type {MouseEvent} */ e) => {
    if (!editable || recallOn) return;
    const b = /** @type {HTMLElement} */ (e.target).closest("[data-kb-blk]");
    if (!b || /** @type {HTMLElement} */ (e.target).closest(".pg-fix, a, button")) return;
    const [sid, n] = (b.getAttribute("data-kb-blk") || "").split(":");
    const sec = parseArticle(st.html);
    const s = sec && sec.querySelector(`section[id="${CSS.escape(sid)}"]`);
    const blk = s && textBlocks(s)[+n];
    if (!blk) return;
    e.preventDefault();
    setFix({ sid, n: +n, text: segText(blockSegments(blk)) });
  };

  const toolbar = html`<div class="pg-bar">
    <span class="pg-seg"><span>要点の位置</span>${["top", "bottom"].map((v) => html`<button type="button" aria-pressed=${cp === v ? "true" : "false"}
      onClick=${() => { setCp(v); try { localStorage.setItem("mado.kb.cp", v); } catch (e) { /* private */ } }}>${v === "top" ? "上" : "下"}</button>`)}</span>
    <button type="button" class="pg-seg1" aria-pressed=${recallOn ? "true" : "false"} onClick=${() => { setRecall(recallOn ? -1 : 0); setOpened(new Set()); setResume(null); }}>想起モード</button>
    <button type="button" class="pg-seg1" aria-pressed=${ai ? "true" : "false"} onClick=${() => setAi(!ai)}>AI が読む形</button>
    <${PinButton} kind="page" id=${id} path=${d.page.path} maps=${[...new Set((d.placements || []).map((/** @type {any} */ x) => x.map_id))]} />
    ${off && canEdit() && html`<span class="pg-offnote muted" role="status">オフライン：読む・印を付けるだけ．編集はハブにつながってから</span>`}
    ${editable && html`<button type="button" class="pg-seg1 pg-deskonly" aria-pressed=${versions ? "true" : "false"} onClick=${() => setVersions(!versions)}>版の履歴</button>`}
    ${editable && html`<${PageMenu} app=${app} page=${d.page} label=${d.label} onChanged=${reload} />`}
  </div>`;
  const lbl = d.label || {};

  return html`<${Page} app=${app} title=${head.title} wide=${true} extra=${toolbar}>
    <div class=${["kb-pg", hueClass(regionHue), recallOn && "pg-recall", recallOn && "pg-recall-" + recall, ai && "pg-ai"].filter(Boolean).join(" ")} ref=${root}>
      ${newer > 0 && html`<div class="pg-newer" role="status">このページは別の場所で更新された（版 ${d.page.version} → ${newer}）．
        <button type="button" onClick=${() => { reload(); setNewer(0); }}>読み込み直す</button></div>`}
      <div class="pg-wrap">
        <main class="pg-doc" onClick=${onClick} onDblClick=${onDbl}>
          <article class="pg-article">
            <header>
              <div class="pg-kind"><span class="pg-chip pg-type">${TYPE_JA[head.type] || head.type}</span>
                ${maps.map((/** @type {any} */ m) => {
                  const c = m.ctx || {}, reg = c.region || (m.ix.by.get(item) || {}).region || "";
                  return html`<a class=${"pg-chip " + hueClass(c.hue != null ? c.hue : m.ix.hues[reg || item])} href=${mapHref(m.tree.map.id, item)}>${m.tree.map.title_ja || m.tree.map.id}${reg && reg !== item ? " › " + itemLabel(items, reg) : ""}</a>`;
                })}
                ${lbl.effective && lbl.effective !== "normal" && html`<span class=${"pg-chip pg-label pg-label-" + lbl.effective} title=${lbl.reason_ja || lbl.reason || ""}>${LABEL_JA[lbl.effective] || lbl.effective}</span>`}</div>
              <h1>${head.title}</h1>
              ${item && html`<div class="pg-u-row"><${ItemChip} d=${d} item=${item} /></div>`}
              <dl>
                ${head.props.map((/** @type {string[]} */ [k, v]) => html`<div><dt>${k}</dt><dd>${v}</dd></div>`)}
                ${created && html`<div class="pg-derived"><dt>作成</dt><dd>${fmtDay(created.at)}（${actor(created)}）</dd></div>`}
                <div class="pg-derived pg-unread-count"><dt>未読</dt><dd>${unread.size ? html`${unread.size} 節 <button type="button" class="pg-allread" onClick=${markAll}>すべて既読にする</button>` : "なし"}</dd></div>
              </dl>
            </header>
            ${recallOn && html`<div class="pg-recall-box"><p><b>想起</b>　これは地図のどこにあり，何を知っているか．位置と見出しを手がかりに要点を声に出して言ってから開く．</p>
              <button type="button" class="pg-recall-next" onClick=${() => { if (recall === 0) setRecall(1); else { setRecall(-1); setOpened(new Set()); } }}>${recall === 0 ? "要点を表示" : "本文をすべて表示"}</button>
              <small>見出しをタップすると，その節だけ開く</small></div>`}
            ${body}
          </article>
          <${History} events=${prov.events} sessions=${prov.sessions || {}} summaries=${summaries} headings=${headings} />
          <${Related} item=${item} maps=${maps} items=${items} bodyRefs=${st.bodyRefs}
            target=${(/** @type {string} */ it, /** @type {string} */ mapID) => {
              const t = targets.get(it) || {};
              if (t.page_id) return { href: t.page_id === id ? "#" + (t.section_id || "") : "/kb/pages/" + encodeURIComponent(t.page_id) + (t.section_id ? "#" + t.section_id : ""), missing: false };
              const m = mapID || t.map || (maps.find((/** @type {any} */ x) => x.ix.by.has(it)) || { tree: { map: { id: "" } } }).tree.map.id;
              return { href: m ? mapHref(m, it) : "/kb/links", missing: true };
            }} />
        </main>
        ${ai && html`<aside class="pg-aipane"><${ReaderPane} pageID=${id} version=${d.page.version} focus=${current} /></aside>`}
        <aside class="pg-rail">
          ${maps.length > 0 && html`<div class="pg-card pg-minicard"><h3>地図での位置${maps.length > 1 ? `（${maps.length} 枚の地図）` : ""}</h3>
            ${maps.map((/** @type {any} */ m) => html`<${MiniMap} view=${m.tree} ctx=${m.ctx} item=${item} items=${items}
              others=${(d.links || []).filter((/** @type {any} */ l) => l.section_id).map((/** @type {any} */ l) => l.item_id)} />`)}
            <div class="pg-mini-cap">○ このページ　● ページ内の節</div></div>`}
          <${Outline} outline=${outline} current=${current} unread=${unread} bookmarked=${bms} onGo=${(/** @type {string} */ sid) => jump(sid)} />
        </aside>
      </div>
      ${versions && editable && html`<div class="pg-sheet"><${VersionsPanel} page=${d.page} sections=${d.sections} onSaved=${onSaved} onClose=${() => setVersions(false)} /></div>`}
      ${resume && html`<${ResumeBar} heading=${resume.heading} at=${resume.at} onClose=${() => setResume(null)}
        onGo=${() => { jump(resume.section_id, resume.offset, false); setResume(null); }} />`}
      ${marks.pending() > 0 && html`<div class="kb-sync muted" title=${marks.syncError() || ""}>未送信の印 ${marks.pending()} 件${marks.syncError() ? "（オフライン）" : ""}</div>`}
    </div>
  </${Page}>`;
}

/** After a stale save: the section as it is now against what the person edited, and a retry. */
function ConflictBox({ c, page, html: pageHTML, version, onSaved, onClose }) {
  const [err, setErr] = useState("");
  const now = sectionSource(pageHTML, c.sid);
  // the same change (the edited span with its context) applied to the current version
  let req = null;
  try { req = textFixRequest(c.before, c.index, c.text, c.val); } catch (e) { req = null; }
  const retry = async () => {
    try {
      const r = await sendFixRequest(page.id, c.sid, version, req);
      onClose();
      onSaved(r);
    } catch (e) { setErr(/** @type {any} */ (e).status ? textFixError(e) : /** @type {any} */ (e).message); }
  };
  const mineNow = !!req;
  return html`<div class="pg-conflict"><b>保存できなかった：この節は別の編集で先に更新されていた．</b>
    <p class="muted">開いていた版と今の版の違い：</p><${Diff} a=${c.before} b=${now} />
    <p class="muted">自分の修正：</p><${Diff} a=${c.before} b=${c.mine} />
    ${err && html`<div class="pg-fix-err">${err}</div>`}
    <div class="pg-fix-bar"><button type="button" onClick=${retry} disabled=${!mineNow}>今の版に同じ修正を当てる</button>
      <button type="button" class="secondary" onClick=${onClose}>破棄する</button>
      ${!mineNow && html`<small class="muted">この修正は組み立て直せない（ソース編集で直す）</small>`}</div></div>`;
}
