package chat

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The prompt's date is the user's local date and names the zone.
func TestDateLineIsLocal(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	morning := time.Date(2026, 11, 21, 23, 30, 0, 0, time.UTC) // 08:30 on the 22nd in Tokyo
	if got := DateLine(morning.In(tokyo)); got != "Today's date is 2026-11-22 (Sunday) in the user's time zone, Asia/Tokyo (JST)." {
		t.Errorf("Tokyo: %q", got)
	}
	if got := DateLine(morning); got != "Today's date is 2026-11-21 (Saturday) in the user's time zone, UTC." {
		t.Errorf("UTC: %q", got)
	}
	if s := DefaultSystem(morning.In(tokyo), nil); !strings.Contains(s, "2026-11-22 (Sunday)") || strings.Contains(s, "2026-11-21") {
		t.Errorf("DefaultSystem: %q", s)
	}
	if s := ConciergeSystem(morning.In(tokyo)); !strings.Contains(s, "2026-11-22 (Sunday) in the user's time zone, Asia/Tokyo") {
		t.Errorf("ConciergeSystem: %q", s)
	}
}

// A turn's Zone moves the runner's date to the user's day.
func TestTurnZoneDatesThePrompt(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		sseWrite(w, streamOf(fmt.Sprintf("msg_%d", n), "ok"))
	})
	r := newRunner(&fakeHost{})
	r.Now = func() time.Time { return time.Date(2026, 11, 21, 23, 30, 0, 0, time.UTC) }
	tn := turn(testModel(up.srv.URL), "hi")
	tn.Zone = tokyo
	if _, err := r.Send(tn); err != nil {
		t.Fatal(err)
	}
	r.Wait("s1")
	if sys := up.req(0).System; !strings.Contains(sys, "2026-11-22 (Sunday) in the user's time zone, Asia/Tokyo (JST)") {
		t.Errorf("system %q", sys)
	}
}

// The knowledge base line is the same bytes in both prompts, and only with kb_outline.
func TestKBLineOnlyWithKnowledgeTools(t *testing.T) {
	now := time.Date(2026, 11, 22, 8, 0, 0, 0, time.UTC)
	rec := []string{"record_add", "record_query"}
	kbt := []string{"kb_outline", "kb_read", "record_add"}
	if s := DefaultSystem(now, rec); strings.Contains(s, KBLine) || strings.Contains(s, "kb_guide") {
		t.Errorf("records only: %q", s)
	}
	if s := DefaultSystem(now, kbt); !strings.HasSuffix(s, "\n"+KBLine) || strings.Count(s, KBLine) != 1 {
		t.Errorf("knowledge: %q", s)
	}
	if ClaudeSystemFor(rec) != ClaudeSystem || ClaudeSystemFor(nil) != ClaudeSystem || strings.Contains(ClaudeSystem, "kb_") {
		t.Error("Claude prompt carries the line without the knowledge tools")
	}
	if a, b := ClaudeSystemFor(kbt), ClaudeSystemFor(append([]string{"web_search"}, kbt...)); a != b || a != ClaudeSystem+"\n"+KBLine {
		t.Errorf("Claude prompt with knowledge tools %q", a)
	}
}
