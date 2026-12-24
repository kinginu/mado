package axtree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// Element is a ref resolved against the live page: what the classifier and the
// approval card need (DESIGN §36.8).
type Element struct {
	Ref          string
	Role         string
	Name         string // accessible name, at most 200 runes
	Tag          string
	InputType    string
	Autocomplete string
	NameAttr     string
	IDAttr       string
	Label        string
	Value        string // never a secret field's value
	Secret       string // SecretPassword, SecretCard, …
	Disabled     bool
	Visible      bool
	NearbyText   string   // text of the closest block around the element, at most 500 runes
	Prices       []string // amounts found near the element
	InForm       bool
	FormAction   string // host and path of the owning form's action
	FormMethod   string // the method the form submits with ("get", "post", "dialog"), "" without a form
	FormTarget   string // the browsing context the submission goes to ("_blank", a name), "" = this one
	// SubmitOnChange: a native select whose change handler submits its form.
	SubmitOnChange bool
	// Editable: a contenteditable host (typed text goes into it).
	Editable bool
	// LinkScripted: the enclosing link acts by script (data-method, onclick, …) or the
	// element is a control inside the anchor; InList: inside a list, an article, a
	// navigation or a page header or footer (headlines and menus).
	LinkScripted, InList bool
	// FormHidden counts the form's hidden inputs (left out of FormFields).
	FormHidden int
	// FilledForm: the element is a field the credential filler filled, or in the form
	// of one, in this document.
	FilledForm   bool
	FormFields   []FormField
	FormPassword bool // the form has a password field
	FormCard     bool // the form has cc-* or card-named fields
	FrameID      string
	FrameOrigin  string
	FrameURL     string // the worker's only (may carry a query)
	TopFrame     bool
	Loader       string // the frame's document (loader id)
	LinkHost     string
	LinkURL      string // the full href: the worker's only (may carry a query)
	LinkPath     string
	Box          Rect // in CSS pixels of the top-level viewport
	Backend      int64
	Fingerprint  string
}

// FormField summarises one field of the element's form.
type FormField struct {
	Tag, Type, Autocomplete, Name string
	Secret                        string
}

// Rect is a box in CSS pixels.
type Rect struct{ X, Y, W, H float64 }

// isolatedWorld is the name of mado's world in each frame; scripts there see pristine
// prototypes, not the page's patched ones.
const isolatedWorld = "mado"

// objectFor resolves a ref's node to a remote object in mado's isolated world.
func (p *Page) objectFor(ctx context.Context, e *refEntry) (string, error) {
	var w struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if err := p.call(ctx, e.Session, "Page.createIsolatedWorld", map[string]any{"frameId": e.Frame, "worldName": isolatedWorld}, &w); err != nil {
		if errors.Is(err, ErrTimeout) {
			return "", err
		}
		return "", ErrStaleRef
	}
	var r struct {
		Object struct {
			ObjectID string `json:"objectId"`
		} `json:"object"`
	}
	if err := p.call(ctx, e.Session, "DOM.resolveNode", map[string]any{"backendNodeId": e.Backend, "executionContextId": w.ExecutionContextID}, &r); err != nil || r.Object.ObjectID == "" {
		if errors.Is(err, ErrTimeout) {
			return "", err
		}
		return "", ErrStaleRef
	}
	return r.Object.ObjectID, nil
}

// callOn runs fn with this = the object and decodes the returned value into out.
func (p *Page) callOn(ctx context.Context, sid, objectID, fn string, args []any, out any) error {
	var al []map[string]any
	for _, a := range args {
		al = append(al, map[string]any{"value": a})
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	params := map[string]any{"objectId": objectID, "functionDeclaration": fn, "returnByValue": true, "awaitPromise": true, "silent": true}
	if len(al) > 0 {
		params["arguments"] = al
	}
	if err := p.call(ctx, sid, "Runtime.callFunctionOn", params, &r); err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		return errors.New("axtree: script failed: " + r.ExceptionDetails.Text)
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}

// entry finds a ref and checks that its document is still the frame's current one.
func (p *Page) entry(ctx context.Context, ref string) (*refEntry, error) {
	e, ok := p.refs[ref]
	if !ok {
		return nil, ErrStaleRef
	}
	var r struct {
		FrameTree frameTreeJSON `json:"frameTree"`
	}
	if err := p.call(ctx, e.Session, "Page.getFrameTree", nil, &r); err != nil {
		if errors.Is(err, ErrTimeout) {
			return nil, err
		}
		return nil, ErrStaleRef
	}
	var find func(t frameTreeJSON) *frameTreeJSON
	find = func(t frameTreeJSON) *frameTreeJSON {
		if t.Frame.ID == e.Frame {
			return &t
		}
		for _, c := range t.ChildFrames {
			if f := find(c); f != nil {
				return f
			}
		}
		return nil
	}
	f := find(r.FrameTree)
	if f == nil || f.Frame.LoaderID != e.Loader {
		delete(p.refs, ref)
		return nil, ErrStaleRef
	}
	return e, nil
}

const describeJS = `function () {
  const el = this, r = {};
  r.connected = el.isConnected;
  r.tag = (el.localName || '').toLowerCase();
  const ga = n => (el.getAttribute && el.getAttribute(n)) || '';
  r.type = r.tag === 'input' ? String(el.type || ga('type') || 'text').toLowerCase() : (r.tag === 'button' ? String(el.type || 'submit') : ga('type'));
  r.autocomplete = ga('autocomplete');
  r.editable = !!el.isContentEditable && (!el.parentElement || !el.parentElement.isContentEditable);
  try { const ts = getComputedStyle(el).webkitTextSecurity; r.masked = !!ts && ts !== 'none'; } catch (e) {}
  r.submitOnChange = r.tag === 'select' && /submit\s*\(|requestSubmit/.test(ga('onchange'));
  r.nameAttr = ga('name'); r.id = el.id || '';
  r.disabled = !!(el.disabled || (el.closest && el.closest('[aria-disabled="true"], fieldset[disabled]')));
  let label = '';
  if (el.labels && el.labels.length) label = el.labels[0].innerText || '';
  r.label = String(label || ga('aria-label') || ga('placeholder') || ga('title')).trim().slice(0, 200);
  const secretish = r.type === 'password' || /(cc-|one-time-code|password)/i.test(r.autocomplete);
  if (r.tag === 'select') r.value = Array.from(el.selectedOptions || []).map(o => o.text).join(', ').slice(0, 200);
  else if ((r.tag === 'input' || r.tag === 'textarea') && !secretish && r.type !== 'file') r.value = String(el.value || '').slice(0, 200);
  else if (r.tag !== 'input' && r.tag !== 'textarea') r.value = String(el.innerText || '').trim().slice(0, 200);
  const form = el.form || (el.closest && el.closest('form'));
  r.inForm = !!form;
  // A submit button outside any form submits nothing.
  if (!form && (r.tag === 'button' || r.tag === 'input') && (r.type === 'submit' || r.type === 'image')) r.type = 'button';
  if (form) {
    const sub = el.hasAttribute && (r.tag === 'button' || r.tag === 'input');
    r.formAction = sub && el.hasAttribute('formaction') ? el.formAction : (form.getAttribute('action') != null ? form.action : '');
    r.formMethod = String((sub && el.hasAttribute('formmethod') && el.formMethod) || form.method || 'get').toLowerCase();
    r.formTarget = String((sub && el.hasAttribute('formtarget') && el.formTarget) || form.target || '');
    r.fields = [];
    for (const f of Array.from(form.elements)) {
      if (r.fields.length >= 40) break;
      const t = String(f.type || '').toLowerCase();
      if (t === 'hidden') { r.hidden = (r.hidden || 0) + 1; continue; }
      if (f.localName === 'fieldset') continue;
      r.fields.push({tag: f.localName, type: t, autocomplete: f.getAttribute('autocomplete') || '', name: f.getAttribute('name') || '',
        id: f.id || '', label: String((f.labels && f.labels[0] && f.labels[0].innerText) || f.getAttribute('aria-label') || '').trim().slice(0, 80)});
    }
  }
  const own = String(el.innerText || '').length;
  let near = '', n = el;
  for (let i = 0; i < 5 && n; i++) {
    n = n.parentElement || (n.getRootNode && n.getRootNode().host) || null;
    if (!n) break;
    const t = String(n.innerText || '').trim();
    if (t.length > own + 8) { near = t; if (t.length > 120 || n === form) break; }
  }
  r.nearby = near.slice(0, 2000);
  const a = el.closest ? el.closest('a[href]') : null;
  if (a) {
    r.href = a.href;
    // A link that acts by script (Rails/Turbo methods, confirms, handlers, pings), or an
    // interactive element inside the anchor, is no plain navigation.
    r.linkScripted = ['data-method', 'data-turbo-method', 'data-confirm', 'data-turbo-confirm', 'data-remote', 'onclick', 'ping']
      .some(n => a.hasAttribute(n)) || (el !== a && !!el.closest && el.matches('button, input, [role=button], [role=menuitem], [role=checkbox], [role=switch]'));
  }
  r.inList = !!(el.closest && el.closest('li, article, nav, aside, header, footer, [role=list], [role=listitem], [role=navigation], [role=feed], [role=article]'));
  const b = el.getBoundingClientRect();
  r.rect = {x: b.x, y: b.y, w: b.width, h: b.height};
  const cs = getComputedStyle(el);
  r.visible = b.width > 0 && b.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none' && parseFloat(cs.opacity || '1') > 0;
  return r;
}`

type describeResult struct {
	Connected    bool    `json:"connected"`
	Tag          string  `json:"tag"`
	Type         string  `json:"type"`
	Autocomplete string  `json:"autocomplete"`
	Masked       bool    `json:"masked"`
	Editable     bool    `json:"editable"`
	LinkScripted bool    `json:"linkScripted"`
	Hidden       int     `json:"hidden"`
	InList       bool    `json:"inList"`
	NameAttr     string  `json:"nameAttr"`
	ID           string  `json:"id"`
	Disabled     bool    `json:"disabled"`
	Label        string  `json:"label"`
	Value        *string `json:"value"`
	InForm       bool    `json:"inForm"`
	FormAction   string  `json:"formAction"`
	FormMethod   string  `json:"formMethod"`
	FormTarget   string  `json:"formTarget"`
	SubmitChange bool    `json:"submitOnChange"`
	Fields       []struct {
		Tag, Type, Autocomplete, Name, ID, Label string
	} `json:"fields"`
	Nearby  string `json:"nearby"`
	Href    string `json:"href"`
	Rect    Rect   `json:"rect"`
	Visible bool   `json:"visible"`
}

// Resolve finds a ref's element in the live page and describes it.
func (p *Page) Resolve(ctx context.Context, ref string) (Element, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.resolve(ctx, ref)
}

func (p *Page) resolve(ctx context.Context, ref string) (Element, error) {
	e, err := p.entry(ctx, ref)
	if err != nil {
		return Element{}, err
	}
	obj, err := p.objectFor(ctx, e)
	if err != nil {
		return Element{}, err
	}
	var d describeResult
	if err := p.callOn(ctx, e.Session, obj, describeJS, nil, &d); err != nil {
		if errors.Is(err, ErrTimeout) {
			return Element{}, err
		}
		return Element{}, ErrStaleRef
	}
	if !d.Connected {
		return Element{}, ErrStaleRef
	}
	filled := p.inFilledForm(ctx, e, obj)
	el := Element{Ref: ref, Role: e.Role, Name: e.Name, Tag: d.Tag, InputType: d.Type, Autocomplete: d.Autocomplete,
		NameAttr: d.NameAttr, IDAttr: d.ID, Label: d.Label, Disabled: d.Disabled, Visible: d.Visible, InForm: d.InForm,
		FormMethod: d.FormMethod, FormTarget: capRunes(d.FormTarget, 60), SubmitOnChange: d.SubmitChange, Editable: d.Editable, LinkScripted: d.LinkScripted, InList: d.InList, FormHidden: d.Hidden, FilledForm: filled, FrameID: e.Frame, FrameURL: e.FrameURL, Loader: e.Loader, Backend: e.Backend, Box: d.Rect}
	// The accessible role and name now, not as of the snapshot.
	var ax struct {
		Nodes []*axNode `json:"nodes"`
	}
	if p.call(ctx, e.Session, "Accessibility.getPartialAXTree", map[string]any{"backendNodeId": e.Backend, "fetchRelatives": false}, &ax) == nil {
		for _, n := range ax.Nodes {
			if n.Backend == e.Backend && !n.Ignored {
				el.Role, el.Name = n.role(), n.name()
			}
		}
	}
	el.Name = capRunes(RedactCards(el.Name), 200)
	el.Secret = SecretKind(Field{Tag: d.Tag, Type: d.Type, Autocomplete: d.Autocomplete, Name: d.NameAttr, ID: d.ID,
		Label: firstNonEmpty(d.Label, el.Name), Role: el.Role, Masked: d.Masked})
	if el.Secret == SecretNone && p.secretSet()[nodeKey{frame: e.Frame, backend: e.Backend}] {
		el.Secret = SecretPassword
	}
	if d.Value != nil && !ValueHidden(el.Secret) && !LooksLikeCard(*d.Value) {
		el.Value = capRunes(*d.Value, 200)
	}
	el.NearbyText = capRunes(RedactCards(strings.Join(strings.Fields(d.Nearby), " ")), 500)
	el.Prices = Prices(strings.Join(strings.Fields(d.Nearby+" "+el.Name), " "))
	if d.FormAction != "" {
		h, path := HostPath(d.FormAction)
		el.FormAction = h + path
	}
	for _, f := range d.Fields {
		k := SecretKind(Field{Tag: f.Tag, Type: f.Type, Autocomplete: f.Autocomplete, Name: f.Name, ID: f.ID, Label: f.Label})
		el.FormFields = append(el.FormFields, FormField{Tag: f.Tag, Type: f.Type, Autocomplete: capRunes(f.Autocomplete, 60), Name: capRunes(f.Name, 60), Secret: k})
		el.FormPassword = el.FormPassword || k == SecretPassword
		el.FormCard = el.FormCard || k == SecretCard || k == SecretCardMeta || strings.Contains(strings.ToLower(f.Autocomplete), "cc-")
	}
	if d.Href != "" {
		el.LinkHost, el.LinkPath = HostPath(d.Href)
		el.LinkURL = d.Href
	}
	frames, main, err := p.frames(ctx)
	if err == nil {
		if f := frames[e.Frame]; f != nil {
			el.FrameOrigin = f.Origin
		}
		el.TopFrame = e.Frame == main
	}
	if off, err := p.frameOffset(ctx, e); err == nil {
		el.Box.X += off.X
		el.Box.Y += off.Y
	}
	el.Fingerprint = Fingerprint(el.FrameID, el.Backend, el.Role, el.Name, el.FrameURL, el.FormAction, el.FormMethod, el.FormTarget)
	return el, nil
}

// Fingerprint is an element's identity for re-validating an approval: frame,
// backend node, role, name, the document URL without the fragment, and what a
// submission does (the effective form action, method and target).
func Fingerprint(frame string, backend int64, role, name, docURL string, submit ...string) string {
	if i := strings.IndexByte(docURL, '#'); i >= 0 {
		docURL = docURL[:i]
	}
	h := sha256.New()
	for _, s := range append([]string{frame, itoa(backend), role, name, docURL}, submit...) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
