package hub

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/prompts"
	"github.com/kinginu/mado/internal/records"
)

// Title suggestions (DESIGN §41.8).

func (x *chatHub) suggest(t *testing.T, sid string) (int, map[string]any) {
	t.Helper()
	var out map[string]any
	st := x.do(t, "POST", "/api/sessions/"+sid+"/title/suggest", nil, &out)
	return st, out
}

// titleReqText is the text of the request's user message.
func titleReqText(req map[string]any) string {
	var blocks []struct{ Text string }
	json.Unmarshal([]byte(lastUserText(req)), &blocks)
	if len(blocks) == 0 {
		return ""
	}
	return blocks[0].Text
}

func titleUsage(t *testing.T, x *chatHub, sid string) int {
	t.Helper()
	rows, err := x.store.UsageRows(sid)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Kind == KindSessionTitle {
			n++
		}
	}
	return n
}

func TestSuggestTitleChat(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	sid := x.chatSession(t, "local", KindChat)
	x.addEvents(t, sid, day(1, 9, 0), userEv("Which database for the shop?"), asstEv(longAnswer))
	for i := 0; i < 30; i++ {
		x.addEvents(t, sid, day(0, 9, i), userEv(strings.Repeat("Now about the backup schedule of the shop server. ", 10)), asstEv(longAnswer))
	}
	var one struct {
		CanSuggestTitle bool `json:"can_suggest_title"`
	}
	x.getJSON(t, "/api/sessions/"+sid, &one)
	if !one.CanSuggestTitle {
		t.Fatal("can_suggest_title false with a digest model")
	}
	x.script(chatStream("t1", "\n「#12 Shop server backup schedule.」\nsecond line"))
	st, out := x.suggest(t, sid)
	if st != 200 || out["title"] != "Shop server backup schedule" {
		t.Fatalf("suggest %d %v", st, out)
	}
	req := x.llm.req(0)
	in := titleReqText(req)
	if sys, _ := req["system"].(string); sys != prompts.SessionTitle || req["model"] != "zai-org/glm-5.3-air" || req["max_tokens"].(float64) != titleMaxTokens {
		t.Fatalf("request %v %v %v", req["system"], req["model"], req["max_tokens"])
	}
	if !strings.Contains(in, "Which database for the shop?") || !strings.Contains(in, `Current title: "Planning"`) ||
		!strings.Contains(in, "[… omitted …]") || !strings.Contains(in, "backup schedule") || len(in) > titleInputMax+1500 {
		t.Fatalf("input (%d bytes): %s", len(in), in)
	}
	if s, _ := x.store.Session(sid); s.Title != "Planning" {
		t.Fatalf("stored title changed to %q", s.Title)
	}
	if n := titleUsage(t, x, sid); n != 1 {
		t.Fatalf("session_title usage rows %d", n)
	}
	// A long answer is cut at the stored limit.
	x.script(chatStream("t2", strings.Repeat("あ", 200)))
	if st, out := x.suggest(t, sid); st != 200 || len([]rune(out["title"].(string))) != titleMaxRunes {
		t.Fatalf("long answer %d %v", st, out)
	}
	// The owner's rename still works.
	x.mustDo(t, "PATCH", "/api/sessions/"+sid, map[string]any{"title": "Backups"}, nil, 200)
	if s, _ := x.store.Session(sid); s.Title != "Backups" {
		t.Fatalf("rename %q", s.Title)
	}
	// Another user gets 404 and no call is made.
	calls := x.llm.count()
	bob := x.loginAs(t, "bob-sub", false)
	var me struct{ CSRF string }
	resp, _ := bob.Get(x.srv.URL + "/api/me")
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	if st := apiDo(t, bob, x.srv.URL, me.CSRF, "POST", "/api/sessions/"+sid+"/title/suggest", nil, nil); st != 404 || x.llm.count() != calls {
		t.Fatalf("other user %d, calls %d", st, x.llm.count()-calls)
	}
}

func TestSuggestTitleRefusesUnrecorded(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	sid := x.chatSession(t, "local", KindChat)
	x.addEvents(t, sid, day(0, 9, 0), userEv("private matter"), asstEv(longAnswer))
	if err := x.store.SetSessionScope(sid, Scope{Mode: ScopeUnrecorded}); err != nil {
		t.Fatal(err)
	}
	st, out := x.suggest(t, sid)
	if st != 400 || !strings.Contains(asJSON(out), "off the record") || x.llm.count() != 0 {
		t.Fatalf("unrecorded %d %v calls %d", st, out, x.llm.count())
	}
	var one struct {
		CanSuggestTitle bool `json:"can_suggest_title"`
	}
	x.getJSON(t, "/api/sessions/"+sid, &one)
	if one.CanSuggestTitle {
		t.Fatal("can_suggest_title on an unrecorded session")
	}
}

func TestSuggestTitleCodeWithAttempt(t *testing.T) {
	x := newDigestHub(t, t.TempDir(), nil)
	sid := x.chatSession(t, "local", KindCode)
	x.addEvents(t, sid, day(0, 9, 0), userEv("Find where the ring stalls."), toolUseEv("c1", "Bash", map[string]any{"command": "make test"}),
		toolResultEv("c1", "ok", false), asstEv("It stalls on chip 6."))
	data, _ := json.Marshal(map[string]any{"item": 7, "approach": "bisect the ring", "outcome": "stalls on chip 6", "status": "ongoing", "session_id": sid})
	if _, err := x.h.records.Add("local", "Asia/Tokyo", records.NewRecord{Type: attemptType, Data: data, SourceKind: records.SourceJob, SourceSessionID: sid},
		records.Editor{Kind: records.EditorJob, SessionID: sid}); err != nil {
		t.Fatal(err)
	}
	x.script(chatStream("t1", "Ring stall on chip 6"))
	if st, out := x.suggest(t, sid); st != 200 || out["title"] != "Ring stall on chip 6" {
		t.Fatalf("suggest %d %v", st, out)
	}
	in := titleReqText(x.llm.req(0))
	if !strings.Contains(in, "coding session") || !strings.Contains(in, "Approach: bisect the ring") || !strings.Contains(in, "Outcome so far: stalls on chip 6") ||
		!strings.Contains(in, "tools: Bash") {
		t.Fatalf("input %s", in)
	}
}

func TestSuggestTitleNotConfigured(t *testing.T) {
	x := newChatHub(t)
	sid := x.newChat(t, "", "")
	var one struct {
		CanSuggestTitle bool `json:"can_suggest_title"`
	}
	x.getJSON(t, "/api/sessions/"+sid, &one)
	if one.CanSuggestTitle {
		t.Fatal("can_suggest_title without a digest model")
	}
	st, out := x.suggest(t, sid)
	if st != 400 || !strings.Contains(asJSON(out), "not configured") || x.llm.count() != 0 {
		t.Fatalf("not configured %d %v", st, out)
	}
}

func TestCleanTitle(t *testing.T) {
	for in, want := range map[string]string{
		`"Shop backups."`:        "Shop backups",
		"Title: #3: Ring stalls": "Ring stalls",
		"  \n『店のバックアップ』。\n":      "店のバックアップ",
		"**Plain**":              "Plain",
	} {
		if got := cleanTitle(in); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}
