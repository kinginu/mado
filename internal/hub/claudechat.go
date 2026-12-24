package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
)

// Claude Code chats (M31, DESIGN §35): a chat session whose model runs as `claude -p`
// on a worker with the chat capability, with no local tools and the hub's tools
// through the mado MCP server. It is a worker session in every other respect: the
// shim, the transcript, usage from result.modelUsage, stop and resume, the rate-limit
// resume.

// KindClaudeChat is the session kind of a Claude Code chat.
const KindClaudeChat = "claude_chat"

// Chat backends of the new-chat form.
const (
	BackendClaude = "claude" // Claude Code (the default when a chat worker is online)
	BackendLight  = "light"  // the hub's lightweight runner (DESIGN §17.3)
)

// ClaudeChatConfig is [chat.claude].
type ClaudeChatConfig struct {
	// Enabled offers Claude Code chats (default true; they also need a worker with
	// chat = true).
	Enabled *bool `toml:"enabled"`
	// Machine pins the chats to one worker; "" = the first online chat worker by name.
	Machine string `toml:"machine"`
	// Profile is the form's default profile (default subscription).
	Profile string `toml:"profile"`
}

func (c ClaudeChatConfig) on() bool { return c.Enabled == nil || *c.Enabled }

func (c ClaudeChatConfig) profile() string {
	if c.Profile == "" {
		return proto.KindSubscription
	}
	return c.Profile
}

// chatUserKey names a user's chat directory on a worker: no sub or e-mail on disk.
func chatUserKey(sub string) string {
	sum := sha256.Sum256([]byte("mado-chat:" + sub))
	return hex.EncodeToString(sum[:8])
}

// chatSpec is the start_session chat part of a Claude Code chat, nil for others.
func (h *Hub) chatSpec(s *Session, defs []proto.ToolDef) *proto.ChatSpec {
	if s.Kind != KindClaudeChat {
		return nil
	}
	var names []string
	for _, d := range defs {
		names = append(names, d.Name)
	}
	return &proto.ChatSpec{UserKey: chatUserKey(s.OwnerSub), System: chat.ClaudeSystemFor(names)}
}

// chatMachines are the online workers that can run a chat on a profile kind, the
// pinned one alone when [chat.claude] machine is set.
func (h *Hub) chatMachines(profileKind string) []Machine {
	ms, _ := h.store.Machines()
	slices.SortFunc(ms, func(a, b Machine) int { return strings.Compare(a.Name, b.Name) })
	var out []Machine
	for _, m := range ms {
		if pin := h.cfg.Chat.Claude.Machine; pin != "" && m.Name != pin {
			continue
		}
		wc := h.worker(m.ID)
		if wc == nil || !h.hasCap(wc, proto.CapChat) || !h.hasCap(wc, proto.CapHubTools) {
			continue
		}
		if profileKind == proto.KindSubscription && !h.hasCap(wc, proto.CapChatSubscription) {
			continue
		}
		out = append(out, m)
	}
	return out
}

// claudeChatInfo is what the new-chat form needs: whether Claude Code chats can
// start, the default backend and profile, and why not when they cannot.
func (h *Hub) claudeChatInfo() map[string]any {
	on := h.cfg.Chat.Enabled && h.cfg.Chat.Claude.on()
	some, sub := len(h.chatMachines(proto.KindRouter)) > 0, len(h.chatMachines(proto.KindSubscription)) > 0
	backend := BackendLight
	if on && some {
		backend = BackendClaude
	}
	reason := ""
	switch {
	case !on:
		reason = "Claude Code chats are off on this hub ([chat.claude] enabled = false)."
	case !some:
		reason = "No worker with chat = true is online."
	case !sub:
		reason = "No chat worker has a subscription login in its chat config dir; router profiles still work."
	}
	return map[string]any{"available": on && some, "subscription": on && sub, "default_backend": backend,
		"default_profile": h.cfg.Chat.Claude.profile(), "reason": reason}
}

type claudeChatReq struct {
	Profile, Model, Title string
	Scope                 Scope
	Browser               SessionBrowser // DESIGN §36.13
	// Resume (DESIGN §21.6) continues a stopped chat's conversation on its machine.
	ResumeClaudeSessionID, ResumedFrom, MachineID string
}

// newClaudeChat creates a Claude Code chat and waits until its worker has started
// claude, so the first message can follow at once.
func (h *Hub) newClaudeChat(ctx context.Context, ws *WebSession, q claudeChatReq) (string, error) {
	if !h.cfg.Chat.Enabled || !h.cfg.Chat.Claude.on() {
		return "", userError("Claude Code chats are disabled on this hub")
	}
	title := strings.TrimSpace(q.Title)
	if utf8.RuneCountInString(title) > 120 {
		return "", userError("title too long")
	}
	if q.Profile == "" {
		q.Profile = h.cfg.Chat.Claude.profile()
	}
	prof, err := h.store.Profile(q.Profile)
	if err != nil {
		return "", userError("unknown profile")
	}
	model, err := pickMain(*prof, q.Model)
	if err != nil {
		return "", err
	}
	if err := q.Scope.Normalize(); err != nil {
		return "", err
	}
	if err := q.Browser.Normalize(); err != nil {
		return "", err
	}
	if err := h.checkProfileBudget(ws.User.Sub, prof.Name); err != nil {
		return "", err
	}
	var m *Machine
	for _, c := range h.chatMachines(prof.Kind) {
		if q.MachineID == "" || c.ID == q.MachineID {
			m = &c
			break
		}
	}
	if m == nil {
		if q.MachineID != "" {
			return "", userError("the machine of this chat is offline or no longer runs chats")
		}
		if prof.Kind == proto.KindSubscription && len(h.chatMachines(proto.KindRouter)) > 0 {
			return "", userError("no chat worker has a subscription login; choose a router profile or log in on the worker (see DESIGN §35)")
		}
		return "", userError("no worker that runs Claude Code chats is online")
	}
	wc := h.worker(m.ID)
	if wc == nil {
		return "", userError("machine is offline")
	}
	s := Session{ID: proto.NewID(), MachineID: m.ID, OwnerSub: ws.User.Sub, Kind: KindClaudeChat, ProfileName: prof.Name,
		MainModel: model, Title: title, PermissionMode: "default", ClaudeSessionID: q.ResumeClaudeSessionID, ResumedFrom: q.ResumedFrom}
	if err := h.store.CreateSession(s); err != nil {
		return "", userError("could not create session")
	}
	if err := h.store.SetSessionScope(s.ID, q.Scope); err != nil {
		return "", userError("could not create session")
	}
	if err := h.store.SetSessionBrowser(s.ID, q.Browser); err != nil { // DESIGN §36.13
		return "", userError("could not create session")
	}
	defs, _ := h.startToolDefs(&s)
	ack := make(chan string, 1)
	frame := &proto.StartSession{Header: proto.Header{ID: proto.NewID()}, SessionID: s.ID, Profile: h.resolveProfile(*prof),
		MainModel: model, PermissionMode: "default", ResumeClaudeSessionID: q.ResumeClaudeSessionID, ToolDefs: defs, Chat: h.chatSpec(&s, defs)}
	h.mu.Lock()
	h.starts[frame.ID] = s.ID
	h.acks[frame.ID] = ack
	if q.ResumeClaudeSessionID != "" {
		h.resumed[s.ID] = time.Now() // as newSession: not a stalled resume for reconcile
	}
	h.mu.Unlock()
	h.store.Audit(ws.User.Sub, "session_start", s.ID+" claude_chat "+m.Name+" "+prof.Name+" "+model+" scope="+q.Scope.Mode)
	if err := wc.send(ctx, frame); err != nil {
		h.mu.Lock()
		delete(h.acks, frame.ID)
		h.mu.Unlock()
		h.store.SetSessionError(s.ID, "could not reach machine")
		return "", userError("could not reach the machine")
	}
	select {
	case msg := <-ack:
		if msg != "" {
			return "", userError("the worker refused the chat: " + msg)
		}
	case <-time.After(20 * time.Second):
		h.mu.Lock()
		delete(h.acks, frame.ID)
		h.mu.Unlock()
	case <-ctx.Done():
	}
	return s.ID, nil
}

// maxChatContent bounds one message's content for claude (attachments inline, in a
// frame the worker reads with a 16 MiB limit).
const maxChatContent = 12 << 20

// claudeChatSend sends one user message to a Claude Code chat: mado's context block
// when the user's date changed since the last message, the attachments expanded as
// the lightweight chat does, then the text. The transcript stores the files as
// mado_file blocks and the text, never the context or base64.
func (h *Hub) claudeChatSend(ctx context.Context, ws *WebSession, s *Session, text string, fileIDs []string) error {
	text = strings.TrimSpace(text)
	if (text == "" && len(fileIDs) == 0) || len(text) > chat.MaxTextBytes || !utf8.ValidString(text) {
		return userError("empty or invalid message")
	}
	if len(fileIDs) > chat.MaxFiles {
		return userError(fmt.Sprintf("at most %d files per message", chat.MaxFiles))
	}
	if s.State == proto.StateExited || s.State == proto.StateDetached {
		return userError("this chat has stopped; resume it to continue")
	}
	if err := h.checkProfileBudget(s.OwnerSub, s.ProfileName); err != nil {
		return err
	}
	var content, echo []any
	zone := time.UTC
	if loc, err := records.LoadZone(h.userTZ(s.OwnerSub)); err == nil {
		zone = loc
	}
	now := time.Now().In(zone)
	today := now.Format("2006-01-02")
	var ctxLines []string
	if h.store.sessionOpt(s.ID, "last_date") != today {
		ctxLines = append(ctxLines, chat.DateLine(now))
	}
	note := h.pendingContextNote(s) // the project the chat was started from (DESIGN §37.3)
	if note != "" {
		ctxLines = append(ctxLines, note)
	}
	if len(ctxLines) > 0 {
		content = append(content, chat.ContextBlock(ctxLines...))
	}
	model := chat.Model{Vision: true, Documents: new(bool)} // PDFs as text: no document blocks through claude
	seen := map[string]bool{}
	for _, id := range fileIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		at, err := chatHost{h}.Attachment(s.OwnerSub, s.ID, id)
		if err != nil {
			return userError("unknown file")
		}
		bs, _, err := chat.ExpandFile(ctx, model, at)
		if err != nil {
			return err
		}
		for _, b := range bs {
			content = append(content, b)
		}
		echo = append(echo, map[string]any{"type": "mado_file", "file_id": at.ID, "name": at.Name, "mime": at.Mime})
	}
	if text != "" {
		content = append(content, messages.Block{Type: "text", Text: text})
		echo = append(echo, messages.Block{Type: "text", Text: text})
	}
	cb, _ := json.Marshal(content)
	eb, _ := json.Marshal(echo)
	if len(cb) > maxChatContent {
		return userError(fmt.Sprintf("the message with its attachments is too large for a Claude Code chat (%d MB at most)", maxChatContent>>20))
	}
	if err := h.sendToSession(ctx, s, &proto.UserMessage{SessionID: s.ID, Text: text, Content: cb, Echo: eb}); err != nil {
		return userError(err.Error())
	}
	_ = h.store.setSessionOpt(s.ID, "last_date", today)
	if note != "" {
		h.store.markContextSent(s.ID)
	}
	if s.Title == "" && text != "" {
		title := strings.Join(strings.Fields(text), " ")
		if r := []rune(title); len(r) > 60 {
			title = string(r[:60]) + "…"
		}
		_ = h.store.SetSessionTitle(s.ID, title)
	}
	h.store.Audit(ws.User.Sub, "message", fmt.Sprintf("%s len=%d files=%d", s.ID, len(text), len(fileIDs)))
	return nil
}

// hubToolAllowed: a permission prompt claude raised for one of the session's hub tools
// that runs without claude's prompt (added by a refresh after claude started).
func (h *Hub) hubToolAllowed(s *Session, toolName string, input json.RawMessage) bool {
	name, ok := strings.CutPrefix(toolName, "mcp__mado__")
	if !ok || s.IsChat() {
		return false
	}
	tc := h.sessionToolCtx(s)
	o := h.toolsFor(tc)
	if !o.has(name) { // an old name the relay maps (tool_alias.go)
		if n, _, ok, err := h.aliasCall(tc, name, input); ok && err == nil {
			name = n
		}
	}
	return o.has(name) && !o.ask[name]
}

// tellClaude gives an approval's outcome to a Claude Code session (DESIGN §35): as a
// user message claude answers, like the lightweight runner's note turn; a quiet note
// (or one over the budget) is only stored in the transcript. A note for a session
// whose machine is offline waits for it.
func (h *Hub) tellClaude(s *Session, kind, note string, quiet bool) {
	if s.State == proto.StateExited || s.State == proto.StateDetached {
		h.log.Info("approval note for a stopped session not delivered", "session", s.ID)
		return
	}
	if !quiet && h.checkProfileBudget(s.OwnerSub, s.ProfileName) != nil {
		quiet = true
	}
	ctx, cancel := context.WithTimeout(h.planCtx, 15*time.Second)
	defer cancel()
	if err := h.sendNote(ctx, s, kind, note, quiet); err != nil {
		_ = h.store.queueNoteOut(s.ID, kind, note, quiet)
	}
}

func (h *Hub) sendNote(ctx context.Context, s *Session, kind, note string, quiet bool) error {
	if quiet {
		return h.sendToSession(ctx, s, &proto.AppendNote{SessionID: s.ID, Note: kind, Text: note})
	}
	return h.sendToSession(ctx, s, &proto.UserMessage{SessionID: s.ID, Text: note, EchoNote: kind})
}

// flushNotesOut delivers the notes that waited for a session's machine.
func (h *Hub) flushNotesOut(ctx context.Context, s *Session) {
	for _, n := range h.store.notesOut(s.ID) {
		if err := h.sendNote(ctx, s, n.Kind, n.Text, n.Quiet); err != nil {
			return
		}
		h.store.dropNoteOut(n.ID)
	}
}

// claudeChatDetail adds a Claude Code chat's panel data to GET /api/sessions/{id}: its
// attachments, the hub tools it is offered now, this month's usage.
func (h *Hub) claudeChatDetail(s *Session, ws *WebSession, out map[string]any) {
	out["month_usage"] = h.store.MonthUsage(ws.User.Sub, monthOf(time.Now()))
	fs, _ := h.store.ReferencedSessionFiles(s.ID)
	list := make([]map[string]any, 0, len(fs))
	for _, f := range fs {
		list = append(list, fileJSON(&f))
	}
	out["files"] = list
	out["tools"] = h.toolsFor(h.sessionToolCtx(s)).Names()
}

// setChatScope changes a chat's knowledge scope (DESIGN §35); a live Claude Code chat
// gets its new tool list at once.
func (h *Hub) setChatScope(ctx context.Context, ws *WebSession, s *Session, sc Scope) error {
	if !(s.Kind == KindChat && !s.Concierge) && s.Kind != KindClaudeChat {
		return userError("only a chat has a knowledge scope")
	}
	if err := sc.Normalize(); err != nil {
		return err
	}
	if err := h.store.SetSessionScope(s.ID, sc); err != nil {
		return errors.New("could not store the scope")
	}
	h.store.Audit(ws.User.Sub, "session_scope", s.ID+" "+sc.Mode)
	if s.Kind == KindClaudeChat {
		h.refreshSessionTools(ctx, s)
	}
	return nil
}
