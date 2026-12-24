// The pending browser approval in the panel (DESIGN §36.8, §36.23): the §31 card with
// the element's crop, behind a guard so that a key meant for the page never decides it.
import { html } from "../lib.js";
import { ToolApprovalCard } from "../components/toolapproval.js";
import { keyForwardedWithin } from "./input.js";

/** How long after a key went to the page a keyboard activation of the card is ignored. */
export const KEY_GUARD_MS = 1500;

/**
 * True when a click on the card must be dropped: a keyboard-made click (detail 0) while
 * keys were going to the page, or while the page held the keyboard.
 * @param {{detail?: number, target?: any}} e
 * @param {boolean} captured
 */
export function guardBlocks(e, captured) {
  const t = e.target;
  const button = t && t.closest ? t.closest("button") : null;
  if (!button) return false;
  const keyboard = !e.detail;
  return keyboard && (captured || keyForwardedWithin(KEY_GUARD_MS));
}

/**
 * @param {{a: any, onDecided: (a: any) => void, captured: () => boolean}} p
 */
export function BrowserApproval({ a, onDecided, captured }) {
  const guard = (/** @type {MouseEvent} */ e) => {
    if (guardBlocks(e, captured())) {
      e.preventDefault();
      e.stopPropagation();
    }
  };
  const keyGuard = (/** @type {KeyboardEvent} */ e) => {
    if ((e.key === "Enter" || e.key === " ") && (captured() || keyForwardedWithin(KEY_GUARD_MS))) {
      e.preventDefault();
      e.stopPropagation();
    }
  };
  return html`<div class="bp-approval" onClickCapture=${guard} onKeyDownCapture=${keyGuard}>
    <${ToolApprovalCard} a=${a} onDecided=${onDecided} />
  </div>`;
}
