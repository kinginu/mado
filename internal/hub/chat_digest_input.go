package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/render"
)

// The input of a chat digest (DESIGN §29.10): one day of a session as text lines, with
// tool names and one-line outcomes but no tool inputs, outputs, images or thinking.

const (
	digestMaxMessage = 4000 // bytes of one message before its middle is cut
	digestMaxToolErr = 120  // characters of a failed tool's first line
	digestMaxErrors  = 3    // failed tools named per tool line
)

// digestEvent is one stored event with its parsed time.
type digestEvent struct {
	Seq int64
	TS  time.Time
	Raw []byte
}

// digestLine is a message, or a run of tool calls between two messages.
type digestLine struct {
	At    time.Time
	Who   string // user, assistant, tools
	Text  string
	Tools []string       // tool names in first-call order
	Count map[string]int // calls per tool
	Fails []string       // "Name: first line"
}

// dayPart collects one local day of a session.
type dayPart struct {
	Date      string
	Lines     []digestLine
	UserMsgs  int
	TextBytes int       // user and assistant text
	LastTS    time.Time // the last user or assistant message
	HasNew    bool      // a message after the digested seq
	MaxSeq    int64
	tools     map[string]int    // tool_use id -> index of its line
	toolNames map[string]string // tool_use id -> tool name
}

func newDayPart(date string) *dayPart {
	return &dayPart{Date: date, tools: map[string]int{}, toolNames: map[string]string{}}
}

// add takes one event; digested is the highest seq an earlier digest covered.
func (p *dayPart) add(ev digestEvent, digested int64) {
	p.MaxSeq = max(p.MaxSeq, ev.Seq)
	message := false
	for _, b := range render.Blocks(ev.Raw) {
		if b.Subagent {
			continue
		}
		switch b.Kind {
		case render.KindUser, render.KindAssistant:
			text := strings.TrimSpace(b.Text)
			if text == "" {
				continue
			}
			text = clipMiddle(redactSecrets(text), digestMaxMessage)
			who := "user"
			if b.Kind == render.KindAssistant {
				who = "assistant"
			}
			p.Lines = append(p.Lines, digestLine{At: ev.TS, Who: who, Text: text})
			p.TextBytes += len(text)
			if !message && who == "user" {
				p.UserMsgs++
			}
			message = true
		case render.KindFile:
			if b.Origin != "generated" {
				p.Lines = append(p.Lines, digestLine{At: ev.TS, Who: "user", Text: "(attached a file: " + redactSecrets(b.Label) + ")"})
			}
		case render.KindToolUse:
			p.toolCall(ev.TS, b.Label, b.ToolID)
		case render.KindToolResult:
			if !b.IsError {
				continue
			}
			i, ok := p.tools[b.ToolID]
			if !ok {
				continue
			}
			l := &p.Lines[i]
			if len(l.Fails) < digestMaxErrors {
				first, _, _ := strings.Cut(strings.TrimSpace(b.Text), "\n")
				l.Fails = append(l.Fails, p.toolNames[b.ToolID]+": "+render.Abbrev(redactSecrets(first), digestMaxToolErr))
			} else {
				l.Fails = append(l.Fails, "")
			}
		}
	}
	if message {
		p.LastTS = ev.TS
		if ev.Seq > digested {
			p.HasNew = true
		}
	}
}

// toolCall counts a call into the tool line after the last message, starting one.
func (p *dayPart) toolCall(at time.Time, name, id string) {
	if name == "" {
		name = "tool"
	}
	n := len(p.Lines)
	if n == 0 || p.Lines[n-1].Who != "tools" {
		p.Lines = append(p.Lines, digestLine{At: at, Who: "tools", Count: map[string]int{}})
		n++
	}
	l := &p.Lines[n-1]
	if l.Count[name] == 0 {
		l.Tools = append(l.Tools, name)
	}
	l.Count[name]++
	if id != "" {
		p.tools[id], p.toolNames[id] = n-1, name
	}
}

// String is the line as the model sees it.
func (l digestLine) String(loc *time.Location) string {
	at := l.At.In(loc).Format("15:04")
	if l.Who != "tools" {
		return "[" + at + "] " + l.Who + ": " + l.Text
	}
	parts := make([]string, 0, len(l.Tools))
	for _, t := range l.Tools {
		if c := l.Count[t]; c > 1 {
			parts = append(parts, fmt.Sprintf("%s ×%d", t, c))
		} else {
			parts = append(parts, t)
		}
	}
	s := "[" + at + "] tools: " + strings.Join(parts, ", ")
	if len(l.Fails) == 0 {
		return s + " (ok)"
	}
	var named []string
	for _, f := range l.Fails {
		if f != "" {
			named = append(named, f)
		}
	}
	s += fmt.Sprintf(" (%d failed", len(l.Fails))
	if len(named) > 0 {
		s += ": " + strings.Join(named, "; ")
	}
	return s + ")"
}

// transcript renders the lines within maxBytes: when they do not fit, the head (a
// third) and the tail (the rest) are kept and one line says what was cut.
func (p *dayPart) transcript(loc *time.Location, maxBytes int) string {
	lines := make([]string, len(p.Lines))
	total := 0
	for i, l := range p.Lines {
		lines[i] = l.String(loc)
		total += len(lines[i]) + 1
	}
	if total <= maxBytes {
		return strings.Join(lines, "\n")
	}
	headBudget, tailBudget := maxBytes/3, maxBytes-maxBytes/3-200
	h, used := 0, 0
	for h < len(lines) && used+len(lines[h])+1 <= headBudget {
		used += len(lines[h]) + 1
		h++
	}
	t, used := len(lines), 0
	for t > h && used+len(lines[t-1])+1 <= tailBudget {
		used += len(lines[t-1]) + 1
		t--
	}
	if h == 0 && t == len(lines) { // a single line larger than the budget
		return clipMiddle(strings.Join(lines, "\n"), maxBytes)
	}
	cut := 0
	for _, l := range lines[h:t] {
		cut += len(l) + 1
	}
	note := fmt.Sprintf("[… %d lines (%d bytes) between %s and %s omitted to fit the input limit …]", t-h, cut,
		p.Lines[h].At.In(loc).Format("15:04"), p.Lines[t-1].At.In(loc).Format("15:04"))
	out := append(slices.Clone(lines[:h]), note)
	return strings.Join(append(out, lines[t:]...), "\n")
}

// clipMiddle keeps the start and the end of s within n bytes, on rune boundaries.
func clipMiddle(s string, n int) string {
	if len(s) <= n {
		return s
	}
	keep := (n - 40) / 2
	head, tail := s[:keep], s[len(s)-keep:]
	for !utf8.ValidString(head) && len(head) > 0 {
		head = head[:len(head)-1]
	}
	for !utf8.ValidString(tail) && len(tail) > 0 {
		tail = tail[1:]
	}
	return head + fmt.Sprintf(" [… %d bytes cut …] ", len(s)-len(head)-len(tail)) + tail
}

// secretPatterns are credentials that must not reach the digest model or the record.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:sk|pk|rk)-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`\bxox[abeprs]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`),
	regexp.MustCompile(`\bmloc_[A-Za-z0-9_\-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`),
}

var (
	secretAssign = regexp.MustCompile(`(?i)\b(token|password|passwd|secret|api[_-]?key)(\s*[:=]\s*)[^\s"']{8,}`)
	secretBearer = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/\-]{16,}=*`)
)

func redactSecrets(s string) string {
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, "[redacted]")
	}
	s = secretAssign.ReplaceAllString(s, "$1$2[redacted]")
	return secretBearer.ReplaceAllString(s, "$1[redacted]")
}

// --- the model's answer

// digestOutput is the JSON contract of the digest model (DESIGN §29.10).
type digestOutput struct {
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Decisions []string `json:"decisions"`
	Facts     []string `json:"facts"`
	Tasks     []string `json:"tasks"`
	People    []string `json:"people"`
	Projects  []string `json:"projects"`
	// Verified are facts the conversation checked, each with what checked it; optional,
	// so answers and records from before it stay valid.
	Verified []digestVerified `json:"verified,omitempty"`
}

type digestVerified struct {
	Statement string `json:"statement"`
	Evidence  string `json:"evidence"`
}

var digestKeys = prompts.ChatDigestKeys

// The limits the prompt quotes (prompts.ChatDigest).
const (
	digestMaxTitle   = prompts.ChatDigestTitleMax
	digestMaxSummary = prompts.ChatDigestSummaryMax
	digestMaxItems   = prompts.ChatDigestItemsMax
	digestMaxItem    = prompts.ChatDigestItemMax
)

// parseDigestOutput reads the answer strictly: one JSON object (a code fence or text
// around it is tolerated), exactly the seven keys, strings and lists of strings.
func parseDigestOutput(text string) (*digestOutput, error) {
	i, j := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if i < 0 || j < i {
		return nil, errors.New("the answer contains no JSON object")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text[i:j+1]), &m); err != nil {
		return nil, fmt.Errorf("the answer is not one valid JSON object (%v)", err)
	}
	var errs []string
	for k := range m {
		if !slices.Contains(digestKeys, k) {
			errs = append(errs, fmt.Sprintf("unknown key %q", k))
		}
	}
	var out digestOutput
	str := func(k string, dst *string, maxRunes int) {
		raw, ok := m[k]
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: missing", k))
			return
		}
		if json.Unmarshal(raw, dst) != nil {
			errs = append(errs, fmt.Sprintf("%s: expected a string", k))
			return
		}
		*dst = strings.TrimSpace(*dst)
		switch n := utf8.RuneCountInString(*dst); {
		case n == 0:
			errs = append(errs, k+": must not be empty")
		case n > maxRunes:
			errs = append(errs, fmt.Sprintf("%s: at most %d characters, got %d", k, maxRunes, n))
		}
	}
	list := func(k string, dst *[]string) {
		raw, ok := m[k]
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: missing (use [] for none)", k))
			return
		}
		var v []string
		if string(raw) == "null" || json.Unmarshal(raw, &v) != nil {
			errs = append(errs, fmt.Sprintf("%s: expected a list of strings (use [] for none)", k))
			return
		}
		items := []string{}
		for _, s := range v {
			s = strings.TrimSpace(s)
			if s == "" || slices.Contains(items, s) {
				continue
			}
			if n := utf8.RuneCountInString(s); n > digestMaxItem {
				errs = append(errs, fmt.Sprintf("%s: each item at most %d characters, one has %d", k, digestMaxItem, n))
				return
			}
			items = append(items, s)
		}
		if len(items) > digestMaxItems {
			errs = append(errs, fmt.Sprintf("%s: at most %d items, got %d", k, digestMaxItems, len(items)))
			return
		}
		*dst = items
	}
	str("title", &out.Title, digestMaxTitle)
	str("summary", &out.Summary, digestMaxSummary)
	list("decisions", &out.Decisions)
	list("facts", &out.Facts)
	list("tasks", &out.Tasks)
	list("people", &out.People)
	list("projects", &out.Projects)
	if raw, ok := m["verified"]; ok && string(raw) != "null" {
		var v []digestVerified
		if json.Unmarshal(raw, &v) != nil {
			errs = append(errs, `verified: expected a list of {"statement", "evidence"} objects (use [] for none)`)
		} else {
			seen := map[string]bool{}
			for _, e := range v {
				e.Statement, e.Evidence = strings.TrimSpace(e.Statement), strings.TrimSpace(e.Evidence)
				if e.Statement == "" || seen[e.Statement] {
					continue
				}
				if e.Evidence == "" {
					errs = append(errs, "verified: each item needs its evidence; put a fact without evidence under facts")
					break
				}
				if utf8.RuneCountInString(e.Statement) > digestMaxItem || utf8.RuneCountInString(e.Evidence) > digestMaxItem {
					errs = append(errs, fmt.Sprintf("verified: statement and evidence at most %d characters each", digestMaxItem))
					break
				}
				seen[e.Statement] = true
				out.Verified = append(out.Verified, e)
			}
			if len(out.Verified) > digestMaxItems {
				errs = append(errs, fmt.Sprintf("verified: at most %d items, got %d", digestMaxItems, len(out.Verified)))
			}
		}
	}
	if len(errs) > 0 {
		slices.Sort(errs)
		return nil, errors.New(strings.Join(errs, "; "))
	}
	return &out, nil
}

// recordData is the chat_digest record of an answer.
func (o *digestOutput) recordData(sessionID string) json.RawMessage {
	d := map[string]any{"session_id": sessionID, "title": o.Title, "summary": o.Summary,
		"decisions": o.Decisions, "facts": o.Facts, "tasks": o.Tasks, "people": o.People, "projects": o.Projects}
	if len(o.Verified) > 0 { // absent otherwise, so a re-run of an older day writes the same data
		d["verified"] = o.Verified
	}
	b, _ := json.Marshal(d)
	return b
}
