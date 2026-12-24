package axtree

import (
	"context"
	"encoding/base64"
	"errors"
	"math"
	"strings"
)

// ReadPage is one page of the main text.
type ReadPage struct {
	Text       string
	Offset     int
	NextOffset int // 0 = the end
	Total      int
	State      State
}

// MaxReadTotal caps the text extracted from one page before pagination.
const MaxReadTotal = 400000

// readJS turns the document into light text: headings with #, paragraphs, list
// items with "-", tables as " | " rows, links as their text plus the target host,
// same-origin frames inlined, cross-origin frames marked. Navigation, headers,
// footers, asides, scripts and hidden elements are dropped when a main region
// exists. Values of secret fields are scrubbed from the text in the page itself.
const readJS = `(function (limit) {
  const out = [], secrets = [];
  let size = 0;
  const skipTags = new Set(['script','style','noscript','template','svg','canvas','head','select','option','button','input','textarea']);
  const boiler = new Set(['nav','header','footer','aside']);
  const block = new Set(['p','div','section','article','main','li','tr','h1','h2','h3','h4','h5','h6','pre','blockquote','dd','dt','figcaption','form','fieldset','table','ul','ol','dl','br','hr','label','summary','details']);
  function push(s) { if (size > limit) return; s = s.replace(/[ \t\r\f\v]+/g, ' ').replace(/ ?\n ?/g, '\n'); if (!s.trim()) return; out.push(s); size += s.length; }
  function hidden(el) { if (el.hidden) return true; const cs = el.ownerDocument.defaultView.getComputedStyle(el); return cs.display === 'none' || cs.visibility === 'hidden'; }
  function collectSecrets(d) {
    for (const i of Array.from(d.querySelectorAll('input, textarea'))) {
      const t = String(i.type || '').toLowerCase(), ac = String(i.getAttribute('autocomplete') || '');
      if ((t === 'password' || /(cc-|one-time-code|password)/i.test(ac)) && i.value && i.value.length >= 3) secrets.push(i.value);
    }
  }
  function inline(el) {
    let s = '';
    for (const n of Array.from(el.childNodes)) {
      if (n.nodeType === 3) s += n.nodeValue;
      else if (n.nodeType === 1 && !skipTags.has(n.localName) && !hidden(n)) {
        if (n.localName === 'a' && n.href) s += link(n);
        else if (n.localName === 'br') s += '\n';
        else s += inline(n);
      }
    }
    return s;
  }
  function link(a) {
    const t = (a.innerText || '').trim().replace(/\s+/g, ' ');
    let host = '';
    try { const u = new URL(a.href, a.ownerDocument.baseURI); if (u.host && u.host !== a.ownerDocument.location.host) host = u.host; } catch (e) {}
    return host ? t + ' (' + host + ')' : t;
  }
  function frame(f) {
    let d = null;
    try { d = f.contentDocument; } catch (e) {}
    let host = '';
    try { host = new URL(f.src, f.ownerDocument.baseURI).host; } catch (e) {}
    if (!d) { push('\n[frame from ' + (host || 'another origin') + ': cross-origin, not read]\n'); return; }
    collectSecrets(d);
    push('\n[frame' + (host ? ' ' + host : '') + ']\n');
    if (d.body) walk(d.body);
    push('\n[end of frame]\n');
  }
  function table(t) {
    for (const r of Array.from(t.rows)) {
      const cells = Array.from(r.cells).map(c => inline(c).trim().replace(/\s+/g, ' '));
      push(cells.join(' | ') + '\n');
    }
    push('\n');
  }
  function walk(el) { walkList(Array.from(el.childNodes)); }
  function walkList(list) {
    for (const n of list) {
      if (size > limit) return;
      if (n.nodeType === 3) { push(n.nodeValue); continue; }
      if (n.nodeType !== 1) continue;
      const tag = n.localName;
      if (skipTags.has(tag) || hidden(n)) continue;
      if (tag === 'iframe' || tag === 'frame') { frame(n); continue; }
      if (/^h[1-6]$/.test(tag)) { push('\n' + '#'.repeat(+tag[1]) + ' ' + inline(n).trim() + '\n'); continue; }
      if (tag === 'li') { push('\n- ' + inline(n).trim() + '\n'); continue; }
      if (tag === 'table') { table(n); continue; }
      if (tag === 'a' && n.href) { push(link(n)); continue; }
      if (tag === 'img') { const alt = n.getAttribute('alt'); if (alt) push('[image: ' + alt + ']'); continue; }
      if (n.shadowRoot) { walk(n.shadowRoot); }
      if (block.has(tag)) push('\n');
      walk(n);
      if (block.has(tag)) push('\n');
    }
  }
  collectSecrets(document);
  const main = document.querySelector('main, [role=main]');
  if (main) walk(main);
  else if (document.body) walkList(Array.from(document.body.childNodes).filter(c => !(c.nodeType === 1 && boiler.has(c.localName))));
  let text = out.join('').replace(/\n{3,}/g, '\n\n').trim();
  for (const s of secrets) text = text.split(s).join('[hidden]');
  return text;
})`

// Read returns the main text from offset (in characters), at most max characters.
func (p *Page) Read(ctx context.Context, offset, max int) (ReadPage, error) {
	if max <= 0 {
		max = 12000
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st, err := p.state(ctx)
	if err != nil {
		return ReadPage{}, err
	}
	var r struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	var w struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := p.call(ctx, p.session, "Page.createIsolatedWorld", map[string]any{"frameId": st.FrameID, "worldName": isolatedWorld}, &w); err != nil {
		return ReadPage{}, err
	}
	expr := readJS + "(" + itoa(MaxReadTotal) + ")"
	if err := p.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": expr, "contextId": w.ExecutionContextID, "returnByValue": true, "silent": true}, &r); err != nil {
		return ReadPage{}, err
	}
	if r.ExceptionDetails != nil {
		return ReadPage{}, errors.New("axtree: read failed")
	}
	raw := r.Result.Value
	if set := p.secretSet(); set != nil {
		if frames, _, err := p.frames(ctx); err == nil {
			raw = scrubValues(raw, p.secretNodeValues(ctx, frames, set))
		}
	}
	notes := p.notes(ctx, st.FrameID)
	if notes.PDF && strings.TrimSpace(raw) == "" {
		raw = "[no text: this is a PDF in the viewer]"
	}
	text := []rune(withNotes(notes, RedactCards(raw)))
	offset = min(max0(offset), len(text))
	end := min(offset+max, len(text))
	out := ReadPage{Text: string(text[offset:end]), Offset: offset, Total: len(text), State: st}
	if end < len(text) {
		out.NextOffset = end
	}
	return out, nil
}

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}

// --- screenshots

// MaxImage bounds a screenshot; MaxCrop an approval card's crop.
const (
	MaxImage = 2 << 20
	MaxCrop  = 200 << 10
)

// Screenshot captures the viewport (or the full page, at most 10000 CSS pixels
// tall) as PNG, falling back to JPEG when the PNG would exceed MaxImage.
func (p *Page) Screenshot(ctx context.Context, full bool) ([]byte, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	params := map[string]any{"format": "png"}
	if full {
		var m layoutMetrics
		if err := p.call(ctx, p.session, "Page.getLayoutMetrics", nil, &m); err == nil && m.CSSContentSize.Width > 0 {
			params["captureBeyondViewport"] = true
			params["clip"] = map[string]any{"x": 0, "y": 0, "width": math.Min(m.CSSContentSize.Width, 4000), "height": math.Min(m.CSSContentSize.Height, 10000), "scale": 1}
		}
	}
	b, err := p.capture(ctx, params)
	if err != nil {
		return nil, "", err
	}
	if len(b) <= MaxImage {
		return b, "image/png", nil
	}
	for _, q := range []int{80, 60, 40, 25} {
		params["format"], params["quality"] = "jpeg", q
		if b, err = p.capture(ctx, params); err != nil {
			return nil, "", err
		}
		if len(b) <= MaxImage {
			return b, "image/jpeg", nil
		}
	}
	return nil, "", errors.New("axtree: screenshot too large")
}

func (p *Page) capture(ctx context.Context, params map[string]any) ([]byte, error) {
	var r struct {
		Data string `json:"data"`
	}
	if err := p.call(ctx, p.session, "Page.captureScreenshot", params, &r); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(r.Data)
}

// CropMargin is the space around the element in an approval card's crop.
const CropMargin = 48

// Crop is a JPEG of the ref's element with CropMargin around it, at most 800×600
// CSS pixels and MaxCrop bytes.
func (p *Page) Crop(ctx context.Context, ref string) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, err := p.entry(ctx, ref)
	if err != nil {
		return nil, err
	}
	_ = p.call(ctx, e.Session, "DOM.scrollIntoViewIfNeeded", map[string]any{"backendNodeId": e.Backend}, nil)
	el, err := p.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	var m layoutMetrics
	if err := p.call(ctx, p.session, "Page.getLayoutMetrics", nil, &m); err != nil {
		return nil, err
	}
	vw, vh := float64(m.CSSLayoutViewport.ClientWidth), float64(m.CSSLayoutViewport.ClientHeight)
	x0, y0 := math.Max(0, el.Box.X-CropMargin), math.Max(0, el.Box.Y-CropMargin)
	x1, y1 := math.Min(vw, el.Box.X+el.Box.W+CropMargin), math.Min(vh, el.Box.Y+el.Box.H+CropMargin)
	if x1-x0 > 800 {
		cx := el.Box.X + el.Box.W/2
		x0, x1 = math.Max(0, cx-400), math.Min(vw, cx+400)
	}
	if y1-y0 > 600 {
		cy := el.Box.Y + el.Box.H/2
		y0, y1 = math.Max(0, cy-300), math.Min(vh, cy+300)
	}
	if x1 <= x0 || y1 <= y0 {
		return nil, ErrNotVisible
	}
	clip := map[string]any{"x": x0 + float64(m.CSSLayoutViewport.PageX), "y": y0 + float64(m.CSSLayoutViewport.PageY), "width": x1 - x0, "height": y1 - y0, "scale": 1}
	for _, q := range []int{80, 60, 40, 25} {
		b, err := p.capture(ctx, map[string]any{"format": "jpeg", "quality": q, "clip": clip})
		if err != nil {
			return nil, err
		}
		if len(b) <= MaxCrop {
			return b, nil
		}
	}
	return nil, errors.New("axtree: crop too large")
}
