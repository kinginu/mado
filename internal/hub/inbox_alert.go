package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/inbox"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// Inbox alerts: every new item of an account with an alert is judged, one model call
// per item, against the owner's interests (a page section in prose); a match is pushed
// to the owner's devices with an excerpt of the post itself, never the model's words.

// KindInboxAlert is the usage kind of the alert judge's calls (the account owner pays).
const KindInboxAlert = "inbox_alert"

const (
	alertItemChars   = 1500 // the item's text the judge reads
	alertRecentChars = 300  // each earlier notification's text
	alertBodyChars   = 180  // the push body, an excerpt of the post
	alertMaxTokens   = 2048 // room for a reasoning model's thinking before the call
	alertTimeout     = 90 * time.Second
	alertPushTTL     = 3 * time.Hour // a deal is worth little after that
	alertBatch       = 100           // pending items looked at per account and round
	interestsTTL     = time.Minute
	alertWarnEvery   = 30 * time.Minute
)

var alertTool = messages.Tool{
	Name:        toolname.AlertVerdict,
	Description: prompts.InboxAlertTool,
	InputSchema: json.RawMessage(`{"type":"object","properties":{"match":{"type":"boolean"},` +
		`"duplicate_of":{"type":"integer","description":"an id listed in <notified>, or 0"},` +
		`"reason":{"type":"string","description":"one short sentence"}},"required":["match","duplicate_of","reason"]}`),
}

type alerter struct {
	h      *Hub
	model  string // a [[chat.models]] name
	cfg    *InboxAlertConfig
	client *messages.Client
	now    func() time.Time

	queue  chan string // account ids
	mu     sync.Mutex
	queued map[string]bool
	cache  map[string]interestText
	warned map[string]*alertWarn

	work   sync.Mutex // one account at a time
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

type interestText struct {
	text string
	at   time.Time
}

type alertWarn struct {
	at         time.Time
	suppressed int
}

// newAlerter resolves the judge's model; nil (alerts off, said once in the log) when
// none resolves.
func (h *Hub) newAlerter(st *inbox.Store) *alerter {
	c := &h.cfg.Inbox.Alert
	if c.maxAge == 0 || c.dupWindow == 0 {
		if err := c.applyDefaults(); err != nil {
			h.log.Warn("inbox alerts are off", "err", err)
			return nil
		}
	}
	used := false
	if as, err := st.Accounts(""); err == nil {
		for _, a := range as {
			used = used || a.Alert != ""
		}
	}
	name, from := c.Model, "[inbox.alert] model"
	if name == "" {
		name, from = h.cfg.Records.Digest.Model, "[records.digest] model"
	}
	if name == "" {
		if used {
			h.log.Warn("inbox alerts are off: set [inbox.alert] model or [records.digest] model")
		}
		return nil
	}
	if _, err := h.store.ChatModel(name); err != nil {
		h.log.Warn("inbox alerts are off: the "+from+" is not a [[chat.models]] name", "model", name)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &alerter{h: h, model: name, cfg: c, client: messages.NewClient(), now: time.Now, queue: make(chan string, 256),
		queued: map[string]bool{}, cache: map[string]interestText{}, warned: map[string]*alertWarn{}, ctx: ctx, cancel: cancel,
		done: make(chan struct{})}
}

// enqueue asks for a round over the account's pending items; it never blocks.
func (a *alerter) enqueue(accountID string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.queued[accountID] {
		return
	}
	select {
	case a.queue <- accountID:
		a.queued[accountID] = true
	default:
	}
}

// start checks every alert's section once (one log line per account that cannot be
// read), queues the accounts so items left pending by a restart are judged, and runs.
func (a *alerter) start() {
	if a == nil {
		return
	}
	as, _ := a.h.inbox.store.Accounts("")
	for _, ac := range as {
		if ac.Alert == "" {
			continue
		}
		if _, err := a.interests(a.ctx, ac); err != nil {
			a.h.log.Warn("inbox alert: the interests section cannot be read; items stay unjudged until it can",
				"account", ac.Name, "alert", ac.Alert, "err", err)
		} else {
			a.h.log.Info("inbox alert on", "account", ac.Name, "model", a.model)
		}
		a.enqueue(ac.ID)
	}
	go a.loop()
}

func (a *alerter) stop() {
	if a == nil {
		return
	}
	a.cancel()
	select {
	case <-a.done:
	case <-time.After(10 * time.Second):
	}
}

func (a *alerter) loop() {
	defer close(a.done)
	for {
		select {
		case <-a.ctx.Done():
			return
		case id := <-a.queue:
			a.mu.Lock()
			delete(a.queued, id)
			a.mu.Unlock()
			a.process(a.ctx, id)
		}
	}
}

// process takes the account's pending items in order: too old is stale, the same
// text as an earlier item is a repeat, the rest goes to the judge. A failure leaves
// the item pending for the next poll and ends the round.
func (a *alerter) process(ctx context.Context, accountID string) {
	a.work.Lock()
	defer a.work.Unlock()
	st := a.h.inbox.store
	acct, err := st.Account(accountID)
	if err != nil || acct.Alert == "" {
		return
	}
	items, err := st.PendingAlerts(accountID, alertBatch)
	if err != nil {
		a.h.log.Error("inbox alert: pending items", "account", acct.Name, "err", err)
		return
	}
	for _, it := range items {
		if ctx.Err() != nil {
			return
		}
		ts, err := time.Parse(time.RFC3339, it.TS)
		if err != nil || a.now().Sub(ts) > a.cfg.maxAge {
			_ = st.SetVerdict(it.ID, inbox.VerdictStale, "")
			continue
		}
		if orig, ok := st.HashOriginal(acct.ID, it.NormHash, it.ID, ts.Add(-a.cfg.dupWindow)); ok {
			if _, err := st.MarkDup(it.ID, orig, "the same text as #"+strconv.FormatInt(orig, 10)); err != nil {
				a.h.log.Error("inbox alert: mark repeat", "item", it.ID, "err", err)
			}
			continue
		}
		if err := a.judge(ctx, acct, it); err != nil {
			if ctx.Err() == nil {
				a.warn(acct, it.ID, err)
			}
			return
		}
	}
}

// warn logs a failure at most once per alertWarnEvery and account, with the count of
// the ones in between, so an empty balance does not write a line per item.
func (a *alerter) warn(acct *inbox.Account, itemID int64, err error) {
	a.mu.Lock()
	w := a.warned[acct.ID]
	now := a.now()
	if w != nil && now.Sub(w.at) < alertWarnEvery {
		w.suppressed++
		a.mu.Unlock()
		return
	}
	n := 0
	if w != nil {
		n = w.suppressed
	}
	a.warned[acct.ID] = &alertWarn{at: now}
	a.mu.Unlock()
	a.h.log.Warn("inbox alert: the judge failed; the item stays pending and is retried on the next poll",
		"account", acct.Name, "item", itemID, "err", err, "suppressed", n)
}

// interests is the alert's section text, read fresh at most once a minute.
func (a *alerter) interests(ctx context.Context, acct *inbox.Account) (string, error) {
	key := acct.OwnerSub + "\x00" + acct.Alert
	a.mu.Lock()
	c, ok := a.cache[key]
	a.mu.Unlock()
	if ok && a.now().Sub(c.at) < interestsTTL {
		return c.text, nil
	}
	page, section, ok := inbox.AlertRef(acct.Alert)
	if !ok {
		return "", fmt.Errorf("alert %q is not PAGE#SECTION", acct.Alert)
	}
	text, _, err := a.h.sectionText(ctx, acct.OwnerSub, page, section)
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", fmt.Errorf("the section %s is empty", acct.Alert)
	}
	a.mu.Lock()
	a.cache[key] = interestText{text: text, at: a.now()}
	a.mu.Unlock()
	return text, nil
}

// alertVerdict is the judge's answer.
type alertVerdict struct {
	Match       *bool  `json:"match"`
	DuplicateOf int64  `json:"duplicate_of"`
	Reason      string `json:"reason"`
}

var errAlertMalformed = errors.New("the judge's answer is malformed")

func parseAlertVerdict(resp *messages.Response) (alertVerdict, error) {
	for _, b := range resp.Content {
		if b.Type != "tool_use" || b.Name != toolname.AlertVerdict {
			continue
		}
		var v alertVerdict
		if json.Unmarshal(b.Input, &v) != nil || v.Match == nil {
			return v, errAlertMalformed
		}
		v.Reason = strings.Join(strings.Fields(v.Reason), " ")
		return v, nil
	}
	return alertVerdict{}, errAlertMalformed
}

// judge asks the model about one item and applies the verdict.
func (a *alerter) judge(ctx context.Context, acct *inbox.Account, it *inbox.ItemRow) error {
	h := a.h
	if err := h.checkBudget(acct.OwnerSub); err != nil {
		return err
	}
	interests, err := a.interests(ctx, acct)
	if err != nil {
		return err
	}
	m, err := h.store.ChatModel(a.model)
	if err != nil {
		return fmt.Errorf("no chat model %q", a.model)
	}
	st := h.inbox.store
	recent, err := st.RecentMatches(acct.ID, a.now().Add(-a.cfg.dupWindow), a.cfg.Recent)
	if err != nil {
		return err
	}
	text, offered := alertMessage(interests, recent, it, h.ownerLoc(acct.OwnerSub))
	key := ""
	if m.KeyRef != "" {
		key = h.secrets.Keys[m.KeyRef]
	}
	maxTokens := alertMaxTokens
	if m.MaxOutput > 0 && m.MaxOutput < maxTokens {
		maxTokens = m.MaxOutput
	}
	req := messages.Request{Model: m.Model, MaxTokens: maxTokens, System: prompts.InboxAlert,
		Messages:   []messages.Message{{Role: "user", Content: []messages.Block{{Type: "text", Text: text}}}},
		Tools:      []messages.Tool{alertTool},
		ToolChoice: &messages.ToolChoice{Type: "tool", Name: toolname.AlertVerdict}}
	var v alertVerdict
	for attempt := 0; ; attempt++ {
		resp, err := a.call(ctx, m, key, req)
		if resp != nil {
			h.recordAlertUsage(acct.OwnerSub, m, resp)
		}
		if err != nil {
			return fmt.Errorf("the alert model failed: %w", err)
		}
		if v, err = parseAlertVerdict(resp); err == nil {
			break
		}
		if attempt >= 1 {
			return err
		}
	}
	switch {
	case v.DuplicateOf != 0 && offered[v.DuplicateOf]:
		if _, err := st.MarkDup(it.ID, v.DuplicateOf, v.Reason); err != nil {
			return err
		}
	case *v.Match:
		if err := st.SetVerdict(it.ID, inbox.VerdictMatch, v.Reason); err != nil {
			return err
		}
		h.notifyInboxMatch(acct, it)
	default:
		if err := st.SetVerdict(it.ID, inbox.VerdictNo, v.Reason); err != nil {
			return err
		}
	}
	return nil
}

func (a *alerter) call(ctx context.Context, m *chat.Model, key string, req messages.Request) (*messages.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, alertTimeout)
	defer cancel()
	ch, err := a.client.Stream(ctx, m.Upstream(key), req)
	if err != nil {
		return nil, err
	}
	var resp *messages.Response
	for ev := range ch {
		switch ev.Type {
		case "message_stop":
			resp = ev.Response
		case "error":
			resp, err = ev.Response, ev.Err
		}
	}
	if err == nil && resp == nil {
		err = errors.New("the stream ended early")
	}
	return resp, err
}

// alertMessage is the judge's user message: the interests, the earlier notifications
// (their ids are the only valid duplicate_of) and the item.
func alertMessage(interests string, recent []*inbox.ItemRow, it *inbox.ItemRow, loc *time.Location) (string, map[int64]bool) {
	local := func(ts string) string {
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			return t.In(loc).Format("2006-01-02 15:04")
		}
		return ts
	}
	offered := map[int64]bool{}
	var b strings.Builder
	b.WriteString("<interests>\n" + strings.TrimSpace(interests) + "\n</interests>\n\n<notified>\n")
	if len(recent) == 0 {
		b.WriteString("(none)\n")
	}
	for _, r := range recent {
		offered[r.ID] = true
		fmt.Fprintf(&b, "[#%d] %s %s\n", r.ID, local(r.TS), clipChars(oneLine(itemText(r)), alertRecentChars))
	}
	b.WriteString("</notified>\n\n<item>\n")
	author := it.Author
	if author == "" {
		author = "-"
	}
	fmt.Fprintf(&b, "[#%d] %s @%s (%s)\n", it.ID, local(it.TS), author, it.AccountName)
	text := strings.TrimSpace(it.Text)
	if t := strings.TrimSpace(it.Title); t != "" && !strings.HasPrefix(text, t) {
		b.WriteString(t + "\n")
	}
	if text != "" {
		b.WriteString(clipChars(text, alertItemChars) + "\n")
	}
	if it.URL != "" {
		b.WriteString(it.URL + "\n")
	}
	b.WriteString("</item>\n")
	return b.String(), offered
}

func itemText(it *inbox.ItemRow) string {
	if t := strings.TrimSpace(it.Text); t != "" {
		return t
	}
	return strings.TrimSpace(it.Title)
}

func clipChars(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// notifyInboxMatch pushes a matched item: the account and author as the title, an
// excerpt of the post as the body (third-party text, never the judge's), and the
// item's view in the inbox, which links to the original.
func (h *Hub) notifyInboxMatch(acct *inbox.Account, it *inbox.ItemRow) {
	title := acct.Name
	if it.Author != "" {
		title += " · @" + it.Author
	}
	body := clipChars(oneLine(itemText(it)), alertBodyChars)
	if body == "" {
		body = "A new item matches your interests."
	}
	id := strconv.FormatInt(it.ID, 10)
	h.enqueuePush(pushJob{owner: acct.OwnerSub, payload: pushPayload(shortTitle(title), body, "/inbox?item="+id, "inbox-"+id),
		ttl: alertPushTTL, urgency: "high"})
}

// recordAlertUsage records one response of the judge; it belongs to no session.
func (h *Hub) recordAlertUsage(owner string, m *chat.Model, resp *messages.Response) {
	u := resp.Usage
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadInputTokens == 0 {
		return
	}
	id := resp.ID
	if id == "" {
		id = "alert_" + proto.NewID()
	}
	model := resp.Model
	if model == "" {
		model = m.Model
	}
	row := UsageRow{Kind: KindInboxAlert, OwnerSub: owner, Model: model, MessageID: id, Input: u.InputTokens,
		CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens, Output: u.OutputTokens}
	if err := h.store.RecordUsage(row, h.rates(model, false)); err != nil {
		h.log.Error("record usage", "kind", KindInboxAlert, "err", err)
	}
}
