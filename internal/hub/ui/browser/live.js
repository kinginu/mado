// The live view's socket (DESIGN §36.10, the protocol in §36.25). One module owns the
// wire: binary messages are media frames (decodeMedia mirrors proto.DecodeMedia), text
// messages are JSON, and every message name in either direction is spelled only here.
//
// Internal interface (what the panel uses):
//   const live = connectLive(bsid, handlers)
//   handlers: frame(header, jpegBlob), state(session), event(ev), log(entry),
//     handoff(h), tabs(list), machine(online), refused(reason), status(conn)   (each optional)
//   live.input(events)  live.view(maxW, maxH)  live.tab(op, id)  live.dialog(id, accept, text)
//   live.upload(fileId)  live.backlog()  live.close()  live.reconnect()
//   conn: {phase, attempt, retryAt, lastFrameAt, lastMsgAt, frames, bytes, drops}

/**
 * Splits a binary message: kind (1 byte), header length (2 bytes, big endian), the
 * JSON header, then the payload (a JPEG for kind 1).
 * @param {ArrayBuffer} buf
 * @returns {{kind: number, header: any, payload: Uint8Array}|null}
 */
export function decodeMedia(buf) {
  if (buf.byteLength < 3) return null;
  const v = new DataView(buf);
  const kind = v.getUint8(0);
  const n = v.getUint16(1);
  if (buf.byteLength < 3 + n) return null;
  let header;
  try {
    header = JSON.parse(new TextDecoder().decode(new Uint8Array(buf, 3, n)));
  } catch (e) {
    return null;
  }
  if (!header || typeof header !== "object") return null;
  return { kind, header, payload: new Uint8Array(buf, 3 + n) };
}

export const MEDIA_FRAME = 1;

/** Connection phases shown on the view. */
export const Phase = {
  connecting: "connecting", // the socket is opening
  live: "live", // open, frames arriving
  still: "still", // open, no new frame for a while (the page did not change)
  stalled: "stalled", // open, but the input we sent got no frame or message back
  reconnecting: "reconnecting", // closed unexpectedly; retrying with back-off
  ended: "ended", // the browser session ended or the socket was closed on purpose
};

const STILL_MS = 2500;
const STALL_MS = 4000;
const BACKOFF = [500, 1000, 2000, 4000, 8000, 15000, 30000];
/** Above this many unsent bytes, pointer moves are coalesced and held (back-pressure). */
export const SLOW_BUFFERED = 32 << 10;
/** The hub's input limits; its hello message may lower them. */
export const limits = { maxEvents: 64, maxText: 4096 };

// The message names (one place), as the hub's browser_live.go speaks them.
const IN = { state: "state", hello: "hello", event: "event", log: "log", handoff: "handoff", tabs: "tabs", machine: "machine", refused: "input_refused" };
const OUT = {
  input: (/** @type {any[]} */ events) => ({ t: "input", events }),
  view: (/** @type {number} */ w, /** @type {number} */ h) => ({ t: "view", max_width: w, max_height: h }),
  // The canvas in device pixels (dpr 1): the hub sizes the cast from it.
  hello: (/** @type {[number, number]|null} */ v) => (v ? { t: "hello", w: v[0], h: v[1], dpr: 1 } : { t: "hello" }),
  tab: (/** @type {string} */ op, /** @type {string} */ id) => ({ t: "tab", op, id }),
  dialog: (/** @type {string} */ id, /** @type {boolean} */ accept, /** @type {string} */ text) => ({ t: "dialog", id, accept, text }),
  upload: (/** @type {string} */ fileId) => ({ t: "upload", file_id: fileId }),
};

/** The live socket's URL on the page's own origin (connect-src 'self' covers it). */
export function liveURL(/** @type {string} */ bsid) {
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  return proto + "//" + location.host + "/api/browser/sessions/" + encodeURIComponent(bsid) + "/live";
}

/**
 * Opens the live socket of a browser session and keeps it open: reconnects with
 * back-off, sends hello (the last frame's seq) and the view size again after each
 * reconnect.
 * @param {string} bsid
 * @param {Record<string, Function>} on
 */
export function connectLive(bsid, on) {
  /** @type {WebSocket|null} */
  let ws = null;
  let closed = false;
  let attempt = 0;
  let retry = 0;
  let tick = 0;
  let lastSeq = 0;
  /** @type {[number, number]|null} */
  let view = null;
  let inputAt = 0;
  const conn = { phase: Phase.connecting, attempt: 0, retryAt: 0, lastFrameAt: 0, lastMsgAt: 0, frames: 0, bytes: 0, drops: 0, openedAt: 0 };
  const setPhase = (/** @type {string} */ p) => {
    if (conn.phase === p) return;
    conn.phase = p;
    if (on.status) on.status({ ...conn });
  };
  const send = (/** @type {any} */ m) => {
    if (!ws || ws.readyState !== WebSocket.OPEN) return false;
    ws.send(JSON.stringify(m));
    return true;
  };
  const open = () => {
    clearTimeout(retry);
    setPhase(attempt ? Phase.reconnecting : Phase.connecting);
    const s = new WebSocket(liveURL(bsid));
    ws = s;
    s.binaryType = "arraybuffer";
    s.onopen = () => {
      attempt = 0;
      conn.attempt = 0;
      conn.openedAt = Date.now();
      conn.lastMsgAt = Date.now();
      setPhase(Phase.still);
      send(OUT.hello(view));
      if (view) send(OUT.view(view[0], view[1]));
    };
    s.onmessage = (e) => {
      conn.lastMsgAt = Date.now();
      if (typeof e.data === "string") {
        let m;
        try { m = JSON.parse(e.data); } catch (err) { return; }
        route(m);
        return;
      }
      const m = decodeMedia(e.data);
      if (!m || m.kind !== MEDIA_FRAME) return;
      if (!m.payload.byteLength) { inputAt = 0; return; } // a keep-alive: the cast is alive, the page still
      if (m.header.seq && lastSeq && m.header.seq > lastSeq + 1) conn.drops += m.header.seq - lastSeq - 1;
      if (m.header.seq) lastSeq = m.header.seq;
      conn.frames++;
      conn.bytes += e.data.byteLength;
      conn.lastFrameAt = Date.now();
      inputAt = 0;
      setPhase(Phase.live);
      if (on.frame) on.frame(m.header, new Blob([m.payload], { type: "image/jpeg" }));
    };
    s.onclose = () => {
      if (ws !== s) return;
      ws = null;
      if (closed) { setPhase(Phase.ended); return; }
      const d = BACKOFF[Math.min(attempt, BACKOFF.length - 1)];
      attempt++;
      conn.attempt = attempt;
      conn.retryAt = Date.now() + d;
      setPhase(Phase.reconnecting);
      if (on.status) on.status({ ...conn });
      retry = setTimeout(open, d + Math.random() * d * 0.2);
    };
  };
  /** @param {any} m */
  const route = (m) => {
    switch (m && m.t) {
      case IN.state: if (on.state && m.session) on.state(m.session); break;
      case IN.hello:
        if (m.max_events > 0) limits.maxEvents = Math.min(64, m.max_events);
        if (m.max_text > 0) limits.maxText = Math.min(4096, m.max_text);
        break;
      case IN.refused: if (on.refused) on.refused(String(m.reason || "")); break;
      case IN.event: if (on.event && m.event) on.event(m.event); break;
      case IN.log: if (on.log && m.entry) on.log(m.entry); break;
      case IN.handoff: if (on.handoff) on.handoff(m.handoff || null); break;
      case IN.tabs: if (on.tabs && Array.isArray(m.tabs)) on.tabs(m.tabs); break;
      case IN.machine: if (on.machine) on.machine(!!m.online); break;
    }
  };
  // still / stalled: frames come only when the page changes, so silence alone is "still";
  // input with nothing coming back is "stalled".
  tick = setInterval(() => {
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    const now = Date.now();
    if (inputAt && now - inputAt > STALL_MS && conn.lastMsgAt < inputAt) setPhase(Phase.stalled);
    else if (ws.bufferedAmount > SLOW_BUFFERED * 4) setPhase(Phase.stalled);
    else if (conn.phase === Phase.live && now - conn.lastFrameAt > STILL_MS) setPhase(Phase.still);
    else if (conn.phase === Phase.stalled && conn.lastMsgAt >= inputAt) setPhase(conn.lastFrameAt && now - conn.lastFrameAt < STILL_MS ? Phase.live : Phase.still);
  }, 500);
  open();
  return {
    conn,
    /** @param {any[]} events */
    input: (events) => {
      if (!events.length) return true;
      if (!inputAt) inputAt = Date.now();
      return send(OUT.input(events));
    },
    /** Unsent bytes on the socket: the input module holds moves above SLOW_BUFFERED. */
    backlog: () => (ws ? ws.bufferedAmount : 0),
    view: (/** @type {number} */ w, /** @type {number} */ h) => {
      if (view && view[0] === w && view[1] === h) return;
      view = [w, h];
      send(OUT.view(w, h));
    },
    tab: (/** @type {string} */ op, /** @type {string} */ id) => send(OUT.tab(op, id)),
    dialog: (/** @type {string} */ id, /** @type {boolean} */ accept, /** @type {string} */ text) => send(OUT.dialog(id, accept, text)),
    upload: (/** @type {string} */ fileId) => send(OUT.upload(fileId)),
    reconnect: () => { if (closed) return; attempt = 0; if (ws) ws.close(); else open(); },
    close: () => {
      closed = true;
      clearTimeout(retry);
      clearInterval(tick);
      if (ws) ws.close();
      ws = null;
      setPhase(Phase.ended);
    },
  };
}
