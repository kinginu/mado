// Checks of the browser panel's pure parts and of the approval guard. Run in a browser
// by importing this module from the hub's /ui/<version>/browser/ path and calling
// run() → Promise<[{name, ok, detail}]>.
import { h, render } from "../lib.js";
import { decodeMedia } from "./live.js";
import { fit, toPage, fromPage, zoomAt, clampView, wheelDelta } from "./geom.js";
import { coalesce, textEvents, keyPress, attachInput, keyForwardedWithin } from "./input.js";
import { BrowserApproval, guardBlocks } from "./approval.js";
import { validPattern } from "./api.js";
import { verdict, mergeLog } from "./log.js";
import { tabLabel } from "./panel.js";

/** A media message as proto.EncodeMedia builds it. */
export function encodeMedia(/** @type {number} */ kind, /** @type {any} */ header, /** @type {Uint8Array} */ payload) {
  const hb = new TextEncoder().encode(JSON.stringify(header));
  const out = new Uint8Array(3 + hb.length + payload.length);
  out[0] = kind;
  out[1] = hb.length >> 8;
  out[2] = hb.length & 255;
  out.set(hb, 3);
  out.set(payload, 3 + hb.length);
  return out.buffer;
}

const near = (/** @type {number} */ a, /** @type {number} */ b, eps = 0.02) => Math.abs(a - b) <= eps;

export async function run() {
  const out = [];
  const ok = (/** @type {string} */ name, /** @type {any} */ cond, detail = "") => out.push({ name, ok: !!cond, detail: String(detail) });

  // media messages
  const m = decodeMedia(encodeMedia(1, { b: "x", seq: 7, w: 640, h: 400, dw: 1280, dh: 800 }, new Uint8Array([0xff, 0xd8, 1, 2])));
  ok("decode: kind, header, payload", m && m.kind === 1 && m.header.seq === 7 && m.payload.length === 4 && m.payload[0] === 0xff);
  ok("decode: short message is null", decodeMedia(new Uint8Array([1, 0]).buffer) === null);
  ok("decode: header length past the end is null", decodeMedia(new Uint8Array([1, 0, 99, 123]).buffer) === null);
  ok("decode: bad JSON is null", decodeMedia(encodeMedia(1, "x", new Uint8Array(0)).slice(0, 4)) === null);

  // letterbox and mapping: a 1280×800 viewport in a wide and a tall canvas, a scaled JPEG
  const cases = [
    { cw: 800, ch: 300, hd: { w: 1280, h: 800, dw: 1280, dh: 800 } },
    { cw: 360, ch: 600, hd: { w: 1280, h: 800, dw: 1280, dh: 800 } },
    { cw: 500, ch: 312.5, hd: { w: 640, h: 400, dw: 1280, dh: 800 } },
    { cw: 700, ch: 500, hd: { w: 960, h: 600, dw: 1280, dh: 800, ot: 0 } },
  ];
  for (const c of cases) {
    const v = fit(c.cw, c.ch, c.hd.w, c.hd.h);
    const tag = `${c.cw}×${c.ch} ${c.hd.w}→${c.hd.dw}`;
    const centre = toPage(v, c.cw / 2, c.ch / 2, c.hd);
    ok("map centre " + tag, centre && near(centre.x, 640, 0.1) && near(centre.y, 400, 0.1), JSON.stringify(centre));
    const p = fromPage(v, 1040, 150, c.hd);
    const back = toPage(v, p.px, p.py, c.hd);
    ok("map round trip " + tag, back && near(back.x, 1040) && near(back.y, 150), JSON.stringify(back));
    ok("letterbox outside is null " + tag, toPage(v, v.ox - 2, v.oy - 2, c.hd) === null);
  }
  // offsetTop, page scale and scroll offsets do not enter the mapping (DESIGN §36.25)
  {
    const a = { w: 640, h: 328, dw: 1279, dh: 656 };
    const b = { ...a, ot: 56, ps: 1.5, sx: 300, sy: 1200 };
    const v = fit(640, 328, 640, 328);
    const pa = toPage(v, 320, 100, a), pb = toPage(v, 320, 100, b);
    ok("ot, ps, sx, sy ignored", pa && pb && pa.x === pb.x && pa.y === pb.y && near(pa.x, 639.5, 0.01) && near(pa.y, 199.84, 0.01), JSON.stringify([pa, pb]));
  }
  // zoom keeps the point under the finger, pans stay inside
  const hd = { w: 1280, h: 800, dw: 1280, dh: 800 };
  let v = fit(400, 250, 1280, 800);
  const before = toPage(v, 100, 60, hd);
  v = zoomAt(v, 3, 100, 60, 400, 250, 1280, 800);
  const after = toPage(v, 100, 60, hd);
  ok("zoom keeps the focus point", before && after && near(before.x, after.x, 0.5) && near(before.y, after.y, 0.5), JSON.stringify([before, after]));
  ok("zoom level", near(v.z, 3));
  const far = clampView({ ...v, ox: 5000, oy: 5000 }, 400, 250, 1280, 800);
  ok("clamp: no gap at the left or top", far.ox === 0 && far.oy === 0);
  ok("zoom out never below fit", near(zoomAt(v, 0.01, 0, 0, 400, 250, 1280, 800).z, 1));
  const tl = toPage(v, 0, 0, hd);
  ok("zoomed corner maps inside the page", tl && tl.x > 0 && tl.y > 0 && tl.x < 1280, JSON.stringify(tl));

  // wheel
  const wl = wheelDelta(0, 3, 1, 800);
  ok("wheel lines ×40", wl.dy === 120 && wl.dx === 0);
  ok("wheel pages", wheelDelta(0, 1, 2, 800).dy === 800);
  ok("wheel capped", wheelDelta(0, 1e6, 0, 800).dy === 2000);

  // batching
  const q = coalesce([
    { k: "pointer", type: "move", x: 1, buttons: 0 }, { k: "pointer", type: "move", x: 2, buttons: 0 },
    { k: "pointer", type: "down", x: 2 }, { k: "pointer", type: "move", x: 3, buttons: 1 }, { k: "pointer", type: "move", x: 4, buttons: 1 },
    { k: "wheel", dx: 0, dy: 10 }, { k: "wheel", dx: 1, dy: 5 }, { k: "key", type: "down", key: "a" },
  ]);
  ok("coalesce keeps order and the last move of each run", q.length === 5 && q[0].x === 2 && q[1].type === "down" && q[2].x === 4 && q[3].dy === 15 && q[4].k === "key",
    JSON.stringify(q));

  // text
  const long = "あ".repeat(1500) + "😀";
  const te = textEvents(long);
  const bytes = (/** @type {string} */ t) => new TextEncoder().encode(t).length;
  ok("text chunks of at most 4096 bytes", te.length === 2 && bytes(te[0].text) <= 4096 && bytes(te[0].text) > 4090 &&
    te.map((e) => e.text).join("") === long && te[1].text.endsWith("😀"));
  ok("text keeps Japanese", textEvents("東京駅")[0].text === "東京駅");
  const kp = keyPress("Enter");
  ok("key press is down then up", kp.length === 2 && kp[0].type === "down" && kp[1].type === "up" && kp[0].key === "Enter");

  // domain patterns
  ok("pattern ok", ["example.com", "*.example.co.jp", "shop.example", "日本.jp", "10.0.0.1"].every(validPattern));
  ok("pattern refused", ["", "http://example.com", "example", "a b.com", "*.", "-x.com", "example.com/path"].every((p) => !validPattern(p)));

  // log
  ok("tab label", tabLabel({ host: "a.example", title: " Shop " }) === "Shop" && tabLabel({ host: "a.example", title: "" }) === "a.example" &&
    tabLabel({}) === "new tab");
  ok("verdicts", verdict({ outcome: "ok" }) === "ok" && verdict({ outcome: "pending" }) === "ask" && verdict({ outcome: "refused" }) === "bad");
  ok("merge log unique, newest first", JSON.stringify(mergeLog([{ id: 1, at: 1 }], [{ id: 2, at: 2 }, { id: 1, at: 1, outcome: "ok" }]).map((a) => a.id)) === "[2,1]");

  // the approval guard: a key that went to the page never decides the card
  const box = document.createElement("div");
  document.body.append(box);
  const canvas = document.createElement("canvas");
  const keys = document.createElement("textarea");
  keys.className = "bv-keys";
  box.append(canvas, keys);
  const sent = [];
  const inp = attachInput({
    canvas, keys, view: () => fit(100, 100, 100, 100), header: () => ({ w: 100, h: 100 }), setView: () => {},
    enabled: () => true, touchMode: () => "scroll", send: (evs) => { sent.push(...evs); return true; }, backlog: () => 0,
    onCapture: () => {}, onComposing: () => {}, onLocal: () => {},
  });
  const posts = [];
  const realFetch = window.fetch;
  window.fetch = /** @type {any} */ ((/** @type {any} */ url, /** @type {any} */ opt) => {
    if (!String(url).startsWith("/api/approvals/")) return realFetch(url, opt);
    posts.push([String(url), opt && opt.body]);
    return Promise.resolve(new Response(JSON.stringify({ id: "t1", state: "done" }), { status: 200, headers: { "Content-Type": "application/json" } }));
  });
  const a = { id: "t1", session_id: "s", tool: "browser_act", title: "Pay ¥1 on x.example", risk: "payment", scopes: ["once"], state: "pending",
    detail: { fields: [{ key: "Page", value: "<img src=x onerror=alert(1)>" }], image: "f1" }, expires_at: Date.now() + 60000 };
  const host = document.createElement("div");
  box.append(host);
  try {
    render(h(BrowserApproval, { a, onDecided: () => {}, captured: () => document.activeElement === keys }), host);
    await new Promise((r) => setTimeout(r, 0));
    const approve = /** @type {HTMLButtonElement} */ ([...host.querySelectorAll("button")].find((b) => b.textContent.trim() === "Pay")); // a payment's approve button
    ok("card shows the crop", host.querySelector(".ta-image img") && host.querySelector(".ta-image img").getAttribute("src") === "/files/f1");
    ok("page text stays text", !host.querySelector(".ta-fields img") && host.querySelector(".ta-fields dd").textContent.includes("<img"));
    ok("Approve is not focused on render", document.activeElement !== approve);
    // Enter typed while the page holds the keyboard: forwarded, never a click
    keys.focus();
    keys.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", code: "Enter", bubbles: true, cancelable: true }));
    await new Promise((r) => requestAnimationFrame(() => setTimeout(r, 0)));
    ok("Enter in capture goes to the page", sent.some((e) => e.k === "key" && e.key === "Enter"), JSON.stringify(sent));
    ok("a key went to the page just now", keyForwardedWithin(1500));
    // the same Enter arriving as a keyboard click on Approve (focus moved by script)
    approve.focus();
    approve.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    approve.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 0 }));
    await new Promise((r) => setTimeout(r, 30));
    ok("keyboard click right after a forwarded key is dropped", posts.length === 0, JSON.stringify(posts));
    ok("guard: keyboard click while captured", guardBlocks({ detail: 0, target: approve }, true));
    ok("guard: a pointer click passes", !guardBlocks({ detail: 1, target: approve }, true));
    approve.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
    await new Promise((r) => setTimeout(r, 30));
    ok("a pointer click approves", posts.length === 1 && String(posts[0][1]).includes('"approve"'), JSON.stringify(posts));
  } finally {
    window.fetch = realFetch;
    inp.detach();
    render(null, host);
    box.remove();
  }
  return out;
}
