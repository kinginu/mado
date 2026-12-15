package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
)

// Chat digests as records (DESIGN §29.10): one chat_digest record per session and local
// day, written by a chat model; the progress is in chat_digest_state, so restarts are safe.

// KindChatDigest is the usage kind of digest calls (the session owner pays).
const KindChatDigest = "chat_digest"

// chatDigestType is the record type the digests are written as.
const chatDigestType = "chat_digest"

const chatDigestSchema = `
CREATE TABLE IF NOT EXISTS chat_digest_state(session_id TEXT PRIMARY KEY, owner_sub TEXT NOT NULL,
  digested_seq INTEGER NOT NULL DEFAULT 0, attempts INTEGER NOT NULL DEFAULT 0, failed_seq INTEGER NOT NULL DEFAULT 0,
  next_try INTEGER NOT NULL DEFAULT 0, last_try INTEGER NOT NULL DEFAULT 0, last_ok INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '', last_note TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS chat_digest_state_owner ON chat_digest_state(owner_sub);
`

// chatDigestTick is how often due sessions are looked for (a variable for the tests).
var chatDigestTick = time.Minute

const (
	chatDigestRunTimeout = 10 * time.Minute // one session, all its days
	chatDigestBackoff    = 10 * time.Minute // after the first failure; tripled each time
	chatDigestMaxBackoff = 24 * time.Hour
)

// chatDigester is the scheduler and the runner. One goroutine runs one session at a time.
type chatDigester struct {
	h      *Hub
	cfg    *RecordsDigestConfig
	db     *sql.DB
	client *messages.Client
	now    func() time.Time

	mu      sync.Mutex
	running map[string]string // session id -> owner, while it runs
	queued  map[string]bool   // manual requests not yet taken
	// draftWait holds back an attempt whose draft failed (DESIGN §39.5).
	draftWait map[int64]time.Time
	manual    chan string
	ctx       context.Context
	cancel    context.CancelFunc
	stop      chan struct{}
	done      chan struct{}
}

// setupChatDigest starts the digester when [records] is on and [records.digest]
// names a model; otherwise h.digests stays nil and nothing is scheduled.
func (h *Hub) setupChatDigest() error {
	c := &h.cfg.Records.Digest
	if err := c.applyDefaults(); err != nil { // idempotent; a Config built in code has no defaults yet
		return err
	}
	if h.records == nil || !c.on() {
		return nil
	}
	if _, err := h.store.ChatModel(c.Model); err != nil {
		return fmt.Errorf("[records.digest] model %q is not a [[chat.models]] name", c.Model)
	}
	if _, err := h.store.db.Exec(chatDigestSchema); err != nil {
		return err
	}
	d := &chatDigester{h: h, cfg: c, db: h.store.db, client: messages.NewClient(), now: time.Now,
		running: map[string]string{}, queued: map[string]bool{}, manual: make(chan string, 64),
		stop: make(chan struct{}), done: make(chan struct{})}
	d.ctx, d.cancel = context.WithCancel(context.Background())
	if err := d.baseline(d.now()); err != nil {
		return err
	}
	h.digests = d
	go d.loop()
	return nil
}

func (h *Hub) closeChatDigest() {
	d := h.digests
	if d == nil {
		return
	}
	select {
	case <-d.stop:
		return
	default:
	}
	d.cancel()
	close(d.stop)
	<-d.done
}

func (d *chatDigester) loop() {
	defer close(d.done)
	t := time.NewTicker(chatDigestTick)
	defer t.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-t.C:
			d.runDue(d.now())
			d.draftAttempts(d.now())
		case sid := <-d.manual:
			d.mu.Lock()
			delete(d.queued, sid)
			d.mu.Unlock()
			_ = d.run(sid, d.now(), true)
		}
	}
}

// notUnrecorded leaves out the sessions whose scope is unrecorded (DESIGN §35).
const notUnrecorded = `
		AND NOT EXISTS (SELECT 1 FROM session_opts o WHERE o.session_id=s.id AND o.scope='` + ScopeUnrecorded + `')`

// kinds are the session kinds that are digested; digest jobs and the concierge never are.
func (d *chatDigester) kinds() []string {
	if *d.cfg.IncludeCodeSessions {
		return []string{KindChat, KindClaudeChat, KindCode}
	}
	return []string{KindChat, KindClaudeChat} // a Claude Code chat is a chat (DESIGN §35)
}

// originFilter leaves out ingested sessions when include_external_sessions is off.
func (d *chatDigester) originFilter() string {
	if *d.cfg.IncludeExternalSessions {
		return "1=1"
	}
	return "COALESCE(s.origin,'')<>'" + OriginExternal + "'"
}

func (d *chatDigester) eligible(s *Session) error {
	switch {
	case s.Concierge:
		return errors.New("the concierge is not digested")
	case s.Origin == OriginExternal && !*d.cfg.IncludeExternalSessions:
		return errors.New("sessions recorded from Claude Code transcripts are not digested on this hub")
	case d.h.store.SessionUnrecorded(s.ID):
		return errors.New("an unrecorded session is not digested")
	case !slices.Contains(d.kinds(), s.Kind):
		if s.Kind == KindCode {
			return errors.New("code sessions are not digested on this hub")
		}
		return fmt.Errorf("sessions of kind %s are not digested", s.Kind)
	}
	return nil
}

// baseline marks the events older than backfill_days of sessions without a state row as
// digested, so turning the feature on does not digest the whole history.
func (d *chatDigester) baseline(now time.Time) error {
	cut := now.AddDate(0, 0, -*d.cfg.BackfillDays).UTC().Format(time.RFC3339Nano)
	kinds := d.kinds()
	args := []any{cut}
	for _, k := range kinds {
		args = append(args, k)
	}
	_, err := d.db.Exec(`INSERT OR IGNORE INTO chat_digest_state(session_id, owner_sub, digested_seq)
		SELECT s.id, s.owner_sub, `+digestedBefore("s.id")+`
		FROM sessions s WHERE COALESCE(s.kind,'code') IN (`+placeholders(len(kinds))+`) AND COALESCE(s.concierge,0)=0`+notUnrecorded+`
		AND `+d.originFilter()+` AND NOT EXISTS (SELECT 1 FROM chat_digest_state d WHERE d.session_id=s.id)`, args...)
	return err
}

func placeholders(n int) string {
	if n == 0 {
		return ""
	}
	b := make([]byte, 0, 2*n)
	for i := range n {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '?')
	}
	return string(b)
}

// digestState is a session's row of chat_digest_state (times in Unix ms).
type digestState struct {
	SessionID, Owner         string
	DigestedSeq, FailedSeq   int64
	Attempts                 int
	NextTry, LastTry, LastOK int64
	LastError, LastNote      string
}

const digestStateCols = `session_id, owner_sub, digested_seq, attempts, failed_seq, next_try, last_try, last_ok, last_error, last_note`

func scanDigestState(sc interface{ Scan(...any) error }) (*digestState, error) {
	var st digestState
	err := sc.Scan(&st.SessionID, &st.Owner, &st.DigestedSeq, &st.Attempts, &st.FailedSeq, &st.NextTry, &st.LastTry,
		&st.LastOK, &st.LastError, &st.LastNote)
	return &st, err
}

// state is the session's row, a zero one when there is none yet.
func (d *chatDigester) state(sid, owner string) *digestState {
	st, err := scanDigestState(d.db.QueryRow(`SELECT `+digestStateCols+` FROM chat_digest_state WHERE session_id=?`, sid))
	if err != nil {
		return &digestState{SessionID: sid, Owner: owner}
	}
	return st
}

func (d *chatDigester) save(st *digestState) {
	_, err := d.db.Exec(`INSERT INTO chat_digest_state(`+digestStateCols+`) VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(session_id) DO UPDATE SET owner_sub=excluded.owner_sub, digested_seq=excluded.digested_seq,
		attempts=excluded.attempts, failed_seq=excluded.failed_seq, next_try=excluded.next_try, last_try=excluded.last_try,
		last_ok=excluded.last_ok, last_error=excluded.last_error, last_note=excluded.last_note`,
		st.SessionID, st.Owner, st.DigestedSeq, st.Attempts, st.FailedSeq, st.NextTry, st.LastTry, st.LastOK, st.LastError, st.LastNote)
	if err != nil {
		d.h.log.Error("chat digest: save state", "session", st.SessionID, "err", err)
	}
}

// digestCandidate is a session with events after its digested seq.
type digestCandidate struct {
	SessionID, Owner     string
	MaxSeq               int64
	LastTS, FirstPending time.Time
	State                *digestState
}

// candidates lists the sessions with undigested events, optionally of one owner.
func (d *chatDigester) candidates(owner string) ([]digestCandidate, error) {
	kinds := d.kinds()
	q := `SELECT s.id, s.owner_sub, MAX(e.seq), MAX(e.ts), MIN(e.ts) FROM sessions s
		JOIN events e ON e.session_id=s.id LEFT JOIN chat_digest_state d ON d.session_id=s.id
		WHERE COALESCE(s.kind,'code') IN (` + placeholders(len(kinds)) + `) AND COALESCE(s.concierge,0)=0` + notUnrecorded + `
		AND ` + d.originFilter() + ` AND e.seq > COALESCE(d.digested_seq, 0)`
	var args []any
	for _, k := range kinds {
		args = append(args, k)
	}
	if owner != "" {
		q += ` AND s.owner_sub=?`
		args = append(args, owner)
	}
	rows, err := d.db.Query(q+` GROUP BY s.id ORDER BY MAX(e.ts)`, args...)
	if err != nil {
		return nil, err
	}
	var out []digestCandidate
	for rows.Next() {
		var c digestCandidate
		var last, first string
		if err := rows.Scan(&c.SessionID, &c.Owner, &c.MaxSeq, &last, &first); err != nil {
			rows.Close()
			return nil, err
		}
		c.LastTS, _ = time.Parse(time.RFC3339Nano, last)
		c.FirstPending, _ = time.Parse(time.RFC3339Nano, first)
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		out[i].State = d.state(out[i].SessionID, out[i].Owner)
	}
	return out, nil
}

// dailySlot is the latest daily_at at or before now in the zone.
func dailySlot(now time.Time, loc *time.Location, hm [2]int) time.Time {
	l := now.In(loc)
	s := time.Date(l.Year(), l.Month(), l.Day(), hm[0], hm[1], 0, 0, loc)
	if s.After(now) {
		s = time.Date(l.Year(), l.Month(), l.Day()-1, hm[0], hm[1], 0, 0, loc)
	}
	return s
}

// nextSlot is the first daily_at after now in the zone.
func nextSlot(now time.Time, loc *time.Location, hm [2]int) time.Time {
	s := dailySlot(now, loc, hm)
	l := s.In(loc)
	return time.Date(l.Year(), l.Month(), l.Day()+1, hm[0], hm[1], 0, 0, loc)
}

// gaveUp: max_attempts failures in a row and nothing new since the last of them.
func (d *chatDigester) gaveUp(st *digestState, maxSeq int64) bool {
	return st.Attempts >= d.cfg.MaxAttempts && maxSeq <= st.FailedSeq
}

// due decides one candidate: not before next_try, not when given up; then idle for
// `idle`, or pending from before the owner's latest daily slot and not tried since.
func (d *chatDigester) due(c digestCandidate, now time.Time) bool {
	st := c.State
	if st.NextTry > now.UnixMilli() || d.gaveUp(st, c.MaxSeq) {
		return false
	}
	if now.Sub(c.LastTS) >= d.cfg.idle {
		return true
	}
	slot := dailySlot(now, d.zone(c.Owner), d.cfg.dailyAt)
	return st.LastTry < slot.UnixMilli() && c.FirstPending.Before(slot)
}

func (d *chatDigester) zone(owner string) *time.Location {
	loc, err := records.LoadZone(d.h.userTZ(owner))
	if err != nil {
		return time.UTC
	}
	return loc
}

// runDue runs every due session, oldest activity first.
func (d *chatDigester) runDue(now time.Time) {
	cs, err := d.candidates("")
	if err != nil {
		d.h.log.Error("chat digest: list sessions", "err", err)
		return
	}
	for _, c := range cs {
		select {
		case <-d.stop:
			return
		default:
		}
		if d.h.runner != nil && d.h.runner.Running(c.SessionID) {
			continue // a chat turn is running; its end is new activity anyway
		}
		if d.due(c, now) {
			_ = d.run(c.SessionID, now, false)
		}
	}
}

// request queues a manual run of a session (POST /api/sessions/{id}/digest).
func (d *chatDigester) request(sid string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.queued[sid] || d.running[sid] != "" {
		return false
	}
	select {
	case d.manual <- sid:
		d.queued[sid] = true
		return true
	default:
		return false
	}
}

// errDigestBudget marks a run put off for the owner's budget.
type errDigestBudget struct{ error }

// run digests the session's days that have new messages. A manual run (force) ignores
// the backoff and a given-up state; nothing ignores the budget.
func (d *chatDigester) run(sid string, now time.Time, force bool) error {
	s, err := d.h.store.Session(sid)
	if err != nil {
		return err
	}
	if err := d.eligible(s); err != nil {
		return err
	}
	d.mu.Lock()
	if d.running[sid] != "" {
		d.mu.Unlock()
		return errors.New("a digest of this session is running")
	}
	d.running[sid] = s.OwnerSub
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.running, sid)
		d.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(d.ctx, chatDigestRunTimeout)
	defer cancel()

	st := d.state(sid, s.OwnerSub)
	st.Owner = s.OwnerSub
	if force || (st.Attempts >= d.cfg.MaxAttempts && !d.gaveUp(st, d.h.store.MaxSeq(sid))) {
		st.Attempts, st.NextTry = 0, 0 // a manual run, or new activity after giving up
	}
	st.LastTry, st.LastNote = now.UnixMilli(), ""
	err = d.digestSession(ctx, s, st, now)
	var be errDigestBudget
	switch {
	case err == nil:
		st.Attempts, st.FailedSeq, st.NextTry, st.LastError, st.LastOK = 0, 0, 0, "", now.UnixMilli()
	case errors.As(err, &be):
		st.LastError, st.LastNote = err.Error(), "budget"
		st.NextTry = nextSlot(now, d.zone(s.OwnerSub), d.cfg.dailyAt).UnixMilli()
	case ctx.Err() != nil && d.ctx.Err() != nil:
		// the hub is stopping: no failure, the next start picks the session up again
	default:
		st.Attempts++
		st.LastError = err.Error()
		st.FailedSeq = d.h.store.MaxSeq(sid)
		wait := chatDigestBackoff
		for i := 1; i < st.Attempts && wait < chatDigestMaxBackoff; i++ {
			wait *= 3
		}
		st.NextTry = now.Add(min(wait, chatDigestMaxBackoff)).UnixMilli()
		action := "chat_digest_failed"
		if st.Attempts >= d.cfg.MaxAttempts {
			action = "chat_digest_gave_up"
		}
		d.h.store.Audit(s.OwnerSub, action, fmt.Sprintf("%s attempt %d: %s", sid, st.Attempts, err))
		d.h.log.Warn("chat digest failed", "session", sid, "attempt", st.Attempts, "err", err)
	}
	d.save(st)
	return err
}

// digestSession runs the days of the session that have events after st.DigestedSeq,
// advancing st.DigestedSeq (and saving it) after each day.
func (d *chatDigester) digestSession(ctx context.Context, s *Session, st *digestState, now time.Time) error {
	tzName := d.h.userTZ(s.OwnerSub)
	loc, err := records.LoadZone(tzName)
	if err != nil {
		loc, tzName = time.UTC, "UTC"
	}
	type meta struct {
		seq  int64
		date string
	}
	var metas []meta
	rows, err := d.db.Query(`SELECT seq, ts FROM events WHERE session_id=? ORDER BY seq`, s.ID)
	if err != nil {
		return err
	}
	// An event's day is that of the newest time up to it in seq order: transcript times
	// jump back, and days must not go backwards along the seqs (DESIGN §34.8).
	dayOf := map[int64]string{}
	var hw time.Time
	for rows.Next() {
		var m meta
		var ts string
		if err := rows.Scan(&m.seq, &ts); err != nil {
			rows.Close()
			return err
		}
		if t, _ := time.Parse(time.RFC3339Nano, ts); t.After(hw) {
			hw = t
		}
		m.date = hw.In(loc).Format("2006-01-02")
		dayOf[m.seq] = m.date
		metas = append(metas, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	affected := map[string]bool{}
	allDays := map[string]bool{}
	dayMax := map[string]int64{}
	maxSeq := int64(0)
	for _, m := range metas {
		allDays[m.date] = true
		dayMax[m.date] = max(dayMax[m.date], m.seq)
		maxSeq = max(maxSeq, m.seq)
		if m.seq > st.DigestedSeq {
			affected[m.date] = true
		}
	}
	if len(affected) == 0 {
		return nil
	}
	lo := int64(-1)
	for _, m := range metas {
		if affected[m.date] && (lo < 0 || m.seq < lo) {
			lo = m.seq
		}
	}
	parts := map[string]*dayPart{}
	for after := lo - 1; ; {
		evs, err := d.eventsAfter(s.ID, after, 500)
		if err != nil {
			return err
		}
		for _, e := range evs {
			after = e.Seq
			date, ok := dayOf[e.Seq]
			if !ok {
				date = e.TS.In(loc).Format("2006-01-02")
			}
			if !affected[date] {
				continue
			}
			p := parts[date]
			if p == nil {
				p = newDayPart(date)
				parts[date] = p
			}
			p.add(e, st.DigestedSeq)
		}
		if len(evs) < 500 {
			break
		}
	}
	dates := make([]string, 0, len(affected))
	for k := range affected {
		dates = append(dates, k)
	}
	sort.Strings(dates)
	var notes []string
	for _, date := range dates {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := parts[date]
		note, err := d.digestDay(ctx, s, p, date, loc, tzName, len(allDays) > 1)
		if err != nil {
			return fmt.Errorf("%s: %w", date, err)
		}
		if note != "" {
			notes = append(notes, date+" "+note)
		}
		adv := int64(0)
		for k, v := range dayMax {
			if k <= date {
				adv = max(adv, v)
			}
		}
		st.DigestedSeq = max(st.DigestedSeq, adv)
		st.LastNote = joinNotes(notes)
		d.save(st)
	}
	st.DigestedSeq = max(st.DigestedSeq, maxSeq)
	return nil
}

// eventsAfter is a page of the session's events with their times.
func (d *chatDigester) eventsAfter(sid string, after int64, limit int) ([]digestEvent, error) {
	rows, err := d.db.Query(`SELECT seq, ts, raw FROM events WHERE session_id=? AND seq>? ORDER BY seq LIMIT ?`, sid, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []digestEvent
	for rows.Next() {
		var e digestEvent
		var ts, raw string
		if err := rows.Scan(&e.Seq, &ts, &raw); err != nil {
			return nil, err
		}
		e.TS, _ = time.Parse(time.RFC3339Nano, ts)
		e.Raw = []byte(raw)
		out = append(out, e)
	}
	return out, rows.Err()
}

func joinNotes(ns []string) string {
	if len(ns) > 5 {
		ns = append(ns[:5:5], fmt.Sprintf("… %d more", len(ns)-5))
	}
	out := ""
	for i, n := range ns {
		if i > 0 {
			out += "; "
		}
		out += n
	}
	return out
}

// digestDay writes the record of one day, or says why it did not ("" = written).
func (d *chatDigester) digestDay(ctx context.Context, s *Session, p *dayPart, date string, loc *time.Location, tz string, otherDays bool) (string, error) {
	if p == nil || !p.HasNew {
		return "nothing new", nil
	}
	if p.UserMsgs < d.cfg.MinUserMessages || p.TextBytes < d.cfg.MinBytes {
		return "skipped (too short)", nil
	}
	ref := "chat:" + s.ID + ":" + date
	if cur, err := d.h.records.ByRef(s.OwnerSub, chatDigestType, ref); err == nil && cur.Protected() {
		return "kept (edited by a person)", nil
	}
	if err := d.h.checkBudget(s.OwnerSub); err != nil {
		return "", errDigestBudget{err}
	}
	m, err := d.h.store.ChatModel(d.cfg.Model)
	if err != nil {
		return "", fmt.Errorf("[records.digest] model %q is not a chat model", d.cfg.Model)
	}
	label := ""
	switch s.Kind {
	case KindChat:
		label = s.Model
		if cm, err := d.h.store.ChatModel(s.Model); err == nil && cm.Label != "" {
			label = cm.Label
		}
	case KindClaudeChat:
		label = s.MainModel // the profile's model name (DESIGN §35)
	}
	text := chatDigestMessage(s, label, date, loc, otherDays, p.transcript(loc, d.cfg.MaxInputTokens*3))
	out, err := d.ask(ctx, s, m, text)
	if err != nil {
		return "", err
	}
	in := records.NewRecord{Type: chatDigestType, Data: out.recordData(s.ID), When: records.MillisTS(p.LastTS, tz),
		SourceKind: records.SourceJob, SourceSessionID: s.ID, SourceRef: ref}
	_, res, err := d.h.records.Derive(s.OwnerSub, tz, in, records.Editor{Kind: records.EditorJob, SessionID: s.ID})
	if err != nil {
		return "", fmt.Errorf("store the record: %w", err)
	}
	if res == records.DeriveProtected {
		return "kept (edited by a person)", nil
	}
	return "", nil
}

// ask calls the model with the contract, once more with the error after an invalid
// answer, and records the usage of every response.
func (d *chatDigester) ask(ctx context.Context, s *Session, m *chat.Model, text string) (*digestOutput, error) {
	key := ""
	if m.KeyRef != "" {
		key = d.h.secrets.Keys[m.KeyRef]
	}
	msgs := []messages.Message{{Role: "user", Content: []messages.Block{{Type: "text", Text: text}}}}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		req := messages.Request{Model: m.Model, MaxTokens: m.MaxOutput, System: ChatDigestPrompt, Messages: msgs}
		resp, err := d.call(ctx, m.Upstream(key), req)
		if resp != nil {
			d.recordUsage(s, m, resp)
		}
		if err != nil {
			return nil, fmt.Errorf("the digest model failed: %w", err)
		}
		answer := resp.Text()
		out, err := parseDigestOutput(answer)
		if err == nil {
			return out, nil
		}
		lastErr = err
		msgs = append(msgs, messages.Message{Role: "assistant", Content: []messages.Block{{Type: "text", Text: answerOrEmpty(answer)}}},
			messages.Message{Role: "user", Content: []messages.Block{{Type: "text", Text: chatDigestRepair(err)}}})
	}
	return nil, fmt.Errorf("invalid answer after a repair attempt: %w", lastErr)
}

func answerOrEmpty(s string) string {
	if s == "" {
		return "(empty answer)"
	}
	return s
}

func (d *chatDigester) call(ctx context.Context, up messages.Upstream, req messages.Request) (*messages.Response, error) {
	ch, err := d.client.Stream(ctx, up, req)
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

func (d *chatDigester) recordUsage(s *Session, m *chat.Model, resp *messages.Response) {
	d.recordUsageAs(s, m, resp, KindChatDigest)
}

// recordUsageAs records one response of the digest model under a usage kind; the owner pays.
func (d *chatDigester) recordUsageAs(s *Session, m *chat.Model, resp *messages.Response, kind string) {
	u := resp.Usage
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadInputTokens == 0 {
		return
	}
	id := resp.ID
	if id == "" {
		id = "rdg_" + proto.NewID()
	}
	model := resp.Model
	if model == "" {
		model = m.Model
	}
	row := UsageRow{SessionID: s.ID, Kind: kind, OwnerSub: s.OwnerSub, Model: model, MessageID: id,
		Input: u.InputTokens, CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens, Output: u.OutputTokens}
	if err := d.h.store.RecordUsage(row, d.h.rates(model, false)); err != nil {
		d.h.log.Error("record usage", "session", s.ID, "err", err)
	}
}

// --- status

// digestStatus is GET /api/records/digest-status for one user.
type digestStatus struct {
	Enabled          bool          `json:"enabled"`
	Model            string        `json:"model,omitempty"`
	Pending          int           `json:"pending"`
	Running          bool          `json:"running"`
	LastRun          int64         `json:"last_run"`
	LastOK           int64         `json:"last_ok"`
	LastError        string        `json:"last_error"`
	LastErrorSession string        `json:"last_error_session"`
	Failed           []digestFault `json:"failed"`
}

// digestFault is a session whose latest attempt failed.
type digestFault struct {
	SessionID string `json:"session_id"`
	Error     string `json:"error"`
	Attempts  int    `json:"attempts"`
	NextTry   int64  `json:"next_try"`
	GaveUp    bool   `json:"gave_up"`
}

func (d *chatDigester) status(owner string) (digestStatus, error) {
	out := digestStatus{Enabled: true, Model: d.cfg.Model, Failed: []digestFault{}}
	cs, err := d.candidates(owner)
	if err != nil {
		return out, err
	}
	out.Pending = len(cs)
	maxSeq := map[string]int64{}
	for _, c := range cs {
		maxSeq[c.SessionID] = c.MaxSeq
	}
	d.mu.Lock()
	for _, o := range d.running {
		if o == owner {
			out.Running = true
		}
	}
	d.mu.Unlock()
	rows, err := d.db.Query(`SELECT `+digestStateCols+` FROM chat_digest_state WHERE owner_sub=? AND last_try>0 ORDER BY last_try DESC`, owner)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		st, err := scanDigestState(rows)
		if err != nil {
			return out, err
		}
		out.LastRun = max(out.LastRun, st.LastTry)
		out.LastOK = max(out.LastOK, st.LastOK)
		if st.LastError == "" {
			continue
		}
		if out.LastError == "" {
			out.LastError, out.LastErrorSession = st.LastError, st.SessionID
		}
		if len(out.Failed) < 20 {
			out.Failed = append(out.Failed, digestFault{SessionID: st.SessionID, Error: st.LastError, Attempts: st.Attempts,
				NextTry: st.NextTry, GaveUp: d.gaveUp(st, max(maxSeq[st.SessionID], st.DigestedSeq))})
		}
	}
	return out, rows.Err()
}
