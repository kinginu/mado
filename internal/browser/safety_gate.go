package browser

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser/axtree"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
)

// The worker's gate in pure form (DESIGN §36.22): the control state, secret fields,
// the classifier, the approval's fingerprint and the session's action cap, decided
// before the Actor is called. The worker's browser_gate.go wraps it; the hub's tests
// drive the same code over fake pages.

// GateInput is one action as the worker sees it just before running it. Target is
// the live resolution of the ref (nil for actions without one); Page the live page.
type GateInput struct {
	BrowserSessionID string
	TabID            string
	Control, Busy    string
	Action           Action
	Target           *Target
	// Focus is, for a press, the element that has the keyboard focus at
	// dispatch (Target is then what Enter or Space activates, else Focus).
	Focus    *Target
	Page     PageContext
	Approved *proto.BrowserApproved
	// Lists are the session's domain lists: a link leaving them is classified other.
	Lists DomainLists
	// MaxActions caps the browser session's actions (0 = Gate.MaxPerSession).
	MaxActions int
	// The navigation rule (DESIGN §36.26): on with AskNewSites, Sites sanctioned.
	AskNewSites bool
	Sites       Sites
	// AfterUpload: an approved upload on this tab and document is recent; it covers
	// the plain submission of a form with a file field (no second card).
	AfterUpload bool
}

// GateDecision says whether the action runs; when not, Code is the result's code and
// Message its fixed text, and Pending what the approval card needs (without the crop).
type GateDecision struct {
	Run         bool
	Code        string
	Message     string
	Verdict     Verdict
	Fingerprint string
	Pending     *proto.BrowserPending
	ApprovalID  string // the approval this run consumes
}

// Gate keeps the approvals already used (each runs once) and the actions per browser
// session. Safe for concurrent use.
type Gate struct {
	MaxPerSession int // 0 = DefaultLimits.ActionsPerSession

	mu     sync.Mutex
	used   map[string]time.Time
	counts map[string]int
	now    func() time.Time
}

// NewGate returns an empty gate.
func NewGate() *Gate {
	return &Gate{used: map[string]time.Time{}, counts: map[string]int{}, now: time.Now}
}

// Fixed texts of the gate's refusals (the model reads them; they carry no page content).
const (
	MsgOwnerControl = prompts.BrowserGateOwnerControl
	MsgPaused       = prompts.BrowserGatePaused
	MsgPassword     = prompts.BrowserGatePassword
	MsgOTP          = prompts.BrowserGateOTP
	MsgCard         = prompts.BrowserGateCard
	MsgNavigated    = prompts.BrowserGateNavigated
	MsgStaleRef     = prompts.BrowserGateStaleRef
	MsgUsed         = prompts.BrowserGateUsed
	MsgLimit        = prompts.BrowserGateLimit
	MsgNeedsApprove = prompts.BrowserGateNeedsApprove
	MsgBadAction    = prompts.BrowserGateBadAction
)

// Check decides one action. cls is the classifier to ask (the worker's, replaceable).
func (g *Gate) Check(cls Classifier, in GateInput) GateDecision {
	a := in.Action
	known := false
	for _, k := range Actions {
		known = known || k == a.Kind
	}
	if !known {
		return GateDecision{Code: proto.BrowserBadRequest, Message: MsgBadAction}
	}
	// The owner's own file choice in the panel, approved on a card: it runs in human
	// control, once (there is no model fingerprint to match).
	if a.Kind == ActUpload && a.Person && in.Approved != nil && in.Control == proto.ControlHuman && in.Busy == "" {
		v := Verdict{Class: ClassOther, Reason: ReasonUpload}
		if !g.fits(in.BrowserSessionID, in.MaxActions) {
			return GateDecision{Code: proto.BrowserLimit, Message: MsgLimit, Verdict: v}
		}
		if in.Approved.ApprovalID == "" || !g.consume(in.Approved.ApprovalID) {
			return GateDecision{Code: proto.BrowserRefused, Message: MsgUsed, Verdict: v}
		}
		if !g.reserve(in.BrowserSessionID, in.MaxActions) {
			return GateDecision{Code: proto.BrowserLimit, Message: MsgLimit, Verdict: v}
		}
		return GateDecision{Run: true, Verdict: v, ApprovalID: in.Approved.ApprovalID}
	}
	// The control state: an approved action may run while its approval paused the
	// browser, never while the owner has control or a credential is being filled.
	switch {
	case in.Control == proto.ControlHuman:
		return GateDecision{Code: proto.BrowserOwnerControl, Message: MsgOwnerControl}
	case in.Busy != "" || in.Control == proto.ControlPaused && in.Approved == nil:
		return GateDecision{Code: proto.BrowserPaused, Message: MsgPaused}
	case in.Control != proto.ControlAgent && in.Control != proto.ControlPaused:
		return GateDecision{Code: proto.BrowserPaused, Message: MsgPaused}
	}
	if !g.fits(in.BrowserSessionID, in.MaxActions) {
		return GateDecision{Code: proto.BrowserLimit, Message: MsgLimit}
	}
	// A tab on a site the owner has not sanctioned is not acted upon or read: only
	// going back, another tab or a sanctioned site gets out of it.
	if in.AskNewSites && !in.Sites.AllowsURL(in.Page.URL) && !leavesPage(a) {
		host := in.Page.Host
		if host == "" {
			host = hostOfURL(in.Page.URL)
		}
		p := &proto.BrowserPending{Class: string(ClassOther), Reason: ReasonNewSite, Host: host, NavURL: in.Page.URL,
			NavSite: SiteOfURL(in.Page.URL), NavFrom: "redirect"}
		return GateDecision{Code: proto.BrowserNewSite, Message: MsgNewSite(host), Verdict: Verdict{Class: ClassOther, Reason: ReasonNewSite},
			Pending: p}
	}
	if !a.Kind.Mutating() {
		if !g.reserve(in.BrowserSessionID, in.MaxActions) {
			return GateDecision{Code: proto.BrowserLimit, Message: MsgLimit}
		}
		return GateDecision{Run: true}
	}
	v := cls.Classify(a, in.Target, in.Page)
	if (a.Kind == ActFill || a.Kind == ActType) && in.Target != nil {
		if sv, secret := secretField(in.Target); secret {
			v = sv // a replaced classifier cannot make a secret field typeable
		}
	}
	if a.Kind == ActPress && in.Focus != nil {
		if kc, _ := axtree.ClassifyKey(a.Key); kc == axtree.KeyText || kc == axtree.KeySpace && textField(in.Focus) {
			if sv, secret := secretField(in.Focus); secret {
				v = sv // a character into a secret field, whichever element has the focus
			}
		}
	}
	switch v.Class {
	case ClassCredential:
		msg := MsgPassword
		if v.Reason == ReasonOTPField || v.Reason == ReasonPasskeyField {
			msg = MsgOTP
		}
		return GateDecision{Code: proto.BrowserSecretField, Message: msg, Verdict: v}
	case ClassRefused:
		if v.Reason == ReasonShortcut {
			return GateDecision{Code: proto.BrowserRefused, Message: ReasonText(v.Reason, "en"), Verdict: v}
		}
		return GateDecision{Code: proto.BrowserSecretField, Message: MsgCard, Verdict: v}
	}
	if v.Class == ClassNone && in.Target != nil && in.Target.Href != "" && linkish(in.Target) {
		if h := hostOfURL(in.Target.Href); h != "" && !listsAllow(in.Lists, h) {
			v = Verdict{Class: ClassOther, Reason: ReasonOffAllowlist}
		}
	}
	if in.AfterUpload && v.Class == ClassIrreversible && v.Reason == ReasonPostForm && in.Target != nil && formHasFile(in.Target) {
		v = Verdict{Reason: ReasonAfterUpload}
	}
	nav := newSiteNav(in)
	if nav != nil && v.Class == ClassNone {
		v = Verdict{Class: ClassOther, Reason: ReasonNewSite}
	}
	fp := ActionFingerprint(in.BrowserSessionID, in.TabID, a, in.Target, in.Page)
	if in.Approved == nil {
		if v.Class == ClassNone {
			if !g.reserve(in.BrowserSessionID, in.MaxActions) {
				return GateDecision{Code: proto.BrowserLimit, Message: MsgLimit, Verdict: v}
			}
			return GateDecision{Run: true, Verdict: v, Fingerprint: fp}
		}
		p := pendingOf(v, in, fp)
		if nav != nil { // approving the card also sanctions the destination's site
			p.NavURL, p.NavSite, p.NavFrom, p.NavFromHost = nav.URL, nav.Site, nav.From, nav.FromHost
		}
		return GateDecision{Code: proto.BrowserNeedsApproval, Message: MsgNeedsApprove, Verdict: v, Fingerprint: fp, Pending: p}
	}
	// An approval: exactly this action on exactly this page, once (whatever the
	// classifier says now).
	if in.Page.NavigatedSince || fpPage(fp) != fpPage(in.Approved.Fingerprint) {
		return GateDecision{Code: proto.BrowserNavigated, Message: MsgNavigated, Verdict: v, Fingerprint: fp}
	}
	if fp != in.Approved.Fingerprint {
		return GateDecision{Code: proto.BrowserStaleRef, Message: MsgStaleRef, Verdict: v, Fingerprint: fp}
	}
	if in.Approved.ApprovalID == "" || !g.consume(in.Approved.ApprovalID) {
		return GateDecision{Code: proto.BrowserRefused, Message: MsgUsed, Verdict: v, Fingerprint: fp}
	}
	if !g.reserve(in.BrowserSessionID, in.MaxActions) {
		return GateDecision{Code: proto.BrowserLimit, Message: MsgLimit, Verdict: v, Fingerprint: fp}
	}
	return GateDecision{Run: true, Verdict: v, Fingerprint: fp, ApprovalID: in.Approved.ApprovalID}
}

func (g *Gate) fits(bsid string, max int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.counts[bsid] < g.limit(max)
}

func (g *Gate) limit(max int) int {
	if max <= 0 {
		max = g.MaxPerSession
	}
	if max <= 0 {
		max = DefaultLimits.ActionsPerSession
	}
	return max
}

// reserve counts one action if it still fits (one locked step: concurrent calls
// cannot overshoot the cap).
func (g *Gate) reserve(bsid string, max int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.counts[bsid] >= g.limit(max) {
		return false
	}
	g.counts[bsid]++
	return true
}

// consume marks an approval used; false when it already was.
func (g *Gate) consume(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for k, at := range g.used {
		if now.Sub(at) > 24*time.Hour {
			delete(g.used, k)
		}
	}
	if _, ok := g.used[id]; ok {
		return false
	}
	g.used[id] = now
	return true
}

// Forget drops a browser session's count (it ended).
func (g *Gate) Forget(bsid string) {
	g.mu.Lock()
	delete(g.counts, bsid)
	g.mu.Unlock()
}

// formHasFile: the element's form has a file field.
func formHasFile(t *Target) bool {
	for _, f := range t.FormFields {
		if strings.EqualFold(f.InputType, "file") {
			return true
		}
	}
	return false
}

// MsgNewSite is the result while a tab is on a site not sanctioned for the chat.
func MsgNewSite(host string) string { return prompts.BrowserNewSite(ModelHost(host)) }

// leavesPage: actions that take the tab elsewhere without touching the page.
func leavesPage(a Action) bool {
	switch a.Kind {
	case ActBack, ActOpen:
		return true
	case ActTabs:
		return true // list, switch and close; new with a URL is judged as a navigation
	}
	return false
}

// navInfo is a model-originated navigation to a site not sanctioned for the chat.
type navInfo struct{ URL, Site, From, FromHost string }

// newSiteNav finds the navigation an action requests to an unsanctioned site: an
// opened URL (or one carried in its query, an open redirect), or a link or a form
// submission leaving the current page's site. nil when none, or the rule is off.
func newSiteNav(in GateInput) *navInfo {
	if !in.AskNewSites {
		return nil
	}
	a, t := in.Action, in.Target
	from := hostOfURL(in.Page.URL)
	check := func(raw, how string) *navInfo {
		if !in.Sites.AllowsURL(raw) {
			return &navInfo{URL: raw, Site: SiteOfURL(raw), From: how, FromHost: from}
		}
		for _, s := range EmbeddedSites(raw) {
			if !in.Sites.Allows(s) {
				return &navInfo{URL: raw, Site: s, From: how, FromHost: from}
			}
		}
		return nil
	}
	switch a.Kind {
	case ActOpen:
		return check(a.URL, "typed")
	case ActTabs:
		if a.URL != "" {
			return check(a.URL, "typed")
		}
		return nil
	case ActClick, ActPress, ActSelect:
	default:
		return nil
	}
	if t == nil {
		return nil
	}
	pageSite := SiteOfURL(in.Page.URL)
	activates := a.Kind == ActClick || a.Kind == ActPress && Activates(a.Key)
	if activates && linkish(t) && t.LinkHost != "" {
		raw := t.LinkURL
		if raw == "" {
			raw = "https://" + t.LinkHost + t.LinkPath
		}
		if Site(t.LinkHost) != pageSite || len(EmbeddedSites(raw)) > 0 {
			return check(raw, "link")
		}
		return nil
	}
	if (activates || a.Kind == ActSelect && t.SubmitOnChange) && t.FormAction != "" && (submitter(t) || a.Kind != ActClick) {
		raw := "https://" + t.FormAction
		if Site(hostOfURL(raw)) != pageSite {
			return check(raw, "form")
		}
	}
	return nil
}

func listsAllow(l DomainLists, host string) bool {
	if anyMatch(l.GlobalDeny, host) || anyMatch(l.Deny, host) {
		return false
	}
	if len(l.Allow) > 0 && !anyMatch(l.Allow, host) {
		return false
	}
	return len(l.SessionAllow) == 0 || anyMatch(l.SessionAllow, host)
}

func pendingOf(v Verdict, in GateInput, fp string) *proto.BrowserPending {
	p := &proto.BrowserPending{Class: string(v.Class), Reason: v.Reason, Host: in.Page.Host, Amount: v.Amount, Fingerprint: fp}
	if p.Host == "" {
		p.Host = hostOfURL(in.Page.URL)
	}
	p.Title, _ = CapRunes(oneLine(in.Page.Title), 200)
	p.Path, _ = CapRunes(urlPath(in.Page.URL), 200)
	if t := in.Target; t != nil {
		p.Label, _ = CapRunes(oneLine(t.Name), 200)
		p.Role = t.Role
	}
	switch in.Action.Kind {
	case ActUpload, ActDownload:
		if p.Label == "" {
			p.Label, _ = CapRunes(oneLine(in.Action.File), 200)
		}
	case ActPress:
		if p.Label == "" {
			p.Label = in.Action.Key
		}
	}
	return p
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// ActionFingerprint binds an approval to one action on one page: "v1:<page>:<element>".
// The page part hashes the browser session, the tab, the top frame's origin and path
// and the document (loader) id; the element part the action kind, the element's
// identity (Target.Fingerprint, else frame origin, backend node, role and name), the
// key, a link's target, a file's name and, for typing, a hash of the text.
func ActionFingerprint(bsid, tabID string, a Action, t *Target, p PageContext) string {
	origin, path := "", ""
	if u, err := url.Parse(p.URL); err == nil {
		origin = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		path = u.EscapedPath()
	}
	page := strings.Join([]string{bsid, tabID, origin, path, p.DocumentID}, "\x1f")
	id := ""
	if t != nil {
		id = t.Fingerprint
		if id == "" {
			id = fmt.Sprintf("%s\x1e%d\x1e%s\x1e%s\x1e%s", t.FrameOrigin, t.BackendNode, t.Role, t.Name, t.Ref)
		}
		id += "\x1e" + t.Href
	}
	text := ""
	if a.Kind == ActFill || a.Kind == ActType {
		s := sha256.Sum256([]byte(a.Text))
		text = hex.EncodeToString(s[:])
	}
	amount := ""
	if t != nil {
		amount = strings.Join(t.Prices, " ") // the amount the card shows
	}
	elem := strings.Join([]string{string(a.Kind), id, a.Key, a.File, text, a.URL, amount}, "\x1f")
	return "v1:" + short(page) + ":" + short(elem)
}

func short(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:10])
}

// fpPage is the page part of a fingerprint.
func fpPage(fp string) string {
	parts := strings.Split(fp, ":")
	if len(parts) != 3 {
		return ""
	}
	return parts[1]
}
