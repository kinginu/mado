package axtree

import "context"

// SecretNode is an element another part filled with a secret (the credential
// filler): its value never leaves the page, whatever its type becomes.
type SecretNode struct {
	FrameID string
	Backend int64
}

// secretSet is the tab's secret nodes now (Options.Secrets), keyed as refs are.
func (p *Page) secretSet() map[nodeKey]bool {
	if p.opt.Secrets == nil {
		return nil
	}
	p.ev.Lock()
	target := p.target
	p.ev.Unlock()
	nodes := p.opt.Secrets(target)
	if len(nodes) == 0 {
		return nil
	}
	set := make(map[nodeKey]bool, len(nodes))
	for _, n := range nodes {
		set[nodeKey{frame: n.FrameID, backend: n.Backend}] = true
	}
	return set
}

// secretNodeValues reads the current values of the secret nodes (to scrub them from
// text); a node that is gone has no value to leak.
func (p *Page) secretNodeValues(ctx context.Context, frames map[string]*frameInfo, set map[nodeKey]bool) []string {
	var out []string
	for k := range set {
		f := frames[k.frame]
		if f == nil {
			continue
		}
		e := &refEntry{Backend: k.backend, Frame: k.frame, Session: f.Session}
		obj, err := p.objectFor(ctx, e)
		if err != nil {
			continue
		}
		var v string
		if p.callOn(ctx, f.Session, obj, `function () { return String(this.value || '') }`, nil, &v) == nil && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// inFilledForm reports whether the element of e is a node the filler filled or
// belongs to the same form as one: only then is it the post-fill submission. Nodes
// of another document no longer resolve, so the answer is bound to the document.
func (p *Page) inFilledForm(ctx context.Context, e *refEntry, obj string) bool {
	for k := range p.secretSet() {
		if k.frame != e.Frame {
			continue
		}
		if k.backend == e.Backend {
			return true
		}
		so, err := p.objectFor(ctx, &refEntry{Backend: k.backend, Frame: k.frame, Session: e.Session})
		if err != nil {
			continue
		}
		var r struct {
			Result struct {
				Value bool `json:"value"`
			} `json:"result"`
		}
		if p.call(ctx, e.Session, "Runtime.callFunctionOn", map[string]any{"objectId": obj, "functionDeclaration": `function (o) {
  const f = this.form || (this.closest && this.closest('form'));
  return !!f && (o.form === f || (o.closest && o.closest('form') === f));
}`, "arguments": []map[string]any{{"objectId": so}}, "returnByValue": true, "silent": true}, &r) == nil && r.Result.Value {
			return true
		}
	}
	return false
}
