package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/records"
)

// The hub's draft of an attempt summary (DESIGN §39.5): when a session with an attempt
// stops without having written its summary, the digest model drafts one from the
// transcript, never from an earlier summary, marked summary_by = hub. A result goes
// under verified only with evidence the transcript shows; everything else is inferred.

// draftRetry is how long a failed draft waits before the next try.
const draftRetry = 10 * time.Minute

// attemptDraft is the model's answer.
type attemptDraft struct {
	Goal     string `json:"goal"`
	Outcome  string `json:"outcome"`
	Verified []struct {
		Statement string `json:"statement"`
		Evidence  string `json:"evidence"`
	} `json:"verified"`
	Inferred []string `json:"inferred"`
	DeadEnds []string `json:"dead_ends"`
	NextStep string   `json:"next_step"`
}

// draftCandidate is an ongoing attempt without a summary.
type draftCandidate struct {
	id         int64
	owner, sid string
}

// draftCandidates are the ongoing attempts nobody summarised, whose session stopped:
// exited or detached, or quiet for the digest's idle time and not running.
func (d *chatDigester) draftCandidates(now time.Time) []draftCandidate {
	rows, err := d.db.Query(`SELECT r.id, r.user_id, r.source_session_id, s.state, s.kind,
		COALESCE((SELECT ts FROM events e WHERE e.session_id=s.id ORDER BY seq DESC LIMIT 1), '')
		FROM records r JOIN sessions s ON s.id=r.source_session_id
		WHERE r.type=? AND r.deleted_at=0 AND json_extract(r.data, '$.status')=? AND json_extract(r.data, '$.summary_by') IS NULL`,
		attemptType, attemptOngoing)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []draftCandidate
	for rows.Next() {
		var c draftCandidate
		var state, kind, last string
		if rows.Scan(&c.id, &c.owner, &c.sid, &state, &kind, &last) != nil || last == "" {
			continue
		}
		t, _ := time.Parse(time.RFC3339Nano, last)
		stopped := state == proto.StateExited || state == proto.StateDetached ||
			(state != proto.StateRunning && now.Sub(t) >= d.cfg.idle)
		if stopped && !(d.h.runner != nil && d.h.runner.Running(c.sid)) {
			out = append(out, c)
		}
	}
	return out
}

// draftAttempts drafts the due attempts, one at a time.
func (d *chatDigester) draftAttempts(now time.Time) {
	for _, c := range d.draftCandidates(now) {
		d.mu.Lock()
		if d.draftWait == nil {
			d.draftWait = map[int64]time.Time{}
		}
		wait := d.draftWait[c.id]
		d.mu.Unlock()
		if now.Before(wait) || d.ctx.Err() != nil {
			continue
		}
		if err := d.draftAttempt(d.ctx, c, now); err != nil {
			d.h.log.Warn("attempt draft", "attempt", c.id, "session", c.sid, "err", err)
			d.mu.Lock()
			d.draftWait[c.id] = now.Add(draftRetry)
			d.mu.Unlock()
		}
	}
}

// draftAttempt writes the hub's draft of one attempt.
func (d *chatDigester) draftAttempt(ctx context.Context, c draftCandidate, now time.Time) error {
	h := d.h
	a, err := h.records.Get(c.owner, c.id)
	if err != nil {
		return err
	}
	s, err := h.store.Session(c.sid)
	if err != nil {
		return err
	}
	if err := h.checkBudget(c.owner); err != nil {
		return err
	}
	tz := h.userTZ(c.owner)
	loc, err := records.LoadZone(tz)
	if err != nil {
		loc, tz = time.UTC, "UTC"
	}
	p := newDayPart("")
	for after := int64(-1); ; {
		evs, err := d.eventsAfter(s.ID, after, 500)
		if err != nil {
			return err
		}
		for _, e := range evs {
			after = e.Seq
			p.add(e, -1)
		}
		if len(evs) < 500 {
			break
		}
	}
	if p.UserMsgs == 0 {
		return nil // nothing was said yet; the next tick looks again
	}
	ad := dataOf(a)
	var item string
	if it, err := h.workItem(c.owner, iOf(ad, "item")); err == nil {
		item = sOf(dataOf(it), "title")
	}
	text := fmt.Sprintf("Today is %s (%s). A %s session on the work item %q, approach %q.\n<transcript>\n%s</transcript>",
		now.In(loc).Format("2006-01-02 (Mon)"), tz, sOf(ad, "session_kind"), item, sOf(ad, "approach"),
		p.transcript(loc, d.cfg.MaxInputTokens*3))
	m, err := h.store.ChatModel(d.cfg.Model)
	if err != nil {
		return err
	}
	key := ""
	if m.KeyRef != "" {
		key = h.secrets.Keys[m.KeyRef]
	}
	req := messages.Request{Model: m.Model, MaxTokens: m.MaxOutput, System: prompts.AttemptDraft,
		Messages: []messages.Message{{Role: "user", Content: []messages.Block{{Type: "text", Text: text}}}}}
	resp, err := d.call(ctx, m.Upstream(key), req)
	if resp != nil {
		d.recordUsage(s, m, resp)
	}
	if err != nil {
		return fmt.Errorf("the digest model failed: %w", err)
	}
	draft, err := parseAttemptDraft(resp.Text())
	if err != nil {
		return err
	}
	patch, _ := json.Marshal(draft.data(now))
	// Written only while nobody else has: a session's or a person's summary wins.
	if cur, err := h.records.Get(c.owner, c.id); err != nil || sOf(dataOf(cur), "summary_by") != "" {
		return err
	}
	_, err = h.records.Update(c.owner, c.id, records.Patch{Data: patch}, records.Editor{Kind: records.EditorJob, SessionID: c.sid})
	return err
}

// parseAttemptDraft reads the answer's JSON object strictly.
func parseAttemptDraft(text string) (*attemptDraft, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return nil, errors.New("the answer has no JSON object")
	}
	var out attemptDraft
	dec := json.NewDecoder(strings.NewReader(text[i : j+1]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("the answer does not match: %w", err)
	}
	return &out, nil
}

// data is the record patch: a verified entry without evidence becomes inferred.
func (a *attemptDraft) data(now time.Time) map[string]any {
	verified := []map[string]string{}
	inferred := []string{}
	for _, v := range a.Verified {
		st, ev := strings.TrimSpace(v.Statement), strings.TrimSpace(v.Evidence)
		switch {
		case st != "" && ev != "":
			verified = append(verified, map[string]string{"statement": st, "evidence": ev})
		case st != "":
			inferred = append(inferred, st)
		}
	}
	for _, s := range a.Inferred {
		if s = strings.TrimSpace(s); s != "" {
			inferred = append(inferred, s)
		}
	}
	deads := []string{}
	for _, s := range a.DeadEnds {
		if s = strings.TrimSpace(s); s != "" {
			deads = append(deads, s)
		}
	}
	out := map[string]any{"verified": verified, "inferred": inferred, "dead_ends": deads,
		"summary_by": "hub", "summary_at": now.UTC().Format(time.RFC3339)}
	for k, v := range map[string]string{"goal": a.Goal, "outcome": a.Outcome, "next_step": a.NextStep} {
		if v = strings.TrimSpace(v); v != "" {
			out[k] = v
		}
	}
	return out
}
