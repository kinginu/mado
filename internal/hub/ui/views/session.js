// /s/{id}: transcript, composer and the right panel. The transcript loads tail first
// (DESIGN §17.14): one GET /api/sessions/{id}/blocks?before=0 for the newest page, then
// the SSE stream continues after its last seq; "Load earlier" (or scrolling to the top)
// prepends the page before the first loaded seq. Deltas show the raw text of a
// streaming chat answer until its stored block arrives.
import { html, useState, useEffect, useRef, useLayoutEffect, useCallback, useMemo, useWindowFocus } from "../lib.js";
import { api, get } from "../api.js";
import { openStream } from "../sse.js";
import { Transcript, PathContext } from "../components/transcript.js";
import { Composer } from "../components/composer.js";
import { Panel } from "../components/panel.js";
import { folderExtras } from "../components/folderselect.js";
import { FilesTab, droppedFolder } from "../components/files.js";
import { mergeApproval } from "../components/toolapproval.js";
import { toast } from "../components/toast.js";
import { IconInfo, IconMenu, IconPanel } from "../components/icons.js";
import { baseState, cx, fmtClock, fmtUntil, tzName, windowName } from "../util.js";
import { BodyContext, ExpandContext, ExternalNotice, isExternal, replaceSeq } from "../components/sessionrecord.js";
import { PinSession } from "../kb/offline_ui.js";
import { ShareButton } from "../kb/share_dialog.js";
import { ResizeHandle } from "../components/resize.js";
import { t } from "../i18n.js"; // the transcript kept for offline reading (DESIGN §33.22)
import { BrowserPanel, browserStreamEvent } from "../browser/panel.js"; // DESIGN §36.13

const runningStates = new Set(["running", "waiting_approval"]);

export function SessionView({ id, app, dock = null }) {
  const [s, setS] = useState(null);
  const [detail, setDetail] = useState(null);
  const [digest, setDigest] = useState(/** @type {any} */ (null));
  const [models, setModels] = useState(null);
  const [blocks, setBlocks] = useState([]);
  const [approvals, setApprovals] = useState([]);
  const [drafts, setDrafts] = useState({});
  const [loaded, setLoaded] = useState(false);
  const [missing, setMissing] = useState(false);
  const [connected, setConnected] = useState(true);
  const [showNoise, setShowNoise] = useState(false);
  const [chatModels, setChatModels] = useState([]);
  const [renaming, setRenaming] = useState(false);
  const [drop, setDrop] = useState(null);
  const [dragging, setDragging] = useState(false);
  const [first, setFirst] = useState(0); // the oldest loaded seq
  const [moreBefore, setMoreBefore] = useState(false);
  const [earlier, setEarlier] = useState(false); // a "Load earlier" request is running
  const [plans, setPlans] = useState({}); // concierge plan id -> its latest state (SSE "plan")
  const [proposals, setProposals] = useState({}); // record type proposal id -> its latest state (SSE "record_type")
  const [toolApprovals, setToolApprovals] = useState({}); // approval id -> its latest state (SSE "tool_approval")
  const [grants, setGrants] = useState(/** @type {any[]} */ ([]));
  const focused = useRef(""); // the card a notification opened, scrolled to once
  const [restart, setRestart] = useState(false); // a mode change waits for a restart (DESIGN §25.3)
  const last = useRef(0);
  const scroller = useRef(null);
  const atBottom = useRef(true);
  /** scrollHeight and scrollTop before a prepend, restored by the layout effect */
  const anchor = useRef(null);
  const busy = useRef(false);
  const gen = useRef(0); // bumps on every session switch; stale "Load earlier" answers are dropped
  const [tab, setTab] = useState("transcript"); // or "files" (DESIGN §40.2)
  const [filesSeen, setFilesSeen] = useState(false);
  const [filePath, setFilePath] = useState("");
  const openFile = useCallback((/** @type {string} */ p) => { setFilePath(p); setTab("files"); setFilesSeen(true); }, []);

  const loadDetail = useCallback(async () => {
    try {
      const d = await get(`/api/sessions/${id}`);
      setS(d.session);
      setDetail(d);
      if (d.models) setModels(d.models);
      return d;
    } catch (e) {
      if (e.status === 404) setMissing(true);
      else toast(e.message);
      return null;
    }
  }, [id]);

  // Auto decisions can come in bursts; refetch the detail at most every half second.
  const autoTimer = useRef(0);
  const refreshAuto = useCallback(() => {
    if (autoTimer.current) return;
    autoTimer.current = setTimeout(() => { autoTimer.current = 0; loadDetail(); }, 500);
  }, [loadDetail]);
  useEffect(() => () => clearTimeout(autoTimer.current), []);

  // Seen (like a page's read mark on display): recorded while this session is open in a focused window.
  const focusedWin = useWindowFocus();
  const row = (app.sessions || []).find((/** @type {any} */ x) => x.id === id);
  const unread = !!(row && row.unread);
  useEffect(() => {
    if (!loaded || !focusedWin || !unread) return;
    api("POST", `/api/sessions/${id}/seen`).then(() => app.refreshSessions(), () => {});
  }, [id, loaded, focusedWin, unread]);

  // Load the newest page, then stream.
  useEffect(() => {
    let close = () => {};
    let cancelled = false;
    setS(null); setDetail(null); setDigest(null); setModels(null); setBlocks([]); setApprovals([]); setDrafts({});
    setLoaded(false); setMissing(false); setRenaming(false); setTab("transcript"); setFilesSeen(false); setFilePath("");
    setFirst(0); setMoreBefore(false); setEarlier(false); setPlans({}); setRestart(false); setToolApprovals({}); setGrants([]);
    focused.current = "";
    last.current = 0;
    atBottom.current = true;
    anchor.current = null;
    busy.current = false;
    gen.current++;
    // A deep link /s/{id}?seq=N (DESIGN §34.10) loads the page that holds event N.
    const target = Number(new URLSearchParams(location.search).get("seq")) || 0;
    (async () => {
      const [d, r] = await Promise.all([
        loadDetail(),
        get(`/api/sessions/${id}/blocks?before=${target > 0 ? target + 200 : 0}`).catch((e) => { if (e.status !== 404) toast(e.message); return null; }),
      ]);
      if (!d || cancelled) return;
      if (d.session.kind === "chat") get("/api/chat/models").then((r) => setChatModels(r.models || []), () => {});
      if (d.session.kind === "chat" || d.session.kind === "claude_chat") loadGrants(); // DESIGN §31.10, §35
      loadDigest(d.session);
      if (r) {
        last.current = r.last;
        setBlocks(r.blocks);
        setFirst(r.first);
        setMoreBefore(!!r.more_before);
        setApprovals((r.approvals || []).map((a) => ({ ...a, afterSeq: a.after_seq || last.current })));
      }
      setLoaded(true);
      close = openStream(id, () => last.current, {
        block: (bs) => {
          if (!Array.isArray(bs) || bs.length === 0 || bs[0].seq <= last.current) return;
          const seq = bs[0].seq;
          last.current = seq;
          setBlocks((xs) => xs.concat(bs));
          setDrafts((ds) => {
            const ks = Object.keys(ds).filter((k) => Number(k) > seq);
            if (ks.length === Object.keys(ds).length) return ds;
            const n = {};
            ks.forEach((k) => { n[k] = ds[k]; });
            return n;
          });
        },
        approval: (a) => {
          if (a.auto) refreshAuto(); // the panel's "Auto decisions" counts
          setApprovals((xs) => {
            const i = xs.findIndex((x) => x.request_id === a.request_id);
            if (i < 0) return xs.concat({ ...a, afterSeq: a.after_seq || last.current });
            const n = xs.slice();
            n[i] = { ...a, afterSeq: xs[i].afterSeq };
            return n;
          });
        },
        browser: (d) => browserStreamEvent(id, d), // the browser panel's push (DESIGN §36.25)
        delta: (d) => {
          if (d.seq <= last.current) return;
          setDrafts((ds) => ({ ...ds, [d.seq]: (ds[d.seq] || "") + d.text }));
        },
        state: (d) => {
          setS((x) => x && { ...x, state: d.state, running: runningStates.has(baseState(d.state)) });
          app.refreshSessions();
          if (!runningStates.has(baseState(d.state))) loadDetail();
        },
        models: (m) => setModels(m),
        // The session's view changed on the hub (mode, rate limit; DESIGN §25.3, §26.1).
        session: (v) => { setS((x) => x && { ...x, ...v }); loadDetail(); if ("done" in v) app.refreshSessions(); },
        record_type: (p) => setProposals((ps) => ({ ...ps, [p.id]: p })),
        // A chat tool's approval changed (DESIGN §31.10).
        tool_approval: (a) => {
          setToolApprovals((m) => mergeApproval(m, a));
          if (a.scope && a.scope !== "once") loadGrants();
          if (app.refreshApprovals) app.refreshApprovals();
        },
        plan: (p) => {
          setPlans((ps) => ({ ...ps, [p.id]: p }));
          if (p.state === "done" || p.state === "failed") { loadDetail(); app.refreshSessions(); }
        },
      }, setConnected);
    })();
    return () => { cancelled = true; close(); };
  }, [id]);

  // The session's grants (DESIGN §31.10), for the panel.
  const loadGrants = useCallback(() => {
    get(`/api/sessions/${id}/grants`).then((r) => setGrants(r.grants || []), () => {});
  }, [id]);
  const revokeGrant = useCallback(async (/** @type {string} */ gid) => {
    try {
      await api("DELETE", `/api/sessions/${id}/grants/${encodeURIComponent(gid)}`);
      toast("Grant revoked: the next call asks again", "info");
    } catch (e) { toast(/** @type {any} */ (e).message); }
    loadGrants();
  }, [id]);
  const onToolApproval = useCallback((/** @type {any} */ a) => {
    setToolApprovals((m) => mergeApproval(m, a));
    if (a.scope && a.scope !== "once") loadGrants();
    if (app.refreshApprovals) app.refreshApprovals();
  }, [loadGrants]);

  // A notification or the pending list opens /s/{id}?approval=… (or ?plan=…): bring
  // that card into view once it is loaded.
  useEffect(() => {
    if (!loaded) return;
    const q = new URLSearchParams(location.search);
    const target = q.get("approval") ? "approval-" + q.get("approval") : q.get("plan") ? "plan-" + q.get("plan")
      : q.get("seq") ? "seq-" + q.get("seq") : "";
    if (!target || focused.current === target) return;
    let el = target.startsWith("seq-") ? seqElement(Number(q.get("seq"))) : document.getElementById(target);
    if (!el) return;
    for (let p = el.parentElement; p; p = p.parentElement) {
      if (p.tagName === "DETAILS" && !(/** @type {HTMLDetailsElement} */ (p)).open) (/** @type {HTMLDetailsElement} */ (p)).open = true;
    }
    focused.current = target;
    atBottom.current = false;
    el.scrollIntoView({ block: "center" });
    el.classList.add("flash");
    setTimeout(() => el.classList.remove("flash"), 1600);
    history.replaceState(null, "", location.pathname);
  }, [loaded, blocks]);

  // The page before the oldest loaded seq, prepended with the viewport kept in place.
  const loadEarlier = useCallback(async () => {
    if (busy.current || !moreBefore) return;
    busy.current = true;
    setEarlier(true);
    const g = gen.current;
    try {
      const r = await get(`/api/sessions/${id}/blocks?before=${first}`);
      if (g !== gen.current) return;
      const el = scroller.current;
      anchor.current = el ? { height: el.scrollHeight, top: el.scrollTop } : null;
      setBlocks((xs) => r.blocks.concat(xs));
      if (r.first) setFirst(r.first);
      setMoreBefore(!!r.more_before);
    } catch (e) {
      toast(e.message);
    } finally {
      if (g === gen.current) { busy.current = false; setEarlier(false); }
    }
  }, [id, first, moreBefore]);

  // Stay at the bottom when the viewer was there; keep the position otherwise. Reaching
  // the top loads the earlier page.
  const onScroll = () => {
    const el = scroller.current;
    if (!el) return;
    atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
    if (el.scrollTop < 200 && moreBefore && loaded) loadEarlier();
  };
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el) return;
    const a = anchor.current;
    if (a) {
      anchor.current = null;
      el.scrollTop = a.top + (el.scrollHeight - a.height);
      return;
    }
    if (atBottom.current) el.scrollTop = el.scrollHeight;
  }, [blocks, drafts, approvals, loaded]);

  // Decided approvals from before the oldest loaded block wait for their page.
  const shown = useMemo(() => (moreBefore
    ? approvals.filter((a) => a.state === "pending" || a.afterSeq >= first)
    : approvals), [approvals, moreBefore, first]);

  const onPlan = useCallback((p) => setPlans((ps) => ({ ...ps, [p.id]: p })), []);
  // "Show full" (DESIGN §34.6): one event's original bodies replace its previews.
  const expand = useCallback(async (/** @type {number} */ seq) => {
    try {
      const r = await get(`/api/sessions/${id}/events/${seq}`);
      setBlocks((xs) => replaceSeq(xs, seq, r.blocks));
    } catch (e) { toast(/** @type {any} */ (e).message); }
  }, [id]);
  const onProposal = useCallback((p) => setProposals((ps) => ({ ...ps, [p.id]: p })), []);

  const onDecided = useCallback((a) => {
    setApprovals((xs) => xs.map((x) => (x.request_id === a.request_id ? { ...a, afterSeq: x.afterSeq } : x)));
  }, []);

  if (missing) {
    return html`<div class="main"><${TopBar} app=${app} title="Not found" /><div class="scroller"><div class="empty-state">
      <h2>No such session</h2><p class="muted">It was deleted, or it belongs to someone else.</p>
      <a class="button" href="/">Back</a></div></div></div>`;
  }

  const running = !!(s && s.running);
  const interrupt = async () => {
    try { await api("POST", `/api/sessions/${id}/interrupt`); toast(t("panel.stop_sent"), "info"); } catch (e) { toast(e.message); }
  };
  // Docked in a project page (DESIGN §37.5) a session opens in the panel, not at /s/.
  const openSession = (/** @type {string} */ sid) => (dock ? dock.onOpen(sid) : app.navigate("/s/" + sid));
  const resume = async () => {
    try {
      const r = await api("POST", `/api/sessions/${id}/resume`);
      app.refreshSessions();
      toast("resumed", "info");
      openSession(r.id);
    } catch (e) {
      toast(e.message);
      if (e.data && e.data.id) openSession(e.data.id);
    }
  };
  // Chat digests of this session (DESIGN §29.10), for the panel's "Summarise now".
  const loadDigest = (/** @type {any} */ ses) => {
    if (!app.me || !app.me.records || ses.concierge || !["chat", "code", "claude_chat"].includes(ses.kind)) return;
    get(`/api/sessions/${id}/digests`).then(setDigest, () => setDigest(null));
  };
  const actions = {
    rename: () => setRenaming(true),
    digest: async () => {
      try {
        const r = await api("POST", `/api/sessions/${id}/digest`);
        toast(r && r.queued ? "Summarising this session; the digest appears on its day" : "Nothing new to summarise", "info");
      } catch (e) {
        if (e.status === 409) toast("A summary of this session is already queued or running", "info");
        else if (e.status === 402) toast("Not summarised: " + e.message);
        else toast(e.message);
      }
      if (s) loadDigest(s);
    },
    interrupt,
    // "End session": claude exits after the turn; continuing needs Resume.
    stop: async () => {
      if (!confirm(t("panel.end_confirm", { title: (s && s.title) || t("nav.untitled") }))) return;
      try { await api("POST", `/api/sessions/${id}/stop`); toast(t("panel.end_sent"), "info"); } catch (e) { toast(e.message); }
    },
    resume,
    // DESIGN §25.3: tell the live claude; when it cannot be told, offer a restart.
    setMode: async (mode) => {
      try {
        const r = await api("POST", `/api/sessions/${id}/mode`, { mode });
        setS((x) => x && { ...x, ...r.session });
        setDetail((d) => d && { ...d, auto: r.auto });
        setRestart(!!r.restart);
        app.refreshSessions();
        toast(r.restart ? `permission mode: ${mode} (restart to apply)` : `permission mode: ${mode}`, "info");
      } catch (e) { toast(e.message); }
    },
    // "Restart to apply": end the session, wait for it to end, then Resume (§21.6).
    restart: async () => {
      try {
        await api("POST", `/api/sessions/${id}/stop`);
        toast(t("panel.restarting"), "info");
        for (let i = 0; i < 60; i++) {
          await new Promise((res) => setTimeout(res, 1000));
          const d = await get(`/api/sessions/${id}`);
          if (d.session.resumable) { setRestart(false); await resume(); return; }
        }
        toast(t("panel.end_failed"));
      } catch (e) { toast(e.message); }
    },
    setAuto: async (on) => {
      try {
        const was = s && s.mado_auto;
        const r = await api("PATCH", `/api/sessions/${id}`, { auto: on });
        setDetail((d) => d && { ...d, auto: r.auto });
        setS((x) => x && { ...x, permission_mode: r.session.permission_mode, mado_auto: r.session.mado_auto });
        app.refreshSessions();
        toast(on ? (was ? "mado decides approvals again" : "mado decides approvals from now on") : "approvals go to you now", "info");
      } catch (e) { toast(e.message); }
    },
    // DESIGN §26.2: the per-session auto-resume switch.
    setAutoResume: async (on) => {
      try {
        const r = await api("POST", `/api/sessions/${id}/auto_resume`, { on });
        setS((x) => x && { ...x, ...r.session });
        toast(on ? "resumes automatically when the limit resets" : "automatic resume is off", "info");
      } catch (e) { toast(e.message); }
    },
    retitle: (/** @type {string} */ title) => saveTitle(title), // Details' title field (DESIGN §41.8)
    setDone: async (/** @type {boolean} */ on) => { // the done mark (DESIGN §41.7)
      try {
        const r = await api("PATCH", `/api/sessions/${id}`, { done: on });
        setS((x) => x && { ...x, done: !!r.session.done });
        app.refreshSessions();
      } catch (e) { toast(e.message); }
    },
    remove: async () => {
      if (!confirm(`Delete "${(s && s.title) || "this session"}" with its messages and files?`)) return;
      try {
        await api("DELETE", `/api/sessions/${id}`);
        app.refreshSessions();
        if (dock) dock.onBack(); else app.navigate("/");
      } catch (e) { toast(e.message); }
    },
  };
  const saveTitle = async (title) => {
    setRenaming(false);
    if (!s || title.trim() === s.title) return;
    try {
      const r = await api("PATCH", `/api/sessions/${id}`, { title });
      setS((x) => ({ ...x, title: r.session.title }));
      app.refreshSessions();
    } catch (e) { toast(e.message); }
  };
  const onModel = async (model) => {
    try {
      const r = await api("PATCH", `/api/sessions/${id}`, { model });
      setS((x) => ({ ...x, model: r.session.model }));
    } catch (e) { toast(e.message); }
  };
  const onSent = (r) => {
    atBottom.current = true;
    if (r.id && r.id !== id) openSession(r.id); // `/new …` started a session
    app.refreshSessions();
    if (s && s.kind === "chat") setS((x) => ({ ...x, running: true }));
  };
  // A continued session (DESIGN §21.6): follow resumed_by to the newest session.
  const openLatest = async () => {
    let cur = s && s.resumed_by;
    try {
      for (let i = 0; cur && i < 50; i++) {
        const d = await get(`/api/sessions/${cur}`);
        if (!d.session.resumed_by) break;
        cur = d.session.resumed_by;
      }
    } catch (e) { /* open the furthest one reached */ }
    if (cur) openSession(cur);
  };
  const pending = approvals.filter((a) => a.state === "pending");
  const noiseToggle = html`<label class="noise-toggle" title="Show hidden diagnostics such as [claude-code:unrecognized_model] and auto-allowed approvals">
    <input type="checkbox" checked=${showNoise} onChange=${(e) => setShowNoise(e.currentTarget.checked)} /> diagnostics</label>`;
  const isChat = s && (s.kind === "chat" || s.kind === "claude_chat"); // both take files (DESIGN §35)
  const unrecorded = s && s.scope && s.scope.mode === "unrecorded";
  const hasFiles = !!(s && !isChat && s.machine_id); // the Files tab and file links (DESIGN §40.2)
  const showTab = (/** @type {string} */ v) => { setTab(v); if (v === "files") setFilesSeen(true); };

  // Chats take dropped files as attachments; a code session's composer puts them into .mado/inbox/.
  const dragProps = isChat || (hasFiles && s.kind === "code" && tab === "transcript") ? {
    onDragOver: (e) => { if (e.dataTransfer && [...e.dataTransfer.types].includes("Files")) { e.preventDefault(); setDragging(true); } },
    onDragLeave: (e) => { if (e.currentTarget === e.target) setDragging(false); },
    onDrop: (e) => {
      e.preventDefault();
      setDragging(false);
      if (e.dataTransfer && !isChat && droppedFolder(e.dataTransfer)) toast(t("files.refused_folder"));
      else if (e.dataTransfer && e.dataTransfer.files.length) setDrop([...e.dataTransfer.files]);
    },
  } : {};

  return html`
    <div class=${cx("main", dragging && "dragging")} ...${dragProps}>
      ${!dock && html`<${ResizeHandle} name="panel" cssVar="--panel-w" min=${260} max=${640} side="end" grow=${-1} className="rz-panel"
        target=${() => document.querySelector(".app > .panel")} label=${t("resize.panel")} />`}
      ${dock ? html`<${DockHead} s=${s} connected=${connected} onBack=${dock.onBack} full=${dock.full} />`
        : html`<${TopBar} app=${app} title=${s ? s.title || "Untitled" : ""} renaming=${renaming} onRename=${saveTitle}
        onStartRename=${() => setRenaming(true)} state=${s && (isExternal(s) ? "recorded" : s.state)} connected=${connected}
        extra=${html`${app.me && app.me.kb && s && html`<${PinSession} id=${s.id} />`}${s && html`<${ShareButton} kind="session" refID=${s.id} title=${s.title || ""} className="secondary sh-btn" />`}${noiseToggle}`} />`}
      <${BrowserPanel} s=${s} app=${app} />
      ${hasFiles && html`<div class="session-tabs" role="tablist">
        <button type="button" role="tab" aria-selected=${String(tab === "transcript")} onClick=${() => showTab("transcript")}>${t("files.transcript")}</button>
        <button type="button" role="tab" aria-selected=${String(tab === "files")} onClick=${() => showTab("files")}>${t("files.tab")}</button>
      </div>`}
      ${hasFiles && filesSeen && html`<div class=${cx("files-host", tab !== "files" && "tab-off")}><${FilesTab} s=${s} path=${filePath} onPath=${setFilePath} /></div>`}
      <div class=${cx("scroller", tab === "files" && "tab-off")} ref=${scroller} onScroll=${onScroll}>
        ${s && s.resumed_by && html`<div class="notice continued">
          This session continues in <a href=${"/s/" + s.resumed_by}>a newer session</a>.
          <button type="button" class="secondary" onClick=${openLatest}>Open latest</button></div>`}
        ${s && s.limited_until > 0 && html`<${LimitBanner} s=${s} setAutoResume=${actions.setAutoResume} />`}
        ${unrecorded && html`<div class="notice unrecorded-note" role="note">Unrecorded chat: no digest, no knowledge tools,
          and other chats cannot search it.</div>`}
        ${!loaded && html`<div class="muted loading">Loading…</div>`}
        ${loaded && moreBefore && html`<div class="load-earlier">
          <button type="button" class="secondary" disabled=${earlier} onClick=${loadEarlier}>${earlier ? "Loading…" : "Load earlier"}</button></div>`}
        ${loaded && blocks.length === 0 && !Object.keys(drafts).length && html`<div class="empty-state small muted">
          ${s && s.concierge ? "Tell mado what you want to start: the machine, the project, the goal. It looks around, then proposes a plan for you to approve."
            : s && s.kind === "claude_chat" ? "Say something to start. This chat runs on Claude Code on " + s.machine + "."
            : isChat ? "Say something to start." : "The session is ready. Messages go to claude on " + (s ? s.machine : "the machine") + "."}</div>`}
        <${PathContext.Provider} value=${hasFiles ? openFile : null}>
        <${ExpandContext.Provider} value=${expand}>
        <${BodyContext.Provider} value=${id}>
        <${Transcript} sessionID=${id} blocks=${blocks} approvals=${shown} drafts=${drafts}
          running=${running} showNoise=${showNoise} onDecided=${onDecided} plans=${plans} onPlan=${onPlan}
            proposals=${proposals} onProposal=${onProposal} toolApprovals=${toolApprovals} onToolApproval=${onToolApproval} />
        <//>
        <//>
        <//>
      </div>
      <div class=${cx("composer-wrap", tab === "files" && "tab-off")}>
        ${isExternal(s) ? html`<${ExternalNotice} s=${s} />`
          : s && s.kind === "digest" ? html`<div class="notice digest-note">An inbox digest run; it takes no messages.
            <a href="/inbox?tab=digests">Inbox → Digests</a>
            ${running && html`<button type="button" class="secondary" onClick=${interrupt}>${t("panel.stop")}</button>`}</div>`
          : s && html`${s.context && s.context.length > 0 && html`<${ContextChips} s=${s} onChange=${(/** @type {any[]} */ c) => setS((x) => x && { ...x, context: c })} />`}
          <${Composer} s=${s} chatModels=${chatModels} running=${running} onSent=${onSent}
          onInterrupt=${interrupt} onModel=${onModel} dropFiles=${drop} clearDrop=${() => setDrop(null)} />`}
      </div>
    </div>
    ${!dock && html`<${Panel} s=${s} detail=${detail} digest=${digest} models=${models} pending=${pending} actions=${actions} restart=${restart}
      onDecided=${onDecided} onClose=${() => app.setSheet(false)} noise=${noiseToggle} currency=${app.me.currency}
      grants=${grants} onRevoke=${revokeGrant} records=${app.me.records} folderExtra=${folderExtras(app)}
      onScope=${(/** @type {any} */ v) => { setS((x) => x && { ...x, ...v }); app.refreshSessions(); loadDetail(); }} />`}`;
}

/** The context a new session will be told about, as removable chips (DESIGN §37.3). */
function ContextChips({ s, onChange }) {
  const drop = async (/** @type {number} */ i) => {
    const next = s.context.filter((/** @type {any} */ _, /** @type {number} */ k) => k !== i);
    try { await api("PATCH", `/api/sessions/${s.id}`, { context: next }); onChange(next); } catch (e) { toast(/** @type {any} */ (e).message); }
  };
  const label = (/** @type {any} */ c) => (c.kind === "page" ? t("ctx.page") : c.kind === "folder" ? t("ctx.folder") : t("ctx.map"));
  return html`<div class="ctx-chips" aria-label=${t("ctx.label")}><span class="muted">${t("ctx.label")}</span>
    ${s.context.map((/** @type {any} */ c, /** @type {number} */ i) => html`<span class="ctx-chip" key=${c.kind + c.id} title=${c.id}>
      <span class="muted">${label(c)}</span> ${c.title || c.id}
      <button type="button" class="ctx-x" aria-label=${t("ctx.remove", { name: c.title || c.id })} onClick=${() => drop(i)}>×</button></span>`)}</div>`;
}

/** The docked session's header: back to the list, the title, kind, machine and state. */
function DockHead({ s, connected, onBack, full }) {
  return html`<header class="dock-head">
    <button type="button" class="icon-btn" aria-label=${t("dock.back")} title=${t("dock.back")} onClick=${onBack}>←</button>
    <b class="dock-title">${s ? s.title || t("nav.untitled") : ""}</b>
    ${s && html`<span class=${"kind-chip k-" + (s.kind === "code" ? "code" : "chat")}>${s.kind === "code" ? t("dock.code") : t("dock.chat")}</span>`}
    ${s && s.machine && html`<span class="muted small">${s.machine}</span>`}
    ${s && html`<span class=${"state s-" + baseState(s.state)}>${s.state}</span>`}
    ${!connected && html`<span class="state s-offline">${t("dock.reconnecting")}</span>`}
    ${s && html`<a class="icon-btn" href=${"/s/" + s.id} title=${t("dock.full")} aria-label=${t("dock.full")} onClick=${full}>⤢</a>`}
  </header>`;
}

/** The first rendered block at or after seq (a deep link's target). */
function seqElement(/** @type {number} */ seq) {
  let best = null;
  let bestSeq = Infinity;
  document.querySelectorAll(".log [class*='seq-'], .log [data-seq]").forEach((el) => {
    const m = /(?:^|\s)seq-(\d+)/.exec(el.className) || [null, el.getAttribute("data-seq")];
    const n = Number(m[1]);
    if (n >= seq && n < bestSeq) { best = el; bestSeq = n; }
  });
  return /** @type {HTMLElement|null} */ (best);
}

/**
 * The usage-limit banner (DESIGN §26.3): the window, when the session resumes by
 * itself (local time; the 7-day window with the date), and the switch. The composer
 * stays usable; what is typed meanwhile is sent again at the reset.
 */
export function LimitBanner({ s, setAutoResume }) {
  const [, tick] = useState(0);
  useEffect(() => {
    const t = setInterval(() => tick((n) => n + 1), 30000);
    return () => clearInterval(t);
  }, []);
  const at = s.limited_until + 90; // the hub resumes 90 s after the reset
  const week = s.limited_type === "seven_day";
  const tz = tzName();
  const when = `${week ? "on " : "at "}${fmtClock(at, week)}${tz ? ` (${tz})` : ""}`;
  const left = fmtUntil(at);
  return html`<div class="notice limited" role="status">
    <span>Usage limit reached (${windowName(s.limited_type)} window).
      ${s.auto_resume ? ` Resumes automatically ${when}${left ? ` · in ${left}` : ""}.` : ` Resets ${when}${left ? ` · in ${left}` : ""}; automatic resume is off.`}</span>
    <label class="switch small"><input type="checkbox" checked=${!!s.auto_resume}
      onChange=${(e) => setAutoResume(e.currentTarget.checked)} /> <span>Resume automatically when the limit resets</span></label>
  </div>`;
}

/** The centre column's top bar: drawer button (phones), title, state, panel toggle. */
export function TopBar({ app, title, renaming, onRename, onStartRename, state, connected = true, extra }) {
  const input = useRef(null);
  useEffect(() => { if (renaming && input.current) { input.current.focus(); input.current.select(); } }, [renaming]);
  return html`<header class="topbar">
    <button type="button" class="icon-btn menu-btn" aria-label=${t("panel.open_sidebar")} onClick=${() => app.setDrawer(true)}><${IconMenu} /></button>
    ${renaming
      ? html`<input ref=${input} class="title-input" value=${title} maxlength="120" aria-label="Title"
          onKeyDown=${(e) => { if (e.key === "Enter") onRename(e.currentTarget.value); if (e.key === "Escape") onRename(title); }}
          onBlur=${(e) => onRename(e.currentTarget.value)} />`
      : html`<h1 class="title" title=${onStartRename ? "Click to rename" : title} onClick=${onStartRename}>${title}</h1>`}
    ${state && html`<span class=${"state s-" + baseState(state)}>${state}</span>`}
    ${!connected && html`<span class="state s-offline" title="Reconnecting to the event stream">reconnecting</span>`}
    <span class="spacer"></span>
    ${extra}
    ${onStartRename && html`<button type="button" class="icon-btn info-btn" aria-label=${t("panel.session_details")} onClick=${() => app.setSheet(true)}><${IconInfo} /></button>
      <button type="button" class="icon-btn panel-btn" aria-label=${t("panel.toggle_panel")} onClick=${() => app.togglePanel()}><${IconPanel} /></button>`}
  </header>`;
}
