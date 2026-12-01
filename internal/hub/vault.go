package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/tools"
)

// The credential broker's hub side (DESIGN §32): the two chat tools, the approval for
// every release and the only code that sends vault_fill. No secret ever reaches it.

const (
	toolSiteLogins = "site_logins"
	toolSiteLogin  = "site_login"

	vaultApprovalTTL = 5 * time.Minute
	vaultFillTimeout = 90 * time.Second // the request's Timeout; the worker gives up at 60 s
	vaultFillWait    = 75 * time.Second
	vaultAskWait     = 20 * time.Second
	// vaultFresh: an approval older than this when the fill would go out is refused.
	vaultFresh = 2 * time.Minute
)

const vaultSchema = `
CREATE TABLE IF NOT EXISTS vault_releases(approval_id TEXT PRIMARY KEY, owner_sub TEXT NOT NULL, session_id TEXT NOT NULL,
  machine_id TEXT NOT NULL, vault_user TEXT NOT NULL, ref TEXT NOT NULL, item TEXT NOT NULL DEFAULT '', origin TEXT NOT NULL,
  decided_by TEXT NOT NULL, code TEXT NOT NULL DEFAULT '', sent_at INTEGER NOT NULL, finished_at INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS vault_releases_owner ON vault_releases(owner_sub, sent_at);
`

// VaultConfig is [vault] (DESIGN §32.5). Optional.
type VaultConfig struct {
	// Enabled defaults to true: the tools appear when a vault worker with a browser
	// is online for the user.
	Enabled *bool `toml:"enabled"`
	// ReleasesPerHour limits releases per user (default 10).
	ReleasesPerHour int `toml:"releases_per_hour"`
}

func (v VaultConfig) on() bool { return v.Enabled == nil || *v.Enabled }

func (v VaultConfig) perHour() int {
	if v.ReleasesPerHour <= 0 {
		return 10
	}
	return v.ReleasesPerHour
}

func (v VaultConfig) validate() error {
	if v.ReleasesPerHour < 0 || v.ReleasesPerHour > 1000 {
		return fmt.Errorf("[vault] releases_per_hour: 0..1000")
	}
	return nil
}

type vaultWaiter struct {
	machineID string
	ch        chan *proto.VaultResult
}

type vaultState struct {
	vaultMu    sync.Mutex
	vaultWaits map[string]vaultWaiter
}

func (h *Hub) setupVault() error {
	if _, err := h.store.db.Exec(vaultSchema); err != nil {
		return err
	}
	h.registerApproval(toolSiteLogin, vaultHandler{h})
	return nil
}

// onVaultStatus keeps the worker's account list; only a worker with the capability.
func (h *Hub) onVaultStatus(wc *workerConn, m *proto.VaultStatus) {
	var users []proto.VaultUser
	for _, u := range m.Users {
		if u.User != "" && len(u.User) <= 320 && utf8.ValidString(u.User) && len(users) < 100 {
			users = append(users, u)
		}
	}
	h.mu.Lock()
	if slices.Contains(wc.caps, proto.CapVault) {
		wc.vaultUsers = users
	}
	h.mu.Unlock()
}

func (h *Hub) onVaultResult(wc *workerConn, m *proto.VaultResult) {
	h.vaultMu.Lock()
	w, ok := h.vaultWaits[m.RequestID]
	h.vaultMu.Unlock()
	if !ok || w.machineID != wc.machineID {
		return
	}
	select {
	case w.ch <- m:
	default:
	}
}

// vaultTarget is the worker and vault user a mado user's releases go to.
type vaultTarget struct {
	machineID, machine, user string
	filler                   bool
}

// vaultTargetFor finds the online vault worker that lists the user (by sub, or by the
// e-mail the hub knows), preferring one with a browser, then by machine name.
func (h *Hub) vaultTargetFor(sub string) *vaultTarget {
	email := ""
	if u, err := h.store.User(sub); err == nil {
		email = u.Email
	}
	ms, _ := h.store.Machines()
	names := map[string]string{}
	for _, m := range ms {
		names[m.ID] = m.Name
	}
	var best *vaultTarget
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, wc := range h.workers {
		if !slices.Contains(wc.caps, proto.CapVault) {
			continue
		}
		for _, vu := range wc.vaultUsers {
			if vu.User != sub && (email == "" || !strings.EqualFold(vu.User, email)) {
				continue
			}
			t := &vaultTarget{machineID: id, machine: names[id], user: vu.User, filler: vu.Filler}
			if best == nil || (t.filler && !best.filler) || (t.filler == best.filler && t.machine < best.machine) {
				best = t
			}
		}
	}
	return best
}

// vaultAsk sends a broker frame and waits for its vault_result; on failure the
// result is nil and code says why.
func (h *Hub) vaultAsk(ctx context.Context, machineID, reqID string, f proto.Frame, wait time.Duration) (r *proto.VaultResult, code string) {
	wc := h.worker(machineID)
	if wc == nil {
		return nil, proto.VaultOffline
	}
	w := vaultWaiter{machineID: machineID, ch: make(chan *proto.VaultResult, 1)}
	h.vaultMu.Lock()
	if h.vaultWaits == nil {
		h.vaultWaits = map[string]vaultWaiter{}
	}
	h.vaultWaits[reqID] = w
	h.vaultMu.Unlock()
	defer func() {
		h.vaultMu.Lock()
		delete(h.vaultWaits, reqID)
		h.vaultMu.Unlock()
	}()
	if err := wc.send(ctx, f); err != nil {
		return nil, proto.VaultOffline
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case r := <-w.ch:
		return r, ""
	case <-t.C:
	case <-ctx.Done():
	}
	return nil, proto.VaultTimeout
}

// vaultWords are the fixed explanations the model gets; nothing from the worker but
// the code (and an origin the hub validated) reaches it.
var vaultWords = map[string]string{
	proto.VaultNotConfigured:    "you have no vault account on the browser machine",
	proto.VaultNoBrowser:        "no browser is attached for you on the browser machine",
	proto.VaultNoListing:        "the browser machine has no list of logins yet; the owner runs `mado vault check` there once",
	proto.VaultItemGone:         "that login is not (any more) in the collection shared with mado",
	proto.VaultNotLogin:         "that item is not a login with a password",
	proto.VaultReprompt:         "that login asks for the master password again in Bitwarden, and mado does not fill such logins",
	proto.VaultOriginMismatch:   "the page is not on one of that login's sites",
	proto.VaultMatchUnsupported: "that login matches its sites by a regular expression only, which mado does not support",
	proto.VaultNavigated:        "the page left the approved site between the approval and the fill",
	proto.VaultLoginFailed:      "the vault account could not log in (its API key may have been rotated)",
	proto.VaultLocked:           "the vault could not be unlocked",
	proto.VaultUnreachable:      "the vault server could not be reached",
	proto.VaultTOTPFailed:       "the one-time code could not be generated (Bitwarden needs a premium or paid organization account for it)",
	proto.VaultFillFailed:       "the browser could not type into the page",
	proto.VaultTimeout:          "the release took too long",
	proto.VaultReplay:           "this approval was already used",
	proto.VaultRateLimited:      "too many sign-ins in the last hour; try again later",
	proto.VaultBadRequest:       "the request was malformed",
	proto.VaultInternal:         "the vault broker failed",
	proto.VaultNotApproved:      "there is no approved, unexpired request for this sign-in",
	proto.VaultOffline:          "the browser machine is offline",
}

// errVault is a tool error naming a reason code; origin adds the page's origin.
func errVault(code, origin string) tools.Error {
	w, ok := vaultWords[code]
	if !ok {
		code, w = proto.VaultInternal, vaultWords[proto.VaultInternal]
	}
	if origin != "" && (code == proto.VaultOriginMismatch || code == proto.VaultNavigated) {
		w += " (the page is on " + origin + ")"
	}
	return tools.Error("not signed in (" + code + "): " + w)
}

// --- the tools

type vaultTools struct {
	h                *Hub
	sessionID, owner string
}

// vaultTools are offered only when a vault worker with a browser is online for the
// owner: nothing half-working is shown to the model.
func (h *Hub) vaultTools(s *Session) chat.ToolSet {
	if !h.cfg.Vault.on() || s.Concierge {
		return nil
	}
	if t := h.vaultTargetFor(s.OwnerSub); t == nil || !t.filler {
		return nil
	}
	return vaultTools{h: h, sessionID: s.ID, owner: s.OwnerSub}
}

func (v vaultTools) Defs() []messages.Tool {
	return []messages.Tool{
		{Name: toolSiteLogins,
			Description: "Lists the site logins mado can sign in with for the user in their browser, as references: ref, name, " +
				"the sites (origins) each applies to and whether it has a one-time code. Never usernames or passwords. " +
				"Give origin to list only the logins for that site.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"origin":{"type":"string","description":"a site such as https://example.com; omit for all"}},"additionalProperties":false}`)},
		{Name: toolSiteLogin,
			Description: "Signs in on the page now open in the user's browser with one of the logins from site_logins: mado types the " +
				"username, password and one-time code into the page after the user approves it on a card. You never see them. " +
				"Call it when the page shows the site's login form.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"ref":{"type":"string","description":"the ref from site_logins"}},"required":["ref"],"additionalProperties":false}`)},
	}
}

func decodeStrict(input json.RawMessage, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(input)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (v vaultTools) Run(ctx context.Context, name string, input json.RawMessage) (tools.Result, error) {
	switch name {
	case toolSiteLogins:
		return v.list(ctx, input)
	case toolSiteLogin:
		return v.login(ctx, input)
	}
	return tools.Result{}, tools.Error("unknown tool " + name)
}

func cleanVaultItem(it proto.VaultItem) (proto.VaultItem, bool) {
	if !proto.ValidVaultRef(it.Ref) || it.Name == "" || len(it.Name) > 800 || !utf8.ValidString(it.Name) ||
		len(it.Username) > 320 || !utf8.ValidString(it.Username) || len(it.Origins) > 50 {
		return it, false
	}
	var os []string
	for _, o := range it.Origins {
		if c := proto.CanonicalOrigin(o); c != "" {
			os = append(os, c)
		}
	}
	it.Origins = os
	if it.Origins == nil {
		it.Origins = []string{}
	}
	return it, true
}

func (v vaultTools) list(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Origin string `json:"origin"`
	}
	if err := decodeStrict(input, &in); err != nil {
		return tools.Result{}, tools.Error(`input: {"origin"?: string}`)
	}
	origin := ""
	if in.Origin = strings.TrimSpace(in.Origin); in.Origin != "" {
		if origin = proto.CanonicalOrigin(in.Origin); origin == "" {
			return tools.Result{}, tools.Error("origin: an http(s) site such as https://example.com")
		}
	}
	t := v.h.vaultTargetFor(v.owner)
	if t == nil {
		return tools.Result{}, errVault(proto.VaultNotConfigured, "")
	}
	id := proto.NewID()
	r, code := v.h.vaultAsk(ctx, t.machineID, id, &proto.VaultList{RequestID: id, User: t.user, Origin: origin}, vaultAskWait)
	if r == nil {
		return tools.Result{}, errVault(code, "")
	}
	if !r.OK {
		return tools.Result{}, errVault(r.Code, "")
	}
	out := []proto.VaultItem{}
	for _, it := range r.Items {
		if c, ok := cleanVaultItem(it); ok && len(out) < 200 {
			out = append(out, c)
		}
	}
	b, _ := json.Marshal(map[string]any{"logins": out})
	return tools.Result{Text: string(b) + "\nTo sign in, open the site's login page in the browser and call site_login with a ref."}, nil
}

// vaultCont is site_login's continuation: no secret, only what the fill needs.
type vaultCont struct {
	Ref       string `json:"ref"`
	Item      string `json:"item"`
	Origin    string `json:"origin"`
	MachineID string `json:"machine_id"`
	User      string `json:"user"`
}

func (v vaultTools) login(ctx context.Context, input json.RawMessage) (tools.Result, error) {
	var in struct {
		Ref string `json:"ref"`
	}
	if err := decodeStrict(input, &in); err != nil || !proto.ValidVaultRef(strings.TrimSpace(in.Ref)) {
		return tools.Result{}, tools.Error(`input: {"ref": a ref from site_logins}`)
	}
	ref := strings.ToLower(strings.TrimSpace(in.Ref))
	h := v.h
	if h.vaultReleasesSince(v.owner, time.Now().Add(-time.Hour)) >= h.cfg.Vault.perHour() {
		return tools.Result{}, errVault(proto.VaultRateLimited, "")
	}
	t := h.vaultTargetFor(v.owner)
	if t == nil {
		return tools.Result{}, errVault(proto.VaultNotConfigured, "")
	}
	id := proto.NewID()
	r, code := h.vaultAsk(ctx, t.machineID, id, &proto.VaultPrepare{RequestID: id, User: t.user, SessionID: v.sessionID, Ref: ref}, vaultAskWait)
	if r == nil {
		return tools.Result{}, errVault(code, "")
	}
	origin := proto.CanonicalOrigin(r.Origin)
	if !r.OK {
		return tools.Result{}, errVault(r.Code, origin)
	}
	it, ok := proto.VaultItem{}, false
	if r.Item != nil {
		it, ok = cleanVaultItem(*r.Item)
	}
	if !ok || origin == "" || !strings.EqualFold(it.Ref, ref) {
		return tools.Result{}, errVault(proto.VaultInternal, "")
	}
	host := origin
	if u, err := url.Parse(origin); err == nil {
		host = u.Host
	}
	username := it.Username
	if username == "" {
		username = "(not shown)"
	}
	totp := "no"
	if it.HasTOTP {
		totp = "yes, mado types the current code"
	}
	cont, _ := json.Marshal(vaultCont{Ref: ref, Item: it.Name, Origin: origin, MachineID: t.machineID, User: t.user})
	return tools.Result{Approval: &approval.Request{
		Title: render.Abbrev("Sign in to "+host+" with "+it.Name, 120),
		Detail: approval.Detail{Fields: []approval.Field{
			{Key: "Login", Value: render.Abbrev(it.Name, 200)},
			{Key: "Username", Value: username},
			{Key: "Typed into", Value: origin},
			{Key: "One-time code", Value: totp},
			{Key: "Browser on", Value: t.machine},
		}, Text: "mado will type this login into the page open on " + origin + " in the browser on " + t.machine +
			". The model never sees the password. The worker checks the page is still on this site right before typing. " +
			"Approve only if you want to sign in there now."},
		Risk:         approval.Credential,
		TTL:          vaultApprovalTTL,
		Timeout:      vaultFillTimeout,
		ReplaceKey:   "site_login:" + ref,
		Continuation: cont,
	}}, nil
}

// --- the release

type vaultHandler struct{ h *Hub }

func (v vaultHandler) Resume(ctx context.Context, c approval.Call) (approval.Outcome, error) {
	var cont vaultCont
	_ = json.Unmarshal(c.Continuation, &cont)
	if code := v.h.sendVaultFill(ctx, c.ID); code != proto.VaultOK {
		return approval.Outcome{}, errVault(code, "")
	}
	return approval.Outcome{Text: fmt.Sprintf("Filled the login %q into the page on %s. Check that the page signed in; you were not shown the password.",
		cont.Item, cont.Origin)}, nil
}

// vaultFillAllowed is the hub's rule for sending a vault_fill: a site_login request
// the owner approved once, before it expired, and only just now.
func vaultFillAllowed(a *toolApproval, now int64) bool {
	return a != nil && a.Tool == toolSiteLogin && a.State == apRunning && a.DecidedBy == "owner" &&
		a.Scope == string(approval.Once) && a.Doc.Risk == approval.Credential &&
		a.ExpiresAt > 0 && a.DecidedAt > 0 && a.DecidedAt <= a.ExpiresAt && now-a.DecidedAt <= vaultFresh.Milliseconds()
}

// sendVaultFill is the only place a vault_fill leaves the hub; it returns the reason
// code (a known one, whatever the worker said).
func (h *Hub) sendVaultFill(ctx context.Context, approvalID string) string {
	a, err := h.store.ToolApproval(approvalID)
	if err != nil || !vaultFillAllowed(a, nowMS()) {
		h.store.Audit(ownerOf(a), "vault_release_refused", approvalID+" "+proto.VaultNotApproved)
		return proto.VaultNotApproved
	}
	var cont vaultCont
	if json.Unmarshal(a.Doc.Continuation, &cont) != nil || !proto.ValidVaultRef(cont.Ref) || proto.CanonicalOrigin(cont.Origin) != cont.Origin {
		return proto.VaultBadRequest
	}
	// The machine must be there and still list this account for the owner.
	if h.worker(cont.MachineID) == nil {
		return proto.VaultOffline
	}
	if t := h.vaultTargetFor(a.Owner); t == nil || t.machineID != cont.MachineID || t.user != cont.User {
		return proto.VaultNotConfigured
	}
	if h.vaultReleasesSince(a.Owner, time.Now().Add(-time.Hour)) >= h.cfg.Vault.perHour() {
		return proto.VaultRateLimited
	}
	now := nowMS()
	// The primary key makes this the single send of the approval.
	if _, err := h.store.db.Exec(`INSERT INTO vault_releases(approval_id, owner_sub, session_id, machine_id, vault_user, ref, item, origin,
		decided_by, sent_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, a.ID, a.Owner, a.SessionID, cont.MachineID, cont.User, cont.Ref, cont.Item,
		cont.Origin, a.DecidedBy, now); err != nil {
		h.store.Audit(a.Owner, "vault_release_refused", a.ID+" "+proto.VaultReplay)
		return proto.VaultReplay
	}
	fctx, cancel := context.WithTimeout(ctx, vaultFillWait)
	defer cancel()
	r, code := h.vaultAsk(fctx, cont.MachineID, a.ID, &proto.VaultFill{RequestID: a.ID, User: cont.User, SessionID: a.SessionID,
		Ref: cont.Ref, Origin: cont.Origin}, vaultFillWait)
	switch {
	case r == nil:
	case r.OK && r.Code == proto.VaultOK:
		code = proto.VaultOK
	case vaultWords[r.Code] != "":
		code = r.Code
	default:
		code = proto.VaultInternal
	}
	_, _ = h.store.db.Exec(`UPDATE vault_releases SET code=?, finished_at=? WHERE approval_id=?`, code, nowMS(), a.ID)
	h.store.Audit(a.Owner, "vault_release", fmt.Sprintf("%s %s %s %s %s", a.SessionID, a.ID, cont.Ref, cont.Origin, code))
	return code
}

func ownerOf(a *toolApproval) string {
	if a == nil {
		return ""
	}
	return a.Owner
}

// vaultReleasesSince counts the releases sent for the owner since t.
func (h *Hub) vaultReleasesSince(owner string, t time.Time) int {
	var n int
	_ = h.store.db.QueryRow(`SELECT COUNT(*) FROM vault_releases WHERE owner_sub=? AND sent_at>=?`, owner, t.UnixMilli()).Scan(&n)
	return n
}

// vaultRelease is one row of the hub's release record.
type vaultRelease struct {
	ApprovalID, SessionID, MachineID, User, Ref, Item, Origin, DecidedBy, Code string
	SentAt, FinishedAt                                                         int64
}

func (s *Store) vaultReleases(owner string) []vaultRelease {
	rows, err := s.db.Query(`SELECT approval_id, session_id, machine_id, vault_user, ref, item, origin, decided_by, code, sent_at, finished_at
		FROM vault_releases WHERE owner_sub=? ORDER BY sent_at DESC`, owner)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []vaultRelease
	for rows.Next() {
		var r vaultRelease
		if rows.Scan(&r.ApprovalID, &r.SessionID, &r.MachineID, &r.User, &r.Ref, &r.Item, &r.Origin, &r.DecidedBy, &r.Code, &r.SentAt, &r.FinishedAt) == nil {
			out = append(out, r)
		}
	}
	return out
}
