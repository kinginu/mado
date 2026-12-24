package axtree

import (
	"context"
	"slices"
	"sort"
	"strings"
)

// secretValuesJS returns the current values of the secret fields of a document and
// its same-origin frames, so a page that echoes a typed password or card number into
// its text cannot leak it into a snapshot. The values stay in the worker.
const secretValuesJS = `(function () {
  const out = [], seen = new Set();
  function walk(d) {
    if (!d || seen.has(d)) return; seen.add(d);
    const all = [];
    (function collect(root) {
      for (const el of Array.from(root.querySelectorAll('*'))) { all.push(el); if (el.shadowRoot) collect(el.shadowRoot); }
    })(d);
    for (const i of all) {
      if (i.localName === 'iframe' || i.localName === 'frame') { let cd = null; try { cd = i.contentDocument; } catch (e) {} walk(cd); continue; }
      if (i.localName !== 'input' && i.localName !== 'textarea') continue;
      const t = String(i.type || '').toLowerCase(), ac = String(i.getAttribute('autocomplete') || ''), nm = (i.getAttribute('name') || '') + ' ' + (i.id || '');
      if ((t === 'password' || /(cc-|one-time-code|password)/i.test(ac) || /(card.?num|cardnumber|cvc|cvv|csc|security.?code)/i.test(nm)) && i.value && i.value.length >= 3) out.push(String(i.value));
    }
  }
  walk(document);
  return out;
})()`

// scrubSecrets replaces the values of secret fields wherever they appear in text.
func (p *Page) scrubSecrets(ctx context.Context, frames map[string]*frameInfo, text string) string {
	return scrubValues(text, p.secretValues(ctx, frames))
}

// SecretValues are the values to keep out of anything returned to the model: those
// of the secret fields now, and those seen in the current document while it lives
// (a page can still show a value after the field was cleared or removed).
func (p *Page) SecretValues(ctx context.Context) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	frames, _, err := p.frames(ctx)
	if err != nil {
		return append([]string(nil), p.sticky...)
	}
	vals := p.secretValues(ctx, frames)
	st, _ := p.state(ctx)
	if st.Loader != p.stickyDoc && len(vals) == 0 {
		p.sticky = nil // a new document without secrets
	}
	for _, v := range vals {
		if !slices.Contains(p.sticky, v) && len(p.sticky) < 64 {
			p.sticky = append(p.sticky, v)
		}
	}
	if len(vals) > 0 {
		p.stickyDoc = st.Loader
	}
	return append([]string(nil), p.sticky...)
}

// ScrubValues replaces each value (and its whitespace-collapsed form) in text.
func ScrubValues(text string, vals []string) string { return scrubValues(text, vals) }

func (p *Page) secretValues(ctx context.Context, frames map[string]*frameInfo) []string {
	var vals []string
	for _, f := range frames {
		if f.Parent != "" && f.Parent != "?" {
			continue // in-process child frames are walked from their parent
		}
		var w struct {
			ExecutionContextID int64 `json:"executionContextId"`
		}
		if p.call(ctx, f.Session, "Page.createIsolatedWorld", map[string]any{"frameId": f.ID, "worldName": isolatedWorld}, &w) != nil {
			continue
		}
		var r struct {
			Result struct {
				Value []string `json:"value"`
			} `json:"result"`
		}
		if p.call(ctx, f.Session, "Runtime.evaluate", map[string]any{"expression": secretValuesJS, "contextId": w.ExecutionContextID, "returnByValue": true, "silent": true}, &r) == nil {
			vals = append(vals, r.Result.Value...)
		}
	}
	if set := p.secretSet(); set != nil {
		vals = append(vals, p.secretNodeValues(ctx, frames, set)...)
	}
	return vals
}

// scrubValues replaces each value (longest first) and its whitespace-collapsed form.
func scrubValues(text string, vals []string) string {
	vals = append([]string(nil), vals...)
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		if len(v) < 3 {
			continue
		}
		text = strings.ReplaceAll(text, v, "[hidden]")
		if c := strings.Join(strings.Fields(v), " "); c != v && len(c) >= 3 {
			text = strings.ReplaceAll(text, c, "[hidden]")
		}
	}
	return text
}
