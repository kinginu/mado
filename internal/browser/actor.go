package browser

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/kinginu/mado/internal/browser/axtree"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/proto"
)

// Actor performs the model's actions on the pinned tab (DESIGN §36.7). It acts; it
// does not decide: the worker's action handler resolves the target, asks the
// Classifier and checks the control state before calling it, and marks the context
// with GateCleared; a mutating method refuses a context without that mark. Owned by
// the actions track (the axtree provider, DESIGN §36.21).
type Actor interface {
	Open(ctx context.Context, url string) (PageInfo, error)
	Click(ctx context.Context, t Target) (PageInfo, error)
	Fill(ctx context.Context, t Target, text string) (PageInfo, error)  // replaces the value
	Type(ctx context.Context, t Target, text string) (PageInfo, error)  // types at the caret
	Press(ctx context.Context, t *Target, key string) (PageInfo, error) // nil t: the focused element
	Select(ctx context.Context, t Target, values []string) (PageInfo, error)
	Scroll(ctx context.Context, t *Target, dx, dy int) (PageInfo, error)
	Wait(ctx context.Context, w WaitSpec) (PageInfo, error)
	Back(ctx context.Context) (PageInfo, error)
	Tabs(ctx context.Context, op TabOp) ([]Tab, error)
	// Read returns the main text of the page as light text, from offset, at most max runes.
	Read(ctx context.Context, offset, max int) (ReadResult, error)
	Screenshot(ctx context.Context, full bool) ([]byte, string, error) // bytes, MIME
	// Crop is a JPEG of the target and its surroundings for an approval card.
	Crop(ctx context.Context, t Target) ([]byte, error)
}

// Tab is one page target.
type Tab struct {
	ID     string `json:"id"`
	Host   string `json:"host"`
	Title  string `json:"title"`
	Active bool   `json:"active"`
}

// TabOp is the tabs action's operation.
type TabOp struct {
	Op  string `json:"op"` // list, switch, close, new
	ID  string `json:"id,omitempty"`
	URL string `json:"url,omitempty"`
}

// WaitSpec is the wait action's input: one of them.
type WaitSpec struct {
	Text   string `json:"text,omitempty"` // until the text appears
	Ref    string `json:"ref,omitempty"`  // until the element is visible
	Load   bool   `json:"load,omitempty"` // until the load event
	Millis int    `json:"ms,omitempty"`   // a plain wait, at most 10 s
	// Added by the actions track.
	Gone bool   `json:"gone,omitempty"` // with Ref: until the element is gone or hidden
	URL  string `json:"url,omitempty"`  // until the page's host and path contain it
}

// PageInfo is the page after an action.
type PageInfo struct {
	URL   string `json:"-"` // the worker's only; the model gets Host and Path
	Host  string `json:"host"`
	Path  string `json:"path"`
	Title string `json:"title"`

	// What the action did (added by the actions track).
	Navigated  bool     `json:"navigated,omitempty"` // a new document
	Loading    bool     `json:"loading,omitempty"`   // the load did not finish in time
	NewTabs    []Tab    `json:"new_tabs,omitempty"`  // pages opened by the page (not switched to)
	Dialogs    []string `json:"dialogs,omitempty"`   // dialog types handled (alert, confirm, …)
	Downloads  []string `json:"downloads,omitempty"` // file names of downloads that began
	Appeared   []string `json:"-"`                   // new interactive elements as snapshot lines (page text)
	Notes      []string `json:"notes,omitempty"`     // fixed notes: a modal dialog, a bot check, a PDF
	DocumentID string   `json:"-"`
}

// ReadResult is the read action's page of text (browser_look mode text).
type ReadResult struct {
	Text       string `json:"text"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset,omitempty"` // 0 = the end
	Total      int    `json:"total"`
}

// ActionResult is what the worker puts into browser_result.data for an action.
type ActionResult struct {
	Page    PageInfo        `json:"page"`
	Text    string          `json:"text,omitempty"` // snapshot or read text, wrapped by the hub
	Extra   json.RawMessage `json:"extra,omitempty"`
	Changed bool            `json:"changed,omitempty"` // the page navigated
}

// Errors of the shipped Actor, mapped to result codes by ResultCode.
var (
	ErrSecretField = axtree.ErrSecretField // typing into a password or card field
	ErrTimeout     = axtree.ErrTimeout     // a wait or a CDP call ran out of time
	ErrBadURL      = axtree.ErrBadURL      // not http(s)
	ErrNotVisible  = axtree.ErrNotVisible
	ErrDisabled    = axtree.ErrDisabled
	ErrNoOption    = axtree.ErrNoOption
	ErrNoTab       = axtree.ErrNoTab
	ErrBadKey      = axtree.ErrBadKey
	ErrBadScope    = axtree.ErrBadScope
	ErrNotCleared  = errStr("browser: a mutating action ran without the gate's clearance")
	ErrFocusMoved  = axtree.ErrFocusMoved    // the focus is not on the element the gate cleared
	ErrUnguarded   = axtree.ErrUnguarded     // the page loaded before the key guard
	ErrGuardFailed = axtree.ErrGuardFailed   // a frame could not be guarded
	ErrKeyAborted  = axtree.ErrKeyAborted    // the key was stopped and released
	ErrBadText     = axtree.ErrBadText       // a tab, or a line break for a single-line field
	ErrNotSelect   = axtree.ErrNotSelectable // select on something else
	ErrNotEditable = axtree.ErrNotEditable   // typing into something that is not a text field
	ErrShortcut    = axtree.ErrShortcut      // a browser shortcut the model may not press
)

// KeyResolver resolves what a key reaches, for the gate (the shipped Snapshotter):
// focus has the keyboard focus at dispatch (ref focused first when given; nil:
// nothing), effect is what Enter or Space activates (nil: nothing).
type KeyResolver interface {
	KeyTarget(ctx context.Context, ref, key string) (focus, effect *Target, err error)
}

// OptionRefused: select reached an option the classifier holds back; the model
// clicks it, which asks the owner.
type OptionRefused struct {
	Name    string
	Verdict Verdict
}

func (e *OptionRefused) Error() string { return "browser: the option needs the owner's approval" }

type keyExpectKey struct{}
type keyExpect struct{ focus, effect *Target }

// WithKeyExpect binds a key press to the elements the gate classified: the shipped
// Actor's Press refuses the key when, just before the dispatch, another element has
// the focus or Enter/Space would activate another element.
func WithKeyExpect(ctx context.Context, focus, effect *Target) context.Context {
	return context.WithValue(ctx, keyExpectKey{}, keyExpect{focus, effect})
}

type focusKey struct{}

// WithFocus carries, for the gate, the element that has the focus when a key is
// pressed (the worker resolves it with KeyResolver).
func WithFocus(ctx context.Context, t *Target) context.Context {
	return context.WithValue(ctx, focusKey{}, t)
}

// FocusOf is the element WithFocus carries (nil: none).
func FocusOf(ctx context.Context) *Target { t, _ := ctx.Value(focusKey{}).(*Target); return t }

// Activates reports whether a key is Enter or Space, with any modifiers.
func Activates(key string) bool {
	kc, _ := axtree.ClassifyKey(key)
	return kc == axtree.KeyEnter || kc == axtree.KeySpace
}

// IsAccessKey reports whether a key is an access-key chord (Alt with a character).
func IsAccessKey(key string) bool {
	kc, _ := axtree.ClassifyKey(key)
	return kc == axtree.KeyAccess
}

// IsEnter reports whether a key is Enter (any spelling, with any modifiers).
func IsEnter(key string) bool {
	kc, _ := axtree.ClassifyKey(key)
	return kc == axtree.KeyEnter
}

type classifierKey struct{}

// WithOptionCheck makes Select ask cls about each option before clicking it (with the
// page of pc); without it the default classifier asks.
func WithOptionCheck(ctx context.Context, cls Classifier, pc PageContext) context.Context {
	return context.WithValue(ctx, classifierKey{}, optionCheck{cls, pc})
}

type optionCheck struct {
	cls Classifier
	pc  PageContext
}

// CoveredError says another element covers the target (Cover is page text).
type CoveredError = axtree.CoveredError

// NavError is a failed navigation (Code is Chromium's net error name).
type NavError = axtree.NavError

// ResultCode maps an Actor or Snapshotter error to a browser_result code and a
// fixed message (never page content).
func ResultCode(err error) (code, message string) {
	var cov *CoveredError
	var nav *NavError
	switch {
	case err == nil:
		return proto.BrowserOK, ""
	case errors.Is(err, ErrStaleRef):
		return proto.BrowserStaleRef, "the element ref is stale: take a new snapshot"
	case errors.As(err, new(*OptionRefused)):
		return proto.BrowserRefused, "the option you named would need the owner's approval: open the list and click the option with browser_act do click, which asks the owner"
	case errors.Is(err, ErrFocusMoved):
		return proto.BrowserStaleRef, "the keyboard focus is not on the element this action was checked for (the page moved it); take a new snapshot and name the field with ref"
	case errors.Is(err, ErrUnguarded):
		return proto.BrowserRefused, "this page loaded before mado could guard its keys (or replaced its document): open it again with browser_open, or use browser_act do type"
	case errors.Is(err, ErrGuardFailed):
		return proto.BrowserRefused, "mado could not guard every frame of the page for this key, so it was not pressed; look at the page again and retry, or use browser_act do type"
	case errors.Is(err, ErrKeyAborted):
		return proto.BrowserRefused, "the page did not take the key in time and it was released; look at the page again before retrying"
	case errors.Is(err, ErrBadText):
		return proto.BrowserBadRequest, "text may not contain tabs, and line breaks only in multi-line fields: to submit, call browser_act do press with key Enter and the field's ref"
	case errors.Is(err, ErrShortcut):
		return proto.BrowserRefused, "that key combination is a browser shortcut (or an access key inside a frame) and is refused; editing chords (Control+A, C, X, Z, Y, arrows, Home, End, Backspace, Delete) are allowed"
	case errors.Is(err, ErrNotEditable):
		return proto.BrowserBadRequest, "browser_act do type and fill take the ref of the text field itself (an input, a textarea or an editable area), not of a form or a container"
	case errors.Is(err, ErrNotSelect):
		return proto.BrowserBadRequest, "browser_act do select works on a select, combobox or listbox only; click other elements"
	case errors.Is(err, ErrSecretField):
		return proto.BrowserSecretField, "this is a password or card field: the model may not type into it"
	case errors.Is(err, context.Canceled):
		return proto.BrowserCancelled, "the owner stopped this turn; the action may or may not have reached the page: take a new snapshot"
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return proto.BrowserTimeout, "the browser did not answer in time; element refs may be stale"
	case errors.Is(err, ErrBadURL):
		return proto.BrowserRefused, "only http and https pages can be opened"
	case errors.Is(err, ErrNotCleared):
		return proto.BrowserRefused, "the action was not cleared by the gate"
	case errors.As(err, &cov):
		return proto.BrowserBadRequest, "another element covers the target: close or scroll past it, then look again"
	case errors.As(err, &nav):
		return proto.BrowserInternal, "the page could not be loaded: " + nav.Code
	case errors.Is(err, ErrNotVisible):
		return proto.BrowserBadRequest, "the element is not visible"
	case errors.Is(err, ErrDisabled):
		return proto.BrowserBadRequest, "the element is disabled"
	case errors.Is(err, ErrNoOption):
		return proto.BrowserBadRequest, "no option matches"
	case errors.Is(err, ErrNoTab):
		return proto.BrowserBadRequest, "no such tab"
	case errors.Is(err, ErrBadKey):
		return proto.BrowserBadRequest, "unknown key"
	case errors.Is(err, ErrBadScope):
		return proto.BrowserBadRequest, "the scope matches nothing"
	case errors.Is(err, ErrNotImplemented):
		return proto.BrowserNotImplemented, ""
	}
	return proto.BrowserInternal, "the browser action failed"
}

// --- the gate's clearance

type clearedKey struct{}

// GateCleared marks ctx as cleared by the worker's gate for one action; the
// shipped Actor's mutating methods refuse a context without it.
func GateCleared(ctx context.Context) context.Context {
	return context.WithValue(ctx, clearedKey{}, true)
}

func cleared(ctx context.Context) bool { v, _ := ctx.Value(clearedKey{}).(bool); return v }

// NewActor builds the actor for the tab: the provider NewSnapshotter returns for the
// same connection and tab. agentBrowser is not used (DESIGN §36.21).
func NewActor(conn cdp.Conn, tab Tab, agentBrowser string) Actor { return providerFor(conn, tab.ID) }

func pageInfo(st axtree.State, ef axtree.Effect) PageInfo {
	pi := PageInfo{URL: st.URL, Host: st.Host, Path: st.Path, Title: st.Title, DocumentID: st.Loader,
		Navigated: ef.Navigated, Loading: ef.Loading || st.Loading, Dialogs: ef.Dialogs, Downloads: ef.Downloads, Appeared: ef.Appeared, Notes: ef.Notes}
	for _, t := range ef.NewTabs {
		pi.NewTabs = append(pi.NewTabs, Tab{ID: t.ID, Host: t.Host, Title: t.Title, Active: t.Active})
	}
	return pi
}

// act runs a mutating action after checking the clearance.
func (p *provider) act(ctx context.Context, fn func(pg *axtree.Page) (axtree.State, axtree.Effect, error)) (PageInfo, error) {
	if !cleared(ctx) {
		return PageInfo{}, ErrNotCleared
	}
	pg, err := p.get(ctx)
	if err != nil {
		return PageInfo{}, err
	}
	st, ef, err := fn(pg)
	if err != nil {
		return pageInfo(st, ef), mapErr(err)
	}
	return pageInfo(st, ef), nil
}

func (p *provider) Open(ctx context.Context, url string) (PageInfo, error) {
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Open(ctx, url) })
}

func (p *provider) Click(ctx context.Context, t Target) (PageInfo, error) {
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Click(ctx, t.Ref) })
}

func (p *provider) Fill(ctx context.Context, t Target, text string) (PageInfo, error) {
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Fill(ctx, t.Ref, text) })
}

func (p *provider) Type(ctx context.Context, t Target, text string) (PageInfo, error) {
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Type(ctx, t.Ref, text) })
}

func (p *provider) Press(ctx context.Context, t *Target, key string) (PageInfo, error) {
	ref := ""
	if t != nil {
		ref = t.Ref
	}
	var want *axtree.PressWant
	if ke, ok := ctx.Value(keyExpectKey{}).(keyExpect); ok {
		want = &axtree.PressWant{}
		if ke.focus != nil {
			want.FocusBackend, want.FocusFrame = ke.focus.BackendNode, ke.focus.FrameID
		}
		if ke.effect != nil {
			want.EffectBackend, want.EffectFrame = ke.effect.BackendNode, ke.effect.FrameID
		}
	}
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Press(ctx, ref, key, want) })
}

func (p *provider) Select(ctx context.Context, t Target, values []string) (PageInfo, error) {
	oc, _ := ctx.Value(classifierKey{}).(optionCheck)
	if oc.cls == nil {
		oc.cls = NewClassifier()
	}
	gctx := axtree.WithOptionGuard(ctx, func(el axtree.Element) error {
		ot := targetOf(el)
		if v := oc.cls.Classify(Action{Kind: ActClick}, &ot, oc.pc); v.Class != ClassNone {
			return &OptionRefused{Name: ot.Name, Verdict: v}
		}
		return nil
	})
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Select(gctx, t.Ref, values) })
}

func (p *provider) Scroll(ctx context.Context, t *Target, dx, dy int) (PageInfo, error) {
	ref := ""
	if t != nil {
		ref = t.Ref
	}
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Scroll(ctx, ref, dx, dy) })
}

func (p *provider) Back(ctx context.Context) (PageInfo, error) {
	return p.act(ctx, func(pg *axtree.Page) (axtree.State, axtree.Effect, error) { return pg.Back(ctx) })
}

func (p *provider) Wait(ctx context.Context, w WaitSpec) (PageInfo, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return PageInfo{}, err
	}
	st, err := pg.Wait(ctx, axtree.WaitFor{Text: w.Text, Ref: w.Ref, Gone: w.Gone, URL: w.URL, Load: w.Load,
		Delay: time.Duration(w.Millis) * time.Millisecond})
	return pageInfo(st, axtree.Effect{}), mapErr(err)
}

func (p *provider) Tabs(ctx context.Context, op TabOp) ([]Tab, error) {
	if op.Op != "list" && op.Op != "" && !cleared(ctx) {
		return nil, ErrNotCleared
	}
	pg, err := p.get(ctx)
	if err != nil {
		return nil, err
	}
	ts, err := pg.Tabs(ctx, op.Op, op.ID, op.URL)
	if err != nil {
		return nil, mapErr(err)
	}
	out := []Tab{}
	for _, t := range ts {
		out = append(out, Tab{ID: t.ID, Host: t.Host, Title: t.Title, Active: t.Active})
	}
	return out, nil
}

func (p *provider) Read(ctx context.Context, offset, max int) (ReadResult, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return ReadResult{}, err
	}
	r, err := pg.Read(ctx, offset, max)
	if err != nil {
		return ReadResult{}, mapErr(err)
	}
	return ReadResult{Text: r.Text, Offset: r.Offset, NextOffset: r.NextOffset, Total: r.Total}, nil
}

func (p *provider) Screenshot(ctx context.Context, full bool) ([]byte, string, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return nil, "", err
	}
	b, mime, err := pg.Screenshot(ctx, full)
	return b, mime, mapErr(err)
}

func (p *provider) Crop(ctx context.Context, t Target) ([]byte, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return nil, err
	}
	b, err := pg.Crop(ctx, t.Ref)
	return b, mapErr(err)
}

// PageState is the shipped Actor's current page (for results of non-page actions).
func (p *provider) PageState(ctx context.Context) (PageInfo, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return PageInfo{}, err
	}
	st, err := pg.State(ctx)
	return pageInfo(st, axtree.Effect{}), mapErr(err)
}

// SecretValues are the values the worker scrubs from every page-derived string of a
// result (titles, paths, dialogs, tab titles, download names, error texts).
func (p *provider) SecretValues(ctx context.Context) []string {
	pg, err := p.get(ctx)
	if err != nil {
		return nil
	}
	return pg.SecretValues(ctx)
}

// ScrubValues replaces each value in text with "[hidden]".
func ScrubValues(text string, vals []string) string { return axtree.ScrubValues(text, vals) }
