// A small time chart in inline SVG (DESIGN §29.9): one series, a line (averages, the
// latest value) or bars (sums, counts), y ticks, x date labels, and a read-out of
// the point under the pointer or finger. Colours come from classes, never style.
import { html, useState, useEffect, useRef } from "../lib.js";

const H = 190, PAD = { r: 10, t: 12, b: 24 };
const DAY = 86400000;

/** Midnight UTC of a period: "2026-11-22" (day or week) or "2026-11" (month). */
export function periodTime(/** @type {string} */ p) {
  return Date.parse((p.length === 7 ? p + "-01" : p) + "T00:00:00Z");
}

// Round steps for durations (seconds): minutes, quarter hours, hours.
const clockSteps = [60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400];

/** About n round tick values covering [lo, hi]; clock steps for durations. */
function ticks(/** @type {number} */ lo, /** @type {number} */ hi, clock = false, n = 4) {
  if (hi === lo) { hi = lo + 1; lo = lo - 1; }
  const raw = (hi - lo) / n, mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = (clock && raw >= 30 && clockSteps.find((s) => s >= raw)) ||
    [1, 2, 2.5, 5, 10].map((m) => m * mag).find((s) => s >= raw) || 10 * mag;
  const out = [];
  for (let v = Math.floor(lo / step) * step; v < hi + step * 0.999; v += step) out.push(+v.toFixed(10));
  return { out, lo: out[0], hi: out[out.length - 1] };
}

/**
 * @param {{points:{period:string,value:number,n:number}[], from:number, to:number, slot:number,
 *   bars:boolean, fmt:(v:number)=>string, tick:(v:number)=>string, label:(p:string)=>string, xlabel:(t:number)=>string,
 *   title:string, clock?:boolean}} props
 * from/to are the first and the last period (ms), slot the width of one period in ms.
 */
export function Chart({ points, from, to, slot, bars, fmt, tick, label, xlabel, title, clock }) {
  const box = useRef(null);
  const [w, setW] = useState(600);
  const [sel, setSel] = useState(-1);
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(() => setW(Math.max(240, Math.floor(el.clientWidth))));
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  useEffect(() => setSel(-1), [points]);

  const vals = points.map((p) => p.value);
  const t = bars ? ticks(0, Math.max(0, ...vals), clock) : ticks(Math.min(...vals), Math.max(...vals), clock);
  const left = 10 + 7 * Math.max(...t.out.map((v) => tick(v).length)); // room for the longest y label
  const pw = w - left - PAD.r, ph = H - PAD.t - PAD.b;
  const span = Math.max(to - from, 0) + slot;
  const x = (/** @type {number} */ ms) => left + ((ms + slot / 2 - from) / span) * pw;
  const y = (/** @type {number} */ v) => PAD.t + ph - ((v - t.lo) / (t.hi - t.lo || 1)) * ph;
  const xs = points.map((p) => x(periodTime(p.period)));
  const bw = Math.max(2, Math.min(28, (slot / span) * pw * 0.72));

  // x labels: the start, the end and up to two between, each at its period's centre.
  const nl = w < 420 ? 3 : 4;
  const xl = [];
  for (let i = 0; i < nl; i++) {
    const ms = from + ((span - slot) * i) / (nl - 1);
    xl.push({ ms, at: x(ms) });
  }
  const pick = (/** @type {PointerEvent} */ e) => {
    if (!points.length) return;
    const r = /** @type {SVGElement} */ (e.currentTarget).getBoundingClientRect();
    const px = ((e.clientX - r.left) / r.width) * w;
    let best = 0;
    xs.forEach((v, i) => { if (Math.abs(v - px) < Math.abs(xs[best] - px)) best = i; });
    setSel(best);
  };
  const shown = sel >= 0 ? points[sel] : points[points.length - 1];
  const path = points.map((p, i) => `${i ? "L" : "M"}${xs[i].toFixed(1)},${y(p.value).toFixed(1)}`).join("");
  const bar = (/** @type {number} */ cx, /** @type {number} */ v) => {
    const top = y(v), base = y(0), h = Math.max(0, base - top), r = Math.min(3, bw / 2, h);
    const l = cx - bw / 2;
    return `M${l},${base}V${top + r}Q${l},${top} ${l + r},${top}H${l + bw - r}Q${l + bw},${top} ${l + bw},${top + r}V${base}Z`;
  };
  return html`<figure class="chart" ref=${box}>
    <figcaption class="chart-read">${shown
      ? html`<span class="chart-v">${fmt(shown.value)}</span> <span class="muted">${label(shown.period)}${shown.n > 1 ? ` · ${shown.n} values` : ""}${sel < 0 ? " · latest" : ""}</span>`
      : html`<span class="muted">No data in this range</span>`}</figcaption>
    <svg class="chart-svg" width=${w} height=${H} viewBox=${`0 0 ${w} ${H}`} role="img" aria-label=${title}
      onPointerMove=${pick} onPointerDown=${pick} onPointerLeave=${(e) => { if (e.pointerType === "mouse") setSel(-1); }}>
      ${t.out.map((v) => html`<g key=${v}>
        <line class="chart-grid" x1=${left} x2=${w - PAD.r} y1=${y(v)} y2=${y(v)} />
        <text class="chart-tick" x=${left - 6} y=${y(v) + 4} text-anchor="end">${tick(v)}</text></g>`)}
      ${xl.map((l, i) => html`<text key=${i} class="chart-tick" x=${l.at} y=${H - 6}
        text-anchor=${i === 0 ? "start" : i === xl.length - 1 ? "end" : "middle"}>${xlabel(l.ms)}</text>`)}
      ${bars
        ? points.map((p, i) => html`<path key=${p.period} class=${sel === i ? "chart-bar on" : "chart-bar"} d=${bar(xs[i], p.value)} />`)
        : html`<path class="chart-line" d=${path} />
          ${points.length <= 40 && points.map((p, i) => html`<circle key=${p.period} class="chart-dot" cx=${xs[i]} cy=${y(p.value)} r="2.5" />`)}`}
      ${sel >= 0 && html`<line class="chart-cross" x1=${xs[sel]} x2=${xs[sel]} y1=${PAD.t} y2=${PAD.t + ph} />
        ${!bars && html`<circle class="chart-sel" cx=${xs[sel]} cy=${y(points[sel].value)} r="4.5" />`}`}
      <rect class="chart-hit" x="0" y="0" width=${w} height=${H} />
    </svg>
  </figure>`;
}

export { DAY };
