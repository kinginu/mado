package records

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/chat"
	"github.com/kinginu/mado/internal/tools"
)

func run(t *testing.T, ts chat.ToolSet, name string, input any) (string, error) {
	t.Helper()
	b, _ := json.Marshal(input)
	res, err := ts.Run(context.Background(), name, b)
	return res.Text, err
}

func TestChatToolsRoundTrip(t *testing.T) {
	s := newStore(t)
	s.Now = func() time.Time { return time.Date(2026, 11, 21, 23, 0, 0, 0, time.UTC) }
	var proposed json.RawMessage
	var ts chat.ToolSet = ChatTools{Store: s, Owner: "u", SessionID: "sess-9", TZ: "Asia/Tokyo",
		Propose: func(_ context.Context, def json.RawMessage) (tools.Result, error) {
			proposed = def
			return tools.Result{Text: "proposal_id: p1"}, nil
		}}
	var names []string
	for _, d := range ts.Defs() {
		names = append(names, d.Name)
		if !json.Valid(d.InputSchema) {
			t.Errorf("%s: invalid schema", d.Name)
		}
	}
	if strings.Join(names, ",") != strings.Join(ChatToolNames, ",") {
		t.Errorf("defs %v", names)
	}
	if strings.Contains(ts.Defs()[0].Description, "weight") || !strings.Contains(ts.Defs()[1].Description, "Asia/Tokyo") {
		t.Error("record_types lists types in its definition, or record_add lacks the zone")
	}
	out, err := run(t, ts, ToolTypes, map[string]any{"type": "weight"})
	if err != nil || !strings.Contains(out, `"today":"2026-11-22"`) || !strings.Contains(out, `"key":"kg","type":"number","label":"Weight","unit":"kg","required":true,"min":1,"max":500`) {
		t.Errorf("record_types: %s %v", out, err)
	}
	out, err = run(t, ts, ToolAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": 72.4}})
	if err != nil {
		t.Fatal(err)
	}
	var added struct {
		Record struct {
			ID      int64
			Time    string
			Date    string
			Summary string
		}
	}
	json.Unmarshal([]byte(out), &added)
	if added.Record.Date != "2026-11-22" || added.Record.Summary != "72.4 kg" || added.Record.Time != "2026-11-22T08:00:00+09:00" {
		t.Errorf("record_add: %s", out)
	}
	r, _ := s.Get("u", added.Record.ID)
	if r.SourceKind != SourceChat || r.SourceSessionID != "sess-9" || r.EditorKind != EditorAssistant {
		t.Errorf("provenance %+v", r)
	}
	if _, err := run(t, ts, ToolAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": "72"}}); err == nil ||
		!strings.Contains(err.Error(), `weight.kg: expected a number, got the string "72"`) {
		t.Errorf("a bad add: %v", err)
	}
	if _, err := run(t, ts, ToolAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": 70}, "when": "now"}); err == nil {
		t.Error("an unknown input key was accepted")
	}
	run(t, ts, ToolAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": 71}, "date": "2026-11-21"})
	out, err = run(t, ts, ToolQuery, map[string]any{"type": "weight", "from": "2026-11-21"})
	if err != nil || strings.Count(out, `"id":`) != 2 || !strings.Contains(out, `"more":false`) {
		t.Errorf("record_query: %s %v", out, err)
	}
	out, err = run(t, ts, ToolQuery, map[string]any{"type": "weight", "aggregate": map[string]any{"fn": "avg", "field": "kg", "group": "day"}})
	if err != nil || !strings.Contains(out, `{"period":"2026-11-21","from":"2026-11-21","to":"2026-11-21","n":1,"value":71}`) {
		t.Errorf("aggregate: %s %v", out, err)
	}
	if _, err := run(t, ts, ToolQuery, map[string]any{"types": []string{"weight", "meal"}, "aggregate": map[string]any{"fn": "count"}}); err == nil {
		t.Error("an aggregate over two types was accepted")
	}
	out, err = run(t, ts, ToolUpdate, map[string]any{"id": added.Record.ID, "data": map[string]any{"body_fat_pct": 18.5}})
	if err != nil || !strings.Contains(out, `"summary":"72.4 kg · 18.5 % fat"`) {
		t.Errorf("record_update: %s %v", out, err)
	}
	if _, err := run(t, ts, ToolUpdate, map[string]any{"id": added.Record.ID}); err == nil {
		t.Error("an empty update was accepted")
	}
	if out, err = run(t, ts, ToolDelete, map[string]any{"id": added.Record.ID}); err != nil || out != `{"deleted":`+jsonInt(added.Record.ID)+`}` {
		t.Errorf("record_delete: %s %v", out, err)
	}
	if _, err := run(t, ts, ToolDelete, map[string]any{"id": 9999}); err == nil || !strings.Contains(err.Error(), "no record 9999") {
		t.Errorf("deleting a missing record: %v", err)
	}
	if out, err = run(t, ts, ToolPropose, map[string]any{"definition": map[string]any{"name": "bp"}}); err != nil || out != "proposal_id: p1" || !strings.Contains(string(proposed), `"bp"`) {
		t.Errorf("propose: %s %v", out, err)
	}
	other := ChatTools{Store: s, Owner: "someone-else", TZ: "UTC"}
	if _, err := run(t, other, ToolUpdate, map[string]any{"id": added.Record.ID, "data": map[string]any{"kg": 1}}); err == nil {
		t.Error("the tools of another user changed the record")
	}
	if len(other.Defs()) != len(ChatToolNames)-1 {
		t.Error("propose_record_type offered without a proposer")
	}
}

func jsonInt(n int64) string { b, _ := json.Marshal(n); return string(b) }
