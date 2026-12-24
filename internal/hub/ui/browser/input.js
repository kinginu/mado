// The person's input on the live view (DESIGN §36.10, §36.23): mouse, wheel, touch
// and keys become InputEvents in the page's CSS pixels; pinch and two-finger pan zoom
// the view locally. Events go out in batches once per animation frame; pointer moves
// and wheel steps are coalesced, and held while the socket has a backlog.
import { toPage, toPageClamped, wheelDelta, zoomAt, panBy, scaleOf } from "./geom.js";
import { SLOW_BUFFERED, limits } from "./live.js";

const MOD = { alt: 1, ctrl: 2, meta: 4, shift: 8 };
const BUTTON = ["left", "middle", "right", "back", "forward"];
const TAP_MS = 300, TAP_SLOP = 10, LONG_MS = 500, DOUBLE_MS = 400;
/** Named keys sent as key events even from the text paths (no text of their own). */
export const NAMED_KEYS = new Set(["Enter", "Tab", "Backspace", "Delete", "Escape", "ArrowUp", "ArrowDown", "ArrowLeft",
  "ArrowRight", "Home", "End", "PageUp", "PageDown", "Insert", "F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12"]);

let lastForwardedKey = 0;
/** True while a key was forwarded to the page within ms: the approval guard (approval.js). */
export function keyForwardedWithin(/** @type {number} */ ms) {
  return Date.now() - lastForwardedKey < ms;
}

/** The CDP modifier bits of an event. */
export function modifiers(/** @type {{altKey?: boolean, ctrlKey?: boolean, metaKey?: boolean, shiftKey?: boolean}} */ e) {
  return (e.altKey ? MOD.alt : 0) | (e.ctrlKey ? MOD.ctrl : 0) | (e.metaKey ? MOD.meta : 0) | (e.shiftKey ? MOD.shift : 0);
}

/** A key's down and up events (on-screen keys, Enter in the text box). */
export function keyPress(/** @type {string} */ key, /** @type {number} */ mods = 0) {
  const code = key.length === 1 ? "" : key;
  return [{ k: "key", type: "down", key, code, modifiers: mods }, { k: "key", type: "up", key, code, modifiers: mods }];
}

/** Text as text events of at most max UTF-8 bytes each, split between characters. */
export function textEvents(/** @type {string} */ s, max = limits.maxText) {
  const out = [];
  const enc = new TextEncoder();
  let cur = "", n = 0;
  for (const c of s) { // code points: a surrogate pair is never split
    const b = enc.encode(c).length;
    if (n + b > max && cur) { out.push({ k: "text", text: cur }); cur = ""; n = 0; }
    cur += c;
    n += b;
  }
  if (cur) out.push({ k: "text", text: cur });
  return out;
}

/**
 * Merges runs of pointer moves (keeps the last of each run with the same buttons) and
 * of wheel steps (sums them) without reordering anything else.
 * @param {any[]} q
 */
export function coalesce(q) {
  /** @type {any[]} */
  const out = [];
  for (const e of q) {
    const p = out[out.length - 1];
    if (p && e.k === "pointer" && e.type === "move" && p.k === "pointer" && p.type === "move" && p.buttons === e.buttons) out[out.length - 1] = e;
    else if (p && e.k === "wheel" && p.k === "wheel" && p.modifiers === e.modifiers) out[out.length - 1] = { ...e, dx: p.dx + e.dx, dy: p.dy + e.dy };
    else out.push(e);
  }
  return out;
}

/**
 * Wires the canvas and the key target (a transparent textarea) to a sink.
 * @param {{canvas: HTMLCanvasElement, keys: HTMLTextAreaElement,
 *   view: () => any, header: () => any, setView: (v: any) => void,
 *   enabled: () => boolean, touchMode: () => string,
 *   send: (events: any[]) => boolean, backlog: () => number,
 *   onCapture: (on: boolean) => void, onComposing: (on: boolean) => void, onLocal: (what: string) => void}} o
 */
export function attachInput(o) {
  const { canvas, keys } = o;
  /** @type {any[]} */
  let queue = [];
  let raf = 0;
  const flush = () => {
    raf = 0;
    if (!queue.length) return;
    let q = coalesce(queue);
    const onlyMoves = q.every((e) => (e.k === "pointer" && e.type === "move") || e.k === "wheel");
    if (onlyMoves && o.backlog() > SLOW_BUFFERED) { queue = q; schedule(); return; } // back-pressure
    queue = [];
    while (q.length) {
      if (!o.send(q.slice(0, limits.maxEvents))) break;
      q = q.slice(limits.maxEvents);
    }
  };
  const schedule = () => { if (!raf) raf = requestAnimationFrame(flush); };
  const push = (/** @type {any[]} */ ...evs) => { queue.push(...evs); schedule(); };
  const rect = () => canvas.getBoundingClientRect();
  const capture = (/** @type {number} */ id) => { try { canvas.setPointerCapture(id); } catch (e) { /* a pointer already gone */ } };
  const local = (/** @type {PointerEvent|WheelEvent|Touch|{clientX:number, clientY:number}} */ e) => {
    const r = rect();
    return { px: e.clientX - r.left, py: e.clientY - r.top, cw: r.width, ch: r.height };
  };
  const page = (/** @type {any} */ e, clamp = false) => {
    const l = local(e);
    return (clamp ? toPageClamped : toPage)(o.view(), l.px, l.py, o.header());
  };

  // --- mouse and pen
  let downs = 0, lastDownAt = 0, lastDownXY = [0, 0];
  /** @type {Map<number, any>} */
  const touches = new Map();
  /** @type {any} */
  let gesture = null; // one finger: {id, x0, y0, t0, mode: "tap"|"scroll"|"drag"|"pending", timer, last}
  /** @type {any} */
  let pinch = null; // two fingers: {d0, m0, view0}
  let mouseDown = 0;

  const onDown = (/** @type {PointerEvent} */ e) => {
    if (e.pointerType === "touch") return touchDown(e);
    if (!o.enabled()) return;
    const p = page(e);
    if (!p) return;
    e.preventDefault();
    keys.focus({ preventScroll: true }); // a click into the page captures the keyboard
    capture(e.pointerId);
    const now = Date.now();
    downs = now - lastDownAt < DOUBLE_MS && Math.hypot(e.clientX - lastDownXY[0], e.clientY - lastDownXY[1]) < 6 ? downs + 1 : 1;
    lastDownAt = now;
    lastDownXY = [e.clientX, e.clientY];
    mouseDown |= 1 << e.button;
    push({ k: "pointer", type: "down", x: p.x, y: p.y, button: BUTTON[e.button] || "left", buttons: e.buttons, click_count: downs, modifiers: modifiers(e) });
  };
  const onMove = (/** @type {PointerEvent} */ e) => {
    if (e.pointerType === "touch") return touchMove(e);
    if (!o.enabled()) return;
    const p = page(e, mouseDown !== 0);
    if (!p) return;
    push({ k: "pointer", type: "move", x: p.x, y: p.y, buttons: e.buttons, modifiers: modifiers(e) });
  };
  const onUp = (/** @type {PointerEvent} */ e) => {
    if (e.pointerType === "touch") return touchUp(e);
    if (!(mouseDown & (1 << e.button))) return;
    mouseDown &= ~(1 << e.button);
    const p = page(e, true);
    if (!p || !o.enabled()) return;
    push({ k: "pointer", type: "up", x: p.x, y: p.y, button: BUTTON[e.button] || "left", buttons: e.buttons, click_count: downs, modifiers: modifiers(e) });
  };
  const onWheel = (/** @type {WheelEvent} */ e) => {
    const l = local(e);
    const hd = o.header();
    if (e.ctrlKey && hd) { // ctrl+wheel (and a trackpad pinch) zooms the view, never the page
      e.preventDefault();
      o.setView(zoomAt(o.view(), Math.exp(-e.deltaY / 300), l.px, l.py, l.cw, l.ch, hd.w, hd.h));
      o.onLocal("zoom");
      return;
    }
    if (!o.enabled()) return;
    const p = page(e);
    if (!p) return;
    e.preventDefault();
    const d = wheelDelta(e.deltaX, e.deltaY, e.deltaMode, hd && hd.dh);
    push({ k: "wheel", x: p.x, y: p.y, dx: d.dx, dy: d.dy, modifiers: modifiers(e) });
  };

  // --- touch: tap = click, one finger = scroll (or drag in drag mode or after a long
  // press), two fingers = the view's own zoom and pan.
  const pageScale = () => {
    const hd = o.header(), v = o.view();
    return hd ? { kx: scaleOf(hd) / v.s, ky: scaleOf(hd) / v.s } : { kx: 1, ky: 1 };
  };
  const touchDown = (/** @type {PointerEvent} */ e) => {
    e.preventDefault();
    capture(e.pointerId);
    touches.set(e.pointerId, { x: e.clientX, y: e.clientY });
    if (touches.size === 2) {
      endGesture(true);
      const [a, b] = [...touches.values()];
      pinch = { d0: Math.hypot(a.x - b.x, a.y - b.y), m0: [(a.x + b.x) / 2, (a.y + b.y) / 2], view0: o.view(), last: [(a.x + b.x) / 2, (a.y + b.y) / 2] };
      return;
    }
    if (touches.size > 2) return;
    gesture = { id: e.pointerId, x0: e.clientX, y0: e.clientY, t0: Date.now(), mode: "pending", last: [e.clientX, e.clientY], timer: 0 };
    if (o.enabled() && o.touchMode() === "drag") startDrag(e);
    else if (o.enabled()) {
      gesture.timer = setTimeout(() => { if (gesture && gesture.mode === "pending") { startDrag({ clientX: gesture.x0, clientY: gesture.y0 }); o.onLocal("long-press"); } }, LONG_MS);
    }
  };
  const startDrag = (/** @type {{clientX:number, clientY:number}} */ e) => {
    const p = page(e);
    if (!p || !gesture) return;
    gesture.mode = "drag";
    push({ k: "pointer", type: "move", x: p.x, y: p.y, buttons: 0 }, { k: "pointer", type: "down", x: p.x, y: p.y, button: "left", buttons: 1, click_count: 1 });
  };
  const touchMove = (/** @type {PointerEvent} */ e) => {
    if (!touches.has(e.pointerId)) return;
    touches.set(e.pointerId, { x: e.clientX, y: e.clientY });
    const hd = o.header();
    if (pinch && touches.size >= 2 && hd) {
      const [a, b] = [...touches.values()];
      const d = Math.hypot(a.x - b.x, a.y - b.y), m = [(a.x + b.x) / 2, (a.y + b.y) / 2];
      const r = rect();
      let v = zoomAt(o.view(), pinch.d0 > 0 ? (d / pinch.d0) * (pinch.view0.z / o.view().z) : 1, m[0] - r.left, m[1] - r.top, r.width, r.height, hd.w, hd.h);
      v = panBy(v, m[0] - pinch.last[0], m[1] - pinch.last[1], r.width, r.height, hd.w, hd.h);
      pinch.last = m;
      o.setView(v);
      o.onLocal("zoom");
      return;
    }
    if (!gesture || gesture.id !== e.pointerId) return;
    const dx = e.clientX - gesture.last[0], dy = e.clientY - gesture.last[1];
    if (gesture.mode === "pending" && Math.hypot(e.clientX - gesture.x0, e.clientY - gesture.y0) > TAP_SLOP) {
      clearTimeout(gesture.timer);
      gesture.mode = "scroll";
    }
    gesture.last = [e.clientX, e.clientY];
    if (!o.enabled()) { // watching: one finger pans a zoomed view
      if (gesture.mode === "scroll" && hd) { const r = rect(); o.setView(panBy(o.view(), dx, dy, r.width, r.height, hd.w, hd.h)); }
      return;
    }
    if (gesture.mode === "drag") {
      const p = page(e, true);
      if (p) push({ k: "pointer", type: "move", x: p.x, y: p.y, buttons: 1 });
    } else if (gesture.mode === "scroll") {
      const p = page({ clientX: gesture.x0, clientY: gesture.y0 }, true);
      const k = pageScale();
      if (p) push({ k: "wheel", x: p.x, y: p.y, dx: -dx * k.kx, dy: -dy * k.ky });
    }
  };
  const endGesture = (/** @type {boolean} */ cancel, /** @type {PointerEvent} */ e = /** @type {any} */ (null)) => {
    const g = gesture;
    gesture = null;
    if (!g) return;
    clearTimeout(g.timer);
    if (!o.enabled()) return;
    if (g.mode === "drag") {
      const p = page(e || { clientX: g.last[0], clientY: g.last[1] }, true);
      if (p) push({ k: "pointer", type: "up", x: p.x, y: p.y, button: "left", buttons: 0, click_count: 1 });
    } else if (!cancel && g.mode === "pending" && Date.now() - g.t0 < TAP_MS + LONG_MS) {
      const p = page({ clientX: g.x0, clientY: g.y0 });
      if (!p) return;
      const now = Date.now();
      downs = now - lastDownAt < DOUBLE_MS && Math.hypot(g.x0 - lastDownXY[0], g.y0 - lastDownXY[1]) < 24 ? downs + 1 : 1;
      lastDownAt = now;
      lastDownXY = [g.x0, g.y0];
      push({ k: "pointer", type: "move", x: p.x, y: p.y, buttons: 0 },
        { k: "pointer", type: "down", x: p.x, y: p.y, button: "left", buttons: 1, click_count: downs },
        { k: "pointer", type: "up", x: p.x, y: p.y, button: "left", buttons: 0, click_count: downs });
    }
  };
  const touchUp = (/** @type {PointerEvent} */ e) => {
    if (!touches.has(e.pointerId)) return;
    touches.delete(e.pointerId);
    if (pinch) { if (touches.size < 2) pinch = null; return; }
    if (gesture && gesture.id === e.pointerId) endGesture(e.type === "pointercancel", e);
  };

  // --- keys: the transparent textarea over the canvas holds the focus while captured.
  /** @type {Map<string, string>} the held keys: code (or key) -> the DOM key value */
  const downKeys = new Map();
  let composing = false;
  const forward = (/** @type {any[]} */ evs) => { lastForwardedKey = Date.now(); push(...evs); };
  const onKeyDown = (/** @type {KeyboardEvent} */ e) => {
    if (!o.enabled()) return;
    if (e.key === "Escape" && !e.shiftKey) { // Escape releases; Shift+Escape sends Escape
      e.preventDefault();
      e.stopPropagation();
      keys.blur();
      return;
    }
    if (composing || e.isComposing || e.keyCode === 229 || e.key === "Process" || e.key === "Unidentified" || e.key === "Dead") return;
    const mods = modifiers(e);
    if ((e.ctrlKey || e.metaKey) && (e.key === "v" || e.key === "V")) return; // the paste event carries the text
    e.stopPropagation(); // the app's own shortcuts never see captured keys
    const key = e.key === "Escape" ? "Escape" : e.key;
    const printable = key.length === 1 || Array.from(key).length === 1;
    if (printable && !e.ctrlKey && !e.metaKey) {
      e.preventDefault();
      downKeys.set(e.code || key, key);
      forward([{ k: "key", type: "down", key, code: e.code, text: key, modifiers: mods }]);
      return;
    }
    if (printable || NAMED_KEYS.has(key) || key.startsWith("Arrow")) {
      e.preventDefault();
      downKeys.set(e.code || key, key);
      forward([{ k: "key", type: "down", key, code: e.code, modifiers: mods }]);
    }
  };
  const onKeyUp = (/** @type {KeyboardEvent} */ e) => {
    const id = e.code || e.key;
    if (!downKeys.has(id)) return;
    downKeys.delete(id);
    e.preventDefault();
    e.stopPropagation();
    if (o.enabled()) forward([{ k: "key", type: "up", key: e.key, code: e.code, modifiers: modifiers(e) }]);
  };
  const onBeforeInput = (/** @type {InputEvent} */ e) => {
    if (!o.enabled()) { e.preventDefault(); return; }
    const t = e.inputType;
    if (t === "insertCompositionText" || composing) return; // the composition shows in the box until committed
    if (t === "insertText" && e.data) { e.preventDefault(); forward(textEvents(e.data)); }
    else if (t === "insertLineBreak" || t === "insertParagraph") { e.preventDefault(); forward(keyPress("Enter")); }
    else if (t === "deleteContentBackward") { e.preventDefault(); forward(keyPress("Backspace")); }
    else if (t === "deleteContentForward") { e.preventDefault(); forward(keyPress("Delete")); }
    else if (t === "insertFromPaste" || t === "insertFromDrop") { /* the paste event sends it */ }
  };
  const onCompStart = () => { composing = true; o.onComposing(true); };
  const onCompEnd = (/** @type {CompositionEvent} */ e) => {
    composing = false;
    o.onComposing(false);
    if (e.data && o.enabled()) forward(textEvents(e.data));
    setTimeout(() => { keys.value = ""; }, 0);
  };
  const onInput = () => { if (!composing) keys.value = ""; };
  const onPaste = (/** @type {ClipboardEvent} */ e) => {
    e.preventDefault();
    const t = e.clipboardData ? e.clipboardData.getData("text/plain") : "";
    if (t && o.enabled()) forward(textEvents(t));
  };
  const onFocus = () => o.onCapture(o.enabled());
  const onBlur = () => {
    o.onCapture(false);
    if (downKeys.size && o.enabled()) forward([...downKeys].map(([c, key]) => ({ k: "key", type: "up", key, code: c })));
    downKeys.clear();
  };
  const onContext = (/** @type {Event} */ e) => { if (o.enabled()) e.preventDefault(); };

  canvas.addEventListener("pointerdown", onDown);
  canvas.addEventListener("pointermove", onMove);
  canvas.addEventListener("pointerup", onUp);
  canvas.addEventListener("pointercancel", onUp);
  canvas.addEventListener("wheel", onWheel, { passive: false });
  canvas.addEventListener("contextmenu", onContext);
  keys.addEventListener("keydown", onKeyDown);
  keys.addEventListener("keyup", onKeyUp);
  keys.addEventListener("beforeinput", onBeforeInput);
  keys.addEventListener("input", onInput);
  keys.addEventListener("compositionstart", onCompStart);
  keys.addEventListener("compositionend", onCompEnd);
  keys.addEventListener("paste", onPaste);
  keys.addEventListener("focus", onFocus);
  keys.addEventListener("blur", onBlur);
  return {
    /** Sends events through the same queue (the text box, the on-screen keys). */
    send: (/** @type {any[]} */ evs) => { if (o.enabled()) forward(evs); },
    /** Releases everything held: buttons, keys, gestures (control left human). */
    reset: () => {
      queue = queue.filter((e) => e.k !== "pointer" || e.type !== "move");
      mouseDown = 0;
      downKeys.clear();
      if (gesture) clearTimeout(gesture.timer);
      gesture = null;
      pinch = null;
      touches.clear();
    },
    detach: () => {
      if (raf) cancelAnimationFrame(raf);
      canvas.removeEventListener("pointerdown", onDown);
      canvas.removeEventListener("pointermove", onMove);
      canvas.removeEventListener("pointerup", onUp);
      canvas.removeEventListener("pointercancel", onUp);
      canvas.removeEventListener("wheel", onWheel);
      canvas.removeEventListener("contextmenu", onContext);
      keys.removeEventListener("keydown", onKeyDown);
      keys.removeEventListener("keyup", onKeyUp);
      keys.removeEventListener("beforeinput", onBeforeInput);
      keys.removeEventListener("input", onInput);
      keys.removeEventListener("compositionstart", onCompStart);
      keys.removeEventListener("compositionend", onCompEnd);
      keys.removeEventListener("paste", onPaste);
      keys.removeEventListener("focus", onFocus);
      keys.removeEventListener("blur", onBlur);
    },
  };
}
