// The composer (DESIGN §17.5): Cmd/Ctrl+Enter sends (isSendKey in util.js), Enter is a
// newline, Esc stops the turn. Chat sessions take files (attach button, paste, drop: POST /api/files,
// then file_ids in the send) and have a model picker; code sessions show their
// permission mode, accept `/new <machine> <project> [profile] [mode]` and put dropped
// or pasted files into .mado/inbox/ of the working directory, naming them in the text.
import { html, useState, useRef, useEffect } from "../lib.js";
import { api } from "../api.js";
import { toast } from "./toast.js";
import { IconClip, IconSend, IconStop } from "./icons.js";
import { cx, fmtBytes, permissionLabel, isSendKey, sendKeyLabel, isApple } from "../util.js";
import { uploadFile, refusal } from "./files.js";
import { t } from "../i18n.js";

let nextLocal = 1;
// A send the hub never answers (a dropped connection, a stuck hub) ends with an error
// and the text kept, instead of a composer that stays disabled.
const sendTimeoutMs = 60000;
// Where the send-key hint goes: "bar" beside the send button, "below" on its own line under the box.
const HINT_AT = "bar";

/**
 * @param {{s:any, chatModels:any[], running:boolean, onSent:(r:any)=>void, onInterrupt:()=>void,
 *   onModel:(m:string)=>void, dropFiles:File[]|null, clearDrop:()=>void}} p
 */
export function Composer({ s, chatModels, running, onSent, onInterrupt, onModel, dropFiles, clearDrop }) {
  const [text, setText] = useState("");
  const [files, setFiles] = useState([]); // {local, name, size, id?, error?}
  const [sending, setSending] = useState(false);
  const ta = useRef(null);
  const fileInput = useRef(null);
  const isChat = s.kind === "chat";
  const cc = s.kind === "claude_chat"; // a Claude Code chat takes files too (DESIGN §35)
  const takesFiles = isChat || cc;
  const inbox = s.kind === "code" && !!s.machine_id; // DESIGN §40.2

  useEffect(() => { setText(""); setFiles([]); if (ta.current) ta.current.focus(); }, [s.id]);
  useEffect(() => {
    if (dropFiles && dropFiles.length) { addFiles(dropFiles); clearDrop(); }
  }, [dropFiles]);

  const toInbox = (/** @type {File} */ f) => {
    const local = nextLocal++;
    setFiles((xs) => [...xs, { local, name: f.name || "pasted", size: f.size }]);
    uploadFile(s.id, "inbox=1&name=" + encodeURIComponent(f.name || "pasted"), f, () => {}).then(
      (r) => setText((v) => v + (v && !/\s$/.test(v) ? " " : "") + r.rel + " "),
      (e) => toast(refusal(e, f.name || "pasted", 0))).finally(() => setFiles((xs) => xs.filter((x) => x.local !== local)));
  };
  const addFiles = (/** @type {File[]} */ list) => {
    if (inbox) { list.forEach(toInbox); return; }
    if (!takesFiles) { toast("code sessions take no attachments"); return; }
    for (const f of list) {
      const local = nextLocal++;
      setFiles((xs) => [...xs, { local, name: f.name || "pasted", size: f.size }]);
      const fd = new FormData();
      fd.append("session_id", s.id);
      fd.append("file", f, f.name || "pasted");
      api("POST", "/api/files", fd).then(
        (r) => setFiles((xs) => xs.map((x) => (x.local === local ? { ...x, id: r.id, mime: r.mime } : x))),
        (e) => {
          toast(`${f.name || "file"}: ${e.message}`);
          setFiles((xs) => xs.filter((x) => x.local !== local));
        });
    }
  };
  const removeFile = (x) => {
    setFiles((xs) => xs.filter((y) => y.local !== x.local));
    if (x.id) api("DELETE", "/api/files/" + encodeURIComponent(x.id)).catch(() => {});
  };

  const uploading = files.some((f) => !f.id);
  const canSend = !sending && !uploading && text.trim() !== "";
  // Keys can arrive faster than Preact re-renders (paste then Enter, IME commits), so
  // send reads the textarea itself, and the latest files through a ref.
  const filesRef = useRef(files);
  filesRef.current = files;
  const sendingRef = useRef(false);

  const send = async () => {
    const value = ta.current ? ta.current.value : text;
    const fs = filesRef.current;
    if (sendingRef.current || fs.some((f) => !f.id) || value.trim() === "") return;
    sendingRef.current = true;
    setSending(true);
    try {
      const body = { text: value };
      if (takesFiles) body.file_ids = fs.map((f) => f.id);
      const r = await api("POST", `/api/sessions/${s.id}/send`, body, { timeoutMs: sendTimeoutMs });
      setText("");
      setFiles([]);
      onSent(r || {});
    } catch (e) {
      toast(e.message);
    } finally {
      sendingRef.current = false;
      setSending(false);
      if (ta.current) ta.current.focus();
    }
  };

  const onKeyDown = (e) => {
    if (isSendKey(e)) {
      e.preventDefault();
      send();
    } else if (e.key === "Escape" && running) {
      e.preventDefault();
      onInterrupt();
    }
  };
  const onPaste = (e) => {
    const fs = e.clipboardData && e.clipboardData.files;
    if (fs && fs.length && (takesFiles || inbox)) {
      e.preventDefault();
      addFiles([...fs]);
    }
  };
  const rows = Math.min(10, Math.max(1, text.split("\n").length));
  const placeholder = s.concierge ? "What do you want to start?" : isChat || cc ? "Message mado, or /new plan"
    : 'Message, or /new <machine> "<project>" [profile] [mode], or /new plan';

  const hint = html`<span class=${cx("send-hint", HINT_AT === "below" && "below")} aria-hidden="true">${isApple() ? t("panel.send_hint_mac") : t("panel.send_hint")}</span>`;
  return html`<form class="composer" onSubmit=${(e) => { e.preventDefault(); send(); }}>
    ${files.length > 0 && html`<div class="chips">${files.map((f) => html`<span key=${f.local} class=${cx("chip", !f.id && "loading")}>
      <span class="c-name">${f.name}</span><span class="muted"> ${f.id ? fmtBytes(f.size) : inbox ? t("files.to_inbox") : "uploading…"}</span>
      <button type="button" class="link" aria-label=${"remove " + f.name} onClick=${() => removeFile(f)}>×</button></span>`)}</div>`}
    <textarea ref=${ta} rows=${rows} value=${text} placeholder=${placeholder} aria-label="Message" enterkeyhint="enter"
      onInput=${(e) => setText(e.currentTarget.value)} onKeyDown=${onKeyDown} onPaste=${onPaste}></textarea>
    <div class="c-bar">
      ${takesFiles && html`<button type="button" class="icon-btn" aria-label="Attach files" title="Attach files"
          onClick=${() => fileInput.current && fileInput.current.click()}><${IconClip} /></button>
        <input ref=${fileInput} type="file" multiple class="hidden-input"
          onChange=${(e) => { addFiles([...e.currentTarget.files]); e.currentTarget.value = ""; }} />`}
      ${isChat
        ? html`<select class="picker" aria-label="Model" value=${s.model} onChange=${(e) => onModel(e.currentTarget.value)}>
            ${chatModels.map((m) => html`<option key=${m.name} value=${m.name}>${m.label || m.name}</option>`)}
            ${!chatModels.some((m) => m.name === s.model) && html`<option value=${s.model}>${s.model}</option>`}
          </select>`
        : cc ? html`<span class="picker static" title="Claude Code chat: profile and main model">Claude Code · ${s.profile} · ${s.main_model}</span>`
        : html`<span class="picker static" title="Permission mode (change it in the details panel)">${permissionLabel(s)}</span>`}
      <span class="spacer"></span>
      ${running && html`<button type="button" class="icon-btn stop" aria-label=${t("panel.stop_esc")} title=${t("panel.stop_esc")} onClick=${onInterrupt}><${IconStop} /></button>`}
      ${HINT_AT === "bar" && hint}
      <button type="submit" class="send" aria-label="Send" title=${`Send (${sendKeyLabel()})`} disabled=${!canSend}><${IconSend} /></button>
    </div>
  </form>${HINT_AT === "below" && hint}`;
}
