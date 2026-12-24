// The browser panel of a chat (DESIGN §36.13, §36.23): the live view, host and lock,
// tabs, the control state with one big button, text entry and on-screen keys, the
// pending approval, the page's dialogs and file requests, downloads and the action
// log. Desktop: beside the transcript, resizable, with a pop-out; phone: a sheet
// between the transcript and the composer (peek, half, full screen).
import { html, useState, useEffect, useRef, useCallback, useMemo } from "../lib.js";
import { cx } from "../util.js";
import { toast } from "../components/toast.js";
import * as B from "./api.js";
import { connectLive, Phase } from "./live.js";
import { createScreen, LiveView } from "./view.js";
import { TextEntry } from "./textentry.js";
import { BrowserApproval } from "./approval.js";
import { ActionLog, Downloads, mergeLog } from "./log.js";

const WIDTHS = [30, 35, 40, 45, 50, 55, 60, 65, 70]; // percent of the chat column, as classes
const WIDTH_KEY = "mado.browser.width";
const SHEET_KEY = "mado.browser.sheet";
const LOG_PAGE = 50;
const HIDDEN_CLOSE_MS = 20000; // a hidden page closes the socket after this: the screencast stops

function stored(/** @type {string} */ k, /** @type {any} */ def, /** @type {(v: any) => boolean} */ ok) {
  try { const v = JSON.parse(localStorage.getItem(k) || "null"); return ok(v) ? v : def; } catch (e) { return def; }
}
function store(/** @type {string} */ k, /** @type {any} */ v) { try { localStorage.setItem(k, JSON.stringify(v)); } catch (e) { /* private mode */ } }

export function useMedia(/** @type {string} */ q) {
  const [m, setM] = useState(() => matchMedia(q).matches);
  useEffect(() => {
    const mq = matchMedia(q);
    const f = () => setM(mq.matches);
    mq.addEventListener("change", f);
    return () => mq.removeEventListener("change", f);
  }, [q]);
  return m;
}

/** False once the page was hidden for HIDDEN_CLOSE_MS; true again when it is shown. */
function useShown() {
  const [shown, setShown] = useState(true);
  useEffect(() => {
    let t = 0;
    const f = () => {
      clearTimeout(t);
      if (document.hidden) t = setTimeout(() => setShown(false), HIDDEN_CLOSE_MS);
      else setShown(true);
    };
    document.addEventListener("visibilitychange", f);
    return () => { clearTimeout(t); document.removeEventListener("visibilitychange", f); };
  }, []);
  return shown;
}

/** The effective control state: a credential fill pauses whatever is stored (§36.9). */
export function effectiveControl(/** @type {any} */ bs) {
  if (!bs) return "";
  return bs.busy ? "paused" : bs.control || "agent";
}

/** @param {{s: any, app: any}} props */
export function BrowserPanel({ s, app }) {
  if (!s || !s.browser) return null; // not a chat, or a hub without the browser
  return html`<${ChatBrowser} key=${s.id} s=${s} app=${app} />`;
}

let noticeSeq = 0;

// The chat's event stream (SSE "browser": {"session"}, {"handoff"}, {"event"}) reaches
// the panel through here; the session view forwards it (views/session.js).
const streamListeners = new Set();
/** @param {string} sid @param {any} data */
export function browserStreamEvent(sid, data) {
  for (const f of streamListeners) f(sid, data);
}
const refusedText = { agent: "Take control first: the AI is controlling the browser.", paused: "The browser is paused.",
  rate: "Too much input at once.", ended: "The browser session ended.", no_chooser: "The page no longer asks for a file.",
  bad_file: "That file cannot be given to the page." };

function ChatBrowser({ s, app }) {
  const sid = s.id;
  const [opt, setOpt] = useState(/** @type {{on: boolean, allow?: string[]}} */ (s.browser));
  useEffect(() => setOpt(s.browser), [JSON.stringify(s.browser)]);
  const ready = !!s.browser_ready;
  const [info, setInfo] = useState(/** @type {any} */ (null));
  const [bs, setBs] = useState(/** @type {any} */ (null));
  const [handoff, setHandoff] = useState(/** @type {any} */ (null));
  const [conn, setConn] = useState(/** @type {any} */ (null));
  const [offline, setOffline] = useState(false); // the browser's machine, as the hub last said
  const [tabs, setTabs] = useState(/** @type {any[]} */ ([]));
  const [page, setPage] = useState(/** @type {{secure: boolean|null, url: string}} */ ({ secure: null, url: "" }));
  const [log, setLog] = useState(/** @type {any[]} */ ([]));
  const [more, setMore] = useState(false);
  const [downloads, setDownloads] = useState(/** @type {any[]} */ ([]));
  const [pending, setPending] = useState(/** @type {any[]} */ ([]));
  const [notices, setNotices] = useState(/** @type {any[]} */ ([]));
  const [busy, setBusy] = useState("");
  const [note, setNote] = useState(/** @type {string|null} */ (null));
  const [sheet, setSheetState] = useState(() => stored(SHEET_KEY, "peek", (v) => v === "peek" || v === "half"));
  const [pop, setPop] = useState(false);
  const [width, setWidth] = useState(() => stored(WIDTH_KEY, 50, (v) => WIDTHS.includes(v)));
  const [debug, setDebug] = useState(false);
  const [details, setDetails] = useState("log");
  const screen = useMemo(createScreen, []);
  useEffect(() => () => screen.dispose(), [screen]);
  const live = useRef(/** @type {any} */ (null));
  const input = useRef(/** @type {any} */ (null));
  const section = useRef(/** @type {HTMLElement|null} */ (null));
  const phone = useMedia("(max-width: 900px)");
  const touch = useMedia("(pointer: coarse)");
  const shown = useShown();
  const setSheet = (/** @type {string} */ v) => { setSheetState(v); if (v !== "full") store(SHEET_KEY, v); };

  const refresh = useCallback(async () => {
    try {
      const r = await B.sessionBrowser(sid);
      setInfo({ ok: true, ready: r.ready, sites: r.sites || [] });
      setBs(r.session && !r.session.ended_at ? r.session : null);
      setHandoff(r.handoff || null);
    } catch (e) {
      const ex = /** @type {any} */ (e);
      setInfo({ error: ex.status === 501 ? "This hub does not run the browser yet." : ex.message });
    }
  }, [sid]);
  useEffect(() => { if (opt.on) refresh(); }, [opt.on, refresh]);
  // Without a live browser session, look again now and then: the model's first browser
  // tool starts one.
  const running = !!s.running;
  useEffect(() => { // the push: a browser session starting or changing in this chat
    const f = (/** @type {string} */ id, /** @type {any} */ d) => {
      if (id !== sid || !d) return;
      if (d.session && d.session.session_id === sid) setBs(d.session.ended_at ? null : d.session);
      if (d.handoff) setHandoff(d.handoff);
    };
    streamListeners.add(f);
    return () => { streamListeners.delete(f); };
  }, [sid]);
  useEffect(() => {
    if (!opt.on || (bs && !bs.ended_at) || (info && info.error)) return;
    const t = setInterval(refresh, running ? 3000 : 15000);
    return () => clearInterval(t);
  }, [opt.on, bs, info, running, refresh]);

  const bsid = bs && !bs.ended_at ? bs.id : "";
  const loadLog = useCallback((/** @type {number} */ before) => {
    B.actionLog(sid, before, LOG_PAGE).then((r) => {
      const xs = r.actions || [];
      setLog((l) => mergeLog(before ? l : [], xs));
      setMore(xs.length >= LOG_PAGE);
    }, () => {});
  }, [sid]);
  const loadDownloads = useCallback(() => {
    B.downloads(sid).then((r) => setDownloads(r.downloads || []), () => {});
  }, [sid]);
  const loadPending = useCallback(() => { B.pendingApprovals(sid).then(setPending, () => {}); }, [sid]);
  useEffect(() => {
    if (!opt.on || (info && info.error)) return;
    loadLog(0);
    loadDownloads();
    loadPending();
  }, [opt.on, bsid, info && info.error]);

  const addNotice = (/** @type {any} */ ev) => setNotices((ns) => ns.concat({ ...ev, nid: ++noticeSeq, at: Date.now() }).slice(-6));
  useEffect(() => {
    if (!bsid || !shown) return;
    setConn(null);
    setOffline(false);
    let url = "";
    const l = connectLive(bsid, {
      frame: (/** @type {any} */ h, /** @type {Blob} */ b) => {
        screen.frame(h, b);
        if (typeof h.u === "string" && h.u !== url) { url = h.u; setPage((p) => ({ ...p, url })); } // the full URL: the person's only
      },
      refused: (/** @type {string} */ r) => toast(refusedText[r] || "The browser refused that input."),
      state: (/** @type {any} */ x) => setBs(x.ended_at ? null : x),
      log: (/** @type {any} */ a) => setLog((xs) => mergeLog(xs, [a])),
      handoff: (/** @type {any} */ h) => setHandoff(h),
      tabs: (/** @type {any[]} */ ts) => setTabs(ts),
      machine: (/** @type {boolean} */ on) => { setOffline(!on); if (on) refresh(); },
      status: (/** @type {any} */ c) => {
        setConn(c);
        if (c.phase === Phase.reconnecting && c.attempt >= 2) refresh();
      },
      event: (/** @type {any} */ ev) => {
        const d = ev.detail || {};
        switch (ev.kind) {
          case "navigated":
            setBs((b) => b && { ...b, host: ev.host || "", title: ev.title || "" });
            setPage((p) => ({ ...p, secure: ev.host ? !!ev.secure : null }));
            if (ev.tab_id) setTabs((ts) => upsertTab(ts, { id: ev.tab_id, host: ev.host, title: ev.title, active: true }, true));
            break;
          case "tab_opened": setTabs((ts) => upsertTab(ts, { id: ev.tab_id, host: ev.host, title: ev.title, active: false }, false)); break;
          case "tab_closed": setTabs((ts) => ts.filter((t) => t.id !== ev.tab_id)); break;
          case "busy": setBs((b) => b && { ...b, busy: ev.busy || "" }); break;
          case "download": loadDownloads(); if (d.state !== "in_progress") addNotice(ev); break;
          case "dialog": // one notice per dialog: its answer replaces the question
            setNotices((ns) => ns.filter((n) => !(n.kind === "dialog" && n.detail && n.detail.id === d.id)));
            addNotice(ev);
            break;
          case "file_chooser": case "blocked": case "crashed": addNotice(ev); break;
          case "stopped": refresh(); break;
        }
      },
    });
    live.current = l;
    setConn({ ...l.conn });
    return () => { l.close(); live.current = null; };
  }, [bsid, shown]);

  // The cast size follows the canvas (device pixels), at least 320 wide.
  useEffect(() => {
    let t = 0;
    const send = () => {
      const { cw, ch, dpr } = screen.size();
      if (!live.current || !cw) return;
      live.current.view(Math.max(320, Math.round(cw * dpr)), Math.max(200, Math.round(ch * dpr)));
    };
    const unsub = screen.subscribe(() => { clearTimeout(t); t = setTimeout(send, 400); });
    send();
    return () => { clearTimeout(t); unsub(); };
  }, [screen, bsid, conn && conn.openedAt]);

  const eff = effectiveControl(bs);
  const human = eff === "human" && !!bsid;
  useEffect(() => { if (!human && input.current) input.current.reset(); }, [human]);
  useEffect(() => { // while paused, an approval may come or go at any moment
    if (eff !== "paused") { loadPending(); return; }
    loadPending();
    const t = setInterval(loadPending, 3000);
    return () => clearInterval(t);
  }, [eff, bsid, log.length && log[0].id]);
  useEffect(() => { // pop-out: Escape closes it when the page does not hold the keyboard
    if (!pop) return;
    const f = (/** @type {KeyboardEvent} */ e) => { if (e.key === "Escape" && !captured()) setPop(false); };
    document.addEventListener("keydown", f);
    return () => document.removeEventListener("keydown", f);
  }, [pop]);

  const control = async (/** @type {"human"|"agent"} */ c, /** @type {string} */ n = "") => {
    setBusy("control");
    try {
      const r = await B.setControl(sid, c, n.trim());
      if (r && r.id) setBs(r);
      setNote(null);
      if (c === "human" && phone) setSheetState("full");
      if (c === "human") { setPending([]); loadPending(); }
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(""); }
  };
  const start = async () => {
    setBusy("start");
    try { const r = await B.startBrowser(sid); setBs(r && r.id ? r : null); if (!r || !r.id) refresh(); } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(""); }
  };
  const stop = async () => {
    setBusy("stop");
    try { await B.stopBrowser(sid); setBs(null); refresh(); } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(""); }
  };
  const setOn = async (/** @type {boolean} */ on, /** @type {string[]} */ allow = opt.allow || []) => {
    setBusy("switch");
    try {
      const r = await B.setSessionBrowser(sid, { on, allow });
      setOpt((r && r.session && r.session.browser) || { on, allow });
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(""); }
  };
  const attach = async (/** @type {any} */ d) => {
    setBusy(d.id);
    try {
      const r = await B.attachDownload(d.id, sid);
      setDownloads((ds) => ds.map((x) => (x.id === d.id ? { ...x, state: "attached", file_id: r.file && r.file.id } : x)));
      toast(`Attached ${d.name} to the chat`, "info");
    } catch (e) { toast(/** @type {any} */ (e).message); } finally { setBusy(""); }
  };
  const sendInput = (/** @type {any[]} */ evs) => { if (input.current) input.current.send(evs); };
  const sink = useMemo(() => ({
    input: (/** @type {any[]} */ evs) => (live.current ? live.current.input(evs) : false),
    backlog: () => (live.current ? live.current.backlog() : 0),
  }), []);
  // On a desktop the details sidebar folds away while the live view is docked, so the
  // view gets the width; the sidebar's button brings it back, and pop-out restores it.
  const docked = !!opt.on && !!bsid && !phone && !pop;
  useEffect(() => {
    if (!docked || !app.autoCollapse) return undefined;
    app.autoCollapse(true);
    return () => app.autoCollapse(false);
  }, [docked]);
  const focusKeys = () => {
    const k = section.current && section.current.querySelector(".bv-keys");
    if (k) /** @type {HTMLElement} */ (k).focus();
  };

  if (!opt.on) {
    if (!ready) return null;
    return html`<section class="browser-panel bp-off" aria-label="Browser">
      <span class="muted small">Browser is off for this chat.</span>
      <button type="button" class="secondary small" disabled=${busy === "switch"} onClick=${() => setOn(true)}>Turn on the browser</button>
    </section>`;
  }

  const host = bs ? bs.host : "";
  const live_ = !!bsid;
  if (!live_ && (!(info && info.ok ? info.ready : ready) || (info && info.error))) { // nothing to show yet: one line, not a column
    return html`<section class="browser-panel bp-off" aria-label="Browser">
      <span class="muted small">Browser on for this chat. ${info && info.error ? info.error : "No browser machine is online for you."}</span>
      <button type="button" class="secondary small" disabled=${busy === "switch"} onClick=${() => setOn(false)}>Turn off</button>
    </section>`;
  }
  const approvalWaiting = pending.length > 0;
  const stateLine = bs && bs.state === "error" && bs.last_error ? bs.last_error
    : !live_ ? "Browser not started"
    : eff === "human" ? "You are controlling"
    : eff === "paused" ? (bs.busy === "credential" ? "Paused: filling in your sign-in" : approvalWaiting ? "Paused: waiting for your approval" : "Paused")
    : "AI is controlling";
  const sheetCls = phone ? "bp-phone bp-sheet-" + sheet : "bp-desk bp-w" + width;
  const compact = phone && sheet === "peek";
  const openHandoff = handoff && handoff.state === "open" ? handoff : null;
  const stageShown = live_;

  return html`<section ref=${section} class=${cx("browser-panel", sheetCls, pop && !phone && "bp-pop", "c-" + (eff || "none"), approvalWaiting && "asks")}
      aria-label="Browser">
    ${!phone && !pop && html`<${Resizer} width=${width} section=${section} onWidth=${(w) => { setWidth(w); store(WIDTH_KEY, w); }} />`}
    <header class="bp-head">
      <${Where} host=${host} title=${bs && bs.title} page=${page} live=${live_} />
      <span class=${"bp-chip c-" + (eff || "none")}>${stateLine}</span>
      ${compact && approvalWaiting && html`<span class="bp-chip asks">Approval waiting</span>`}
      ${phone ? html`
        ${sheet !== "peek" && html`<button type="button" class="icon-btn bp-sheet-btn" aria-label="Make the browser small" onClick=${() => setSheet("peek")}>Small</button>`}
        ${sheet !== "half" && html`<button type="button" class="icon-btn bp-sheet-btn" aria-label="Half screen" onClick=${() => setSheet("half")}>Half</button>`}
        ${sheet !== "full" && html`<button type="button" class="icon-btn bp-sheet-btn" aria-label="Full screen" onClick=${() => setSheetState("full")}>Full</button>`}`
      : html`<button type="button" class="icon-btn" aria-pressed=${pop} aria-label=${pop ? "Back beside the chat" : "Pop out, larger"}
          title=${pop ? "Back beside the chat (Esc)" : "Pop out, larger"} onClick=${() => setPop(!pop)}>${pop ? "⤡" : "⤢"}</button>`}
      <${Menu} live=${live_} busy=${busy} onStop=${stop} onOff=${() => setOn(false)} />
    </header>
    <div class="bp-body">
      ${compact && html`<button type="button" class="bp-thumb-btn" aria-label="Open the browser" onClick=${() => setSheet("half")}></button>`}
      ${info && info.sites && info.sites.length > 0 && !compact && html`<div class="bp-sites small muted">Sites allowed in this chat:
        ${info.sites.map((x) => html`<span key=${x.site} class="bp-site" title=${"from " + x.source}><code>${x.site}</code>
          <button type="button" class="icon-btn" aria-label=${"Remove " + x.site} onClick=${async () => { await B.removeSite(sid, x.site); refresh(); }}>×</button></span>`)}</div>`}
      ${tabs.length > 1 && html`<${Tabs} tabs=${tabs} human=${human} onTab=${(op, id) => live.current && live.current.tab(op, id)} />`}
      ${openHandoff && html`<div class="bp-handoff" role="status">
        <strong>The AI asks you to take over.</strong>
        ${openHandoff.reason && html` <span class="bp-handoff-reason">“${openHandoff.reason}”</span>`}
        ${human ? html` <span class="muted small">Hand back when you are done.</span>` : ""}
      </div>`}
      <${ControlBar} eff=${eff} live=${live_} busy=${busy} approvalWaiting=${approvalWaiting} credential=${bs && bs.busy === "credential"}
        handoff=${!!openHandoff} note=${note} setNote=${setNote} onControl=${control} onStart=${start} canStart=${true} />
      ${pending.map((a) => html`<${BrowserApproval} key=${a.id} a=${a} captured=${captured}
        onDecided=${(x) => { setPending((ps) => ps.filter((p) => p.id !== x.id || x.state === "pending")); if (app.refreshApprovals) app.refreshApprovals(); }} />`)}
      ${stageShown ? html`<${LiveView} screen=${screen} conn=${conn} human=${human} host=${host} touch=${touch} sink=${sink} offline=${offline}
          onInput=${(x) => { input.current = x; }} debug=${debug} setDebug=${setDebug} compact=${compact} />`
        : html`<div class="bv-stage placeholder"><p class="muted small">The browser starts when the AI first uses it, or with Start browser.</p></div>`}
      ${human && html`<${TextEntry} send=${sendInput} keys=${touch} onDirect=${touch ? focusKeys : undefined} />`}
      ${notices.map((n) => html`<${Notice} key=${n.nid} n=${n} sid=${sid} human=${human} live=${live.current}
        onClose=${() => setNotices((ns) => ns.filter((x) => x.nid !== n.nid))} />`)}
      <p class="bp-explain small muted">The AI never sees or types passwords or card numbers; payments and other consequential steps wait for your approval. You can take control at any time.</p>
      <div class="bp-details">
        <div class="bp-filters" role="tablist" aria-label="Details">
          ${[["log", "Activity"], ["downloads", `Downloads${downloads.length ? " (" + downloads.length + ")" : ""}`], ["chat", "This chat"]].map(([id, label]) =>
            html`<button key=${id} type="button" role="tab" aria-selected=${details === id} class=${cx("bp-filter", details === id && "on")}
              onClick=${() => setDetails(id)}>${label}</button>`)}
        </div>
        ${details === "log" && html`<${ActionLog} log=${log} more=${more} onMore=${() => loadLog(log.length ? log[log.length - 1].id : 0)} />`}
        ${details === "downloads" && html`<${Downloads} downloads=${downloads} onAttach=${attach} busy=${busy} />`}
        ${details === "chat" && html`<${ChatOptions} opt=${opt} busy=${busy} onSave=${(allow) => setOn(true, allow)} />`}
      </div>
    </div>
  </section>`;
}

/** True while the page holds the keyboard (the capture box has the focus). */
function captured() {
  const a = document.activeElement;
  return !!(a && a.classList && a.classList.contains("bv-keys"));
}

function upsertTab(/** @type {any[]} */ ts, /** @type {any} */ t, /** @type {boolean} */ active) {
  const rest = ts.filter((x) => x.id !== t.id).map((x) => (active ? { ...x, active: false } : x));
  const i = ts.findIndex((x) => x.id === t.id);
  const n = { ...(i >= 0 ? ts[i] : {}), ...t, active: active || (i >= 0 && ts[i].active) };
  if (i < 0) return rest.concat(n);
  rest.splice(i, 0, n);
  return rest;
}

/** The page's host with the lock, its title, and the full URL to copy when the hub gave one. */
function Where({ host, title, page, live }) {
  if (!live) return html`<span class="bp-where muted">Browser</span>`;
  const copy = async () => {
    try { await navigator.clipboard.writeText(page.url); toast("Address copied", "info"); } catch (e) { toast("Could not copy"); }
  };
  return html`<span class="bp-where" title=${title || ""}>
    ${page.secure === true && html`<span class="bp-lock ok" role="img" aria-label="Secure connection">🔒</span>`}
    ${page.secure === false && host && html`<span class="bp-lock bad" role="img" aria-label="Not secure">⚠</span>`}
    <span class="bp-host">${host || "about:blank"}</span>
    ${title && html`<span class="bp-title muted small">${title}</span>`}
    ${page.url && html`<button type="button" class="link small" onClick=${copy} title="Copy the full address">Copy address</button>`}
  </span>`;
}

/** A tab's label: its title (tabs of one site differ only there), else the host. */
export function tabLabel(/** @type {{title?: string, host?: string}} */ t) {
  const title = String(t.title || "").trim();
  return title || t.host || "new tab";
}

function Tabs({ tabs, human, onTab }) {
  return html`<div class="bp-tabs" role="tablist" aria-label="Browser tabs">
    ${tabs.map((t) => html`<span key=${t.id} class=${cx("bp-tab", t.active && "on")}>
      <button type="button" role="tab" aria-selected=${!!t.active} disabled=${!human && !t.active} title=${[t.title, t.host].filter(Boolean).join(" · ")}
        onClick=${() => !t.active && onTab("switch", t.id)}>${tabLabel(t)}</button>
      ${human && html`<button type="button" class="bp-tab-x" aria-label=${"Close tab " + tabLabel(t)} onClick=${() => onTab("close", t.id)}>×</button>`}
    </span>`)}
  </div>`;
}

function ControlBar({ eff, live, busy, approvalWaiting, credential, handoff, note, setNote, onControl, onStart, canStart }) {
  if (!live) {
    return html`<div class="bp-control">
      <button type="button" class="bp-big" disabled=${!canStart || busy === "start"} onClick=${onStart}>Start browser</button>
    </div>`;
  }
  if (eff === "human") {
    return html`<form class="bp-control" onSubmit=${(e) => { e.preventDefault(); onControl("agent", note || ""); }}>
      <button type="submit" class="bp-big human" disabled=${busy === "control"}>Hand back to AI</button>
      ${note === null ? html`<button type="button" class="link small" onClick=${() => setNote("")}>Add a note for the AI…</button>`
        : html`<textarea class="bp-note" rows="2" maxlength="500" value=${note} aria-label="Note for the AI (optional)"
            placeholder=${handoff ? "What you did, or what the AI should do next (optional)" : "Note for the AI (optional)"}
            onInput=${(e) => setNote(e.currentTarget.value)}></textarea>`}
    </form>`;
  }
  const paused = eff === "paused";
  return html`<div class="bp-control">
    <button type="button" class=${cx("bp-big", paused && "secondary")} disabled=${busy === "control"} onClick=${() => onControl("human")}>Take control</button>
    ${paused && approvalWaiting && html`<span class="small muted">Taking control rejects the waiting action.</span>`}
    ${paused && credential && html`<span class="small muted">Your password manager is filling in a sign-in.</span>`}
    ${!paused && handoff && html`<span class="small">The AI is waiting for you.</span>`}
  </div>`;
}

function Menu({ live, busy, onStop, onOff }) {
  return html`<details class="bp-menu">
    <summary class="icon-btn" aria-label="Browser menu">⋯</summary>
    <div class="bp-menu-list">
      ${live && html`<button type="button" class="link" disabled=${busy === "stop"} onClick=${onStop}>Stop the browser</button>`}
      <button type="button" class="link" disabled=${busy === "switch"} onClick=${onOff}>Turn off for this chat</button>
      <a href="/browser">Browser settings</a>
    </div>
  </details>`;
}

const dialogType = { alert: "an alert", confirm: "a confirmation", prompt: "a question", beforeunload: "a leave-page warning" };

/** A page's dialog, file request, refusal or crash. The page's words stay inside a quote, attributed to its host. */
function Notice({ n, sid, human, live, onClose }) {
  const d = n.detail || {};
  const [files, setFiles] = useState(/** @type {any[]|null} */ (null));
  const [file, setFile] = useState("");
  const [answer, setAnswer] = useState(typeof d.default === "string" ? d.default : "");
  const host = n.host || "the page";
  useEffect(() => { if (n.kind === "file_chooser") B.chatFiles(sid).then(setFiles, () => setFiles([])); }, []);
  let body;
  if (n.kind === "dialog") {
    const open = d.action === "pending" && human && live && d.id;
    body = html`<div><strong>${host}</strong> showed ${dialogType[d.type] || "a dialog"}:</div>
      <blockquote class="bp-quote">${String(d.message || "")}</blockquote>
      ${open ? html`<div class="buttons">
          ${d.type === "prompt" && html`<input type="text" value=${answer} aria-label="Answer to the page" onInput=${(e) => setAnswer(e.currentTarget.value)} />`}
          <button type="button" class="secondary" onClick=${() => { live.dialog(d.id, true, answer); onClose(); }}>OK</button>
          ${d.type !== "alert" && html`<button type="button" class="secondary" onClick=${() => { live.dialog(d.id, false, ""); onClose(); }}>Cancel</button>`}
        </div>`
        : html`<div class="small muted">${d.action === "accepted" ? "Answered OK." : d.action === "dismissed" ? "Answered Cancel." : d.action === "cancelled" ? "The sign-in prompt was cancelled." : ""}</div>`}`;
  } else if (n.kind === "file_chooser") {
    body = html`<div><strong>${host}</strong> asks for a file.</div>
      ${files && files.length ? html`<div class="buttons">
          <select value=${file} aria-label="A file of this chat" onChange=${(e) => setFile(e.currentTarget.value)}>
            <option value="">Choose a file of this chat…</option>
            ${files.map((f) => html`<option key=${f.id} value=${f.id}>${f.name}</option>`)}
          </select>
          <button type="button" class="secondary" disabled=${!file || !live} onClick=${() => { live.upload(file); onClose(); }}>Give it to the page</button>
        </div><div class="small muted">You approve the upload on the card that follows.</div>`
        : html`<div class="small muted">${files ? "Attach the file to the chat first, then choose it here." : "Loading the chat's files…"}</div>`}`;
  } else if (n.kind === "download") {
    body = html`<div>Download from <strong>${host}</strong>: <span>${String(d.name || "")}</span> ${d.state === "refused" ? "(refused)" : ""}</div>`;
  } else if (n.kind === "blocked") {
    body = html`<div>Blocked a connection to <strong>${host}</strong>${d.reason ? html` <span class="muted small">(${String(d.reason)})</span>` : ""}.</div>`;
  } else {
    body = html`<div>The browser tab crashed. The AI's next step reloads it.</div>`;
  }
  return html`<div class=${"bp-notice k-" + n.kind} role=${n.kind === "dialog" || n.kind === "file_chooser" ? "alert" : "status"}>
    <div class="bp-notice-body">${body}</div>
    <button type="button" class="icon-btn bp-notice-x" aria-label="Dismiss" onClick=${onClose}>×</button>
  </div>`;
}

/** The chat's own domain allowlist (narrows the owner's lists for this chat). */
function ChatOptions({ opt, busy, onSave }) {
  const [text, setText] = useState("");
  const allow = opt.allow || [];
  const add = (/** @type {Event} */ e) => {
    e.preventDefault();
    const p = text.trim().toLowerCase();
    if (!p) return;
    if (!B.validPattern(p)) { toast("A domain like example.com or *.example.com"); return; }
    onSave(allow.concat(p));
    setText("");
  };
  return html`<div class="bp-chat-opts">
    <p class="small muted">${allow.length ? "In this chat the browser may open only these sites (and their subdomains):" : "This chat may open any site your browser settings allow. Add domains to narrow it."}</p>
    ${allow.length > 0 && html`<ul class="bp-domains">${allow.map((p) => html`<li key=${p}><code>${p}</code>
      <button type="button" class="link small" disabled=${busy === "switch"} onClick=${() => onSave(allow.filter((x) => x !== p))} aria-label=${"Remove " + p}>remove</button></li>`)}</ul>`}
    <form class="bp-text-row" onSubmit=${add}>
      <input type="text" value=${text} placeholder="example.com" aria-label="Domain to allow in this chat" autocapitalize="off" spellcheck="false"
        onInput=${(e) => setText(e.currentTarget.value)} />
      <button type="submit" class="secondary" disabled=${!text.trim() || busy === "switch"}>Allow</button>
    </form>
  </div>`;
}

/** The split's handle: drag or arrow keys; widths in steps of WIDTHS. */
function Resizer({ width, section, onWidth }) {
  const drag = useRef(false);
  const pick = (/** @type {number} */ clientX) => {
    const main = section.current && section.current.parentElement;
    if (!main) return;
    const r = main.getBoundingClientRect();
    const pct = ((r.right - clientX) / r.width) * 100;
    const best = WIDTHS.reduce((a, b) => (Math.abs(b - pct) < Math.abs(a - pct) ? b : a));
    if (best !== width) onWidth(best);
  };
  return html`<div class="bp-resizer" role="separator" aria-orientation="vertical" aria-label="Width of the browser panel"
    aria-valuemin=${WIDTHS[0]} aria-valuemax=${WIDTHS[WIDTHS.length - 1]} aria-valuenow=${width} tabindex="0"
    onPointerDown=${(e) => { drag.current = true; e.currentTarget.setPointerCapture(e.pointerId); e.preventDefault(); }}
    onPointerMove=${(e) => { if (drag.current) pick(e.clientX); }}
    onPointerUp=${() => { drag.current = false; }}
    onKeyDown=${(e) => {
      const i = WIDTHS.indexOf(width);
      if (e.key === "ArrowLeft" && i < WIDTHS.length - 1) { e.preventDefault(); onWidth(WIDTHS[i + 1]); }
      if (e.key === "ArrowRight" && i > 0) { e.preventDefault(); onWidth(WIDTHS[i - 1]); }
    }}></div>`;
}
