package browser

import (
	"context"
	"errors"
	"sync"

	"github.com/kinginu/mado/internal/browser/axtree"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/fill"
)

// Snapshotter turns the pinned tab into the accessibility-tree text the model reads,
// with element refs, and resolves a ref back to its node (DESIGN §36.4). The shipped
// provider is internal/browser/axtree (Accessibility.getFullAXTree and DOM over CDP,
// DESIGN §36.21); agent-browser is pinned and runnable but not used for it. Owned by
// the actions track.
type Snapshotter interface {
	// Snapshot returns the tree as text with refs ("e12"), secret fields redacted.
	Snapshot(ctx context.Context, opt SnapshotOptions) (Snapshot, error)
	// Resolve finds the element of a ref in the latest snapshot; ErrStaleRef when it
	// is gone. The Target carries what the classifier needs.
	Resolve(ctx context.Context, ref string) (Target, error)
}

// PageContexter is implemented by the shipped Snapshotter: the page an action runs
// on, for the classifier.
type PageContexter interface {
	PageContext(ctx context.Context) (PageContext, error)
}

// SnapshotOptions are the options of a look at the page's tree.
type SnapshotOptions struct {
	InteractiveOnly bool   // only elements that take input
	Scope           string // a ref or CSS selector to start from; "" = the whole page
	MaxChars        int    // cap (Limits.SnapshotChars)
	Ceiling         int    // cap of a tree not condensed to MaxChars (LookCeiling); 0 = MaxChars
}

// Snapshot is one tree.
type Snapshot struct {
	Text      string // the tree; the caller wraps it as untrusted
	Refs      int    // how many refs it names
	Truncated bool
	URL       string
	Title     string
}

// ErrStaleRef: the ref is not in the current snapshot (take a new one).
var ErrStaleRef = errStr("browser: stale element ref")

type errStr string

func (e errStr) Error() string { return string(e) }

// NewSnapshotter builds the snapshot provider for the tab: the AX-tree provider of
// package axtree, shared with NewActor for the same connection and tab (refs are
// common to both). agentBrowser is accepted for the seam's signature and not used.
func NewSnapshotter(conn cdp.Conn, tab Tab, agentBrowser string) Snapshotter {
	return providerFor(conn, tab.ID)
}

// --- the shared provider

type provKey struct {
	conn cdp.Conn
	tab  string
}

var (
	provMu    sync.Mutex
	providers = map[provKey]*provider{}
)

// ProviderOptions tune the provider of a connection and tab; set them with
// ConfigureProvider before the first call.
type ProviderOptions = axtree.Options

// TabIDs is the short tab-id registry shared by the provider, the panel and the log.
type TabIDs = axtree.TabIDs

// SecretNode is a filled secret element for ProviderOptions.Secrets.
type SecretNode = axtree.SecretNode

// SecretNodesOf adapts the fill track's secret nodes to ProviderOptions.Secrets.
func SecretNodesOf(s fill.SecretNodes) func(targetID string) []SecretNode {
	return func(targetID string) []SecretNode {
		var out []SecretNode
		for _, n := range s.SecretNodes(targetID) {
			out = append(out, SecretNode{FrameID: n.FrameID, Backend: n.BackendNodeID})
		}
		return out
	}
}

// ConfigureProvider sets the options of the provider for conn and tab (the tab
// switch callback, dialog handling, timeouts).
func ConfigureProvider(conn cdp.Conn, tabID string, opt ProviderOptions) {
	p := providerFor(conn, tabID)
	p.mu.Lock()
	p.opt = opt
	p.mu.Unlock()
}

func providerFor(conn cdp.Conn, tabID string) *provider {
	provMu.Lock()
	defer provMu.Unlock()
	k := provKey{conn: conn, tab: tabID}
	if p, ok := providers[k]; ok {
		return p
	}
	p := &provider{conn: conn, tabID: tabID, target: tabID}
	providers[k] = p
	go func() {
		<-conn.Done()
		provMu.Lock()
		delete(providers, k)
		provMu.Unlock()
		p.close()
	}()
	return p
}

// provider adapts an axtree.Page to Snapshotter, Actor and PageContexter. It
// attaches lazily, on its first call, with that call's context.
type provider struct {
	conn  cdp.Conn
	tabID string // the tab it was made for (its key)
	opt   axtree.Options

	mu     sync.Mutex
	page   *axtree.Page
	target string // the tab to attach to on first use
}

func (p *provider) get(ctx context.Context) (*axtree.Page, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.page != nil {
		return p.page, nil
	}
	pg, err := axtree.New(ctx, p.conn, p.target, p.opt)
	if err != nil {
		return nil, mapErr(err)
	}
	p.page = pg
	return pg, nil
}

// Repin moves the provider to another tab without calling OnSwitch (the worker's
// own tab switch, or the pinned tab closed).
func (p *provider) Repin(ctx context.Context, targetID string) error {
	p.mu.Lock()
	pg := p.page
	if pg == nil {
		p.target = targetID
	}
	p.mu.Unlock()
	if pg == nil {
		return nil
	}
	return mapErr(pg.Repin(ctx, targetID))
}

// PinnedTarget is the provider's tab, after any command in flight finished.
func (p *provider) PinnedTarget() string {
	p.mu.Lock()
	pg, t := p.page, p.target
	p.mu.Unlock()
	if pg == nil {
		return t
	}
	return pg.TargetID()
}

// Repinner is implemented by the shipped provider (NewSnapshotter, NewActor).
type Repinner interface {
	Repin(ctx context.Context, targetID string) error
	PinnedTarget() string
}

func (p *provider) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.page != nil {
		p.page.Close()
		p.page = nil
	}
}

func (p *provider) Snapshot(ctx context.Context, opt SnapshotOptions) (Snapshot, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	max := opt.MaxChars
	if max <= 0 {
		max = DefaultLimits.SnapshotChars
	}
	s, err := pg.Snapshot(ctx, axtree.SnapOptions{Interactive: opt.InteractiveOnly, Scope: opt.Scope, MaxChars: max, Ceiling: opt.Ceiling})
	if err != nil {
		return Snapshot{}, mapErr(err)
	}
	return Snapshot{Text: s.Text, Refs: s.Refs, Truncated: s.Truncated, URL: s.State.URL, Title: s.State.Title}, nil
}

func (p *provider) Resolve(ctx context.Context, ref string) (Target, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return Target{}, err
	}
	el, err := pg.Resolve(ctx, ref)
	if err != nil {
		return Target{}, mapErr(err)
	}
	return targetOf(el), nil
}

func (p *provider) PageContext(ctx context.Context) (PageContext, error) {
	pg, err := p.get(ctx)
	if err != nil {
		return PageContext{}, err
	}
	st, err := pg.State(ctx)
	if err != nil {
		return PageContext{}, mapErr(err)
	}
	return PageContext{URL: st.URL, Host: st.Host, Title: st.Title, Lang: st.Lang, DocumentID: st.Loader}, nil
}

// targetOf converts the provider's element to the shared Target.
func targetOf(el axtree.Element) Target {
	t := Target{Ref: el.Ref, Role: el.Role, Name: el.Name, Tag: el.Tag, InputType: el.InputType, Autocomplete: el.Autocomplete,
		Value: el.Value, NearbyText: el.NearbyText, FormAction: el.FormAction, FormMethod: el.FormMethod, FrameOrigin: el.FrameOrigin,
		BackendNode: el.Backend, Fingerprint: el.Fingerprint, NameAttr: el.NameAttr, IDAttr: el.IDAttr, Label: el.Label,
		Secret: el.Secret, Disabled: el.Disabled, Visible: el.Visible, InForm: el.InForm, FormPassword: el.FormPassword,
		FormCard: el.FormCard, Prices: el.Prices, TopFrame: el.TopFrame, FrameID: el.FrameID, DocumentID: el.Loader,
		LinkHost: el.LinkHost, LinkPath: el.LinkPath, Box: Rect(el.Box), FormTarget: el.FormTarget, SubmitOnChange: el.SubmitOnChange, FilledForm: el.FilledForm, LinkURL: el.LinkURL,
		LinkScripted: el.LinkScripted, InList: el.InList, FormHidden: el.FormHidden, Editable: el.Editable}
	if el.LinkHost != "" {
		t.Href = el.LinkHost + el.LinkPath // what the classifier and the gate read: never the query
	}
	for _, f := range el.FormFields {
		t.FormFields = append(t.FormFields, FormField{Tag: f.Tag, InputType: f.Type, Autocomplete: f.Autocomplete, Name: f.Name, Secret: f.Secret})
	}
	return t
}

// KeyTarget implements KeyResolver.
func (p *provider) KeyTarget(ctx context.Context, ref, key string) (focus, effect *Target, err error) {
	pg, err := p.get(ctx)
	if err != nil {
		return nil, nil, err
	}
	kt, err := pg.KeyTarget(ctx, ref, key)
	if err != nil {
		return nil, nil, mapErr(err)
	}
	if kt.Focus != nil {
		t := targetOf(*kt.Focus)
		focus = &t
	}
	if kt.Effect != nil {
		t := targetOf(*kt.Effect)
		effect = &t
	}
	return focus, effect, nil
}

// mapErr turns the provider's errors into the package's.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, axtree.ErrStaleRef):
		return ErrStaleRef
	}
	return err
}
