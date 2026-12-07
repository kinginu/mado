// The colour theme (DESIGN §40): a classic script in <head>, so data-theme is on <html>
// before the first paint. The setting is localStorage "mado.theme": light, dark or system.
(function () {
  var mq = window.matchMedia ? matchMedia("(prefers-color-scheme: dark)") : null;
  var BG = { light: "#ffffff", dark: "#1e1e1e" }; // app.css --bg
  function apply() {
    var p = "";
    try { p = localStorage.getItem("mado.theme") || ""; } catch (e) { /* private mode */ }
    var t = p === "dark" || p === "light" ? p : mq && mq.matches ? "dark" : "light";
    var root = document.documentElement;
    if (root.getAttribute("data-theme") === t) return;
    root.setAttribute("data-theme", t);
    var m = document.querySelectorAll('meta[name="theme-color"]');
    for (var i = 0; i < m.length; i++) m[i].setAttribute("content", BG[t]);
    window.dispatchEvent(new Event("mado-theme"));
  }
  apply(); // the pages load this after their theme-color meta
  if (mq && mq.addEventListener) mq.addEventListener("change", apply);
  window.addEventListener("storage", function (e) { if (e.key === "mado.theme") apply(); });
  window.madoApplyTheme = apply;
})();
