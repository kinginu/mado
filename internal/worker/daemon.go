// Package worker is the per-machine daemon: it keeps an outbound WebSocket to the hub,
// owns the tmux server, discovers shims through their unix sockets, relays frames and
// runs the loopback model router.
package worker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/router"
	"github.com/kinginu/mado/internal/shim"
	"github.com/kinginu/mado/internal/vault"
)

// Version is set by the main package.
var Version = "dev"

type Daemon struct {
	cfg    *Config
	log    *slog.Logger
	token  string
	tmux   Tmux
	router *router.Server

	claudeVersion string
	uploads       Uploads // the Files tab's open uploads (DESIGN §40.2)

	hubMu  sync.Mutex
	hub    *websocket.Conn
	hubGen uint64 // counts hub connections; a forwarded call remembers its own
	// The writer's priority (writeLive, writeMedia, sendBulk): live and media writers
	// waiting for hubMu, the condition lower classes wait on, the last live write.
	liveWaiting  atomic.Int32
	mediaWaiting atomic.Int32
	condOnce     sync.Once
	hubWake      *sync.Cond
	lastLive     atomic.Int64
	// dialClient, when set, dials the hub (tests use it to throttle the connection).
	dialClient *http.Client

	// calls are the hub tool calls forwarded and not yet answered (DESIGN §35).
	callsMu sync.Mutex
	calls   map[callKey]fwdCall

	history *historyShipper // nil unless claude_history (and no [ingest])
	ingest  *ingestRunner   // nil unless [ingest] is on (DESIGN §34)
	vault   *vault.Broker   // nil unless vault_file is set and usable (DESIGN §32)
	fillers *vault.Registry // the browsers; empty until the browser milestone supplies one
	browser *browserManager // nil unless [browser] is on and ready (DESIGN §36)

	mu       sync.Mutex
	sessions map[string]*session
	starting map[string]bool // startSession in progress; discover keeps off
}

type callKey struct{ sessionID, callID string }

type fwdCall struct {
	s   *session
	gen uint64
}

// ErrHubLost answers a hub tool call whose hub connection ended before its result.
const ErrHubLost = prompts.HubLost

type session struct {
	id          string
	lc          *proto.LineConn
	conn        net.Conn
	state       string
	claudeSID   string
	hubSeq      int64 // last seq handed to the hub
	routerToken string
}

func New(cfg *Config, log *slog.Logger) (*Daemon, error) {
	if cfg.TmuxBin == "" {
		return nil, errors.New("tmux not found; install it (brew install tmux) or set tmux_bin")
	}
	if _, err := exec.LookPath(cfg.TmuxBin); err != nil {
		return nil, fmt.Errorf("tmux not found at %s; install it (brew install tmux) or set tmux_bin", cfg.TmuxBin)
	}
	if _, err := exec.LookPath(cfg.ClaudeBin); err != nil {
		return nil, fmt.Errorf("claude not found at %s; install Claude Code (https://code.claude.com/docs/en/setup) or set claude_bin", cfg.ClaudeBin)
	}
	b, err := os.ReadFile(cfg.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("machine token: %w (run `mado enroll` first)", err)
	}
	if fi, err := os.Stat(cfg.TokenFile); err == nil && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must not be readable by group/others", cfg.TokenFile)
	}
	d := &Daemon{cfg: cfg, log: log, token: strings.TrimSpace(string(b)),
		tmux:     Tmux{Bin: cfg.TmuxBin, Socket: cfg.TmuxSocket, SystemdRun: UseScope(cfg.TmuxScope, os.Getenv, exec.LookPath), Log: log.Warn},
		sessions: map[string]*session{}, starting: map[string]bool{}, calls: map[callKey]fwdCall{}}
	if out, err := exec.Command(cfg.ClaudeBin, "--version").Output(); err == nil {
		d.claudeVersion = strings.TrimSpace(string(out))
	}
	d.fillers = &vault.Registry{}
	d.vault = newVault(cfg, d.fillers, log)
	d.fillers.OnChange(d.sendVaultStatus)
	d.setupBrowser()
	return d, nil
}

// newVault starts the credential broker when vault_file is set; a file with a wider
// mode, a bad entry or a missing bw turns the feature off with an error in the log.
func newVault(cfg *Config, fillers *vault.Registry, log *slog.Logger) *vault.Broker {
	if cfg.VaultFile == "" {
		return nil
	}
	b, err := vault.New(VaultOptions(cfg, fillers, log))
	if err != nil {
		log.Error("vault feature off", "err", err)
		return nil
	}
	log.Info("vault broker ready", "accounts", len(b.Accounts()))
	return b
}

// VaultOptions are the broker options of a worker config (also for `mado vault`).
func VaultOptions(cfg *Config, fillers *vault.Registry, log *slog.Logger) vault.Options {
	return vault.Options{File: cfg.VaultFile, Dir: cfg.VaultDir, Bin: cfg.BWBin, Fillers: fillers,
		ReleasesPerHour: cfg.VaultReleasesPerHour, Log: log}
}

// Fillers is the browser registry the browser milestone attaches to.
func (d *Daemon) Fillers() *vault.Registry { return d.fillers }

func (d *Daemon) sendVaultStatus() {
	if d.vault != nil {
		_ = d.send(&proto.VaultStatus{Users: d.vault.Users()})
	}
}

func (d *Daemon) Run(ctx context.Context) error {
	dirs := []string{d.cfg.RuntimeDir, d.cfg.SpoolDir}
	if d.cfg.Jobs {
		dirs = append(dirs, d.cfg.JobDir)
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	rs, err := router.Listen(d.cfg.RouterListen, router.New(d.log))
	if err != nil {
		return fmt.Errorf("router on %s: %w", d.cfg.RouterListen, err)
	}
	defer rs.Close()
	defer func() {
		// Leave the shims running; just hang up on them.
		d.mu.Lock()
		for _, s := range d.sessions {
			s.conn.Close()
		}
		d.mu.Unlock()
	}()
	d.router = rs
	d.log.Info("router listening", "addr", rs.Addr, "tmux_scope", d.tmux.SystemdRun != "")
	if strings.HasSuffix(d.cfg.RouterListen, ":0") {
		d.log.Warn("router_listen uses a random port: router sessions break when the daemon restarts")
	}

	if d.cfg.Ingest.On() {
		d.ingest = newIngestRunner(d)
		go d.ingest.run(ctx)
		if d.cfg.ClaudeHistory {
			d.log.Info("claude_history is superseded by [ingest]; the one-shot import is not run")
		}
	} else if d.cfg.ClaudeHistory {
		d.history = newHistoryShipper(d)
		go d.history.run(ctx)
	}
	if d.browser != nil {
		go d.browser.media.Run(ctx)
		defer d.browser.close()
	}
	d.discover(ctx)
	backoff := backoffInitial
	for {
		up, err := d.connectOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		backoff = resetBackoff(backoff, up)
		d.log.Warn("hub connection ended", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = growBackoff(backoff)
	}
}

const (
	backoffInitial = time.Second
	backoffMax     = 30 * time.Second
	// A connection that stayed up this long counts as healthy and resets the backoff.
	backoffHealthyUp = 5 * time.Second
)

// resetBackoff returns the initial backoff when the last connection was up long enough.
func resetBackoff(cur, up time.Duration) time.Duration {
	if up >= backoffHealthyUp {
		return backoffInitial
	}
	return cur
}

// growBackoff doubles the backoff, capped at backoffMax.
func growBackoff(cur time.Duration) time.Duration {
	cur *= 2
	if cur > backoffMax {
		cur = backoffMax
	}
	return cur
}

// connectOnce runs one hub connection and returns how long it was established.
func (d *Daemon) connectOnce(ctx context.Context) (up time.Duration, err error) {
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+d.token)
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	c, _, err := websocket.Dial(dctx, d.cfg.HubURL, &websocket.DialOptions{HTTPHeader: hdr, HTTPClient: d.dialClient})
	cancel()
	if err != nil {
		return 0, err
	}
	connected := time.Now()
	defer func() { up = time.Since(connected) }()
	defer c.CloseNow()
	c.SetReadLimit(16 << 20) // a digest's records arrive as one user_message (≤ 4 MiB of text)
	d.hubMu.Lock()
	d.hub = c
	d.hubGen++
	gen := d.hubGen
	d.hubMu.Unlock()
	defer func() {
		d.hubMu.Lock()
		d.hub = nil
		d.hubMu.Unlock()
		d.hubCond().Broadcast() // bulk writers waiting on this connection give up
		d.failCalls(func(f fwdCall) bool { return f.gen == gen }, ErrHubLost)
	}()
	d.log.Info("connected to hub", "url", d.cfg.HubURL)

	caps := []string{"router", "subscription", "approve", "spool", "gc"}
	if d.cfg.browserOnly() {
		caps = append(caps, proto.CapBrowserOnly) // no coding sessions, no fs frames (browser_dedicated.go)
	} else {
		caps = append(caps, proto.CapFS, proto.CapFSRead)                        // the file viewer (DESIGN §27)
		caps = append(caps, proto.CapFSList, proto.CapFSWrite, proto.CapFSRange) // the Files tab (DESIGN §40.2)
	}
	if d.history != nil {
		caps = append(caps, "history")
	}
	if d.ingest != nil {
		caps = append(caps, proto.CapIngest)
	}
	jobDir := ""
	if d.cfg.JobsReady(runtime.GOOS) {
		caps, jobDir = append(caps, proto.CapJobs), d.cfg.JobDir
	} else if d.cfg.Jobs {
		d.log.Warn("jobs = true but no subscription login found; not offering jobs", "credentials", filepath.Join(d.cfg.ClaudeHome, ".credentials.json"))
	}
	if d.vault != nil {
		caps = append(caps, proto.CapVault)
	}
	caps = append(caps, proto.CapHubTools) // DESIGN §35
	if d.browser != nil {
		caps = append(caps, proto.CapBrowser, proto.CapBrowserCancel) // DESIGN §36
	}
	if d.cfg.Chat {
		caps = append(caps, proto.CapChat)
		if d.cfg.ChatSubscriptionReady(runtime.GOOS) {
			caps = append(caps, proto.CapChatSubscription)
		}
	}
	if err := d.send(&proto.Hello{Machine: d.cfg.MachineName, Version: Version, ClaudeVersion: d.claudeVersion,
		Capabilities: caps, Projects: ListProjects(d.cfg.sessionRoots()), Roots: d.cfg.sessionRoots(), JobDir: jobDir}); err != nil {
		return 0, err
	}
	d.sendVaultStatus()
	if d.browser != nil {
		d.browser.sendStatus()
		d.browser.sendTabs()
	}
	if d.ingest != nil {
		d.ingest.hubReady.Store(false) // until this hub's ingest_rescan
		d.ingest.sendStatus()
	}
	d.discover(ctx)
	// The hub answers with profile refreshes, resyncs (from its own last contiguous
	// seq) and resumes for sessions that should be alive here but have no shim.
	if err := d.send(d.sessionsFrame()); err != nil {
		return 0, err
	}

	pctx, pcancel := context.WithCancel(ctx)
	defer pcancel()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-pctx.Done():
				return
			case <-t.C:
				ictx, icancel := context.WithTimeout(pctx, 15*time.Second)
				err := c.Ping(ictx)
				icancel()
				if err != nil {
					c.CloseNow()
					return
				}
			}
		}
	}()
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return 0, err
		}
		f, err := proto.Decode(b)
		if err != nil {
			d.log.Warn("bad hub frame", "err", err)
			continue
		}
		if m, ok := f.(*proto.ToolResult); ok {
			// Before the read can fail: an answer read here is not failed as lost.
			d.callsMu.Lock()
			delete(d.calls, callKey{m.SessionID, m.CallID})
			d.callsMu.Unlock()
		}
		go d.handleHub(ctx, f)
	}
}

// Frames to the hub share one connection, in three classes (DESIGN §34.3, §36.25):
// live frames (session events, states, tool calls, acks, browser control and action
// results) first, the browser's binary media next, ingestion last. A writer waits while
// a writer of a higher class waits, so a live frame waits at most for the one message
// being written, and media frames (one per browser session, replaced while waiting)
// go before any further ingestion batch.

const hubWriteTimeout = 30 * time.Second

// liveRecentFor: live traffic this recent makes the ingestion use smaller batches.
const liveRecentFor = 5 * time.Second

func (d *Daemon) send(f proto.Frame) error {
	b, err := proto.Encode(f)
	if err != nil {
		return err
	}
	return d.writeLive(b, nil)
}

// writeLive writes a frame ahead of any waiting bulk frame; before runs under the
// writer lock with the connection's generation, just before the write.
func (d *Daemon) writeLive(b []byte, before func(gen uint64)) error {
	d.liveWaiting.Add(1)
	d.hubMu.Lock()
	d.liveWaiting.Add(-1)
	defer func() {
		d.hubMu.Unlock()
		d.hubCond().Broadcast()
	}()
	d.lastLive.Store(time.Now().UnixNano())
	if d.hub == nil {
		return errors.New("hub not connected")
	}
	if before != nil {
		before(d.hubGen)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hubWriteTimeout)
	defer cancel()
	return d.hub.Write(ctx, websocket.MessageText, b)
}

// writeMedia writes a binary browser message when no live frame is waiting; it
// counts as interactive traffic for the ingestion's batch size.
func (d *Daemon) writeMedia(ctx context.Context, msg []byte) error {
	d.mediaWaiting.Add(1)
	d.hubMu.Lock()
	for d.liveWaiting.Load() > 0 && d.hub != nil && ctx.Err() == nil {
		d.hubCond().Wait()
	}
	d.mediaWaiting.Add(-1)
	defer func() {
		d.hubMu.Unlock()
		d.hubCond().Broadcast()
	}()
	if d.hub == nil {
		return errors.New("hub not connected")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.lastLive.Store(time.Now().UnixNano())
	return d.hub.Write(ctx, websocket.MessageBinary, msg)
}

// sendBulk writes an ingestion frame when no live or media frame is waiting.
func (d *Daemon) sendBulk(f proto.Frame) error {
	b, err := proto.Encode(f)
	if err != nil {
		return err
	}
	d.hubMu.Lock()
	defer func() {
		d.hubMu.Unlock()
		d.hubCond().Broadcast()
	}()
	for (d.liveWaiting.Load() > 0 || d.mediaWaiting.Load() > 0) && d.hub != nil {
		d.hubCond().Wait()
	}
	if d.hub == nil {
		return errors.New("hub not connected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), hubWriteTimeout)
	defer cancel()
	return d.hub.Write(ctx, websocket.MessageText, b)
}

// hubCond is the condition bulk writers wait on (created on first use).
func (d *Daemon) hubCond() *sync.Cond {
	d.condOnce.Do(func() { d.hubWake = sync.NewCond(&d.hubMu) })
	return d.hubWake
}

// liveRecent reports live frames written in the last liveRecentFor.
func (d *Daemon) liveRecent() bool {
	return time.Since(time.Unix(0, d.lastLive.Load())) < liveRecentFor
}

// forwardCall sends a shim's tool call to the hub and remembers it under the current
// hub connection, so the call fails at once if that connection ends first.
func (d *Daemon) forwardCall(s *session, f *proto.ToolCall) error {
	b, err := proto.Encode(f)
	if err != nil {
		return err
	}
	key := callKey{s.id, f.CallID}
	err = d.writeLive(b, func(gen uint64) {
		d.callsMu.Lock()
		if d.calls == nil {
			d.calls = map[callKey]fwdCall{}
		}
		d.calls[key] = fwdCall{s: s, gen: gen}
		d.callsMu.Unlock()
	})
	if err != nil {
		d.callsMu.Lock()
		delete(d.calls, key)
		d.callsMu.Unlock()
	}
	return err
}

// failCalls answers the forwarded calls that match with an error; text empty only
// forgets them (their shim is gone).
func (d *Daemon) failCalls(match func(fwdCall) bool, text string) {
	d.callsMu.Lock()
	var lost []callKey
	var to []*session
	for k, f := range d.calls {
		if match(f) {
			delete(d.calls, k)
			lost, to = append(lost, k), append(to, f.s)
		}
	}
	d.callsMu.Unlock()
	if text == "" {
		return
	}
	for i, k := range lost {
		_ = to[i].lc.Write(proto.Local{T: proto.LToolResult, CallID: k.callID, Text: text, IsError: true})
	}
}

func (d *Daemon) ack(ref string, err error) {
	a := &proto.Ack{Ref: ref, OK: err == nil}
	if err != nil {
		a.Error = err.Error()
	}
	_ = d.send(a)
}

func (d *Daemon) sessionsFrame() *proto.Sessions {
	d.mu.Lock()
	defer d.mu.Unlock()
	f := &proto.Sessions{Sessions: []proto.SessionInfo{}}
	for _, s := range d.sessions {
		f.Sessions = append(f.Sessions, proto.SessionInfo{SessionID: s.id, State: s.state, ClaudeSessionID: s.claudeSID, LastSeq: s.hubSeq})
	}
	f.Spools = SpoolIDs(d.cfg.SpoolDir, d.liveLocked)
	return f
}

// liveLocked: a shim is attached or being started. d.mu must be held.
func (d *Daemon) liveLocked(id string) bool {
	_, ok := d.sessions[id]
	return ok || d.starting[id]
}

func (d *Daemon) live(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.liveLocked(id)
}

func (d *Daemon) handleHub(ctx context.Context, f proto.Frame) {
	ref := proto.HeaderOf(f).ID
	switch m := f.(type) {
	case *proto.StartSession:
		if m.Refresh {
			d.ack(ref, d.refreshSession(m))
			return
		}
		d.ack(ref, d.startSession(ctx, m))
	case *proto.UserMessage:
		d.ack(ref, d.toShim(m.SessionID, proto.Local{T: proto.LUserMessage, Text: m.Text, Note: m.Note, Message: m.NoteText,
			Content: m.Content, Echo: m.Echo, EchoNote: m.EchoNote}))
	case *proto.SessionTools:
		// DESIGN §35: the hub's refreshed list; the shim tells the MCP server.
		err := proto.ValidateToolDefs(m.Tools)
		if err == nil {
			tools := m.Tools
			if tools == nil {
				tools = []proto.ToolDef{}
			}
			err = d.toShim(m.SessionID, proto.Local{T: proto.LTools, Tools: tools})
		}
		d.ack(ref, err)
	case *proto.SetPermissionMode:
		// DESIGN §25.3: the shim answers with mode_result; without a shim we answer.
		err := errors.New("permission mode " + m.Mode + " is not allowed")
		if proto.ClaudeModes[m.Mode] {
			err = d.toShim(m.SessionID, proto.Local{T: proto.LSetMode, RequestID: m.RequestID, Mode: m.Mode})
		}
		if err != nil {
			_ = d.send(&proto.ModeResult{SessionID: m.SessionID, RequestID: m.RequestID, Mode: m.Mode, Error: err.Error()})
		}
	case *proto.AppendNote:
		d.ack(ref, d.toShim(m.SessionID, proto.Local{T: proto.LNote, Note: m.Note, Text: m.Text}))
	case *proto.Interrupt:
		d.ack(ref, d.toShim(m.SessionID, proto.Local{T: proto.LInterrupt}))
	case *proto.StopSession:
		d.ack(ref, d.toShim(m.SessionID, proto.Local{T: proto.LStop}))
	case *proto.ApprovalResponse:
		switch m.Decision {
		case proto.DecisionAllow, proto.DecisionAllowSession, proto.DecisionDeny:
		default:
			d.ack(ref, errors.New("bad decision"))
			return
		}
		d.ack(ref, d.toShim(m.SessionID, proto.Local{T: proto.LApprovalResponse, RequestID: m.RequestID, Decision: m.Decision, Message: m.Message,
			UpdatedInput: m.UpdatedInput}))
	case *proto.ToolResult:
		// Forgotten in the read loop; a late answer to a failed call goes on and the
		// shim ignores it.
		ev := m.Event
		if len(ev) > 0 && (ev[0] != '{' || !json.Valid(ev) || len(ev) > 256<<10) {
			ev = nil
		}
		if err := d.toShim(m.SessionID, proto.Local{T: proto.LToolResult, CallID: m.CallID, Text: m.Content, IsError: m.IsError, Raw: ev}); err != nil {
			d.log.Info("tool result for a session without a shim", "session", m.SessionID)
		}
	case *proto.ListSessions:
		d.discover(ctx)
		_ = d.send(d.sessionsFrame())
	case *proto.Resync:
		d.ack(ref, d.toShim(m.SessionID, proto.Local{T: proto.LReplay, FromSeq: m.FromSeq}))
	case *proto.HistoryOffsets:
		if d.history != nil {
			d.history.offsets(m)
		}
	case *proto.HistoryRescan:
		if d.history != nil {
			d.history.poke()
		}
	case *proto.IngestAck:
		if d.ingest != nil {
			d.ingest.onAck(m)
		}
	case *proto.IngestRescan:
		if d.ingest != nil {
			d.ingest.parts.Store(slices.Contains(m.Features, proto.IngestFeatureParts))
			d.ingest.hubReady.Store(true)
			d.ingest.poke()
		}
	case *proto.FSInspect:
		if d.cfg.browserOnly() {
			_ = d.send(fsRefused(m.RequestID))
			return
		}
		_ = d.send(d.fsInspect(ctx, m))
	case *proto.FSPrepare:
		if d.cfg.browserOnly() {
			_ = d.send(fsRefused(m.RequestID))
			return
		}
		_ = d.send(d.fsPrepare(ctx, m))
	case *proto.FSRead:
		if d.cfg.browserOnly() {
			_ = d.send(fsRefused(m.RequestID))
			return
		}
		if m.Download { // file bytes wait for live frames (DESIGN §34.3)
			_ = d.sendBulk(d.fsRead(m))
		} else {
			_ = d.send(d.fsRead(m))
		}
	case *proto.FSList:
		if d.cfg.browserOnly() {
			_ = d.send(fsRefused(m.RequestID))
			return
		}
		_ = d.send(d.fsList(m))
	case *proto.FSWrite:
		if d.cfg.browserOnly() {
			_ = d.send(fsRefused(m.RequestID))
			return
		}
		_ = d.send(d.fsWrite(m))
	case *proto.VaultList, *proto.VaultPrepare, *proto.VaultFill:
		_ = d.send(d.vaultFrame(ctx, f))
	case *proto.BrowserStart, *proto.BrowserStop, *proto.BrowserAction, *proto.BrowserQuery,
		*proto.BrowserControl, *proto.BrowserCast, *proto.BrowserInput, *proto.BrowserCancel:
		d.browserFrame(ctx, f) // DESIGN §36.6
	case *proto.GC:
		if ids := CollectSpools(d.cfg.SpoolDir, m.SessionIDs, d.live, d.cfg.Retention(), time.Now()); len(ids) > 0 {
			d.log.Info("spools collected", "sessions", len(ids))
		}
	default:
		d.ack(ref, fmt.Errorf("unexpected frame %s", proto.HeaderOf(f).T))
	}
}

// vaultFrame answers a broker frame; without the feature every one is not_configured.
func (d *Daemon) vaultFrame(ctx context.Context, f proto.Frame) *proto.VaultResult {
	if d.vault == nil {
		var id string
		switch m := f.(type) {
		case *proto.VaultList:
			id = m.RequestID
		case *proto.VaultPrepare:
			id = m.RequestID
		case *proto.VaultFill:
			id = m.RequestID
		}
		return &proto.VaultResult{RequestID: id, Code: proto.VaultNotConfigured}
	}
	return d.vault.Handle(ctx, f)
}

func (d *Daemon) toShim(id string, m proto.Local) error {
	d.mu.Lock()
	s := d.sessions[id]
	d.mu.Unlock()
	if s == nil {
		return errors.New("no such session on this machine")
	}
	return s.lc.Write(m)
}

func randomToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// refreshSession re-registers a live session's router token with the profile and
// keys the hub pushes after a reconnect. Nothing is spawned.
func (d *Daemon) refreshSession(m *proto.StartSession) error {
	d.mu.Lock()
	s := d.sessions[m.SessionID]
	d.mu.Unlock()
	if s == nil {
		return errors.New("no live shim for this session")
	}
	if m.Profile.Kind != proto.KindRouter {
		return nil
	}
	if err := router.Validate(m.Profile); err != nil {
		return err
	}
	if s.routerToken == "" {
		return errors.New("session has no persisted router token")
	}
	d.router.Register(s.routerToken, s.id, m.Profile)
	d.log.Info("router profile refreshed", "session", s.id, "profile", m.Profile.Name)
	return nil
}

func (d *Daemon) startSession(ctx context.Context, m *proto.StartSession) error {
	if !proto.ValidSessionID(m.SessionID) {
		return errors.New("bad session id")
	}
	if ctx.Err() != nil {
		return errors.New("worker is shutting down")
	}
	if m.SeqBase < 0 || m.FromSeq < 0 {
		return errors.New("bad seq")
	}
	if err := d.cfg.localCodeRefused(m); err != nil {
		return err
	}
	d.mu.Lock()
	_, exists := d.sessions[m.SessionID]
	busy := d.starting[m.SessionID]
	if !exists && !busy {
		d.starting[m.SessionID] = true
	}
	d.mu.Unlock()
	if exists || busy {
		return errors.New("session already running")
	}
	defer func() {
		d.mu.Lock()
		delete(d.starting, m.SessionID)
		d.mu.Unlock()
	}()
	sock := shim.SockPath(d.cfg.RuntimeDir, m.SessionID)
	params := SpawnParams{ClaudeBin: d.cfg.ClaudeBin, ShimBin: d.cfg.ShimBin, SocketPath: sock,
		ClaudeConfigBase: d.cfg.ClaudeConfigBase}
	if d.cfg.Jobs {
		params.JobDir = d.cfg.JobDir
	}
	if d.cfg.Chat {
		params.ChatDir = d.cfg.ChatDir
	}
	var token string
	if m.Profile.Kind == proto.KindRouter {
		token = randomToken()
		params.RouterURL, params.RouterToken = d.router.URL(), token
	}
	spawn, err := BuildSpawn(m, d.cfg.sessionRoots(), params)
	if err != nil {
		return err
	}
	spawn.RouterToken = token
	if token != "" {
		d.router.Register(token, m.SessionID, m.Profile)
	}
	fail := func(err error) error {
		if token != "" {
			d.router.Unregister(token)
		}
		return err
	}
	argv := ShimArgv(d.cfg.ShimBin, m.SessionID, d.cfg.RuntimeDir, d.cfg.SpoolDir, m.ResumeClaudeSessionID, m.SeqBase)
	if err := d.tmux.StartWindow(ctx, WindowName(m.SessionID), argv); err != nil {
		return fail(err)
	}
	var s *session
	for i := 0; i < 100; i++ {
		if s, err = d.attach(ctx, m.SessionID, m.FromSeq, false, token); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return fail(fmt.Errorf("shim did not come up: %w", err))
	}
	if err := s.lc.Write(proto.Local{T: proto.LStart, Spawn: spawn}); err != nil {
		return fail(err)
	}
	d.log.Info("session started", "session", m.SessionID, "profile", m.Profile.Name, "cwd", spawn.CWD,
		"resume", m.ResumeClaudeSessionID)
	return nil
}

// ShimArgv is the command line of the tmux window for a session.
func ShimArgv(shimBin, sessionID, runtimeDir, spoolDir, resumeID string, seqBase int64) []string {
	argv := []string{shimBin, "shim", "--session", sessionID, "--runtime-dir", runtimeDir, "--spool-dir", spoolDir}
	if resumeID != "" {
		argv = append(argv, "--resume", resumeID)
	}
	if seqBase > 0 {
		argv = append(argv, "--seq-base", fmt.Sprint(seqBase))
	}
	return argv
}

// discover attaches to every shim socket in the runtime dir that we are not attached to.
func (d *Daemon) discover(ctx context.Context) {
	ents, err := os.ReadDir(d.cfg.RuntimeDir)
	if err != nil {
		return
	}
	windows := map[string]bool{}
	for _, w := range d.tmux.Windows(ctx) {
		windows[w] = true
	}
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".sock")
		if !ok || !proto.ValidSessionID(id) {
			continue
		}
		d.mu.Lock()
		_, have := d.sessions[id]
		have = have || d.starting[id]
		d.mu.Unlock()
		if have {
			continue
		}
		// Hold: the hub's resync tells the shim where to start.
		if _, err := d.attach(ctx, id, 0, true, shim.ReadToken(d.cfg.SpoolDir, id)); err != nil {
			d.log.Info("stale shim socket", "session", id, "err", err, "window", windows[WindowName(id)])
		}
	}
}

// attach connects to a shim as the daemon and starts relaying.
func (d *Daemon) attach(ctx context.Context, id string, fromSeq int64, hold bool, token string) (*session, error) {
	sock := shim.SockPath(d.cfg.RuntimeDir, id)
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return nil, err
	}
	lc := proto.NewLineConn(c)
	if err := lc.Write(proto.Local{T: proto.LHello, Role: "daemon", FromSeq: fromSeq, Hold: hold}); err != nil {
		c.Close()
		return nil, err
	}
	s := &session{id: id, lc: lc, conn: c, state: proto.StateStarting, hubSeq: fromSeq, routerToken: token}
	d.mu.Lock()
	if old, ok := d.sessions[id]; ok {
		d.mu.Unlock()
		c.Close()
		return old, nil
	}
	d.sessions[id] = s
	d.mu.Unlock()
	if hold {
		// A shim that outlived the previous daemon: its claude still uses the token it
		// was given. Accept it now; the hub's profile refresh fills in the upstreams.
		if token != "" {
			d.router.Reserve(token, id)
		}
		d.log.Info("attached to running shim", "session", id, "router_token", s.routerToken != "")
	}
	go d.relay(ctx, s)
	return s, nil
}

// relay forwards shim frames to the hub until the shim goes away.
func (d *Daemon) relay(ctx context.Context, s *session) {
	defer func() {
		s.conn.Close()
		d.mu.Lock()
		delete(d.sessions, s.id)
		d.mu.Unlock()
		d.failCalls(func(f fwdCall) bool { return f.s == s }, "") // the shim fails them itself
		if s.routerToken != "" {
			d.router.Unregister(s.routerToken)
		}
		if ctx.Err() != nil {
			return // shutting down: the shims may die with us; leave them resumable
		}
		if s.state != proto.StateExited && s.state != proto.StateDetached {
			// Lost without saying goodbye (tmux server gone, shim killed). Tell the
			// hub what is still alive; it resumes the missing session (DESIGN §8).
			d.log.Warn("shim lost", "session", s.id, "state", s.state)
			_ = d.send(d.sessionsFrame())
		}
	}()
	for {
		var m proto.Local
		if err := s.lc.Read(&m); err != nil {
			return
		}
		switch m.T {
		case proto.LEvent:
			if err := d.send(&proto.Event{SessionID: s.id, Seq: m.Seq, Raw: m.Raw}); err == nil {
				d.mu.Lock()
				if m.Seq > s.hubSeq {
					s.hubSeq = m.Seq
				}
				d.mu.Unlock()
			}
		case proto.LState:
			d.mu.Lock()
			s.state, s.claudeSID = m.State, m.ClaudeSessionID
			d.mu.Unlock()
			_ = d.send(&proto.SessionState{SessionID: s.id, State: m.State, ClaudeSessionID: m.ClaudeSessionID,
				ExitCode: m.ExitCode, Error: m.Error})
		case proto.LApprovalRequest:
			input := m.Input
			if len(input) == 0 || !json.Valid(input) {
				input = json.RawMessage("{}")
			}
			_ = d.send(&proto.ApprovalRequest{SessionID: s.id, RequestID: m.RequestID, ToolName: m.ToolName, Input: input})
		case proto.LModeResult:
			_ = d.send(&proto.ModeResult{SessionID: s.id, RequestID: m.RequestID, Mode: m.Mode, OK: m.Error == "", Error: m.Error})
		case proto.LToolCall:
			args := m.Input
			if len(args) == 0 || !json.Valid(args) {
				args = json.RawMessage("{}")
			}
			if err := d.forwardCall(s, &proto.ToolCall{SessionID: s.id, CallID: m.CallID, Name: m.ToolName, Args: args}); err != nil {
				_ = s.lc.Write(proto.Local{T: proto.LToolResult, CallID: m.CallID, Text: "mado: the hub is not connected", IsError: true})
			}
		}
	}
}
