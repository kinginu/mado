(() => {
  "use strict";
  const $ = (id) => document.getElementById(id);
  const say = (m) => { const e = $("msg"); e.textContent = m; e.hidden = false; };
  const M = {
    crypto: "This page opens only over HTTPS in a current browser. / このページは HTTPS で、新しいブラウザでのみ開けます。",
    old: "This browser is too old to open this page. / このブラウザではこのページを開けません。",
    nokey: "This link is missing its key (the part after #). Ask the sender for the whole link. / リンクに鍵(# 以降)がありません。送り主にリンク全体を確かめてください。",
    badkey: "The key in this link does not open this page. / このリンクの鍵ではページを開けません。",
    badpw: "Wrong password. / パスワードが違います。",
    broken: "The page could not be opened: its file is damaged. / ファイルが壊れているため開けません。",
  };
  const p = $("payload");
  if (!window.isSecureContext || !window.crypto || !crypto.subtle) { say(M.crypto); return; }
  if (typeof DecompressionStream !== "function") { say(M.old); return; }
  const b64 = (s) => {
    s = s.replace(/-/g, "+").replace(/_/g, "/").replace(/\s+/g, "");
    while (s.length % 4) s += "=";
    const bin = atob(s), out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  };
  let raw;
  try { raw = b64(p.textContent); } catch (e) { say(M.broken); return; }
  const open = async (key, bad) => {
    let pt;
    try {
      pt = await crypto.subtle.decrypt({ name: "AES-GCM", iv: raw.subarray(0, 12) }, key, raw.subarray(12));
    } catch (e) { say(bad); return false; }
    try {
      const s = new Blob([pt]).stream().pipeThrough(new DecompressionStream("gzip"));
      const d = JSON.parse(await new Response(s).text());
      document.title = d.t;
      if (d.l) document.documentElement.lang = d.l;
      const st = document.createElement("style");
      st.textContent = d.c;
      document.head.append(st);
      document.body.innerHTML = d.b;
    } catch (e) { say(M.broken); }
    return true;
  };
  if (p.dataset.mode === "key") {
    const m = /(?:^#|&)k=([A-Za-z0-9_-]+)/.exec(location.hash);
    if (!m) { say(M.nokey); return; }
    let k;
    try { k = b64(m[1]); } catch (e) { say(M.badkey); return; }
    if (k.length !== 32) { say(M.badkey); return; }
    crypto.subtle.importKey("raw", k, "AES-GCM", false, ["decrypt"]).then((key) => open(key, M.badkey), () => say(M.badkey));
    return;
  }
  const f = $("pw"), btn = f.querySelector("button");
  f.hidden = false;
  f.elements.password.focus();
  f.addEventListener("submit", async (ev) => {
    ev.preventDefault();
    btn.disabled = true;
    $("msg").hidden = true;
    try {
      const pw = new TextEncoder().encode(f.elements.password.value);
      const base = await crypto.subtle.importKey("raw", pw, "PBKDF2", false, ["deriveKey"]);
      const key = await crypto.subtle.deriveKey(
        { name: "PBKDF2", hash: "SHA-256", salt: b64(p.dataset.salt), iterations: Number(p.dataset.iter) },
        base, { name: "AES-GCM", length: 256 }, false, ["decrypt"]);
      if (await open(key, M.badpw)) return;
    } catch (e) { say(M.badpw); }
    btn.disabled = false;
  });
})();
