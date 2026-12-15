// Checks of util.js's send-key rule. Run in a browser by importing this module from the
// hub's /ui/<version>/ path and calling run() → [{name, ok, detail}].
import { isSendKey } from "./util.js";

export function run() {
  /** @type {{name: string, ok: boolean, detail?: string}[]} */
  const out = [];
  const check = (/** @type {string} */ name, /** @type {boolean} */ ok, /** @type {string} */ detail = "") => out.push({ name, ok, detail });
  const k = (/** @type {any} */ o) => isSendKey({ key: "Enter", keyCode: 13, ...o });
  check("plain Enter is a newline", !k({}));
  check("Shift+Enter is a newline", !k({ shiftKey: true }));
  check("Ctrl+Enter sends", k({ ctrlKey: true }));
  check("Cmd+Enter sends", k({ metaKey: true }));
  check("Ctrl+Shift+Enter does not send", !k({ ctrlKey: true, shiftKey: true }));
  check("IME composing never sends", !k({ isComposing: true }) && !k({ isComposing: true, ctrlKey: true }) && !k({ isComposing: true, metaKey: true }));
  check("keyCode 229 never sends", !k({ keyCode: 229 }) && !k({ keyCode: 229, ctrlKey: true }) && !k({ keyCode: 229, metaKey: true }));
  check("other keys do not send", !isSendKey({ key: "a", ctrlKey: true }) && !isSendKey({ key: "Escape", metaKey: true }));
  return out;
}
