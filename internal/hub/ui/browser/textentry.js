// Text for the page and the on-screen keys (DESIGN §36.23). The box is an ordinary
// input, so the system's IME composes as usual; only committed text leaves, as a text
// event, when the person presses Send or Enter outside a composition.
import { html, useState, useRef } from "../lib.js";
import { keyPress, textEvents } from "./input.js";

const KEYS = [
  { key: "Enter", label: "Enter", aria: "Enter" },
  { key: "Tab", label: "Tab", aria: "Tab" },
  { key: "Backspace", label: "⌫", aria: "Backspace" },
  { key: "Escape", label: "Esc", aria: "Escape" },
  { key: "ArrowLeft", label: "←", aria: "Arrow left" },
  { key: "ArrowUp", label: "↑", aria: "Arrow up" },
  { key: "ArrowDown", label: "↓", aria: "Arrow down" },
  { key: "ArrowRight", label: "→", aria: "Arrow right" },
];

/**
 * @param {{send: (evs: any[]) => void, keys: boolean, onDirect?: () => void}} p
 */
export function TextEntry({ send, keys, onDirect }) {
  const [text, setText] = useState("");
  const composing = useRef(false);
  const box = useRef(/** @type {HTMLInputElement|null} */ (null));
  const submit = (/** @type {boolean} */ enter) => {
    const t = box.current ? box.current.value : text;
    const evs = t ? textEvents(t) : [];
    if (enter) evs.push(...keyPress("Enter"));
    if (!evs.length) return;
    send(evs);
    setText("");
    if (box.current) box.current.value = "";
  };
  return html`<div class="bp-text">
    <form class="bp-text-row" onSubmit=${(e) => { e.preventDefault(); submit(false); }}>
      <input ref=${box} type="text" class="bp-text-input" value=${text} maxlength="4000" enterkeyhint="send"
        placeholder="Text to type into the page" aria-label="Text to type into the page"
        autocapitalize="off" autocomplete="off" autocorrect="off" spellcheck="false"
        onInput=${(e) => setText(e.currentTarget.value)}
        onCompositionStart=${() => { composing.current = true; }}
        onCompositionEnd=${(e) => { composing.current = false; setText(e.currentTarget.value); }}
        onKeyDown=${(e) => {
          if (e.key !== "Enter") return;
          if (e.isComposing || composing.current || e.keyCode === 229) return; // Enter confirms the IME's choice
          e.preventDefault();
          submit(e.shiftKey);
        }} />
      <button type="submit" class="secondary" disabled=${!text}>Send</button>
      <button type="button" class="secondary" disabled=${!text} onClick=${() => submit(true)} title="Send the text, then press Enter">Send ⏎</button>
    </form>
    ${keys && html`<div class="bp-keys" role="group" aria-label="Keys">
      ${KEYS.map((k) => html`<button key=${k.key} type="button" class="bp-key" aria-label=${k.aria}
        onPointerDown=${(e) => e.preventDefault()} onClick=${() => send(keyPress(k.key))}>${k.label}</button>`)}
      ${onDirect && html`<button type="button" class="bp-key wide" onClick=${onDirect} title="Type straight into the page with the keyboard">Keyboard</button>`}
    </div>`}
  </div>`;
}
