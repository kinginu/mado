package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/render"
	"github.com/kinginu/mado/internal/tools"
	"github.com/kinginu/mado/internal/webpush"
)

// Web Push (DESIGN §31.9): "approval needed" and "reply ready" to the owner's
// devices; payloads carry a generic title, the session title and a path, nothing else.

// PushConfig is [push].
type PushConfig struct {
	// Enabled defaults to true; nothing is sent until a device subscribes.
	Enabled *bool `toml:"enabled"`
	// Subject is the VAPID contact (mailto: or https:); default base_url.
	Subject string `toml:"subject"`
	// EndpointHosts replaces the allowlist of push service hosts ("*.x" matches
	// subdomains); empty = the known browser push services.
	EndpointHosts []string `toml:"endpoint_hosts"`
	// AllowAnyHost drops the host allowlist; https and public addresses are still required.
	AllowAnyHost bool `toml:"allow_any_host"`
}

func (p *PushConfig) applyDefaults(baseURL string) error {
	if p.Enabled == nil {
		on := true
		p.Enabled = &on
	}
	if p.Subject == "" {
		p.Subject = baseURL
	}
	if !strings.HasPrefix(p.Subject, "mailto:") && !strings.HasPrefix(p.Subject, "https://") && !strings.HasPrefix(p.Subject, "http://") {
		return errors.New("[push] subject must be a mailto: or https: URL")
	}
	if len(p.EndpointHosts) == 0 {
		p.EndpointHosts = webpush.DefaultHosts
	}
	return nil
}

type pushJob struct {
	owner   string
	only    string // one subscription id; "" = every device of the owner
	payload []byte
	ttl     time.Duration
	urgency string
}

type pushState struct {
	keys    *webpush.Keys
	subject string
	client  *http.Client
	check   func(endpoint string) error
	queue   chan pushJob
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	retries []time.Duration // waits before the second and later attempts
}

// pushSub is a stored subscription.
type pushSub struct {
	ID, Owner, Endpoint, P256dh, Auth, Device string
	CreatedAt, LastSuccessAt, LastErrorAt     int64
	LastError                                 string
}

const pushSubCols = `id, owner_sub, endpoint, p256dh, auth, device, created_at, last_success_at, last_error, last_error_at`

func (s *Store) pushSubs(q string, args ...any) ([]*pushSub, error) {
	rows, err := s.db.Query(`SELECT `+pushSubCols+` FROM push_subscriptions WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pushSub
	for rows.Next() {
		var p pushSub
		if err := rows.Scan(&p.ID, &p.Owner, &p.Endpoint, &p.P256dh, &p.Auth, &p.Device, &p.CreatedAt, &p.LastSuccessAt, &p.LastError, &p.LastErrorAt); err != nil {
			return nil, err
		}
		out = append(out, &p)
	}
	return out, rows.Err()
}

// vapidKeys loads the hub's VAPID keys, generating them on first start. They live in
// the database (mode 0600), never in a config file.
func (s *Store) vapidKeys() (*webpush.Keys, error) {
	var pem string
	err := s.db.QueryRow(`SELECT private_pem FROM push_vapid WHERE id=1`).Scan(&pem)
	if err == nil {
		return webpush.ParsePEM([]byte(pem))
	}
	k, err := webpush.GenerateKeys()
	if err != nil {
		return nil, err
	}
	b, err := k.MarshalPEM()
	if err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO push_vapid(id, private_pem, created_at) VALUES(1,?,?)`, string(b), nowMS()); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT private_pem FROM push_vapid WHERE id=1`).Scan(&pem); err != nil {
		return nil, err
	}
	return webpush.ParsePEM([]byte(pem))
}

func (h *Hub) setupPush() error {
	c := &h.cfg.Push
	if err := c.applyDefaults(h.cfg.BaseURL); err != nil {
		return err
	}
	if !*c.Enabled {
		return nil
	}
	keys, err := h.store.vapidKeys()
	if err != nil {
		return fmt.Errorf("push keys: %w", err)
	}
	client := tools.Guard{}.Client(15 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return errors.New("push services do not redirect") }
	ctx, cancel := context.WithCancel(context.Background())
	p := &pushState{keys: keys, subject: c.Subject, client: client, queue: make(chan pushJob, 256), ctx: ctx, cancel: cancel,
		done: make(chan struct{}), retries: []time.Duration{2 * time.Second, 10 * time.Second},
		check: func(ep string) error { return webpush.ValidateEndpoint(ep, c.EndpointHosts, c.AllowAnyHost) }}
	h.push = p
	go h.pushLoop(p)
	return nil
}

func (h *Hub) closePush() {
	if h.push != nil {
		h.push.cancel()
		<-h.push.done
	}
}

// enqueuePush never blocks the caller; a full queue drops the message.
func (h *Hub) enqueuePush(j pushJob) bool {
	if h.push == nil {
		return false
	}
	select {
	case h.push.queue <- j:
		return true
	default:
		h.log.Warn("push queue full; notification dropped")
		return false
	}
}

func (h *Hub) pushLoop(p *pushState) {
	defer close(p.done)
	for {
		select {
		case <-p.ctx.Done():
			return
		case j := <-p.queue:
			subs, _ := h.store.pushSubs(`owner_sub=?`, j.owner)
			for _, s := range subs {
				if j.only == "" || j.only == s.ID {
					h.deliver(p, s, j)
				}
			}
		}
	}
}

// deliver sends one message to one device with bounded retries and prunes a
// subscription the push service reports gone.
func (h *Hub) deliver(p *pushState, s *pushSub, j pushJob) {
	if err := p.check(s.Endpoint); err != nil { // the allowlist may have changed since
		h.pushFailed(s, err.Error())
		return
	}
	p256, err1 := webpush.Decode64(s.P256dh)
	auth, err2 := webpush.Decode64(s.Auth)
	if err1 != nil || err2 != nil {
		h.pushFailed(s, "bad keys")
		return
	}
	sub := webpush.Subscription{Endpoint: s.Endpoint, P256dh: p256, Auth: auth}
	var r webpush.Result
	for attempt := 0; ; attempt++ {
		ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
		r = p.keys.Send(ctx, p.client, sub, p.subject, webpush.Message{Payload: j.payload, TTL: j.ttl, Urgency: j.urgency})
		cancel()
		if !r.Retry || attempt >= len(p.retries) || p.ctx.Err() != nil {
			break
		}
		wait := p.retries[attempt]
		if r.RetryAfter > wait {
			wait = min(r.RetryAfter, time.Minute)
		}
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(wait):
		}
	}
	switch {
	case r.Err == nil:
		_, _ = h.store.db.Exec(`UPDATE push_subscriptions SET last_success_at=? WHERE id=?`, nowMS(), s.ID)
	case r.Gone:
		_, _ = h.store.db.Exec(`DELETE FROM push_subscriptions WHERE id=?`, s.ID)
		h.store.Audit(s.Owner, "push_prune", s.ID+" "+endpointHost(s.Endpoint))
	default:
		h.pushFailed(s, r.Err.Error())
	}
}

func (h *Hub) pushFailed(s *pushSub, msg string) {
	_, _ = h.store.db.Exec(`UPDATE push_subscriptions SET last_error=?, last_error_at=? WHERE id=?`, render.Abbrev(msg, 300), nowMS(), s.ID)
}

func endpointHost(ep string) string {
	u, err := url.Parse(ep)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// pushPayload is the JSON the service worker reads. Nothing else goes in it.
func pushPayload(title, body, path, tag string) []byte {
	b, _ := json.Marshal(map[string]string{"title": title, "body": body, "url": path, "tag": tag})
	return b
}

func shortTitle(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if r := []rune(t); len(r) > 60 {
		t = string(r[:60]) + "…"
	}
	return t
}

// notifyApproval tells the owner's devices that a request waits: no title, detail,
// amounts or URLs of the request itself.
func (h *Hub) notifyApproval(a *toolApproval) {
	if a.SessionID == "" { // a card no session raised (an event job) is decided on the approvals page
		h.enqueuePush(pushJob{owner: a.Owner, payload: pushPayload("Approval needed", shortTitle(a.Doc.Title), "/approvals", "approval-"+a.ID),
			ttl: time.Hour, urgency: "high"})
		return
	}
	h.notifyWaiting(a.Owner, a.SessionID, "/s/"+a.SessionID+"?approval="+a.ID, "approval-"+a.ID)
}

func (h *Hub) notifyWaiting(owner, sessionID, path, tag string) {
	body := shortTitle(h.sessionTitle(sessionID))
	if body == "" {
		body = "A chat in mado waits for your decision."
	}
	h.enqueuePush(pushJob{owner: owner, payload: pushPayload("Approval needed", body, path, tag), ttl: time.Hour, urgency: "high"})
}

// notifyReply tells the owner a reply after their decision is ready, unless someone
// has the session open.
func (h *Hub) notifyReply(sessionID, owner string) {
	if h.push == nil || h.broker.watching(sessionID) {
		return
	}
	body := shortTitle(h.sessionTitle(sessionID))
	if body == "" {
		body = "mado answered."
	}
	h.enqueuePush(pushJob{owner: owner, payload: pushPayload("Reply ready", body, "/s/"+sessionID, "reply-"+sessionID), ttl: time.Hour})
}

// --- API (DESIGN §31.5)

func pushSubView(s *pushSub) map[string]any {
	return map[string]any{"id": s.ID, "device": s.Device, "host": endpointHost(s.Endpoint), "created_at": s.CreatedAt,
		"last_success_at": s.LastSuccessAt, "last_error": s.LastError, "last_error_at": s.LastErrorAt}
}

const maxPushSubs = 20

func (h *Hub) apiPush(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	out := map[string]any{"enabled": h.push != nil, "subscriptions": []any{}}
	if h.push != nil {
		out["public_key"] = h.push.keys.PublicKey()
		subs, _ := h.store.pushSubs(`owner_sub=? ORDER BY created_at`, ws.User.Sub)
		var vs []any
		for _, s := range subs {
			vs = append(vs, pushSubView(s))
		}
		if vs != nil {
			out["subscriptions"] = vs
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hub) pushOn(next func(http.ResponseWriter, *http.Request, *WebSession)) func(http.ResponseWriter, *http.Request, *WebSession) {
	return func(w http.ResponseWriter, r *http.Request, ws *WebSession) {
		if h.push == nil {
			apiError(w, http.StatusNotFound, "push notifications are off on this hub")
			return
		}
		next(w, r, ws)
	}
}

// apiPushSubscribe stores a device's subscription (the PushSubscription JSON).
func (h *Hub) apiPushSubscribe(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Device string `json:"device"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	if err := h.push.check(q.Endpoint); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	p256, err1 := webpush.Decode64(q.Keys.P256dh)
	auth, err2 := webpush.Decode64(q.Keys.Auth)
	if err1 != nil || err2 != nil {
		apiError(w, http.StatusBadRequest, "keys: base64url p256dh and auth")
		return
	}
	if err := (webpush.Subscription{P256dh: p256, Auth: auth}).Validate(); err != nil {
		apiError(w, http.StatusBadRequest, err.Error())
		return
	}
	dev := strings.TrimSpace(q.Device)
	if !utf8.ValidString(dev) || utf8.RuneCountInString(dev) > 80 {
		dev = ""
	}
	sub := ws.User.Sub
	// One row per endpoint: a device that changes hands moves to its new user.
	_, _ = h.store.db.Exec(`DELETE FROM push_subscriptions WHERE endpoint=? AND owner_sub<>?`, q.Endpoint, sub)
	if old, _ := h.store.pushSubs(`endpoint=?`, q.Endpoint); len(old) == 1 {
		_, _ = h.store.db.Exec(`UPDATE push_subscriptions SET p256dh=?, auth=?, device=?, last_error='', last_error_at=0 WHERE id=?`,
			q.Keys.P256dh, q.Keys.Auth, dev, old[0].ID)
		cur, _ := h.store.pushSubs(`id=?`, old[0].ID)
		writeJSON(w, http.StatusOK, pushSubView(cur[0]))
		return
	}
	if n, _ := h.store.pushSubs(`owner_sub=?`, sub); len(n) >= maxPushSubs {
		apiError(w, http.StatusConflict, fmt.Sprintf("at most %d devices; remove one first", maxPushSubs))
		return
	}
	s := &pushSub{ID: proto.NewID(), Owner: sub, Endpoint: q.Endpoint, P256dh: q.Keys.P256dh, Auth: q.Keys.Auth, Device: dev, CreatedAt: nowMS()}
	if _, err := h.store.db.Exec(`INSERT INTO push_subscriptions(`+pushSubCols+`) VALUES(?,?,?,?,?,?,?,0,'',0)`,
		s.ID, s.Owner, s.Endpoint, s.P256dh, s.Auth, s.Device, s.CreatedAt); err != nil {
		apiError(w, http.StatusInternalServerError, "internal error")
		return
	}
	h.store.Audit(sub, "push_subscribe", s.ID+" "+endpointHost(s.Endpoint))
	writeJSON(w, http.StatusCreated, pushSubView(s))
}

func (h *Hub) apiPushDelete(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	res, err := h.store.db.Exec(`DELETE FROM push_subscriptions WHERE id=? AND owner_sub=?`, r.PathValue("id"), ws.User.Sub)
	if n, _ := res.RowsAffected(); err != nil || n == 0 {
		apiError(w, http.StatusNotFound, "no such device")
		return
	}
	h.store.Audit(ws.User.Sub, "push_unsubscribe", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

// apiPushUnsubscribe is the browser's "turn off on this device": it knows its endpoint, not the id.
func (h *Hub) apiPushUnsubscribe(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		Endpoint string `json:"endpoint"`
	}
	if !decodeBody(w, r, &q) {
		return
	}
	subs, _ := h.store.pushSubs(`endpoint=? AND owner_sub=?`, q.Endpoint, ws.User.Sub)
	for _, s := range subs {
		_, _ = h.store.db.Exec(`DELETE FROM push_subscriptions WHERE id=?`, s.ID)
		h.store.Audit(ws.User.Sub, "push_unsubscribe", s.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiPushTest queues a test notification to one device or all; the result shows in
// the list as last_success_at or last_error.
func (h *Hub) apiPushTest(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	var q struct {
		ID string `json:"id"`
	}
	if r.ContentLength > 0 && !decodeBody(w, r, &q) {
		return
	}
	subs, _ := h.store.pushSubs(`owner_sub=?`, ws.User.Sub)
	n := 0
	for _, s := range subs {
		if q.ID == "" || q.ID == s.ID {
			n++
		}
	}
	if n == 0 {
		apiError(w, http.StatusNotFound, "no device to notify")
		return
	}
	h.enqueuePush(pushJob{owner: ws.User.Sub, only: q.ID, payload: pushPayload("mado", "Test notification: this device gets mado's notifications.", "/settings", "test"),
		ttl: 10 * time.Minute})
	writeJSON(w, http.StatusAccepted, map[string]any{"queued": n})
}
