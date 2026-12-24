package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/approval"
	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// The browser tools (DESIGN §36.7). Owned by the safety-tools track: the handlers
// (policy, limits, control state, browser_action through browserAsk, approvals with
// the crop as the card's image, handoff, the action log, untrusted wrapping). The
// definitions below are the contract; their bytes must stay stable per release.

const (
	toolBrowserOpen    = toolname.BrowserOpen
	toolBrowserLook    = toolname.BrowserLook
	toolBrowserAct     = toolname.BrowserAct
	toolBrowserFiles   = toolname.BrowserFiles
	toolBrowserHandoff = toolname.BrowserHandoff
)

func browserDef(name, desc, schema string) messages.Tool {
	return messages.Tool{Name: name, Description: desc, InputSchema: json.RawMessage(schema)}
}

// browserToolDefs are the definitions, sorted by name.
var browserToolDefs = []messages.Tool{
	browserDef(toolBrowserAct, prompts.BrowserAct,
		`{"type":"object","properties":{"do":{"type":"string","enum":["click","type","fill","select","press","scroll","wait"]},"ref":{"type":"string"},"text":{"type":"string","maxLength":4000},"values":{"type":"array","items":{"type":"string"},"maxItems":20},"key":{"type":"string","maxLength":40},"dx":{"type":"integer"},"dy":{"type":"integer"},"load":{"type":"boolean"},"ms":{"type":"integer","maximum":10000}},"required":["do"],"additionalProperties":false}`),
	browserDef(toolBrowserFiles, prompts.BrowserFiles,
		`{"type":"object","properties":{"download":{"type":"string"},"upload":{"type":"string"}},"additionalProperties":false}`),
	browserDef(toolBrowserHandoff, prompts.BrowserHandoff,
		`{"type":"object","properties":{"reason":{"type":"string","maxLength":500}},"required":["reason"],"additionalProperties":false}`),
	browserDef(toolBrowserLook, prompts.BrowserLook,
		`{"type":"object","properties":{"mode":{"type":"string","enum":["inputs","tree","text","screenshot"]},"scope":{"type":"string"},"full":{"type":"boolean"}},"additionalProperties":false}`),
	browserDef(toolBrowserOpen, prompts.BrowserOpen,
		`{"type":"object","properties":{"url":{"type":"string","maxLength":2048},"back":{"type":"boolean"},"tab":{"type":"string","enum":["list","switch","close","new"]},"id":{"type":"string"}},"additionalProperties":false}`),
}

// Approval constants of browser actions (DESIGN §36.8 rule 2).
const (
	browserApprovalTTL     = 10 * time.Minute
	browserApprovalTimeout = 90 * time.Second
	browserNoteKind        = "browser"
	browserMaxUpload       = 8 << 20 // a file sent to the worker inside browser_action
	browserStartWait       = 90 * time.Second
	takeControlReason      = "the owner took control of the browser"
	browserStoppedReason   = "the browser was stopped"
	browserStopReason      = "the owner stopped the turn"
)

// browserSafety is the hub's in-memory safety state: per-turn counts, file choosers,
// the exfiltration tripwire and the start locks.
type browserSafety struct {
	mu       sync.Mutex
	turns    map[string]browserTurn // chat session -> the running turn's count
	choosers map[string]bool        // browser session -> a file chooser is open
	starts   map[string]*sync.Mutex // owner -> start lock
	trip     *brw.Tripwire
	policy   brw.Policy
}

type browserTurn struct {
	key int64
	n   int
}

var browserSafeties sync.Map // *browserHub -> *browserSafety

func (h *Hub) brSafe() *browserSafety {
	if v, ok := browserSafeties.Load(h.br); ok {
		return v.(*browserSafety)
	}
	v, _ := browserSafeties.LoadOrStore(h.br, &browserSafety{turns: map[string]browserTurn{}, choosers: map[string]bool{},
		starts: map[string]*sync.Mutex{}, trip: brw.NewTripwire(), policy: brw.NewPolicy()})
	return v.(*browserSafety)
}

// setupBrowserTools registers the approval handler of every browser tool.
func (h *Hub) setupBrowserTools() {
	for _, d := range browserToolDefs {
		h.registerApproval(d.Name, browserApprovals{h})
	}
}

// browserTools is the browser provider's set for a session: nil unless the owner
// switched the browser on for it and a browser worker is online for the owner.
func (h *Hub) browserTools(c toolCtx) chat.ToolSet {
	if !h.browserOffered(c) {
		return nil
	}
	return browserToolSet{h: h, s: c.S}
}

type browserToolSet struct {
	h *Hub
	s *Session
}

func (b browserToolSet) Defs() []messages.Tool { return browserToolDefs }

// MaxToolRounds lets a browser turn run longer than plain chat (DESIGN §31.7).
func (b browserToolSet) MaxToolRounds() int { return b.h.cfg.Browser.limits().MaxToolRounds }

// Run runs one browser tool.
func (b browserToolSet) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	return b.h.browserRun(ctx, b.s, name, input)
}

// --- arguments

var reBrowserRef = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

// browserArgs validates a tool's input and returns the concrete action, the input as
// the worker gets it for that action, and what the hub's checks read. A merged tool
// names its action (look mode, act do, files download or upload); an argument that
// belongs to another action is refused, never dropped.
func browserArgs(name string, input json.RawMessage) (string, json.RawMessage, brw.Action, error) {
	var a brw.Action
	dec := json.NewDecoder(bytes.NewReader(orEmpty(input)))
	dec.DisallowUnknownFields()
	bad := func(msg string) (string, json.RawMessage, brw.Action, error) {
		return "", nil, a, tools.Error(name + ": " + msg)
	}
	ref := func(r string, required bool) error {
		if r == "" && !required {
			return nil
		}
		if !reBrowserRef.MatchString(r) {
			return tools.Error(name + ": ref must be a ref from browser_look, such as e12")
		}
		return nil
	}
	var action string
	var v any
	switch name {
	case toolBrowserOpen:
		var q struct {
			URL  string `json:"url"`
			Back bool   `json:"back"`
			Tab  string `json:"tab"`
			ID   string `json:"id"`
		}
		if err := dec.Decode(&q); err != nil || len(q.URL) > 2048 {
			return bad("url (http or https, at most 2048 bytes), back, tab and id only")
		}
		if q.Tab != "" || q.ID != "" {
			if q.Back {
				return bad("back goes with neither tab nor id")
			}
			t := brw.TabOp{Op: q.Tab, ID: q.ID, URL: q.URL}
			switch {
			case q.Tab == "list" && q.ID == "" && q.URL == "":
			case (q.Tab == "switch" || q.Tab == "close") && q.ID != "" && len(q.ID) <= 100 && q.URL == "":
			case q.Tab == "new" && q.ID == "":
				a.URL = q.URL
			default:
				return bad("tab is list, switch or close (with id) or new (url optional)")
			}
			action, v = string(brw.ActTabs), t
			break
		}
		if q.Back == (q.URL != "") {
			return bad("give url (http or https), back: true, or tab")
		}
		if q.Back {
			action, v = string(brw.ActBack), struct{}{}
			break
		}
		action, a.URL, v = string(brw.ActOpen), q.URL, struct {
			URL string `json:"url"`
		}{q.URL}
	case toolBrowserLook:
		var q struct {
			Mode  string `json:"mode"`
			Scope string `json:"scope"`
			Full  bool   `json:"full"`
		}
		if err := dec.Decode(&q); err != nil {
			return bad("mode, scope and full only")
		}
		switch q.Mode {
		case "", "inputs", "tree":
			if q.Full || len(q.Scope) > 200 {
				return bad("mode inputs and tree take scope (a ref or a selector), not full")
			}
			action, v = string(brw.ActSnapshot), struct {
				Interactive bool   `json:"interactive"`
				Scope       string `json:"scope,omitempty"`
			}{q.Mode != "tree", q.Scope}
		case "text":
			if q.Full || q.Scope != "" {
				return bad("mode text takes neither scope nor full")
			}
			action, v = string(brw.ActRead), struct{}{}
		case "screenshot":
			if q.Scope != "" {
				return bad("mode screenshot takes full, not scope")
			}
			action, v = string(brw.ActScreenshot), struct {
				Full bool `json:"full,omitempty"`
			}{q.Full}
		default:
			return bad("mode is inputs, tree, text or screenshot")
		}
	case toolBrowserAct:
		var q struct {
			Do     string   `json:"do"`
			Ref    string   `json:"ref"`
			Text   *string  `json:"text"`
			Values []string `json:"values"`
			Key    *string  `json:"key"`
			DX     *int     `json:"dx"`
			DY     *int     `json:"dy"`
			Load   *bool    `json:"load"`
			Ms     *int     `json:"ms"`
		}
		if err := dec.Decode(&q); err != nil {
			return bad("do, ref, text, values, key, dx, dy, load and ms only")
		}
		// Which arguments each action takes; any other one is a mistake of the caller.
		takes := map[string]string{"click": "ref", "type": "ref text", "fill": "ref text", "select": "ref values",
			"press": "ref key", "scroll": "ref dx dy", "wait": "ref text load ms"}[q.Do]
		if takes == "" {
			return bad("do is click, type, fill, select, press, scroll or wait")
		}
		for _, f := range []struct {
			name string
			set  bool
		}{{"text", q.Text != nil}, {"values", q.Values != nil}, {"key", q.Key != nil}, {"dx", q.DX != nil}, {"dy", q.DY != nil},
			{"load", q.Load != nil}, {"ms", q.Ms != nil}} {
			if f.set && !strings.Contains(" "+takes+" ", " "+f.name+" ") {
				return bad("do " + q.Do + " takes " + strings.ReplaceAll(takes, " ", ", ") + ", not " + f.name)
			}
		}
		action = q.Do
		switch q.Do {
		case "click":
			if err := ref(q.Ref, true); err != nil {
				return "", nil, a, err
			}
			v = struct {
				Ref string `json:"ref"`
			}{q.Ref}
		case "type", "fill":
			if q.Text == nil || utf8.RuneCountInString(*q.Text) > 4000 || !utf8.ValidString(*q.Text) {
				return bad("do " + q.Do + " needs ref and text (at most 4000 characters)")
			}
			if err := ref(q.Ref, true); err != nil {
				return "", nil, a, err
			}
			a.Text, v = *q.Text, struct {
				Ref  string `json:"ref"`
				Text string `json:"text"`
			}{q.Ref, *q.Text}
		case "select":
			if len(q.Values) == 0 || len(q.Values) > 20 {
				return bad("do select needs ref and values (1 to 20)")
			}
			for _, s := range q.Values {
				if len(s) > 200 {
					return bad("a value is at most 200 bytes")
				}
			}
			if err := ref(q.Ref, true); err != nil {
				return "", nil, a, err
			}
			v = struct {
				Ref    string   `json:"ref"`
				Values []string `json:"values"`
			}{q.Ref, q.Values}
		case "press":
			if q.Key == nil || *q.Key == "" || len(*q.Key) > 40 {
				return bad("do press needs key")
			}
			if err := ref(q.Ref, false); err != nil {
				return "", nil, a, err
			}
			if brw.IsEnter(*q.Key) && q.Ref == "" {
				return bad("pressing Enter needs the ref of the field it goes to")
			}
			a.Key, v = *q.Key, struct {
				Key string `json:"key"`
				Ref string `json:"ref,omitempty"`
			}{*q.Key, q.Ref}
		case "scroll":
			dx, dy := 0, 0
			if q.DX != nil {
				dx = *q.DX
			}
			if q.DY != nil {
				dy = *q.DY
			}
			if dx < -100000 || dx > 100000 || dy < -100000 || dy > 100000 {
				return bad("dx and dy are pixels, at most 100000 either way")
			}
			if err := ref(q.Ref, false); err != nil {
				return "", nil, a, err
			}
			if dx == 0 && dy == 0 {
				dy = 600
			}
			v = struct {
				Ref string `json:"ref,omitempty"`
				DX  int    `json:"dx"`
				DY  int    `json:"dy"`
			}{q.Ref, dx, dy}
		case "wait":
			w := brw.WaitSpec{Ref: q.Ref}
			if q.Text != nil {
				w.Text = *q.Text
			}
			if q.Load != nil {
				w.Load = *q.Load
			}
			if q.Ms != nil {
				w.Millis = *q.Ms
			}
			if w.Millis < 0 || w.Millis > 10000 || len(w.Text) > 200 {
				return bad("do wait takes text (at most 200 bytes), ref, load or ms (at most 10000)")
			}
			if err := ref(q.Ref, false); err != nil {
				return "", nil, a, err
			}
			if w.Text == "" && w.Ref == "" && !w.Load && w.Millis == 0 {
				return bad("do wait needs text, ref, load or ms")
			}
			v = w
		}
	case toolBrowserFiles:
		var q struct {
			Download *string `json:"download"`
			Upload   *string `json:"upload"`
		}
		if err := dec.Decode(&q); err != nil || q.Download != nil && q.Upload != nil {
			return bad("download (a download's id), upload (a file of this chat), or nothing for the list")
		}
		switch {
		case q.Upload != nil:
			if !proto.ValidSessionID(*q.Upload) {
				return bad("upload takes the id of one of this chat's files")
			}
			action, v = string(brw.ActUpload), struct {
				FileID string `json:"file_id"`
			}{*q.Upload}
		case q.Download != nil:
			if *q.Download == "" || len(*q.Download) > 100 {
				return bad("download takes the id of a download from the list")
			}
			action, v = string(brw.ActDownload), struct {
				ID string `json:"id"`
			}{*q.Download}
		default:
			action, v = string(brw.ActDownload), struct{}{}
		}
	default:
		return bad("unknown tool")
	}
	a.Kind = brw.ActionKind(action)
	b, _ := json.Marshal(v)
	return action, b, a, nil
}

func orEmpty(b json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(b)) == 0 {
		return json.RawMessage(`{}`)
	}
	return b
}

// --- running a tool

// browserRun is one tool call of the model.
func (h *Hub) browserRun(ctx context.Context, s *Session, name string, input json.RawMessage) (tools.Result, error) {
	if name == toolBrowserHandoff {
		return h.browserHandoff(ctx, s, input)
	}
	action, args, act, err := browserArgs(name, input)
	if err != nil {
		return tools.Result{}, err
	}
	tgt := h.browserTargetFor(s.OwnerSub)
	if tgt == nil {
		return tools.Result{}, tools.Error(browserCodeText(proto.BrowserOffline, ""))
	}
	bs, err := h.browserEnsure(ctx, s, tgt)
	if err != nil {
		return tools.Result{}, err
	}
	// The control state: nothing queues while the owner acts or a decision waits.
	if ok, code := brw.ToolAllowed(name, bs.Control, bs.Busy); !ok {
		h.browserLog(s, bs, action, "", bs.Host, bs.Control, code, "", "", "")
		msg := browserCodeText(code, "")
		if code == proto.BrowserPaused && h.browserPending(s.ID, bs.ID) != nil {
			msg = prompts.BrowserPendingElsewhere
		}
		return tools.Result{}, tools.Error(msg)
	}
	sf := h.brSafe()
	limits := h.cfg.Browser.limits()
	if ok, reason := sf.policy.Action(limits, h.browserTurnCount(s), h.browserSessionActions(s)); !ok {
		h.browserLog(s, bs, action, "", bs.Host, bs.Control, proto.BrowserLimit, "", reason, "")
		return tools.Result{}, tools.Error(browserLimitText(reason, limits))
	}
	// Navigation: the domain lists, the navigation rule, then the tripwire on what leaves.
	dest, shown := bs.Host, bs.Host
	var nav *proto.BrowserPending
	if act.URL != "" {
		ok, reason := sf.policy.Navigate(act.URL, h.browserLists(s))
		if !ok {
			h.browserLog(s, bs, action, "", hostOnly(act.URL), bs.Control, proto.BrowserRefused, "", reason, "")
			return tools.Result{}, tools.Error(browserNavText(reason))
		}
		dest, _ = brw.NavigationHost(act.URL)
		shown = urlHostPort(act.URL)
		if on, sites := h.browserSites(s.OwnerSub, s.ID); on {
			site := brw.SiteOfURL(act.URL)
			for _, e := range brw.EmbeddedSites(act.URL) {
				if !sites.Allows(e) && sites.Allows(site) {
					site = e
				}
			}
			if !sites.Allows(site) {
				nav = &proto.BrowserPending{Class: string(brw.ClassOther), Reason: brw.ReasonNewSite, Host: shown, Title: bs.Title,
					NavURL: act.URL, NavSite: site, NavFrom: "typed", NavFromHost: bs.Host, NavMethod: "GET"}
			}
		}
	}
	if out := act.URL + act.Text; out != "" {
		if from, hit := sf.trip.Check(s.ID, dest, out); hit {
			p := nav
			if p == nil {
				p = &proto.BrowserPending{Class: string(brw.ClassOther), Host: shown, Title: bs.Title}
			}
			p.Reason, p.Label = brw.ReasonDataLeaving, browserVerb(action, "")+" (text read on "+from+")"
			return h.browserPendingResult(s, bs, name, action, args, p, true)
		}
	}
	if nav != nil {
		return h.browserPendingResult(s, bs, name, action, args, nav, true)
	}
	switch brw.ActionKind(action) {
	case brw.ActUpload:
		if err := h.browserUploadCheck(s, bs, args); err != nil {
			return tools.Result{}, err
		}
	case brw.ActDownload:
		var q struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(args, &q)
		if q.ID != "" {
			return h.browserDownloadAttach(ctx, s, bs, name, action, args, q.ID)
		}
	}
	h.browserTurnAdd(s)
	r, code := h.browserAction(ctx, tgt, bs, action, args, nil)
	return h.browserResult(ctx, s, bs, name, action, args, r, code)
}

// browserAction sends one browser_action and waits for its result within ctx.
func (h *Hub) browserAction(ctx context.Context, tgt *browserTarget, bs brw.Session, action string, args json.RawMessage,
	approved *proto.BrowserApproved) (*proto.BrowserResult, string) {
	wait := 110 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		wait = max(time.Until(dl)-time.Second, time.Second)
	}
	id := proto.NewID()
	_, _ = h.br.store.CountAction(bs.OwnerSub, bs.ID)
	_, sites := h.browserSites(bs.OwnerSub, bs.SessionID)
	r, code := h.browserAsk(ctx, bs.MachineID, id, &proto.BrowserAction{RequestID: id, User: tgt.user, BrowserSessionID: bs.ID,
		Action: action, Args: args, Approved: approved, Sites: sites, Control: h.browserControlOf(bs)}, wait)
	if r != nil {
		code = r.Code
		if code == "" {
			code = proto.BrowserInternal
		}
	}
	return r, code
}

// browserResult turns a worker's answer into the model's result.
func (h *Hub) browserResult(ctx context.Context, s *Session, bs brw.Session, name, action string, args json.RawMessage,
	r *proto.BrowserResult, code string) (tools.Result, error) {
	if code == proto.BrowserNeedsApproval && r != nil && r.Pending != nil {
		return h.browserPendingResult(s, bs, name, action, args, r.Pending, false)
	}
	if code == proto.BrowserNewSite && r != nil && r.Pending != nil {
		return h.browserNewSite(s, bs, name, action, r.Pending)
	}
	if code == proto.BrowserOK && r != nil {
		// The hub's mirror of the worker's landing check.
		if host := parseBrowserData(r.Data).Page.Host; host != "" {
			if on, sites := h.browserSites(s.OwnerSub, s.ID); on && !sites.Allows(host) {
				return h.browserNewSite(s, bs, name, action, &proto.BrowserPending{Class: string(brw.ClassOther), Reason: brw.ReasonNewSite,
					Host: host, NavSite: brw.Site(host), NavFrom: "redirect", NavFromHost: bs.Host})
			}
		}
	}
	host := bs.Host
	if r != nil && r.Host != "" {
		host = r.Host
	}
	h.browserLog(s, bs, action, browserTargetSummary(action, args, r), host, bs.Control, code, "", "", "")
	if code != proto.BrowserOK {
		if code == proto.BrowserNotRunning {
			_ = h.br.store.SetState(bs.OwnerSub, bs.ID, proto.BrowserStopped, "")
		}
		msg := ""
		if r != nil {
			msg = r.Message
		}
		return tools.Result{}, tools.Error(browserCodeText(code, msg))
	}
	d := parseBrowserData(r.Data)
	if d.Page.Host != "" {
		_ = h.br.store.SetPage(bs.OwnerSub, bs.ID, d.Page.Host, d.Page.Title)
	}
	switch brw.ActionKind(action) {
	case brw.ActSnapshot:
		note := ""
		if d.Truncated {
			note = prompts.BrowserTreeCut
		}
		return h.browserLook(ctx, s, browserPageHeader(d.Page), d.Page.Host, d.Text, note)
	case brw.ActRead:
		note := ""
		if d.NextOffset > 0 {
			note = prompts.BrowserLookCut
		}
		return h.browserLook(ctx, s, browserPageHeader(d.Page), d.Page.Host, d.Text, note)
	case brw.ActScreenshot:
		return h.browserScreenshot(s, r)
	case brw.ActTabs:
		var out []map[string]any
		for _, t := range d.Tabs {
			out = append(out, map[string]any{"id": t.ID, "host": brw.ModelHost(t.Host), "title": brw.WrapUntrustedInline(capStr(t.Title, 200)), "active": t.Active})
		}
		return tools.Result{Text: jsonText(map[string]any{"tabs": orNone(out)})}, nil
	case brw.ActDownload:
		var out []map[string]any
		for _, x := range d.Downloads {
			out = append(out, map[string]any{"id": x.ID, "name": brw.WrapUntrustedInline(capStr(x.Name, 200)), "mime": x.MIME,
				"size": x.Size, "state": x.State, "host": brw.ModelHost(x.Host)})
		}
		return tools.Result{Text: jsonText(map[string]any{"downloads": orNone(out)})}, nil
	case brw.ActUpload:
		h.brSafe().setChooser(bs.ID, false)
	}
	return tools.Result{Text: browserActionText(d)}, nil
}

// browserNewSite answers an action whose tab is on (or was stopped before) a site
// not sanctioned for the chat: the model learns only the host, the owner gets the
// allow-site card.
func (h *Hub) browserNewSite(s *Session, bs brw.Session, name, action string, p *proto.BrowserPending) (tools.Result, error) {
	p.Class, p.Reason = string(brw.ClassOther), brw.ReasonNewSite
	if p.NavSite == "" {
		p.NavSite = brw.Site(p.Host)
	}
	if p.NavSite == "" {
		return tools.Result{}, tools.Error(brw.MsgNewSite(p.Host))
	}
	return h.browserPendingResultAs(s, bs, name, action, "allow_site", json.RawMessage(`{}`), p, true)
}

// urlHostPort is a URL's host with its port, as a card shows it: in ASCII, so a
// look-alike Unicode name shows as the punycode it is.
func urlHostPort(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return brw.ModelHost(strings.ToLower(u.Host))
}

// browserActionText is a mutating action's result: the page, then what the action
// caused (dialogs, new tabs, downloads, new interactive elements), page text wrapped.
func browserActionText(d browserData) string {
	out := map[string]any{"page": browserPageMap(d.Page), "changed": d.Changed}
	if len(d.Dialogs) > 0 {
		var ds []map[string]any
		for _, x := range d.Dialogs {
			dl := map[string]any{"type": brw.CleanLabel(x.Type, 20), "action": brw.CleanLabel(x.Action, 20), "host": brw.ModelHost(x.Host)}
			if x.Message != "" {
				dl["message"] = browserRewrap(x.Message, 500)
			}
			if x.Default != "" {
				dl["default"] = browserRewrap(x.Default, 200)
			}
			ds = append(ds, dl)
		}
		out["dialogs"] = ds
	}
	if len(d.Page.Notes) > 0 {
		out["notes"] = d.Page.Notes
	}
	var tabs []map[string]any
	for _, t := range d.Page.NewTabs {
		tabs = append(tabs, map[string]any{"id": t.ID, "host": brw.ModelHost(t.Host), "title": brw.WrapUntrustedInline(capStr(t.Title, 200))})
	}
	if len(tabs) > 0 {
		out["new_tabs"] = tabs
	}
	var dls []string
	for _, n := range d.Page.Downloads {
		dls = append(dls, brw.WrapUntrustedInline(capStr(n, 200)))
	}
	if len(dls) > 0 {
		out["downloads"] = dls
	}
	text := jsonText(out)
	if t := strings.TrimSpace(d.Text); t != "" {
		t, _ = brw.CapRunes(t, 4000)
		text += "\n" + brw.WrapUntrusted(t)
	}
	return text
}

// browserData is any action's data, read leniently (brw.ActionResult and the shapes
// the read, tabs and download actions add).
type browserData struct {
	Page       brw.PageInfo   `json:"page"`
	Text       string         `json:"text"`
	Changed    bool           `json:"changed"`
	Truncated  bool           `json:"truncated"`
	Offset     int            `json:"offset"`
	NextOffset int            `json:"next_offset"`
	Total      int            `json:"total"`
	Tabs       []brw.Tab      `json:"tabs"`
	Downloads  []brw.Download `json:"downloads"`
	// Dialogs an action caused (from extra; message and default arrive wrapped as untrusted).
	Dialogs []struct {
		Type    string `json:"type"`
		Message string `json:"message,omitempty"`
		Default string `json:"default,omitempty"`
		Host    string `json:"host,omitempty"`
		Action  string `json:"action"`
	} `json:"dialogs"`
}

func parseBrowserData(b json.RawMessage) browserData {
	var d browserData
	if len(b) == 0 {
		return d
	}
	_ = json.Unmarshal(b, &d)
	var ex struct {
		Extra json.RawMessage `json:"extra"`
	}
	if json.Unmarshal(b, &ex) == nil && len(ex.Extra) > 0 {
		_ = json.Unmarshal(ex.Extra, &d) // fields an action put under extra
	}
	return d
}

func jsonText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(b.String())
}

func orNone(v []map[string]any) []map[string]any {
	if v == nil {
		return []map[string]any{}
	}
	return v
}

// browserPageJSON is {"page":{host,path,title},"changed"}.
func browserPageJSON(p brw.PageInfo, changed bool) string {
	return jsonText(map[string]any{"page": browserPageMap(p), "changed": changed})
}

// browserPageMap is a page as the model reads it: the host in ASCII, the path (a page
// can set it with pushState) and the title as page text.
func browserPageMap(p brw.PageInfo) map[string]any {
	return map[string]any{"host": brw.ModelHost(p.Host), "path": brw.WrapUntrustedInline(capStr(p.Path, 200)),
		"title": brw.WrapUntrustedInline(capStr(p.Title, 200))}
}

func browserPageHeader(p brw.PageInfo) string {
	return "page: " + brw.ModelHost(p.Host) + " path: " + brw.WrapUntrustedInline(capStr(p.Path, 200)) +
		" title: " + brw.WrapUntrustedInline(capStr(p.Title, 200)) + "\n"
}

// browserRewrap is page text the worker sent wrapped, wrapped again by the hub unless it
// is exactly one wrapper around defused text.
func browserRewrap(s string, n int) string {
	if in, ok := strings.CutPrefix(s, brw.UntrustedOpen); ok {
		if in, ok = strings.CutSuffix(in, brw.UntrustedClose); ok && brw.DefuseMarkers(in) == in {
			s = in
		}
	}
	return brw.WrapUntrustedInline(capStr(s, n))
}

func capStr(s string, n int) string { s, _ = brw.CapRunes(s, n); return s }

func hostOnly(raw string) string {
	h, _ := brw.NavigationHost(raw)
	return h
}

// browserTargetSummary is the log's target: the host for open, else the ref; never a value.
func browserTargetSummary(action string, args json.RawMessage, r *proto.BrowserResult) string {
	var q struct {
		URL, Ref, Key, Op, ID string
		FileID                string `json:"file_id"`
	}
	_ = json.Unmarshal(args, &q)
	switch {
	case action == "open" || action == "tabs" && q.URL != "":
		return hostOnly(q.URL)
	case q.Ref != "":
		return "ref " + q.Ref
	case q.Key != "":
		return "key " + q.Key
	case q.Op != "":
		return "tabs " + q.Op
	case q.FileID != "":
		return "file " + q.FileID
	}
	return ""
}

// browserScreenshot stores the image as a chat file the person sees. The lightweight
// runner shows it inline; a Claude Code chat gets the file's id.
func (h *Hub) browserScreenshot(s *Session, r *proto.BrowserResult) (tools.Result, error) {
	if len(r.Image) == 0 {
		return tools.Result{}, tools.Error("the browser returned no image")
	}
	mime := http.DetectContentType(r.Image)
	if mime != "image/png" && mime != "image/jpeg" {
		return tools.Result{}, tools.Error("the browser returned no image")
	}
	if s.IsChat() {
		return tools.Result{Image: &tools.Image{Data: r.Image, Mime: mime, Model: "browser"}}, nil
	}
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg"}[mime]
	at, err := chatHost{h}.StoreImage(&chat.Turn{SessionID: s.ID, Owner: s.OwnerSub}, "screenshot-"+time.Now().UTC().Format("20060102-150405")+ext, mime, r.Image)
	if err != nil {
		return tools.Result{}, tools.Error("could not store the screenshot: " + userMessage(err, "storage failed"))
	}
	return tools.Result{Text: "The screenshot was saved as file " + at.ID + " (" + at.Name + "); the user can open it in this chat's files."}, nil
}

// --- approvals

// browserCont is the continuation of a browser approval.
type browserCont struct {
	BrowserSessionID string          `json:"browser_session_id"`
	Action           string          `json:"action"`
	Args             json.RawMessage `json:"args"`
	Fingerprint      string          `json:"fingerprint"`
	Host             string          `json:"host"`
	Class            string          `json:"class"`
	Reason           string          `json:"reason"`
	Label            string          `json:"label"`
	HubOnly          bool            `json:"hub_only,omitempty"` // the hub's own check asked (the worker has no approval to verify)
	Download         string          `json:"download,omitempty"`
	// Person: the owner chose the file in the panel while holding control; it runs in
	// human control and tells the model nothing.
	Person bool `json:"person,omitempty"`
	// A navigation to a site not sanctioned for the chat: approving sanctions NavSite
	// first; for allow_site a stopped GET navigation to NavURL is opened again.
	NavSite   string `json:"nav_site,omitempty"`
	NavURL    string `json:"nav_url,omitempty"`
	NavMethod string `json:"nav_method,omitempty"`
}

// browserPendingResult turns a pending action into the §31 request the gate stores;
// the browser pauses until the owner decides (not under a matching grant).
func (h *Hub) browserPendingResult(s *Session, bs brw.Session, name, action string, args json.RawMessage, p *proto.BrowserPending,
	hubOnly bool) (tools.Result, error) {
	return h.browserPendingResultAs(s, bs, name, action, action, args, p, hubOnly)
}

// browserPendingResultAs is browserPendingResult for a card whose action differs from
// the call's (allow_site): the log names the call's concrete action.
func (h *Hub) browserPendingResultAs(s *Session, bs brw.Session, name, called, action string, args json.RawMessage,
	p *proto.BrowserPending, hubOnly bool) (tools.Result, error) {
	if h.browserPending(s.ID, bs.ID) != nil {
		return tools.Result{}, tools.Error("Another browser action is waiting for the owner's decision, so this one was not performed. End your turn now.")
	}
	class := brw.Class(p.Class)
	risk := approval.Risk(p.Class)
	switch class {
	case brw.ClassPayment, brw.ClassIrreversible, brw.ClassOther:
	default:
		risk = approval.Other // a class the hub does not know is at least other
	}
	host := p.Host
	if host == "" {
		host = bs.Host
	}
	req := &approval.Request{Risk: risk, TTL: browserApprovalTTL, Timeout: browserApprovalTimeout,
		ReplaceKey: "browser:" + bs.ID}
	label := brw.CleanLabel(p.Label, 200)
	if action == "upload" {
		label = h.browserUploadName(s, args) // the worker only knows the file's id
	}
	var covers string
	switch {
	case p.NavSite != "" && p.Class == string(brw.ClassOther):
		// One decision allows the site for the rest of the chat (DESIGN §36.26); it is a
		// sanction, never a grant, so the key carries no scope.
		req.GrantKey, covers = "browser:nav:"+p.NavSite, p.NavSite+" (and its subdomains) is allowed for the rest of this chat: pages there open without asking."
	case p.NavSite != "":
		// An effect leaving for a new site is decided on its own card: no grant covers it.
	case (risk == approval.Irreversible || risk == approval.Other) && action != "upload" && host != "":
		if key, text := browserGrant(host, action, string(risk), p.Reason, label, p.Path); key != "" {
			req.GrantKey, covers = key, text
			req.Scopes = []approval.Scope{approval.Session, approval.Timed}
		}
	}
	req.Title = browserTitle(p, action, label, host)
	req.ModelTitle = browserModelTitle(p, action, label, host)
	machine := ""
	if t := h.browserTargetFor(s.OwnerSub); t != nil {
		machine = t.machine
	}
	var fields []approval.Field
	if p.NavSite != "" {
		fields = append(fields, browserNavFields(p)...)
		if action != "allow_site" {
			fields = append(fields, approval.Field{Key: "Action", Value: browserVerb(action, label)})
		}
	} else {
		fields = append(fields, approval.Field{Key: "Action", Value: browserVerb(action, label)}, approval.Field{Key: "Site", Value: host})
	}
	if p.Title != "" {
		fields = append(fields, approval.Field{Key: "Page", Value: brw.CleanLabel(p.Title, 200)})
	}
	fields = append(fields, approval.Field{Key: "Why", Value: brw.ReasonText(p.Reason, "en")},
		approval.Field{Key: "理由", Value: brw.ReasonText(p.Reason, "ja")})
	if p.NavSite != "" && p.Reason != brw.ReasonNewSite {
		fields = append(fields, approval.Field{Key: "Also", Value: brw.ReasonText(brw.ReasonNewSite, "en")})
	}
	if p.Amount != "" {
		fields = append(fields, approval.Field{Key: "Amount", Value: capStr(p.Amount, 60)})
	}
	if machine != "" {
		fields = append(fields, approval.Field{Key: "Browser on", Value: machine})
	}
	if covers != "" {
		key := "If allowed for this chat"
		if p.NavSite != "" && p.Class == string(brw.ClassOther) {
			key = "If approved"
		}
		fields = append(fields, approval.Field{Key: key, Value: covers})
	}
	req.Detail = approval.Detail{Fields: fields}
	if len(p.Crop) > 0 && len(p.Crop) <= 200<<10 && http.DetectContentType(p.Crop) == "image/jpeg" {
		at, err := chatHost{h}.StoreImage(&chat.Turn{SessionID: s.ID, Owner: s.OwnerSub},
			"browser-"+time.Now().UTC().Format("20060102-150405")+".jpg", "image/jpeg", p.Crop)
		if err == nil {
			req.Detail.Image = at.ID
		}
	}
	req.Continuation, _ = json.Marshal(browserCont{BrowserSessionID: bs.ID, Action: action, Args: args, Fingerprint: p.Fingerprint,
		Host: host, Class: string(risk), Reason: p.Reason, Label: label, HubOnly: hubOnly, NavSite: p.NavSite, NavURL: p.NavURL,
		NavMethod: p.NavMethod})
	h.browserLog(s, bs, called, label, host, bs.Control, "pending", string(risk), p.Reason, "")
	// Under a matching grant the gate runs it at once: no pause then.
	granted := req.GrantKey != "" && h.store.MatchGrant(s.ID, name, req.GrantKey, string(risk), nowMS()) != nil
	if !granted {
		h.browserSetControl(s.OwnerSub, bs.ID, proto.ControlPaused)
	}
	return tools.Result{Approval: req}, nil
}

// browserTitle is the card's title, the host first so that no name can push it out
// of view: "<host>: Pay <amount>", "<host>: click "<label>"".
func browserTitle(p *proto.BrowserPending, action, label, host string) string {
	label = brw.CleanLabel(label, 60)
	var t string
	switch {
	case action == "allow_site" || p.Reason == brw.ReasonNewSite && p.NavFrom == "typed":
		t = "Open this new site?"
	case p.Reason == brw.ReasonNewSite:
		t = "Leave for a new site: " + browserVerb(action, label)
	case p.Class == string(brw.ClassPayment) && p.Amount != "":
		t = "Pay " + brw.CleanLabel(p.Amount, 30)
	case action == "upload":
		t = "Upload " + strconv.Quote(label)
	case label != "":
		t = browserVerb(action, label)
	default:
		t = browserVerb(action, "")
	}
	t = strings.Join(strings.Fields(t), " ")
	if host == "" {
		if t == "" {
			return "Browser action"
		}
		return capStr(t, 110)
	}
	return capStr(host+": "+t, 110)
}

// browserModelTitle is the card's title in mado's notes to the model: the same words,
// the host in ASCII and every page-derived piece as page text.
func browserModelTitle(p *proto.BrowserPending, action, label, host string) string {
	var t string
	switch {
	case action == "allow_site" || p.Reason == brw.ReasonNewSite && p.NavFrom == "typed":
		t = "Open this new site?"
	case p.Reason == brw.ReasonNewSite:
		t = "Leave for a new site: " + browserModelVerb(action, label)
	case p.Class == string(brw.ClassPayment) && p.Amount != "":
		t = "Pay " + brw.WrapUntrustedInline(brw.CleanLabel(p.Amount, 30))
	default:
		t = browserModelVerb(action, label)
	}
	if host = brw.ModelHost(host); host != "" {
		t = host + ": " + t
	}
	return t
}

// browserModelVerb is browserVerb with the label as page text; an upload names the
// chat's own file, which the page did not choose.
func browserModelVerb(action, label string) string {
	if label == "" || action == "upload" {
		return browserVerb(action, label)
	}
	return browserVerb(action, "") + " " + brw.WrapUntrustedInline(brw.CleanLabel(label, 200))
}

// browserNavFields describe a navigation to a new site: the host on its own line,
// then the full address (the owner judges what leaves with it), the query's size,
// where the request came from.
func browserNavFields(p *proto.BrowserPending) []approval.Field {
	to := p.Host
	if h := urlHostPort(p.NavURL); h != "" {
		to = h // the destination, not the page the link is on
	}
	f := []approval.Field{{Key: "Go to", Value: to}, {Key: "New site", Value: p.NavSite}}
	if p.NavURL != "" {
		f = append(f, approval.Field{Key: "Full address", Value: capStr(p.NavURL, 1900)})
		if u, err := url.Parse(p.NavURL); err == nil {
			q := "none"
			if u.RawQuery != "" || u.Fragment != "" {
				q = fmt.Sprintf("yes: query %d characters, fragment %d characters (it leaves with the request)", len(u.RawQuery), len(u.Fragment))
			}
			f = append(f, approval.Field{Key: "Data in the address", Value: q})
		}
	}
	from := map[string]string{"typed": "a URL the assistant typed", "link": "a link on " + p.NavFromHost, "form": "a form on " + p.NavFromHost,
		"redirect": "the page went there by itself (a redirect or a script)"}[p.NavFrom]
	if p.NavFrom == "redirect" && p.NavFromHost != "" {
		from += ", from " + p.NavFromHost
	}
	if from != "" {
		f = append(f, approval.Field{Key: "Requested by", Value: from})
	}
	return f
}

// browserGrant is the grant key of a card and what "for this chat" covers in words;
// "" for the reasons approved one at a time. The key names the concrete action and the
// reason (and for named irreversible buttons the label), so a grant covers only what
// the card showed, never another action of the same merged tool.
func browserGrant(host, action, risk, reason, label, path string) (key, covers string) {
	base := "browser:" + host + ":" + action + ":" + risk + ":" + reason
	switch reason {
	case brw.ReasonPostForm:
		return base, "Later form submissions on " + host + " that change data (not payments, deletions or settings) run without asking."
	case brw.ReasonCommitWords:
		return base, "Later sign-ups, bookings or subscriptions without a price on " + host + " run without asking."
	case brw.ReasonEnterInEditor:
		return base, "Later Enter presses in text editors on " + host + " (which may send the text) run without asking."
	case brw.ReasonConsentAll:
		return base, "Later \"accept all cookies\" buttons on " + host + " are clicked without asking."
	case brw.ReasonIrreversible:
		// A page names its own buttons: a grant covers this name on this page only,
		// and generic names ("Continue", "OK", "Remove") are approved one at a time.
		if label == "" || brw.SevereLabel(label) || brw.GenericLabel(label) {
			return "", ""
		}
		if path == "" {
			path = "/"
		}
		return base + ":" + path + ":" + strings.ToLower(label), "Later clicks on buttons named " + strconv.Quote(label) + " on " + host + path +
			" (this page only) run without asking."
	}
	return "", "" // permissions, terms, account settings, data leaving, uploads, downloads: once
}

// browserVerb is the Action field: `click "Place order"`.
func browserVerb(action, label string) string {
	v := map[string]string{"click": "click", "fill": "fill", "type": "type into", "press": "press a key in", "select": "select in",
		"upload": "upload", "open": "open", "tabs": "open a tab", "download": "attach the download", "allow_site": "allow the site"}[action]
	if v == "" {
		v = action
	}
	if label == "" {
		return v
	}
	return v + " " + fmt.Sprintf("%q", brw.CleanLabel(label, 200))
}

// browserPending is the browser session's pending approval, nil without one.
func (h *Hub) browserPending(sessionID, bsid string) *toolApproval {
	as, err := h.store.toolApprovals(`session_id=? AND replace_key=? AND state=? ORDER BY created_at DESC LIMIT 1`,
		sessionID, "browser:"+bsid, apPending)
	if err != nil || len(as) == 0 {
		return nil
	}
	return as[0]
}

// browserApprovals runs approved browser actions (approval.Handler and Closer).
type browserApprovals struct{ h *Hub }

func (b browserApprovals) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	h := b.h
	var k browserCont
	if err := json.Unmarshal(c.Continuation, &k); err != nil {
		return approval.Outcome{}, errors.New("bad continuation")
	}
	s, err := h.store.Session(c.SessionID)
	if err != nil {
		return approval.Outcome{}, errors.New("the chat no longer exists")
	}
	note := func(text string) approval.Outcome {
		return approval.Outcome{Text: text, Note: fmt.Sprintf("Approval %s: the owner approved %q. %s", c.ID, c.ModelTitle, text)}
	}
	bs, err := h.br.store.Session(c.Owner, k.BrowserSessionID)
	if err != nil || bs.EndedAt != 0 {
		return note("Not performed: the browser session ended before it could run."), nil
	}
	defer h.browserUnpause(c.Owner, bs.ID)
	if k.NavSite != "" {
		if c.ByGrant { // only the owner's decision on this very card sanctions a site
			return note("Not performed: it leaves for a site the owner has not allowed; ask again."), nil
		}
		h.browserSanction(c.Owner, s.ID, brw.SiteFromApproval, []string{k.NavSite}) // it stands even if the action cannot run now
	}
	tgt := h.browserTargetFor(c.Owner)
	if tgt == nil {
		return note("Not performed: the browser's machine is offline."), nil
	}
	if k.Person {
		if bs.Control != proto.ControlHuman || bs.Busy != "" {
			return approval.Outcome{Text: "Not performed: you no longer had control of the browser.", Quiet: true}, nil
		}
	} else if bs.Control == proto.ControlHuman || bs.Busy != "" {
		return note("Not performed: the owner has control of the browser."), nil
	}
	if k.Action == "allow_site" {
		h.browserUnpause(c.Owner, bs.ID)
		return note(h.browserAllowSite(ctx, s, bs, tgt, k, c.ID)), nil
	}
	if k.Download != "" {
		fileID, err := h.browserAttachDownload(ctx, s, bs, k.Download)
		if err != nil {
			return note("Not performed: the download could not be attached."), nil
		}
		h.browserLog(s, bs, string(brw.ActDownload), "download "+k.Download, k.Host, bs.Control, proto.BrowserOK, k.Class, k.Reason, c.ID)
		return note("Performed: the download was attached as file " + fileID + "."), nil
	}
	args := k.Args
	if k.Action == "upload" {
		if args, err = h.browserUploadArgs(s, args, k.Person); err != nil {
			return note("Not performed: " + err.Error()), nil
		}
	}
	var approved *proto.BrowserApproved
	if !k.HubOnly {
		approved = &proto.BrowserApproved{ApprovalID: c.ID, Fingerprint: k.Fingerprint}
	} else {
		// Only the hub asked: the worker has no approval to verify, so the browser must
		// leave the pause before the action reaches the gate.
		h.browserUnpause(c.Owner, bs.ID)
	}
	r, code := h.browserAction(ctx, tgt, bs, k.Action, args, approved)
	h.browserLog(s, bs, k.Action, k.Label, k.Host, bs.Control, code, k.Class, k.Reason, c.ID)
	if k.Person {
		if code == proto.BrowserOK {
			h.brSafe().setChooser(bs.ID, false)
			return approval.Outcome{Text: "The file was given to the page.", Quiet: true}, nil
		}
		msg := ""
		if r != nil {
			msg = r.Message
		}
		return approval.Outcome{Text: "Not performed: " + browserCodeText(code, msg), Quiet: true}, nil
	}
	switch code {
	case proto.BrowserOK:
		d := parseBrowserData(r.Data)
		if d.Page.Host != "" {
			_ = h.br.store.SetPage(bs.OwnerSub, bs.ID, d.Page.Host, d.Page.Title)
		}
		if k.Action == "upload" {
			h.brSafe().setChooser(bs.ID, false)
		}
		return note(fmt.Sprintf("Performed: %s on %s, once. The page is now %s.", browserModelVerb(k.Action, k.Label), brw.ModelHost(k.Host),
			browserPageJSON(d.Page, d.Changed))), nil
	case proto.BrowserNavigated, proto.BrowserStaleRef:
		return note(prompts.BrowserApprovedStale), nil
	case proto.BrowserNeedsApproval:
		return note("Not performed: the browser classified the action again; ask again if it is still needed."), nil
	}
	msg := ""
	if r != nil {
		msg = r.Message
	}
	return note("Not performed: " + browserCodeText(code, msg)), nil
}

// browserAllowSite finishes an approved allow-site card: a stopped GET navigation is
// opened again (the site is sanctioned now); the note says where the tab is.
func (h *Hub) browserAllowSite(ctx context.Context, s *Session, bs brw.Session, tgt *browserTarget, k browserCont, id string) string {
	text := "The owner allowed " + brw.ModelHost(k.NavSite) + " for this chat."
	if k.NavURL == "" || (k.NavMethod != "" && !strings.EqualFold(k.NavMethod, "GET")) {
		if k.NavURL != "" {
			text += " The stopped request was a form submission: go back and submit it again if it is still needed."
		}
		return text + " Look at the page again with browser_look."
	}
	args, _ := json.Marshal(map[string]string{"url": k.NavURL})
	r, code := h.browserAction(ctx, tgt, bs, "open", args, nil)
	h.browserLog(s, bs, string(brw.ActOpen), k.NavSite, k.Host, bs.Control, code, k.Class, k.Reason, id)
	if code != proto.BrowserOK {
		msg := ""
		if r != nil {
			msg = r.Message
		}
		return text + " Opening the page again failed: " + browserCodeText(code, msg)
	}
	d := parseBrowserData(r.Data)
	return text + " The page is now " + browserPageJSON(d.Page, d.Changed) + "."
}

func (b browserApprovals) Closed(c approval.Call, state, reason string) approval.Outcome {
	h := b.h
	var k browserCont
	_ = json.Unmarshal(c.Continuation, &k)
	h.browserUnpause(c.Owner, k.BrowserSessionID)
	if s, err := h.store.Session(c.SessionID); err == nil {
		if bs, err := h.br.store.Session(c.Owner, k.BrowserSessionID); err == nil {
			h.browserLog(s, bs, k.Action, k.Label, k.Host, bs.Control, state, k.Class, k.Reason, c.ID)
		}
	}
	switch reason {
	case takeControlReason, browserStoppedReason:
		return approval.Outcome{Note: fmt.Sprintf("Approval %s: %q was not performed: %s.", c.ID, c.ModelTitle, reason), Quiet: true}
	}
	return approval.Outcome{}
}

// browserUnpause hands control back to the model after a decision, unless the owner
// took it meanwhile.
func (h *Hub) browserUnpause(owner, bsid string) {
	bs, err := h.br.store.Session(owner, bsid)
	if err != nil || bs.Control != proto.ControlPaused || bs.EndedAt != 0 {
		return
	}
	h.browserSetControl(owner, bsid, proto.ControlAgent)
}

// browserRejectPending rejects the browser session's pending approval (the owner took
// control, or the browser stopped or moved).
func (h *Hub) browserRejectPending(owner, sessionID, bsid, reason string) {
	as, err := h.store.toolApprovals(`session_id=? AND replace_key=? AND state=?`, sessionID, "browser:"+bsid, apPending)
	if err != nil {
		return
	}
	for _, a := range as {
		ok, err := h.store.claimToolApproval(a.ID, owner, apRejected, "", reason, "owner", nowMS())
		if err != nil || !ok {
			continue
		}
		a.State, a.Reason, a.DecidedBy, a.DecidedAt = apRejected, reason, "owner", nowMS()
		h.store.Audit(owner, "approval_reject", approvalAudit(a))
		h.finishClosed(a, "rejected", reason)
	}
}

// browserStopTurn is the owner's Stop or interrupt: the chat's pending browser cards
// are rejected, so an approval that arrives later runs nothing.
func (h *Hub) browserStopTurn(owner, sessionID string) {
	if h.br == nil {
		return
	}
	as, err := h.store.toolApprovals(`session_id=? AND replace_key LIKE 'browser:%' AND state=?`, sessionID, apPending)
	if err != nil {
		return
	}
	for _, a := range as {
		ok, err := h.store.claimToolApproval(a.ID, owner, apRejected, "", browserStopReason, "owner", nowMS())
		if err != nil || !ok {
			continue
		}
		a.State, a.Reason, a.DecidedBy, a.DecidedAt = apRejected, browserStopReason, "owner", nowMS()
		h.store.Audit(owner, "approval_reject", approvalAudit(a))
		h.finishClosed(a, "rejected", browserStopReason)
	}
}

// --- uploads and downloads

func (h *Hub) browserUploadCheck(s *Session, bs brw.Session, args json.RawMessage) error {
	var q struct {
		FileID string `json:"file_id"`
	}
	_ = json.Unmarshal(args, &q)
	f, err := h.store.File(q.FileID)
	if err != nil || f.OwnerSub != s.OwnerSub || f.SessionID != s.ID {
		return tools.Error(toolBrowserFiles + ": no such file in this chat")
	}
	if f.Size > browserMaxUpload {
		return tools.Error(fmt.Sprintf("%s: the file is larger than %d MB", toolBrowserFiles, browserMaxUpload>>20))
	}
	return nil
}

// browserUploadName is the name of the chat file an upload names, "" when unknown.
func (h *Hub) browserUploadName(s *Session, args json.RawMessage) string {
	var q struct {
		FileID string `json:"file_id"`
	}
	_ = json.Unmarshal(args, &q)
	f, err := h.store.File(q.FileID)
	if err != nil || f.OwnerSub != s.OwnerSub || f.SessionID != s.ID {
		return ""
	}
	return capStr(f.Name, 200)
}

// browserUploadArgs adds the file's name, type and bytes for the worker's chooser.
// person marks the owner's own choice in the panel (the worker lets it run in human control).
func (h *Hub) browserUploadArgs(s *Session, args json.RawMessage, person bool) (json.RawMessage, error) {
	var q struct {
		FileID string `json:"file_id"`
	}
	_ = json.Unmarshal(args, &q)
	f, err := h.store.File(q.FileID)
	if err != nil || f.OwnerSub != s.OwnerSub || f.SessionID != s.ID || f.Size > browserMaxUpload {
		return nil, errors.New("the file is no longer in this chat")
	}
	data, err := h.blobs.Read(f.SHA256)
	if err != nil {
		return nil, errors.New("the file could not be read")
	}
	q2 := map[string]any{"file_id": f.ID, "name": f.Name, "mime": f.Mime, "data": base64.StdEncoding.EncodeToString(data)}
	if person {
		q2["person"] = true
	}
	b, _ := json.Marshal(q2)
	return b, nil
}

// browserDownloadAttach attaches a download; a program or an archive needs approval.
func (h *Hub) browserDownloadAttach(ctx context.Context, s *Session, bs brw.Session, name, action string, args json.RawMessage,
	id string) (tools.Result, error) {
	var row *brw.DownloadRow
	if ds, err := h.br.store.Downloads(s.OwnerSub, s.ID); err == nil {
		for i := range ds {
			if ds[i].ID == id && ds[i].BrowserSessionID == bs.ID { // this chat's browser session only
				row = &ds[i]
			}
		}
	}
	if row == nil {
		return tools.Result{}, tools.Error(toolBrowserFiles + ": no such download; call " + toolBrowserFiles + " without arguments for the list")
	}
	v := brw.NewClassifier().Classify(brw.Action{Kind: brw.ActDownload, File: row.Name}, nil, brw.PageContext{})
	if v.Reason == brw.ReasonExecutable || v.Reason == brw.ReasonArchive {
		// browserFetchDownload never attaches these, so a card would only fail after approval.
		h.browserLog(s, bs, action, "download "+id, row.Host, bs.Control, proto.BrowserRefused, string(v.Class), v.Reason, "")
		return tools.Result{}, tools.Error(prompts.BrowserDownloadQuarantined(brw.WrapUntrustedInline(capStr(row.Name, 200))))
	}
	if v.Class != brw.ClassNone {
		p := &proto.BrowserPending{Class: string(v.Class), Reason: v.Reason, Host: row.Host, Label: row.Name}
		res, err := h.browserPendingResult(s, bs, name, action, args, p, true)
		if res.Approval != nil {
			var k browserCont
			_ = json.Unmarshal(res.Approval.Continuation, &k)
			k.Download = id
			res.Approval.Continuation, _ = json.Marshal(k)
			res.Approval.Scopes, res.Approval.GrantKey = nil, ""
		}
		return res, err
	}
	fileID, err := h.browserAttachDownload(ctx, s, bs, id)
	h.browserLog(s, bs, action, "download "+id, row.Host, bs.Control, map[bool]string{true: proto.BrowserOK, false: proto.BrowserInternal}[err == nil], "", "", "")
	if err != nil {
		return tools.Result{}, tools.Error(toolBrowserFiles + ": the download could not be attached")
	}
	return tools.Result{Text: jsonText(map[string]any{"file": map[string]any{"id": fileID, "name": brw.WrapUntrustedInline(capStr(row.Name, 200))}})}, nil
}

// browserPersonUpload turns the owner's choice of a chat file for the page's file
// chooser (the panel, in human control) into an upload request on a card, once
// only; "" when the card was made, else a refusal reason for the viewer.
func (h *Hub) browserPersonUpload(ctx context.Context, bs brw.Session, fileID string) string {
	if !proto.ValidSessionID(fileID) {
		return "bad_request"
	}
	s, err := h.store.Session(bs.SessionID)
	if err != nil || s.OwnerSub != bs.OwnerSub {
		return "ended"
	}
	if !h.brSafe().chooserOpen(bs.ID) {
		return "no_chooser"
	}
	args, _ := json.Marshal(map[string]string{"file_id": fileID})
	if err := h.browserUploadCheck(s, bs, args); err != nil {
		return "bad_file"
	}
	f, _ := h.store.File(fileID)
	label := capStr(f.Name, 200)
	fields := []approval.Field{{Key: "Action", Value: browserVerb("upload", label)}, {Key: "Site", Value: bs.Host}}
	if bs.Title != "" {
		fields = append(fields, approval.Field{Key: "Page", Value: brw.CleanLabel(bs.Title, 200)})
	}
	fields = append(fields, approval.Field{Key: "Why", Value: brw.ReasonText(brw.ReasonUpload, "en")},
		approval.Field{Key: "理由", Value: brw.ReasonText(brw.ReasonUpload, "ja")})
	if t := h.browserTargetFor(s.OwnerSub); t != nil && t.machine != "" {
		fields = append(fields, approval.Field{Key: "Browser on", Value: t.machine})
	}
	req := &approval.Request{Risk: approval.Other, TTL: browserApprovalTTL, Timeout: browserApprovalTimeout,
		ReplaceKey: "browser:" + bs.ID, Title: capStr("Upload \""+label+"\" on "+bs.Host, 110), Detail: approval.Detail{Fields: fields}}
	req.Continuation, _ = json.Marshal(browserCont{BrowserSessionID: bs.ID, Action: "upload", Args: args, Host: bs.Host,
		Class: string(approval.Other), Reason: brw.ReasonUpload, Label: label, Person: true})
	if _, err := h.requestApproval(ctx, s.ID, s.OwnerSub, toolBrowserFiles, tools.Result{Approval: req}); err != nil {
		return "bad_request"
	}
	h.browserLog(s, bs, string(brw.ActUpload), label, bs.Host, bs.Control, "pending", string(approval.Other), brw.ReasonUpload, "")
	return ""
}

func (sf *browserSafety) chooserOpen(bsid string) bool {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	return sf.choosers[bsid]
}

func (sf *browserSafety) setChooser(bsid string, open bool) {
	sf.mu.Lock()
	defer sf.mu.Unlock()
	if open {
		sf.choosers[bsid] = true
	} else {
		delete(sf.choosers, bsid)
	}
}

// --- handoff

func (h *Hub) browserHandoff(ctx context.Context, s *Session, input json.RawMessage) (tools.Result, error) {
	var q struct {
		Reason string `json:"reason"`
	}
	dec := json.NewDecoder(bytes.NewReader(orEmpty(input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil || strings.TrimSpace(q.Reason) == "" || utf8.RuneCountInString(q.Reason) > 500 {
		return tools.Result{}, tools.Error(toolBrowserHandoff + ": reason is required (at most 500 characters)")
	}
	tgt := h.browserTargetFor(s.OwnerSub)
	if tgt == nil {
		return tools.Result{}, tools.Error(browserCodeText(proto.BrowserOffline, ""))
	}
	bs, err := h.browserEnsure(ctx, s, tgt)
	if err != nil {
		return tools.Result{}, err
	}
	reason := strings.TrimSpace(q.Reason)
	ho := brw.Handoff{ID: proto.NewID(), OwnerSub: s.OwnerSub, BrowserSessionID: bs.ID, SessionID: s.ID, Reason: reason}
	if err := h.br.store.OpenHandoff(ho); err != nil {
		return tools.Result{}, tools.Error(toolBrowserHandoff + ": could not record the handoff")
	}
	h.browserRejectPending(s.OwnerSub, s.ID, bs.ID, takeControlReason)
	h.browserSetControl(s.OwnerSub, bs.ID, proto.ControlHuman)
	h.browserLog(s, bs, "handoff", "", bs.Host, proto.ControlHuman, proto.BrowserOK, "", "", "")
	if cur, err := h.br.store.OpenHandoffOf(s.OwnerSub, bs.ID); err == nil {
		h.browserPublish(bs.ID, map[string]any{"t": "handoff", "handoff": cur})
		h.browserSSE(s.ID, map[string]any{"handoff": cur})
	}
	return tools.Result{Text: prompts.BrowserHandoffAsked}, nil
}

// --- the browser session

// browserEnsure returns the chat's live browser session, starting (or moving) the
// owner's instance to it when needed.
func (h *Hub) browserEnsure(ctx context.Context, s *Session, tgt *browserTarget) (brw.Session, error) {
	sf := h.brSafe()
	sf.mu.Lock()
	lk := sf.starts[s.OwnerSub]
	if lk == nil {
		lk = &sync.Mutex{}
		sf.starts[s.OwnerSub] = lk
	}
	sf.mu.Unlock()
	lk.Lock()
	defer lk.Unlock()
	bs, err := h.br.store.LiveFor(s.OwnerSub, s.ID)
	if err == nil && bs.State == proto.BrowserRunning && bs.MachineID == tgt.machineID {
		return bs, nil
	}
	if err != nil {
		bs = brw.Session{ID: proto.NewID(), OwnerSub: s.OwnerSub, SessionID: s.ID, MachineID: tgt.machineID, State: proto.BrowserStarting,
			Control: proto.ControlAgent}
		ended, err := h.br.store.CreateSession(bs)
		if err != nil {
			return bs, tools.Error("could not start the browser")
		}
		for _, id := range ended {
			h.browserEnded(s.OwnerSub, id, "the browser moved to another chat")
		}
		bs, _ = h.br.store.Session(s.OwnerSub, bs.ID)
		h.browserPublishState(s.OwnerSub, bs.ID) // the chat's panel learns it at once (SSE "browser")
	} else if bs.MachineID != tgt.machineID {
		_, _ = h.store.db.Exec(`UPDATE browser_sessions SET machine_id=? WHERE id=? AND owner_sub=?`, tgt.machineID, bs.ID, s.OwnerSub)
		h.browserForget(bs.ID)
		bs.MachineID = tgt.machineID
	}
	id := proto.NewID()
	r, code := h.browserAsk(ctx, tgt.machineID, id, &proto.BrowserStart{RequestID: id, User: tgt.user, BrowserSessionID: bs.ID,
		SessionID: s.ID, Control: bs.Control, Policy: h.browserPolicy(s.OwnerSub, s.ID)}, browserStartWait)
	msg := ""
	if r != nil {
		code, msg = r.Code, r.Message
	}
	if code != proto.BrowserOK {
		why := code
		if code == proto.BrowserLimit && msg != "" {
			why = msg // over the profile's or the downloads' size cap: the owner clears it
		}
		_ = h.br.store.SetState(s.OwnerSub, bs.ID, proto.BrowserError, why)
		h.browserPublishState(s.OwnerSub, bs.ID)
		return bs, tools.Error("The browser could not start: " + browserCodeText(code, msg) + " Tell the user.")
	}
	_ = h.br.store.SetState(s.OwnerSub, bs.ID, proto.BrowserRunning, "")
	h.browserPublishState(s.OwnerSub, bs.ID)
	return h.br.store.Session(s.OwnerSub, bs.ID)
}

// browserEnded closes what hangs on a browser session that ended (moved or stopped).
func (h *Hub) browserEnded(owner, bsid, why string) {
	bs, err := h.br.store.Session(owner, bsid)
	if err != nil {
		return
	}
	h.browserRejectPending(owner, bs.SessionID, bsid, browserStoppedReason)
	if ho, err := h.br.store.OpenHandoffOf(owner, bsid); err == nil {
		_ = h.br.store.CloseHandoff(owner, ho.ID, brw.HandoffCancelled, "")
	}
	h.browserForget(bsid)
	h.brSafe().setChooser(bsid, false)
	h.browserPublish(bsid, map[string]any{"t": "state", "session": bs, "ended": why})
	h.browserSSE(bs.SessionID, map[string]any{"session": bs})
}

// browserSetControl stores a control state, tells the worker and the viewers.
func (h *Hub) browserSetControl(owner, bsid, control string) {
	bs, err := h.br.store.Session(owner, bsid)
	if err != nil || bs.Control == control {
		return
	}
	if err := h.br.store.SetControl(owner, bsid, control); err != nil {
		return
	}
	if tgt := h.browserTargetFor(owner); tgt != nil {
		if wc := h.worker(bs.MachineID); wc != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = wc.send(ctx, &proto.BrowserControl{BrowserSessionID: bsid, User: tgt.user, Control: control})
			cancel()
		}
	}
	h.browserPublishState(owner, bsid)
}

// browserPublishState sends the session's row to its viewers and its chat.
func (h *Hub) browserPublishState(owner, bsid string) {
	bs, err := h.br.store.Session(owner, bsid)
	if err != nil {
		return
	}
	h.browserPublish(bsid, map[string]any{"t": "state", "session": bs})
	h.browserSSE(bs.SessionID, map[string]any{"session": bs})
}

// browserSSE tells the chat's transcript about the browser ({"session"}, {"handoff"},
// {"event"}, {"log"}).
func (h *Hub) browserSSE(sessionID string, v map[string]any) {
	b, err := json.Marshal(v)
	if err != nil || sessionID == "" {
		return
	}
	h.broker.publish(sessionID, sseMsg{event: "browser", data: string(b)})
}

// browserLog writes one action log row and shows it to the viewers.
func (h *Hub) browserLog(s *Session, bs brw.Session, tool, target, host, control, outcome, class, reason, approvalID string) {
	actor := "agent"
	if tool == "takeover" {
		actor = "human"
	}
	a := brw.ActionLog{BrowserSessionID: bs.ID, SessionID: s.ID, OwnerSub: s.OwnerSub, Tool: tool, Target: target, Host: host,
		Control: control, Actor: actor, Outcome: outcome, Class: class, Reason: reason, ApprovalID: approvalID}
	if control == "" {
		a.Control = proto.ControlAgent
	}
	id, err := h.br.store.LogAction(a)
	if err != nil {
		return
	}
	a.ID, a.At = id, time.Now().UnixMilli()
	h.browserPublish(bs.ID, map[string]any{"t": "log", "entry": a})
}

// browserLists are the domain lists of a chat (DESIGN §36.8 rule 1).
func (h *Hub) browserLists(s *Session) brw.DomainLists { return h.browserListsFor(s.OwnerSub, s.ID) }

// browserPolicy is the one policy browser_start carries, for a chat's start and for
// a push of changed lists: the domain lists of browserListsFor and the session cap.
func (h *Hub) browserPolicy(owner, sessionID string) proto.BrowserPolicy {
	l := h.browserListsFor(owner, sessionID)
	on, sites := h.browserSites(owner, sessionID)
	return proto.BrowserPolicy{Allow: l.Allow, Deny: append(append([]string{}, l.GlobalDeny...), l.Deny...),
		SessionAllow: l.SessionAllow, MaxActions: h.cfg.Browser.limits().ActionsPerSession, AskNewSites: on, Sites: sites,
		HubHosts: l.HubHosts}
}

// browserSites is the navigation rule of a chat (DESIGN §36.26): whether it is on, and
// the sites sanctioned: the owner's allow list and trusted sites, the chat's
// allowlist, and the chat's recorded sites (the owner's messages and notes, the
// person's own navigation, cards the owner approved).
func (h *Hub) browserSites(owner, sessionID string) (on bool, sites brw.Sites) {
	st, _ := h.br.store.Settings(owner)
	allow, _, _ := h.br.store.Domains(owner)
	var chat []string
	if sessionID != "" {
		chat = h.store.SessionBrowser(sessionID).Allow
	}
	sites = brw.SitesOf(allow, st.TrustedSites, chat)
	if sessionID != "" {
		rows, _ := h.br.store.Sites(owner, sessionID)
		for _, r := range rows {
			if !slices.Contains(sites, r.Site) {
				sites = append(sites, r.Site)
			}
		}
	}
	return !st.AnySite, sites
}

// browserControlOf is the stored control state of a browser session now.
func (h *Hub) browserControlOf(bs brw.Session) string {
	if cur, err := h.br.store.Session(bs.OwnerSub, bs.ID); err == nil {
		return cur.Control
	}
	return bs.Control
}

// browserSanction records sites for a chat (source: brw.SiteFrom*).
func (h *Hub) browserSanction(owner, sessionID, source string, sites []string) {
	if h.br == nil || len(sites) == 0 || sessionID == "" {
		return
	}
	if n, err := h.br.store.AddSites(owner, sessionID, source, sites); err == nil && n > 0 {
		h.log.Info("browser: sites allowed for a chat", "session", sessionID, "source", source, "n", n)
	}
}

func (h *Hub) browserListsFor(owner, sessionID string) brw.DomainLists {
	l := brw.DomainLists{GlobalDeny: h.cfg.Browser.Deny}
	if sessionID != "" {
		l.SessionAllow = h.store.SessionBrowser(sessionID).Allow
	}
	l.Allow, l.Deny, _ = h.br.store.Domains(owner)
	// The hub's public name, the name of its OIDC callback and the identity provider.
	for _, raw := range []string{h.cfg.BaseURL, h.cfg.OIDC.RedirectURL, h.cfg.OIDC.Issuer} {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" && !strings.Contains(" "+strings.Join(l.HubHosts, " ")+" ", " "+u.Hostname()+" ") {
			l.HubHosts = append(l.HubHosts, u.Hostname())
		}
	}
	return l
}

// --- limits

// browserTurnKey identifies the running turn: the newest event that is a person's
// message or a note (not a tool result).
func (h *Hub) browserTurnKey(sessionID string) int64 {
	var seq int64
	_ = h.store.db.QueryRow(`SELECT seq FROM events WHERE session_id=? AND instr(raw, '"type":"user"') > 0
		AND instr(raw, '"tool_result"') = 0 ORDER BY seq DESC LIMIT 1`, sessionID).Scan(&seq)
	return seq
}

func (h *Hub) browserTurnCount(s *Session) int {
	key := h.browserTurnKey(s.ID)
	sf := h.brSafe()
	sf.mu.Lock()
	defer sf.mu.Unlock()
	t := sf.turns[s.ID]
	if t.key != key {
		return 0
	}
	return t.n
}

func (h *Hub) browserTurnAdd(s *Session) {
	key := h.browserTurnKey(s.ID)
	sf := h.brSafe()
	sf.mu.Lock()
	defer sf.mu.Unlock()
	t := sf.turns[s.ID]
	if t.key != key {
		t = browserTurn{key: key}
	}
	t.n++
	sf.turns[s.ID] = t
}

// browserSessionActions counts the chat's browser actions over its browser sessions.
func (h *Hub) browserSessionActions(s *Session) int {
	n := 0
	list, _ := h.br.store.SessionsOf(s.OwnerSub, s.ID)
	for _, b := range list {
		n += b.Actions
	}
	return n
}

// --- texts

func browserCodeText(code, workerMsg string) string {
	switch code {
	case proto.BrowserOffline:
		return "No browser is online for you right now (the browser's machine is offline). Tell the user."
	case proto.BrowserOwnerControl:
		return brw.MsgOwnerControl
	case proto.BrowserPaused:
		return brw.MsgPaused
	case proto.BrowserStaleRef:
		if workerMsg != "" {
			return workerMsg
		}
		return "That ref is not on the current page; call browser_look for fresh refs."
	case proto.BrowserNoChooser:
		return "No file chooser is open: click the page's file input (or its upload button) first, then call browser_files with upload."
	case proto.BrowserTimeout:
		return "The browser did not answer in time."
	case proto.BrowserCancelled:
		if workerMsg != "" {
			return workerMsg
		}
		return "The owner stopped this turn before the browser answered."
	case proto.BrowserNotRunning:
		return "The browser is not running; it starts again on the next call."
	case proto.BrowserNotConfigured:
		return "The browser is not set up for you on its machine."
	case proto.BrowserNotImplemented:
		return "This browser action is not available yet."
	case proto.BrowserLimit:
		if workerMsg != "" {
			return workerMsg
		}
		return "The browser's action limit was reached."
	}
	if workerMsg != "" {
		return workerMsg
	}
	switch code {
	case proto.BrowserSecretField:
		return brw.MsgPassword
	case proto.BrowserNavigated:
		return brw.MsgNavigated
	case proto.BrowserRefused:
		return "The browser refused this action."
	case proto.BrowserBadRequest:
		return "The browser did not understand this action."
	}
	return "The browser action failed."
}

func browserNavText(reason string) string {
	switch reason {
	case brw.NavScheme:
		return "Refused: only http and https pages can be opened."
	case brw.NavCredentials:
		return "Refused: a URL with a user name or password in it cannot be opened."
	case brw.NavHub:
		return "Refused: the browser cannot open mado itself."
	case brw.NavDenied:
		return "Refused: the user denied this site for the browser."
	case brw.NavNotAllowed:
		return "Refused: this site is not on the browser's allow list for this chat."
	}
	return "Refused: not a valid URL."
}

func browserLimitText(reason string, l brw.Limits) string {
	if reason == brw.LimitTurn {
		return fmt.Sprintf("Refused: this turn used its %d browser actions. End your turn and tell the user where you got to.", l.ActionsPerTurn)
	}
	return fmt.Sprintf("Refused: this chat used its %d browser actions. Tell the user.", l.ActionsPerSession)
}
