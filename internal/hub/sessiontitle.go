package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
)

// A title suggestion on the owner's request (DESIGN §41.8): the [records.digest] model
// reads the session's recent part and answers one line; nothing is saved here.

// KindSessionTitle is the usage kind of title suggestions (the session owner pays).
const KindSessionTitle = "session_title"

const (
	titleInputMax   = 10_000 // bytes of transcript in one request
	titleFirstMax   = 1_500  // bytes of the first user message within it
	titleHeadEvents = 50     // events searched for the first user message
	titleTailEvents = 400    // newest events read for the recent part
	titleMaxTokens  = 2048   // room for a reasoning model's thinking before the one line
	titleTimeout    = 90 * time.Second
	titleMaxRunes   = 120 // the stored title's limit (PATCH title)
)

var (
	errTitleOff        = userError("title suggestions are not configured: they use the [records.digest] model")
	errTitleUnrecorded = userError("this session is off the record: its content is not sent to a model")
	errTitleEmpty      = userError("nothing has been said in this session yet")
)

// canSuggestTitle: the digest model is set up and the session is on the record.
func (h *Hub) canSuggestTitle(s *Session) bool {
	return h.digests != nil && !h.store.SessionUnrecorded(s.ID)
}

// apiSuggestTitle is POST /api/sessions/{id}/title/suggest: {"title"} without saving it.
func (h *Hub) apiSuggestTitle(w http.ResponseWriter, r *http.Request, ws *WebSession) {
	s := h.apiOwnSession(w, r, ws)
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), titleTimeout)
	defer cancel()
	t, err := h.suggestTitle(ctx, s)
	if err != nil {
		var ue userError
		status := http.StatusBadGateway // the model failed
		if errors.As(err, &ue) {
			status = http.StatusBadRequest
		}
		apiError(w, errStatus(err, status), userMessage(err, err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"title": t})
}

func (h *Hub) suggestTitle(ctx context.Context, s *Session) (string, error) {
	d := h.digests
	if d == nil {
		return "", errTitleOff
	}
	if h.store.SessionUnrecorded(s.ID) {
		return "", errTitleUnrecorded
	}
	if err := h.checkBudget(s.OwnerSub); err != nil {
		return "", err
	}
	m, err := h.store.ChatModel(d.cfg.Model)
	if err != nil {
		return "", errTitleOff
	}
	text, err := h.titleInput(s)
	if err != nil {
		return "", err
	}
	key := ""
	if m.KeyRef != "" {
		key = h.secrets.Keys[m.KeyRef]
	}
	req := messages.Request{Model: m.Model, MaxTokens: titleMaxTokens, System: prompts.SessionTitle,
		Messages: []messages.Message{{Role: "user", Content: []messages.Block{{Type: "text", Text: text}}}}}
	resp, err := d.call(ctx, m.Upstream(key), req)
	if resp != nil {
		d.recordUsageAs(s, m, resp, KindSessionTitle)
	}
	if err != nil {
		return "", fmt.Errorf("the title model failed: %w", err)
	}
	t := cleanTitle(resp.Text())
	if t == "" {
		return "", errors.New("the title model gave no title")
	}
	return t, nil
}

// titleInput is the user message: what the session is, its current title, its attempt,
// then the first user message and as much of the newest part as fits.
func (h *Hub) titleInput(s *Session) (string, error) {
	d := h.digests
	loc, err := records.LoadZone(h.userTZ(s.OwnerSub))
	if err != nil {
		loc = time.UTC
	}
	head, err := d.eventsAfter(s.ID, -1, titleHeadEvents)
	if err != nil {
		return "", err
	}
	first, firstSeq := "", int64(-1)
	hp := newDayPart("")
	for _, e := range head {
		hp.add(e, -1)
		if i := firstUserLine(hp); i >= 0 {
			first, firstSeq = clipMiddle(hp.Lines[i].String(loc), titleFirstMax), e.Seq
			break
		}
	}
	tail, err := d.eventsTail(s.ID, titleTailEvents)
	if err != nil {
		return "", err
	}
	tp := newDayPart("")
	for _, e := range tail {
		tp.add(e, -1)
	}
	if first == "" && tp.UserMsgs == 0 {
		return "", errTitleEmpty
	}
	// The first user message is always kept; when the tail reaches it, the tail starts after it.
	withFirst, covered, start := first != "", len(tail) > 0 && tail[0].Seq <= firstSeq, 0
	if withFirst && covered {
		start = firstUserLine(tp) + 1
	}
	budget := titleInputMax
	if withFirst {
		budget -= len(first) + 1
	}
	var recent []string // newest first
	for i := len(tp.Lines) - 1; i >= start; i-- {
		l := tp.Lines[i].String(loc)
		if len(l)+1 > budget {
			if len(recent) == 0 { // the newest message alone is larger than the budget
				recent = append(recent, clipMiddle(l, budget-1))
			}
			break
		}
		budget -= len(l) + 1
		recent = append(recent, l)
	}
	cut := !(covered || !withFirst) || len(recent) < len(tp.Lines)-start
	var b strings.Builder
	if s.Kind == KindCode {
		fmt.Fprintf(&b, "Session: a coding session in the project %q.\n", path.Base(s.CWD))
	} else {
		b.WriteString("Session: a chat.\n")
	}
	fmt.Fprintf(&b, "Current title: %q\n", s.Title)
	if a := h.sessionAttempt(s.OwnerSub, s.ID); a != nil {
		ad := dataOf(a)
		fmt.Fprintf(&b, "Work item #%d. Approach: %s\n", iOf(ad, "item"), clipMiddle(sOf(ad, "approach"), 300))
		if o := sOf(ad, "outcome"); o != "" {
			fmt.Fprintf(&b, "Outcome so far: %s\n", clipMiddle(redactSecrets(o), 600))
		}
	}
	b.WriteString("<transcript>\n")
	if withFirst {
		b.WriteString(first + "\n")
	}
	if cut && len(recent) > 0 {
		b.WriteString("[… omitted …]\n")
	}
	for i := len(recent) - 1; i >= 0; i-- {
		b.WriteString(recent[i] + "\n")
	}
	b.WriteString("</transcript>")
	return b.String(), nil
}

func firstUserLine(p *dayPart) int {
	for i, l := range p.Lines {
		if l.Who == "user" {
			return i
		}
	}
	return -1
}

// eventsTail is the session's newest n events with their times, oldest first.
func (d *chatDigester) eventsTail(sid string, n int) ([]digestEvent, error) {
	var lo int64
	if err := d.db.QueryRow(`SELECT COALESCE(MIN(seq),0) FROM (SELECT seq FROM events WHERE session_id=? ORDER BY seq DESC LIMIT ?)`, sid, n).Scan(&lo); err != nil {
		return nil, err
	}
	return d.eventsAfter(sid, lo-1, n)
}

var (
	titleLabel      = regexp.MustCompile(`(?i)^(title|タイトル|題名)\s*[:：]\s*`)
	titleItemPrefix = regexp.MustCompile(`^#\d+\s*[:：\-–]?\s*`)
)

// cleanTitle is the answer's first non-empty line without quotes, label, "#N" prefix or
// final period, cut to the stored title's limit.
func cleanTitle(answer string) string {
	t := ""
	for _, l := range strings.Split(answer, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			t = l
			break
		}
	}
	t = titleLabel.ReplaceAllString(t, "")
	for prev := ""; prev != t; { // quotes and a final period, in any order
		prev = t
		t = strings.TrimRight(strings.TrimSpace(strings.Trim(t, "\"'`“”‘’「」『』*")), ".。")
	}
	t = strings.TrimSpace(titleItemPrefix.ReplaceAllString(t, ""))
	if utf8.RuneCountInString(t) > titleMaxRunes {
		t = strings.TrimSpace(string([]rune(t)[:titleMaxRunes]))
	}
	return t
}
