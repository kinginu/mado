// The live canvas (DESIGN §36.23): draws the newest JPEG frame letterboxed with the
// person's local zoom, at the device pixel ratio, only while the page is visible; the
// keyboard capture box, the connection state and the debug figures sit over it.
import { html, useEffect, useRef, useState } from "../lib.js";
import { cx } from "../util.js";
import { fit, refit, zoomAt } from "./geom.js";
import { attachInput } from "./input.js";
import { Phase } from "./live.js";

/**
 * The frame pipeline, outside Preact: frames arrive faster than renders should run.
 * One decode at a time; a frame arriving meanwhile replaces the waiting one.
 */
export function createScreen() {
  /** @type {HTMLCanvasElement|null} */
  let canvas = null;
  /** @type {CanvasRenderingContext2D|null} */
  let ctx = null;
  /** @type {ImageBitmap|null} */
  let bmp = null;
  /** @type {any} */
  let header = null;
  /** @type {[any, Blob]|null} */
  let waiting = null;
  let decoding = false;
  let raf = 0;
  let cw = 0, ch = 0, dpr = 1;
  let view = { z: 1, ox: 0, oy: 0, s: 1 };
  /** @type {Set<() => void>} */
  const listeners = new Set();
  const stats = { drawn: 0, replaced: 0, fps: 0, latency: 0, decodeMs: 0, w: 0, h: 0, dw: 0, dh: 0, kbps: 0, drawMs: 0 };
  /** @type {number[]} */
  let times = [];
  let bytes = 0, bytesAt = Date.now();
  const notify = () => listeners.forEach((f) => f());

  const draw = () => {
    raf = 0;
    if (!ctx || !canvas || document.hidden) return;
    const t0 = performance.now();
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    ctx.clearRect(0, 0, canvas.width, canvas.height);
    if (bmp) {
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      ctx.imageSmoothingEnabled = true;
      ctx.imageSmoothingQuality = view.s * dpr < 1 ? "medium" : "high";
      ctx.drawImage(bmp, view.ox, view.oy, bmp.width * view.s, bmp.height * view.s);
    }
    stats.drawMs = performance.now() - t0;
  };
  const request = () => { if (!raf) raf = requestAnimationFrame(draw); };
  const decode = () => {
    if (decoding || !waiting || document.hidden) return;
    const [hd, blob] = waiting;
    waiting = null;
    decoding = true;
    const t0 = performance.now();
    createImageBitmap(blob).then((b) => {
      stats.decodeMs = performance.now() - t0;
      const resized = !header || header.w !== b.width || header.h !== b.height;
      if (bmp) bmp.close();
      bmp = b;
      header = { ...hd, w: b.width, h: b.height };
      if (resized) view = refit(view, cw, ch, b.width, b.height);
      const now = Date.now();
      times.push(now);
      times = times.filter((t) => now - t < 2000);
      stats.fps = times.length / 2;
      if (hd.ts) stats.latency = Math.max(0, now - hd.ts);
      stats.drawn++;
      stats.w = b.width; stats.h = b.height; stats.dw = hd.dw || b.width; stats.dh = hd.dh || b.height;
      request();
      if (resized || stats.drawn === 1) notify();
    }, () => { /* a broken JPEG: skip it */ }).finally(() => {
      decoding = false;
      decode();
    });
  };
  const resize = () => {
    if (!canvas) return;
    const r = canvas.getBoundingClientRect();
    dpr = Math.min(3, window.devicePixelRatio || 1);
    cw = r.width; ch = r.height;
    const W = Math.max(1, Math.round(cw * dpr)), H = Math.max(1, Math.round(ch * dpr));
    if (canvas.width !== W) canvas.width = W;
    if (canvas.height !== H) canvas.height = H;
    if (header) view = refit(view, cw, ch, header.w, header.h);
    draw();
    notify();
  };
  const onVisible = () => { if (!document.hidden) { decode(); request(); } };
  /** @type {ResizeObserver|null} */
  let ro = null;
  return {
    stats,
    /** @param {any} hd @param {Blob} blob */
    frame(hd, blob) {
      if (waiting) stats.replaced++;
      waiting = [hd, blob];
      bytes += blob.size;
      const now = Date.now();
      if (now - bytesAt > 1000) { stats.kbps = Math.round((bytes * 8) / (now - bytesAt)); bytes = 0; bytesAt = now; }
      decode();
    },
    attach(/** @type {HTMLCanvasElement} */ c) {
      canvas = c;
      ctx = c.getContext("2d", { alpha: true });
      ro = new ResizeObserver(resize);
      ro.observe(c);
      document.addEventListener("visibilitychange", onVisible);
      resize();
    },
    detach() {
      if (ro) ro.disconnect();
      document.removeEventListener("visibilitychange", onVisible);
      if (raf) cancelAnimationFrame(raf);
      canvas = null;
      ctx = null;
    },
    dispose() {
      if (bmp) bmp.close();
      bmp = null;
      waiting = null;
    },
    header: () => header,
    view: () => view,
    size: () => ({ cw, ch, dpr }),
    setView(/** @type {any} */ v) { view = v; request(); notify(); },
    fit() { if (header) { view = fit(cw, ch, header.w, header.h); request(); notify(); } },
    zoom(/** @type {number} */ k) { if (header) { view = zoomAt(view, k, cw / 2, ch / 2, cw, ch, header.w, header.h); request(); notify(); } },
    subscribe(/** @type {() => void} */ f) { listeners.add(f); return () => listeners.delete(f); },
  };
}

const phaseText = {
  [Phase.connecting]: "Connecting…",
  [Phase.live]: "Live",
  [Phase.still]: "Live",
  [Phase.stalled]: "Not responding",
  [Phase.reconnecting]: "Reconnecting…",
  [Phase.ended]: "Ended",
};

/**
 * @param {{screen: any, conn: any, human: boolean, host: string, touch: boolean, sink: any,
 *   onInput: (api: any) => void, debug: boolean, setDebug: (b: boolean) => void, compact?: boolean, offline?: boolean}} p
 */
export function LiveView({ screen, conn, human, host, touch, sink, onInput, debug, setDebug, compact, offline }) {
  const canvas = useRef(/** @type {HTMLCanvasElement|null} */ (null));
  const keys = useRef(/** @type {HTMLTextAreaElement|null} */ (null));
  const humanRef = useRef(human);
  humanRef.current = human;
  const sinkRef = useRef(sink);
  sinkRef.current = sink;
  const [captured, setCaptured] = useState(false);
  const [composing, setComposing] = useState(false);
  const [mode, setMode] = useState(/** @type {"scroll"|"drag"} */ ("scroll"));
  const modeRef = useRef(mode);
  modeRef.current = mode;
  const [, rerender] = useState(0);
  const [hint, setHint] = useState("");
  useEffect(() => {
    const c = canvas.current, k = keys.current;
    if (!c || !k) return;
    screen.attach(c);
    const unsub = screen.subscribe(() => rerender((n) => n + 1));
    const inp = attachInput({
      canvas: c, keys: k, view: screen.view, header: screen.header, setView: screen.setView,
      enabled: () => humanRef.current, touchMode: () => modeRef.current,
      send: (evs) => sinkRef.current.input(evs), backlog: () => sinkRef.current.backlog(),
      onCapture: setCaptured, onComposing: setComposing,
      onLocal: (what) => { if (what === "long-press") { setHint("Dragging"); setTimeout(() => setHint(""), 1200); } },
    });
    onInput(inp);
    return () => { inp.detach(); unsub(); screen.detach(); onInput(null); };
  }, [screen]);
  useEffect(() => { if (!human && keys.current && document.activeElement === keys.current) keys.current.blur(); }, [human]);
  // The debug figures refresh twice a second while shown.
  useEffect(() => {
    if (!debug) return;
    const t = setInterval(() => rerender((n) => n + 1), 500);
    return () => clearInterval(t);
  }, [debug]);
  const v = screen.view();
  const zoomed = v.z > 1.01;
  const phase = conn ? conn.phase : Phase.connecting;
  const down = !!offline && phase !== Phase.ended;
  const phaseLabel = down ? "Machine offline" : phaseText[phase] || phase;
  const st = screen.stats;
  const label = `Live view of ${host || "the browser"}: ${phaseLabel}${human ? ", you are controlling" : ""}`;
  const tools = html`<div class="bv-bar">
      <span class=${"bv-phase p-" + (down ? "offline" : phase)} role="status" aria-live="polite">${phaseLabel}${!down && conn && phase === Phase.reconnecting && conn.attempt > 1 ? ` (try ${conn.attempt})` : ""}</span>
      ${captured && html`<span class="bv-captured" role="status">Keys go to the page · Esc releases</span>`}
      ${hint && html`<span class="bv-hint">${hint}</span>`}
      <span class="spacer"></span>
      ${human && !captured && !touch && html`<button type="button" class="bv-tool" title="Send your keys to the page until Esc"
        onClick=${() => keys.current && keys.current.focus({ preventScroll: true })}>Type into page</button>`}
      ${human && touch && html`<button type="button" class=${cx("bv-tool", mode === "drag" && "on")} aria-pressed=${mode === "drag"}
        title="One finger scrolls the page, or drags (select text, move sliders)"
        onClick=${() => setMode(mode === "drag" ? "scroll" : "drag")}>${mode === "drag" ? "Finger drags" : "Finger scrolls"}</button>`}
      ${zoomed && html`<button type="button" class="bv-tool" onClick=${() => screen.fit()} title="Show the whole page">Fit</button>`}
      ${!touch && html`<button type="button" class="bv-tool" aria-label="Zoom the view in" title="Zoom the view (not the page); Ctrl+wheel too" onClick=${() => screen.zoom(1.5)}>+</button>
      ${zoomed && html`<button type="button" class="bv-tool" aria-label="Zoom the view out" onClick=${() => screen.zoom(1 / 1.5)}>−</button>`}`}
      <button type="button" class=${cx("bv-tool", debug && "on")} aria-pressed=${debug} aria-label="Frame rate and latency"
        title="Frame rate and latency" onClick=${() => setDebug(!debug)}>fps</button>
    </div>`;
  return html`<div class=${cx("bv-wrap", "ph-" + (down ? "offline" : phase), compact && "compact")}>
    <div class=${cx("bv-stage", captured && "captured", composing && "composing")}>
      <canvas ref=${canvas} class=${cx("bv-canvas", human && "human", human && mode === "drag" && "drag")} role="img" aria-label=${label}></canvas>
      <textarea ref=${keys} class="bv-keys" tabindex="-1" aria-label="Keys and text to the page (Escape releases)"
        autocapitalize="off" autocomplete="off" autocorrect="off" spellcheck="false" enterkeyhint="send"></textarea>
      ${debug && !compact && html`<div class="bv-debug mono small" aria-hidden="true">
        ${st.fps.toFixed(1)} fps · ${Math.round(st.latency)} ms · ${st.kbps} kb/s · decode ${st.decodeMs.toFixed(1)} ms · draw ${st.drawMs.toFixed(1)} ms<br />
        ${st.w}×${st.h} → ${st.dw}×${st.dh} css · zoom ${v.z.toFixed(2)} · drawn ${st.drawn} · skipped ${st.replaced + (conn ? conn.drops : 0)}
      </div>`}
      ${down && html`<div class="bv-empty bv-offline small">${compact ? "Offline" : "The browser's machine is offline; the view returns when it reconnects."}</div>`}
      ${!down && !st.drawn && !compact && phase !== Phase.ended && html`<div class="bv-empty small">${phase === Phase.reconnecting ? "Reconnecting to the browser…" : "Waiting for the first picture…"}</div>`}
    </div>
    ${!compact && tools}
  </div>`;
}
