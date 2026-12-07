package chat

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/toolname"
)

// The prompt's date is the user's local date and names the zone.
func TestDateLineIsLocal(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	morning := time.Date(2026, 11, 21, 23, 30, 0, 0, time.UTC) // 08:30 on the 22nd in Tokyo
	if got := DateLine(morning.In(tokyo)); !strings.Contains(got, "2026-11-22 (Sunday)") || !strings.HasSuffix(got, " Asia/Tokyo (JST).") {
		t.Errorf("Tokyo: %q", got)
	}
	if got := DateLine(morning); !strings.Contains(got, "2026-11-21 (Saturday)") || !strings.HasSuffix(got, " UTC.") {
		t.Errorf("UTC: %q", got)
	}
	// The system prompts carry no date, so their bytes hold across days.
	if s := DefaultSystem(nil) + ConciergeSystem(); strings.Contains(s, "Today's date") || strings.Contains(s, "2026") {
		t.Errorf("a system prompt carries a date: %q", s)
	}
}

// A turn's Zone puts the user's date in a <context> block of the first message of
// each of the user's days; the system prompt stays the same bytes across midnight.
func TestTurnZoneDatesTheMessage(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		sseWrite(w, streamOf(fmt.Sprintf("msg_%d", n), "ok"))
	})
	h := &fakeHost{}
	r := newRunner(h)
	now := time.Date(2026, 11, 21, 23, 30, 0, 0, time.UTC) // 08:30 on the 22nd in Tokyo
	r.Now = func() time.Time { return now }
	send := func(text string) {
		tn := turn(testModel(up.srv.URL), text)
		tn.Zone = tokyo
		if _, err := r.Send(tn); err != nil {
			t.Fatal(err)
		}
		r.Wait("s1")
	}
	send("hi")
	send("again")                 // same day: no new context
	now = now.Add(16 * time.Hour) // 00:30 on the 23rd in Tokyo
	send("next day")
	ctx := func(req int) []string {
		var out []string
		for _, m := range up.req(req).Messages {
			for _, b := range m.Content {
				if m.Role == "user" && strings.HasPrefix(b.Text, "<context>") {
					out = append(out, b.Text)
				}
			}
		}
		return out
	}
	day1 := "<context>\n" + DateLine(time.Date(2026, 11, 22, 8, 30, 0, 0, tokyo)) + "\n</context>"
	day2 := "<context>\n" + DateLine(time.Date(2026, 11, 23, 0, 30, 0, 0, tokyo)) + "\n</context>"
	if got := ctx(0); len(got) != 1 || got[0] != day1 {
		t.Errorf("first turn: %q", got)
	}
	if got := ctx(1); len(got) != 1 || got[0] != day1 {
		t.Errorf("same day: %q", got)
	}
	if got := ctx(2); len(got) != 2 || got[0] != day1 || got[1] != day2 {
		t.Errorf("next day: %q", got)
	}
	if a, b := up.req(0).System, up.req(2).System; a != b || strings.Contains(a, "2026") {
		t.Errorf("system prompt changed across midnight:\n%q\n%q", a, b)
	}
	// The stored message shows only the user's text.
	if raw := string(h.events[0].Raw); !strings.Contains(raw, `"mado_date":"2026-11-22"`) || strings.Contains(raw, `"text":"<context>`) {
		t.Errorf("stored %s", raw)
	}
}

// The knowledge base line is the same bytes in both prompts, and only with read.
func TestKBLineOnlyWithKnowledgeTools(t *testing.T) {
	rec := []string{toolname.WebSearch, toolname.FetchURL}
	kbt := []string{toolname.Guide, toolname.Read, toolname.RecordWrite}
	if s := DefaultSystem(rec); strings.Contains(s, KBLine) || strings.Contains(s, toolname.Guide) {
		t.Errorf("records only: %q", s)
	}
	if s := DefaultSystem(kbt); !strings.HasSuffix(s, "\n"+KBLine) || strings.Count(s, KBLine) != 1 {
		t.Errorf("knowledge: %q", s)
	}
	if ClaudeSystemFor(rec) != ClaudeSystem || ClaudeSystemFor(nil) != ClaudeSystem || strings.Contains(ClaudeSystem, "kb_") {
		t.Error("Claude prompt carries the line without the knowledge tools")
	}
	if a, b := ClaudeSystemFor(kbt), ClaudeSystemFor(append([]string{toolname.WebSearch}, kbt...)); a != b || a != ClaudeSystem+"\n"+KBLine {
		t.Errorf("Claude prompt with knowledge tools %q", a)
	}
}
