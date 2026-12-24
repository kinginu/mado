package axtree

import (
	"context"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/prompts"
)

// Notes about the page the model should know before acting (DESIGN §36.27): a modal
// dialog that hides the rest, a bot check or CAPTCHA, a PDF in the viewer.

// PageNotes are what notesJS found on the top document.
type PageNotes struct {
	Modal     string `json:"modal"`     // the name of a modal dialog covering the page ("" none)
	ModalOpen bool   `json:"modalOpen"` // a modal dialog is open (it may have no name)
	Challenge string `json:"challenge"` // what kind of bot check is shown ("" none)
	PDF       bool   `json:"pdf"`
}

// Lines are the notes as text for the model (fixed wording; a dialog's name is
// page text and is quoted, capped).
func (n PageNotes) Lines() []string {
	var out []string
	if n.ModalOpen {
		name := ""
		if n.Modal != "" {
			name = " " + strconvQuote(capRunes(n.Modal, 80))
		}
		out = append(out, prompts.BrowserNoteModal(name))
	}
	switch n.Challenge {
	case "a CAPTCHA or bot-check frame", "a challenge page", "a CAPTCHA on the page":
	case "":
	default:
		n.Challenge = "a bot check" // only the script's fixed words reach the model
	}
	if n.Challenge != "" {
		out = append(out, "note: the page shows a bot check ("+n.Challenge+"). Never try to solve it: ask the owner with browser_handoff.")
	}
	if n.PDF {
		out = append(out, prompts.BrowserNotePDF)
	}
	return out
}

func strconvQuote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `'`) + `"` }

// notesJS runs in mado's world of the top document.
const notesJS = `(() => {
  const r = {modal: '', modalOpen: false, challenge: '', pdf: document.contentType === 'application/pdf'};
  const vis = (el) => { const b = el.getBoundingClientRect(), cs = getComputedStyle(el); return b.width > 0 && b.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none'; };
  const dialogs = Array.from(document.querySelectorAll('[aria-modal="true"], dialog[open]')).filter(d => vis(d) && (d.localName !== 'dialog' || d.matches(':modal')) );
  if (dialogs.length) {
    const d = dialogs[dialogs.length - 1];
    r.modalOpen = true;
    let name = d.getAttribute('aria-label') || '';
    const lb = d.getAttribute('aria-labelledby');
    if (!name && lb) name = lb.split(/\s+/).map(id => { const e = document.getElementById(id); return e ? e.innerText : ''; }).join(' ');
    if (!name) { const h = d.querySelector('h1,h2,h3,[role=heading]'); if (h) name = h.innerText; }
    r.modal = String(name || '').trim().replace(/\s+/g, ' ').slice(0, 120);
  }
  const hosts = /(^|\.)(challenges\.cloudflare\.com|hcaptcha\.com|arkoselabs\.com|funcaptcha\.com|captcha-delivery\.com|perimeterx\.net|px-cloud\.net|geetest\.com)$/i;
  for (const f of Array.from(document.querySelectorAll('iframe[src]'))) {
    try {
      const u = new URL(f.src, location.href);
      if ((hosts.test(u.hostname) || /\/recaptcha\/(api2|enterprise)\/(anchor|bframe)/.test(u.pathname)) && vis(f)) { r.challenge = 'a CAPTCHA or bot-check frame'; break; }
    } catch (e) {}
  }
  if (!r.challenge) {
    const t = (document.title || '').toLowerCase();
    const body = (document.body ? document.body.innerText : '').slice(0, 3000).toLowerCase();
    if (/just a moment|attention required|access denied|are you a robot|verify you are human|unusual traffic|ロボットではありません|不正なアクセス/.test(t + ' ' + body) &&
        (document.querySelector('#challenge-form, #cf-challenge-running, .g-recaptcha, .h-captcha, [data-sitekey], #px-captcha, form[action*="captcha"]') || body.length < 1500))
      r.challenge = 'a challenge page';
    else if (document.querySelector('.g-recaptcha, .h-captcha, [data-sitekey], img[src*="captcha" i], input[name*="captcha" i]'))
      r.challenge = 'a CAPTCHA on the page';
  }
  return r;
})()`

// notes reads the top document's notes ("" on any failure: notes are advisory).
func (p *Page) notes(ctx context.Context, frameID string) PageNotes {
	var n PageNotes
	var w struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if frameID == "" || p.call(ctx, p.session, "Page.createIsolatedWorld", map[string]any{"frameId": frameID, "worldName": isolatedWorld}, &w) != nil {
		return n
	}
	var r struct {
		Result struct {
			Value PageNotes `json:"value"`
		} `json:"result"`
	}
	if p.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": notesJS, "contextId": w.ExecutionContextID, "returnByValue": true, "silent": true}, &r) == nil {
		n = r.Result.Value
	}
	return n
}

// withNotes puts the notes' lines before text.
func withNotes(n PageNotes, text string) string {
	if l := n.Lines(); len(l) > 0 {
		return strings.Join(l, "\n") + "\n" + text
	}
	return text
}

// reSettle: a first snapshot of a document with this few refs is taken again once
// after this pause (pages that redirect or render late on the client).
const (
	sparseRefs = 2
	reSettle   = 800 * time.Millisecond
)
