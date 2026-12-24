package hub

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/media"
	"github.com/kinginu/mado/internal/proto"
)

// The live view's WebSocket to the SPA (DESIGN §36.10, protocol in §36.20):
//
//	GET /api/browser/sessions/{bsid}/live   (cookie; same-origin Origin required)
//
// Only the browser session's owner gets it (another user's id is 404). Server to
// client: the worker's MediaFrame messages unchanged (binary), and JSON texts
// {"t":"state"|"hello"|"input_refused"|"pong"|"event"|"log"|"handoff"|"tabs", …}. Client
// to server: {"t":"hello"|"view"|"input"|"dialog"|"tab"|"upload"|"ping", …} (the table
// in DESIGN §36.25). The screencast runs while at least one viewer is connected; the
// hub renews it every castRenew.

const (
	liveQueue     = 8
	liveReadLimit = 64 << 10
	liveWriteWait = 10 * time.Second
	livePing      = 30 * time.Second // server WebSocket pings; a dead viewer is dropped
	castRenew     = 30 * time.Second // the worker stops a cast not renewed for 75 s
	// Per viewer: messages per second (burst twice that) and the refusal notice rate.
	liveMsgRate   = 60
	liveRefuseGap = time.Second
)

// liveState are the browser sessions with viewers.
type liveState struct {
	mu   sync.Mutex
	sess map[string]*liveSess
	tabs map[string][]byte // browser session -> its newest {"t":"tabs"} message
}

// liveSess is one watched browser session.
type liveSess struct {
	owner, machine, user string
	viewers              map[*liveViewer]struct{}
	inSeq, castSeq       int64
	renew                chan struct{} // closed to stop the renewal loop
	cast                 proto.BrowserCast
}

// liveViewer is one connected panel.
type liveViewer struct {
	c        *websocket.Conn
	maxW     int // wanted frame size in pixels, 0 = the hub's default
	maxH     int
	tokens   float64
	tokAt    time.Time
	refused  time.Time
	outMu    sync.Mutex
	writeCtx context.Context
}

func (h *Hub) browserLiveRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/browser/sessions/{bsid}/live", h.handleBrowserLive)
}

func (h *Hub) handleBrowserLive(w http.ResponseWriter, r *http.Request) {
	ws := h.webSession(r)
	if ws == nil {
		apiError(w, http.StatusUnauthorized, "not logged in")
		return
	}
	if !h.sameOrigin(r.Header.Get("Origin")) {
		apiError(w, http.StatusForbidden, "bad origin")
		return
	}
	bsid := r.PathValue("bsid")
	if h.br == nil || !proto.ValidBrowserSessionID(bsid) {
		apiError(w, http.StatusNotFound, "no such browser session")
		return
	}
	// Scoped to the caller: another user's browser session is not found.
	bs, err := h.br.store.Session(ws.User.Sub, bsid)
	if err != nil || bs.EndedAt != 0 {
		apiError(w, http.StatusNotFound, "no such browser session")
		return
	}
	// The Origin was checked against base_url above; the library's own check compares
	// it with Host, which a reverse proxy may rewrite.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(liveReadLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	v := &liveViewer{c: c, tokens: 2 * liveMsgRate, tokAt: time.Now(), writeCtx: ctx}
	h.liveJoin(bs, v)
	defer h.liveLeave(bsid, v)
	sub, unsub := h.br.fan.Subscribe(bsid, liveQueue)
	defer unsub()
	first, _ := json.Marshal(map[string]any{"t": "state", "session": bs})
	hello, _ := json.Marshal(map[string]any{"t": "hello", "heartbeat_ms": livePing.Milliseconds(),
		"max_events": proto.MaxInputEvents, "max_text": proto.MaxInputText})
	go func() {
		defer cancel()
		if !v.write(websocket.MessageText, first) || !v.write(websocket.MessageText, hello) {
			return
		}
		if tabs := h.liveTabs(bsid); tabs != nil && !v.write(websocket.MessageText, tabs) {
			return
		}
		if !h.online(bs.MachineID) && !v.write(websocket.MessageText, []byte(`{"t":"machine","online":false}`)) {
			return
		}
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-sub.T: // its own queue: frames never push a state or an event out
				if !v.write(websocket.MessageText, m.Data) {
					return
				}
			case m := <-sub.C:
				typ := websocket.MessageText
				if m.Binary {
					typ = websocket.MessageBinary
				}
				if !v.write(typ, m.Data) {
					return
				}
			}
		}
	}()
	go func() {
		t := time.NewTicker(livePing)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Ping(pctx)
			pcancel()
			if err != nil {
				cancel()
				return
			}
		}
	}()
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			h.browserLiveMessage(ctx, ws, bsid, v, b)
		}
	}
}

// write sends one message to this viewer (the fan-out loop and the replies share it).
func (v *liveViewer) write(typ websocket.MessageType, b []byte) bool {
	v.outMu.Lock()
	defer v.outMu.Unlock()
	wctx, cancel := context.WithTimeout(v.writeCtx, liveWriteWait)
	defer cancel()
	return v.c.Write(wctx, typ, b) == nil
}

func (v *liveViewer) send(m map[string]any) {
	b, err := json.Marshal(m)
	if err == nil {
		go v.write(websocket.MessageText, b)
	}
}

// liveJoin registers a viewer before it subscribes (browserViewers needs the owner).
func (h *Hub) liveJoin(bs brw.Session, v *liveViewer) {
	user := ""
	if t := h.browserTargetFor(bs.OwnerSub); t != nil && t.machineID == bs.MachineID {
		user = t.user
	}
	l := &h.br.live
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sess == nil {
		l.sess = map[string]*liveSess{}
	}
	s := l.sess[bs.ID]
	if s == nil {
		base := time.Now().UnixMilli() * 1000
		s = &liveSess{owner: bs.OwnerSub, viewers: map[*liveViewer]struct{}{}, inSeq: base, castSeq: base}
		l.sess[bs.ID] = s
	}
	s.machine = bs.MachineID
	if user != "" {
		s.user = user
	}
	s.viewers[v] = struct{}{}
}

func (h *Hub) liveLeave(bsid string, v *liveViewer) {
	l := &h.br.live
	l.mu.Lock()
	defer l.mu.Unlock()
	if s := l.sess[bsid]; s != nil {
		delete(s.viewers, v)
	}
}

// browserViewers is called when a browser session's viewer count changes: the
// screencast runs while somebody watches (browser_cast on at every new viewer, so
// the worker sends the newest frame at once; off after the last leaves).
func (h *Hub) browserViewers(bsid string, n int) {
	l := &h.br.live
	l.mu.Lock()
	s := l.sess[bsid]
	if s == nil {
		l.mu.Unlock()
		return
	}
	if n == 0 {
		if s.renew != nil {
			close(s.renew)
			s.renew = nil
		}
		if len(s.viewers) == 0 { // else a viewer joined and is about to subscribe
			delete(l.sess, bsid)
		}
		s.castSeq++
		off := proto.BrowserCast{BrowserSessionID: bsid, User: s.user, On: false, Seq: s.castSeq}
		s.cast = proto.BrowserCast{}
		machine := s.machine
		l.mu.Unlock()
		if wc := h.worker(machine); wc != nil && off.User != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = wc.send(ctx, &off)
			cancel()
		}
		return
	}
	if s.renew == nil {
		s.renew = make(chan struct{})
		go h.liveRenew(bsid, s.renew)
	}
	l.mu.Unlock()
	h.liveCast(bsid, true, true)
}

// liveRenew repeats browser_cast on while viewers stay (the worker's lease).
func (h *Hub) liveRenew(bsid string, stop chan struct{}) {
	t := time.NewTicker(castRenew)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			h.liveCast(bsid, true, true)
		}
	}
}

// liveCast sends browser_cast with the size the viewers want (the largest of them,
// capped by [browser] max_width) and the owner's quality. Without force an unchanged
// cast is not sent again.
func (h *Hub) liveCast(bsid string, on, force bool) {
	l := &h.br.live
	l.mu.Lock()
	s := l.sess[bsid]
	var f proto.BrowserCast
	var machine string
	if s == nil {
		l.mu.Unlock()
		return
	}
	maxW, maxH := h.liveMaxSize()
	w, hh := 0, 0
	for v := range s.viewers { // a viewer that named no size wants the default
		vw, vh := v.maxW, v.maxH
		if vw == 0 {
			vw = maxW
		}
		if vh == 0 {
			vh = maxH
		}
		w, hh = max(w, vw), max(hh, vh)
	}
	w, hh = min(max(w, 1), maxW), min(max(hh, 1), maxH)
	fps, kibs := h.cfg.Browser.CastFPS, h.cfg.Browser.CastKiBs
	if fps <= 0 {
		fps = brw.CastFPS
	}
	if kibs <= 0 {
		kibs = brw.CastKiBPerSec
	}
	f = proto.BrowserCast{BrowserSessionID: bsid, User: s.user, On: on, MaxWidth: w, MaxHeight: hh,
		Quality: h.liveQuality(s.owner), MaxFPS: fps, MaxBytesPerSec: kibs << 10}
	if !force && f == s.cast {
		l.mu.Unlock()
		return
	}
	s.cast = f
	s.castSeq++
	f.Seq = s.castSeq
	machine = s.machine
	l.mu.Unlock()
	if f.User == "" {
		return
	}
	if wc := h.worker(machine); wc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = wc.send(ctx, &f)
		cancel()
	}
}

func (h *Hub) liveMaxSize() (int, int) {
	w := h.cfg.Browser.MaxWidth
	if w <= 0 {
		w = brw.CastMaxWidth
	}
	return w, max(w*brw.CastMaxHeight/brw.CastMaxWidth, 120)
}

func (h *Hub) liveQuality(owner string) int {
	if st, err := h.br.store.Settings(owner); err == nil && st.Quality > 0 && st.Quality <= 100 {
		return st.Quality
	}
	if q := h.cfg.Browser.Quality; q > 0 {
		return q
	}
	return brw.CastQuality
}

// liveMessage is a client's text message.
type liveMessage struct {
	T string `json:"t"`
	// hello: the canvas's CSS size and devicePixelRatio; view: the frame size wanted.
	W         float64 `json:"w"`
	H         float64 `json:"h"`
	DPR       float64 `json:"dpr"`
	MaxWidth  int     `json:"max_width"`
	MaxHeight int     `json:"max_height"`
	// input
	Events []proto.InputEvent `json:"events"`
	// dialog
	Accept bool   `json:"accept"`
	Text   string `json:"text"`
	// tab: the operation and the tab id; dialog: the dialog's id (a number)
	Op string          `json:"op"`
	ID json.RawMessage `json:"id"`
	// upload: one of the chat's files for the page's file chooser
	FileID string `json:"file_id"`
	// ping
	TS int64 `json:"ts"`
}

// liveMachine tells the viewers of a machine's watched sessions that it went offline
// or came back ({"t":"machine"}); the view says so instead of looking stalled.
func (h *Hub) liveMachine(machineID string, online bool) {
	if h.br == nil {
		return
	}
	l := &h.br.live
	l.mu.Lock()
	var ids []string
	for id, s := range l.sess {
		if s.machine == machineID {
			ids = append(ids, id)
		}
	}
	l.mu.Unlock()
	for _, id := range ids {
		h.browserPublish(id, map[string]any{"t": "machine", "online": online})
	}
}

// liveTabs is the newest tab list of a browser session, nil before the first.
func (h *Hub) liveTabs(bsid string) []byte {
	l := &h.br.live
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tabs[bsid]
}

// liveSetTabs keeps the newest tab list for viewers that join later and sends it.
func (h *Hub) liveSetTabs(bsid string, tabs any) {
	b, err := json.Marshal(map[string]any{"t": "tabs", "tabs": tabs})
	if err != nil {
		return
	}
	l := &h.br.live
	l.mu.Lock()
	if l.tabs == nil {
		l.tabs = map[string][]byte{}
	}
	l.tabs[bsid] = b
	l.mu.Unlock()
	h.br.fan.Publish(bsid, media.Msg{Data: b})
}

// liveForget drops what the live view keeps of an ended browser session.
func (h *Hub) liveForget(bsid string) {
	l := &h.br.live
	l.mu.Lock()
	delete(l.tabs, bsid)
	l.mu.Unlock()
}

// take spends one message token of the viewer.
func (v *liveViewer) take() bool {
	now := time.Now()
	v.tokens = math.Min(2*liveMsgRate, v.tokens+now.Sub(v.tokAt).Seconds()*liveMsgRate)
	v.tokAt = now
	if v.tokens < 1 {
		return false
	}
	v.tokens--
	return true
}

func (v *liveViewer) refuse(reason string) {
	if time.Since(v.refused) < liveRefuseGap {
		return
	}
	v.refused = time.Now()
	v.send(map[string]any{"t": "input_refused", "reason": reason})
}

// browserLiveMessage handles one text message of a viewer.
func (h *Hub) browserLiveMessage(ctx context.Context, ws *WebSession, bsid string, v *liveViewer, b []byte) {
	var m liveMessage
	if json.Unmarshal(b, &m) != nil {
		return
	}
	switch m.T {
	case "ping":
		v.send(map[string]any{"t": "pong", "ts": m.TS})
	case "hello", "view":
		w, hh := m.MaxWidth, m.MaxHeight
		if m.T == "hello" {
			dpr := m.DPR
			if dpr <= 0 || dpr > 4 || math.IsNaN(dpr) {
				dpr = 1
			}
			w, hh = int(m.W*dpr), int(m.H*dpr)
		}
		if w < 0 || hh < 0 || w > 8192 || hh > 8192 {
			return
		}
		h.br.live.mu.Lock()
		v.maxW, v.maxH = w, hh
		if w > 0 && w < 320 {
			v.maxW = 320
		}
		if hh > 0 && hh < 200 {
			v.maxH = 200
		}
		h.br.live.mu.Unlock()
		h.liveCast(bsid, true, false)
	case "input", "dialog", "tab", "upload":
		if !v.take() {
			v.refuse("rate")
			return
		}
		evs := m.Events
		switch m.T {
		case "dialog":
			typ := "dismiss"
			if m.Accept {
				typ = "accept"
			}
			var id int64
			if len(m.ID) > 0 && json.Unmarshal(m.ID, &id) != nil {
				v.refuse("bad_request")
				return
			}
			evs = []proto.InputEvent{{Kind: proto.InDialog, Type: typ, Text: m.Text, ID: id}}
		case "tab":
			var id string
			if len(m.ID) > 0 && json.Unmarshal(m.ID, &id) != nil {
				v.refuse("bad_request")
				return
			}
			evs = []proto.InputEvent{{Kind: proto.InTab, Type: m.Op, Text: id}}
		case "upload":
			evs = nil
		}
		if m.T != "upload" {
			if reason := validInput(evs); reason != "" {
				v.refuse(reason)
				return
			}
		}
		bs, err := h.br.store.Session(ws.User.Sub, bsid)
		if err != nil || bs.EndedAt != 0 {
			v.refuse("ended")
			return
		}
		if st := bs.Effective(); st != proto.ControlHuman {
			v.refuse(st) // agent or paused: the panel shows "take control" first
			return
		}
		if m.T == "upload" {
			if reason := h.browserPersonUpload(ctx, bs, m.FileID); reason != "" {
				v.refuse(reason)
			}
			return
		}
		h.liveInput(ctx, bsid, evs)
	}
}

// validInput checks a batch the way the worker will; "" when it is fine.
func validInput(evs []proto.InputEvent) string {
	if len(evs) == 0 || len(evs) > proto.MaxInputEvents {
		return "bad_request"
	}
	finite := func(fs ...float64) bool {
		for _, f := range fs {
			if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 100000 {
				return false
			}
		}
		return true
	}
	for _, e := range evs {
		switch e.Kind {
		case proto.InPointer, proto.InWheel, proto.InKey, proto.InTouch, proto.InDialog:
		case proto.InText:
			if e.Text == "" {
				return "bad_request"
			}
		case proto.InTab:
			switch e.Type {
			case "", proto.TabSwitch, proto.TabClose:
				if e.Text == "" || len(e.Text) > 64 {
					return "bad_request"
				}
			case proto.TabNew:
				if e.Text != "" {
					return "bad_request"
				}
			default:
				return "bad_request"
			}
		default:
			return "bad_request"
		}
		if len(e.Text) > proto.MaxInputText || !utf8.ValidString(e.Text) || len(e.Key) > 32 || len(e.Code) > 32 ||
			len(e.Type) > 16 || len(e.Points) > 10 || !finite(e.X, e.Y, e.DX, e.DY) {
			return "bad_request"
		}
		for _, p := range e.Points {
			if !finite(p.X, p.Y) {
				return "bad_request"
			}
		}
	}
	return ""
}

// liveInput sends a batch to the browser's worker, numbered for the worker's order.
func (h *Hub) liveInput(ctx context.Context, bsid string, evs []proto.InputEvent) {
	l := &h.br.live
	l.mu.Lock()
	s := l.sess[bsid]
	if s == nil || s.user == "" {
		l.mu.Unlock()
		return
	}
	s.inSeq++
	f := &proto.BrowserInput{BrowserSessionID: bsid, User: s.user, Events: evs, Seq: s.inSeq}
	machine := s.machine
	l.mu.Unlock()
	if h.browserMachine(bsid) != machine {
		return
	}
	if wc := h.worker(machine); wc != nil {
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = wc.send(wctx, f)
		cancel()
	}
}
