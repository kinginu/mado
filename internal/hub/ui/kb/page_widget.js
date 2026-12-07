// Widgets (<template data-widget>, DESIGN §33.3): run only in a sandboxed iframe without
// network access, theme colours passed in as CSS variables, height reported by message.
// A srcdoc frame would inherit the app's CSP (script-src 'self'), so the frame loads the
// hub's widget host document (DESIGN §33.18), which takes the widget by postMessage.
import { html, useRef, useEffect } from "../lib.js";
import { t } from "../i18n.js";

/** The widget document's own policy: no network, no nested documents, inline code only. */
export const WIDGET_CSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; " +
  "font-src 'none'; connect-src 'none'; media-src 'none'; frame-src 'none'; child-src 'none'; worker-src 'none'; " +
  "manifest-src 'none'; form-action 'none'; base-uri 'none'";
export const HOST_PATH = "/kb/widget-host";
// The UI version names the host document, so the browser may keep it for offline reading.
const UI_VER = (/\/ui\/([^/]+)\//.exec(import.meta.url) || [])[1] || "";
const HOST_SRC = UI_VER ? HOST_PATH + "?v=" + UI_VER : HOST_PATH;

// Runs inside the widget: reports its height and applies theme updates.
const BOOT = "(function(){var last=0;function h(){var v=Math.ceil(document.documentElement.getBoundingClientRect().height);" +
  "if(v!==last){last=v;parent.postMessage({type:'mado-widget-height',h:v},'*');}}" +
  "addEventListener('load',h);if(window.ResizeObserver)new ResizeObserver(h).observe(document.documentElement);" +
  "addEventListener('message',function(e){var d=e.data||{};if(e.source===parent&&d.type==='mado-theme'){" +
  "var s=document.getElementById('mado-vars');if(s)s.textContent=d.css;}});})();";

const VARS = ["bg", "ink", "soft", "line", "accent", "accent-ink", "tint", "warn"];

/** The theme as CSS for the widget, read from probe elements under `root` (hue included). */
export function themeCSS(/** @type {Element|null} */ root) {
  const host = root || document.body;
  const box = document.createElement("div");
  box.className = "pg-themeprobe";
  host.appendChild(box);
  let css = ":root{";
  for (const v of VARS) {
    const s = document.createElement("span");
    s.className = "pg-tv-" + v;
    box.appendChild(s);
    css += `--${v}:${getComputedStyle(s).color};`;
  }
  const dark = document.documentElement.getAttribute("data-theme") === "dark";
  css += `--font:${getComputedStyle(host).fontFamily.replace(/[<>;{}]/g, "")};color-scheme:${dark ? "dark" : "light"}}`;
  box.remove();
  return css;
}

/** The complete widget document. */
export function widgetDoc(/** @type {string} */ body, /** @type {string} */ css) {
  return '<!DOCTYPE html><html lang="ja"><head><meta charset="utf-8">' +
    `<meta http-equiv="Content-Security-Policy" content="${WIDGET_CSP}">` +
    `<style id="mado-vars">${css.replace(/</g, "\\3c ")}</style><script>${BOOT}<\/script></head><body>${body}</body></html>`;
}

/** Live widget frames, for height messages and theme updates. */
const frames = new Set();
window.addEventListener("message", (e) => {
  const d = e.data || {};
  if (d.type !== "mado-widget-height") return;
  for (const f of frames) {
    if (f.contentWindow === e.source && d.h > 40) f.height = String(Math.min(2400, Math.ceil(d.h)));
  }
});
window.addEventListener("mado-theme", () => { // theme_boot.js: the setting or the system changed
  for (const f of frames) {
    const css = themeCSS(f.closest(".kb-pg"));
    if (f.contentWindow) f.contentWindow.postMessage({ type: "mado-theme", css }, "*");
  }
});

/** One widget figure's medium. `tpl` is the parsed template element. */
export function Widget({ tpl, caption, descID }) {
  const ref = useRef(/** @type {HTMLDivElement|null} */ (null));
  const body = tpl ? tpl.innerHTML : "";
  const height = Math.max(80, Math.min(2400, parseInt(tpl && tpl.getAttribute("data-height") || "300", 10) || 300));
  useEffect(() => {
    const box = ref.current;
    if (!box) return;
    const f = document.createElement("iframe");
    f.setAttribute("sandbox", "allow-scripts");
    f.setAttribute("referrerpolicy", "no-referrer");
    f.setAttribute("title", caption || t("kb.fig.widget"));
    if (descID) f.setAttribute("aria-describedby", descID);
    f.height = String(height);
    const doc = widgetDoc(body, themeCSS(box.closest(".kb-pg")));
    f.addEventListener("load", () => { if (f.contentWindow) f.contentWindow.postMessage({ type: "mado-widget-load", html: doc }, "*"); }, { once: true });
    f.src = HOST_SRC;
    frames.add(f);
    box.appendChild(f);
    return () => { frames.delete(f); f.remove(); };
  }, [body]);
  return html`<div class="pg-widget-box" ref=${ref}></div>`;
}
