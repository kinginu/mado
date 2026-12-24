// Runs in mado's isolated world of one frame (DESIGN §36.24): reports inputs and buttons,
// never a value, and keeps the elements in this world's global, hidden from the page.
(() => {
  const MAX_FIELDS = 300, MAX_BUTTONS = 200, MAX_DEPTH = 6;
  const st = (globalThis.__madoFill = { els: [] });
  const out = { title: document.title || "", url: location.href, fields: [], buttons: [] };
  const forms = [], groups = [];
  let order = 0;
  const clip = (s, n) => (s || "").replace(/\s+/g, " ").trim().toLowerCase().slice(0, n);
  const parentOf = (a) => a.parentElement || (a.parentNode instanceof ShadowRoot ? a.parentNode.host : null);
  const indexIn = (list, x) => {
    if (!x) return -1;
    let i = list.indexOf(x);
    if (i < 0) { list.push(x); i = list.length - 1; }
    return i;
  };
  const formOf = (el) => indexIn(forms, el.form || (el.closest && el.closest("form")));
  const groupOf = (el) => {
    let a = parentOf(el);
    for (let d = 0; a && d < 3; d++, a = parentOf(a)) {
      if (a.querySelectorAll("input").length >= 4) return indexIn(groups, a);
    }
    return -1;
  };
  const why = (el) => {
    if (el.disabled) return "disabled";
    if (el.readOnly) return "readonly";
    if (el.type === "hidden") return "hidden";
    for (let a = el; a; a = parentOf(a)) {
      if (a.getAttribute("aria-hidden") === "true") return "aria_hidden";
      if (a.hidden) return "hidden_attr";
      const cs = getComputedStyle(a);
      if (cs.display === "none") return "display";
      if (a === el && (cs.visibility === "hidden" || cs.visibility === "collapse")) return "visibility";
      if (parseFloat(cs.opacity) < 0.1) return "opacity";
    }
    const r = el.getBoundingClientRect();
    if (r.width < 4 || r.height < 4) return "size";
    const de = document.documentElement;
    const W = Math.max(de.scrollWidth, innerWidth), H = Math.max(de.scrollHeight, innerHeight);
    if (r.right + scrollX <= 0 || r.bottom + scrollY <= 0 || r.left + scrollX >= W || r.top + scrollY >= H) return "offscreen";
    const cs = getComputedStyle(el);
    if (/inset\(\s*50%|circle\(\s*0/.test(cs.clipPath || "") || /rect\(\s*0(px)?[ ,]+0(px)?[ ,]+0(px)?[ ,]+0(px)?\s*\)/.test(cs.clip || "")) return "clip";
    return "";
  };
  const labelText = (el) => {
    let t = "";
    if (el.labels) for (const l of el.labels) t += " " + l.textContent;
    const ids = el.getAttribute("aria-labelledby");
    if (ids) {
      const root = el.getRootNode();
      for (const id of ids.split(/\s+/)) {
        const n = root.getElementById ? root.getElementById(id) : document.getElementById(id);
        if (n) t += " " + n.textContent;
      }
    }
    return t;
  };
  const near = (el) => {
    const cell = el.closest && el.closest("td,dd,li,p,div");
    const prev = cell && cell.previousElementSibling;
    return prev ? clip(prev.textContent, 60) : "";
  };
  const button = (el, depth) => {
    if (out.buttons.length >= MAX_BUTTONS) return;
    const text = clip(el.innerText || el.value || el.getAttribute("aria-label") || el.title, 80);
    const t = (el.getAttribute("type") || "").toLowerCase();
    const submit = (el.tagName === "BUTTON" && (t === "" || t === "submit")) || (el.tagName === "INPUT" && (t === "submit" || t === "image"));
    out.buttons.push({ i: st.els.push(el) - 1, text, form: formOf(el), order: order++, vis: why(el) === "", submit });
  };
  const skipTypes = new Set(["checkbox", "radio", "file", "button", "reset", "color", "range", "date", "datetime-local", "month", "week", "time", "search"]);
  const walk = (root, depth) => {
    for (const el of root.querySelectorAll("*")) {
      if (el.shadowRoot && depth < MAX_DEPTH) walk(el.shadowRoot, depth + 1);
      const tag = el.tagName;
      if (tag === "INPUT") {
        const type = (el.type || "text").toLowerCase();
        if (type === "submit" || type === "image") { button(el, depth); continue; }
        if (skipTypes.has(type) || out.fields.length >= MAX_FIELDS) continue;
        const hint = clip([el.name, el.id, el.getAttribute("placeholder"), el.getAttribute("aria-label"), el.title, labelText(el)].filter(Boolean).join(" "), 300);
        out.fields.push({
          i: st.els.push(el) - 1, type, ac: clip(el.getAttribute("autocomplete"), 80), hint, near: near(el),
          max: el.maxLength, im: clip(el.inputMode || el.getAttribute("inputmode"), 20), form: formOf(el), grp: groupOf(el),
          order: order++, why: why(el), shadow: depth > 0,
        });
      } else if (tag === "BUTTON" || tag === "A" || el.getAttribute("role") === "button") {
        button(el, depth);
      }
    }
  };
  walk(document, 0);
  return out;
})()
