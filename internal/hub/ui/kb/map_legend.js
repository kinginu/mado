// The map's legend (DESIGN §33.15): display states, relation kinds and the switch between
// the two alternatives notations. Collapsible; collapsed by default on phones.
import { html } from "../lib.js";
import { altArc, arrow, brace } from "./map_geom.js";

const HUE = "kbh-290";

function Word({ u, text = "read", label = "仮想記憶" }) {
  return html`<svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true">
    <g class=${"kbm-node kb-c " + HUE} data-d="2" data-u=${u} data-text=${text}>
      <line class="kbm-ul" x1="2" y1="17" x2="58" y2="17" stroke-width="2.4" />
      <text class="kbm-t" x="2" y="13.5" font-size="13" font-weight="550">${label}</text>
      ${text === "unread" && html`<circle class="kbm-unread" cx="64" cy="9.5" r="2.6" />`}
    </g></svg>`;
}

function Step({ s, n }) {
  return html`<svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class=${"kbm-node kb-c " + HUE} data-d="3" data-u=${s === "done" ? "known" : s === "doing" ? "vague" : "other"}>
    <circle class=${"kbm-num-bg" + (s === "done" ? " done" : "")} cx="8" cy="10" r="6" />
    ${s === "doing" && html`<path class="kbm-num-half" d="M8 4 A6 6 0 0 1 8 16 Z" />`}
    <text class="kbm-num" x="8" y="13" text-anchor="middle" font-size="8.7">${s === "done" ? "✓" : n}</text>
    <text class="kbm-t" x="18" y="14" font-size="11">工程</text></g></svg>`;
}

/** @param {{open: boolean, setOpen: (b: boolean) => void, alt: string, setAlt: (s: string) => void, project?: boolean}} p */
export function Legend(p) {
  return html`<div class=${"kbm-legend" + (p.open ? "" : " closed")}>
    <button type="button" class="kbm-legend-head" aria-expanded=${p.open ? "true" : "false"} onClick=${() => p.setOpen(!p.open)}>凡例</button>
    ${p.open && html`<div class="kbm-legend-body kbm-near">
      ${p.project ? html`
      <div class="kbm-lrow"><${Word} u="known" label="仮説" />検証済み</div>
      <div class="kbm-lrow"><${Word} u="other" label="仮説" />未検証</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class=${"kbm-node refuted kb-c " + HUE} data-d="2" data-u="other">
        <line class="kbm-ul" x1="2" y1="17" x2="30" y2="17" stroke-width="2.4" /><text class="kbm-t" x="2" y="13.5" font-size="13" font-weight="550">仮説</text>
        <path class="kbm-refuted" d="M34 6 l6 6 m0 -6 l-6 6" /></g></svg>反証された</div>
      <div class="kbm-lrow"><${Step} s="done" n="1" />完了</div>
      <div class="kbm-lrow"><${Step} s="doing" n="2" />進行中</div>
      <div class="kbm-lrow"><${Step} s="todo" n="3" />未着手</div>` : html`
      <div class="kbm-lrow"><${Word} u="known" />知っている</div>
      <div class="kbm-lrow"><${Word} u="vague" />曖昧</div>
      <div class="kbm-lrow"><${Word} u="other" />知らない・未評価</div>`}
      <div class="kbm-lrow"><${Word} u="vague" text="unread" />未読の本文がある（拡大時）</div>
      <div class="kbm-lrow"><${Word} u="other" text="nopage" />未作成（拡大時）</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><text class="kbm-t plain" x="2" y="13.5" font-size="13">仮想記憶</text>
        <g class="kbm-multi"><rect x="60" y="2" width="4.6" height="4.6" rx="0.8" /><rect x="57.8" y="4.2" width="4.6" height="4.6" rx="0.8" /></g></svg>他の地図にもある</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class=${"kb-c " + HUE} data-d="2" data-u="known">
        <circle class="kbm-num-bg" cx="8" cy="10" r="6" /><text class="kbm-num" x="8" y="13" text-anchor="middle" font-size="8.7">1</text>
        <path class="kbm-glyph seq" d=${arrow(22, 10, 36, 10)} />
        <circle class="kbm-num-bg" cx="46" cy="10" r="6" /><text class="kbm-num" x="46" y="13" text-anchor="middle" font-size="8.7">2</text></g></svg>手順（順序）</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class=${"kb-c " + HUE} data-d="2" data-u="known">
        <text class="kbm-t" x="2" y="14" font-size="11">A</text><text class="kbm-swap" x="30" y="15" text-anchor="middle">⇄</text>
        <text class="kbm-t" x="50" y="14" font-size="11">B</text></g></svg>トレードオフ（軸の両端）</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class=${"kb-c " + HUE} data-d="2" data-u="known">
        <path class="kbm-glyph parts" d=${brace(10, 2, 18, -1, 6)} /><text class="kbm-t" x="16" y="9" font-size="8">部品</text><text class="kbm-t" x="16" y="18" font-size="8">部品</text></g></svg>構成要素（あわせて全体）</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class=${"kb-c " + HUE} data-d="2" data-u="known">
        ${p.alt === "arc"
          ? html`<path class="kbm-edge" d="M6 10 L24 3 M6 10 L24 17" /><path class="kbm-glyph alt" d=${altArc(6, 10, [{ x: 24, y: 3 }, { x: 24, y: 17 }], 9)} />
            <text class="kbm-t" x="28" y="7" font-size="8">案 A</text><text class="kbm-t" x="28" y="19" font-size="8">案 B</text>`
          : html`<path class="kbm-guide" d="M6 2 V17" /><path class="kbm-glyph alt div" d="M3.5 13 L8.5 7" />
            <text class="kbm-t" x="12" y="7" font-size="8">案 A</text><text class="kbm-t" x="12" y="18" font-size="8">案 B</text>`}</g></svg>択一（どれか一つ）</div>
      <div class="kbm-lrow kbm-altswitch">択一の表し方：
        <button type="button" aria-pressed=${p.alt !== "arc" ? "true" : "false"} onClick=${() => p.setAlt("dividers")}>／ 区切り</button>
        <button type="button" aria-pressed=${p.alt === "arc" ? "true" : "false"} onClick=${() => p.setAlt("arc")}>⌒ 弧</button></div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class="kbm-xlink on"><path d="M4 14 Q36 0 66 12" /></g></svg>相互リンク（タップで語句）</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><g class="kbm-new"><circle class="ring" cx="10" cy="10" r="6" /><circle class="dot" cx="10" cy="10" r="3" /></g>
        <g class="kbm-ghost"><line x1="30" y1="10" x2="62" y2="10" /><circle cx="30" cy="10" r="4" /></g></svg>新しい項目・元の位置</div>
      <div class="kbm-lrow"><svg class="kbm-sample" viewBox="0 0 74 20" aria-hidden="true"><rect class="kbm-ext" fill="url(#kbm-hatch-legend)" x="2" y="3" width="40" height="14" rx="3" />
        <defs><pattern id="kbm-hatch-legend" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(45)"><line class="kbm-hatch-line" x1="0" y1="0" x2="0" y2="7" /></pattern></defs></svg>あふれて広げた部分（超過）</div>
      <div class="kbm-lrow kbm-tallyhelp">${p.project ? "領域名の横：済・進行・反証・未の数" : "領域名の横：知っている・曖昧・その他の数と未読"}</div>
    </div>`}
  </div>`;
}
