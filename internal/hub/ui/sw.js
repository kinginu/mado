// mado's service worker (DESIGN §29.9): it makes the app installable and keeps the
// static shell for a start without network. It never touches /api, SSE or files:
// those go to the network as if there were no worker, so no user data is cached here
// (authenticated JSON in a shared cache is hard to scope per user and to clear reliably;
// the knowledge views keep their offline copies in IndexedDB per user, DESIGN §33.22).
// The one exception is the widget host, a constant document without credentials.
// It also shows Web Push notifications and opens their page on a tap (DESIGN §31.9).
const VERSION = "{{VERSION}}";
const CACHE = "mado-shell-" + VERSION;
const FILES = {{FILES}};
const WIDGET_HOST = "/kb/widget-host";
// draw.io's viewer script: the one file of draw.io that reading a page needs. It is named
// by its own version (?v=), so it outlives UI updates in a cache of its own; the editor
// is never stored.
const DIAGRAM_HOST = "/kb/diagram-host";
const DRAWIO_VIEWER = "/drawio/js/viewer-static.min.js";
const DRAWIO_CACHE = "mado-drawio";
// A hub behind a VPN that is off may never answer: fall back to the stored copy after this.
const NAV_TIMEOUT_MS = 4000;

/** The network, or the stored copy once the network failed or took longer than NAV_TIMEOUT_MS. */
function networkOr(/** @type {Request} */ req, /** @type {() => Promise<Response|undefined>} */ stored, /** @type {(r: Response) => void} */ keep) {
  const net = fetch(req).then((resp) => { keep(resp); return resp; });
  return new Promise((ok) => {
    let settled = false;
    const fallback = () => stored().then((hit) => { if (hit && !settled) { settled = true; ok(hit); } return hit; });
    const t = setTimeout(fallback, NAV_TIMEOUT_MS);
    net.then((resp) => { clearTimeout(t); if (!settled) { settled = true; ok(resp); } },
      () => { clearTimeout(t); fallback().then((hit) => { if (!hit && !settled) { settled = true; ok(Response.error()); } }); });
  });
}

self.addEventListener("install", (e) => {
  e.waitUntil(caches.open(CACHE)
    .then((c) => c.addAll(FILES.map((f) => "/ui/" + VERSION + "/" + f)).then(() => c.add(WIDGET_HOST).catch(() => {})).then(() => c.add(DIAGRAM_HOST).catch(() => {})))
    .then(() => self.skipWaiting()));
});

self.addEventListener("activate", (e) => {
  e.waitUntil(caches.keys()
    .then((keys) => Promise.all(keys.filter((k) => k.startsWith("mado-shell-") && k !== CACHE).map((k) => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener("fetch", (e) => {
  const req = e.request;
  if (req.method !== "GET") return;
  const url = new URL(req.url);
  if (url.origin !== self.location.origin) return;
  // Versioned files never change: cache first.
  if (url.pathname.startsWith("/ui/" + VERSION + "/")) {
    e.respondWith(caches.match(req).then((hit) => hit || fetch(req)));
    return;
  }
  // The widget host frame: constant, unauthenticated, kept with its own headers (CSP sandbox).
  if (url.pathname === WIDGET_HOST) {
    e.respondWith(networkOr(req, () => caches.match(WIDGET_HOST), (resp) => {
      if (resp.ok) { const copy = resp.clone(); caches.open(CACHE).then((c) => c.put(WIDGET_HOST, copy)); }
    }));
    return;
  }
  if (url.pathname === DIAGRAM_HOST) {
    e.respondWith(networkOr(req, () => caches.match(DIAGRAM_HOST), (resp) => {
      if (resp.ok) { const copy = resp.clone(); caches.open(CACHE).then((c) => c.put(DIAGRAM_HOST, copy)); }
    }));
    return;
  }
  if (url.pathname === DRAWIO_VIEWER && url.searchParams.get("v")) {
    e.respondWith(caches.open(DRAWIO_CACHE).then((c) => c.match(req).then((hit) => hit || fetch(req).then((resp) => {
      if (resp.ok) {
        const copy = resp.clone();
        c.keys().then((ks) => Promise.all(ks.map((k) => c.delete(k)))).then(() => c.put(req, copy));
      }
      return resp;
    }))));
    return;
  }
  // Pages: the network; the stored shell when the network fails or hangs. The shell holds
  // no user data (the SPA asks /api for everything); the hub marks it, so the login page is never stored.
  if (req.mode === "navigate") {
    e.respondWith(networkOr(req, () => caches.match("/"), (resp) => {
      if (resp.ok && resp.headers.get("X-Mado-Shell") === VERSION) {
        const copy = resp.clone();
        caches.open(CACHE).then((c) => c.put("/", copy));
      }
    }));
  }
});

// Only same-origin paths are opened; anything else falls back to the start page.
function safePath(/** @type {any} */ u) {
  return typeof u === "string" && u.startsWith("/") && !u.startsWith("//") ? u : "/";
}

self.addEventListener("push", (e) => {
  let d = {};
  try { d = e.data ? e.data.json() : {}; } catch (err) { d = {}; }
  const title = typeof d.title === "string" && d.title ? d.title : "mado";
  e.waitUntil(self.registration.showNotification(title, {
    body: typeof d.body === "string" ? d.body : "",
    tag: typeof d.tag === "string" ? d.tag : undefined,
    icon: "/ui/" + VERSION + "/icons/icon-192.png",
    badge: "/ui/" + VERSION + "/icons/icon-192.png",
    data: { url: safePath(d.url) },
  }));
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  const path = safePath(e.notification.data && e.notification.data.url);
  e.waitUntil(self.clients.matchAll({ type: "window", includeUncontrolled: true }).then((cs) => {
    for (const c of cs) {
      if (new URL(c.url).origin === self.location.origin) {
        c.postMessage({ type: "open", url: path });
        return c.focus();
      }
    }
    return self.clients.openWindow(path);
  }));
});
