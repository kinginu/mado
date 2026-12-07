package records

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/toolname"
	"github.com/kinginu/mado/internal/tools"
)

// A session with a restricted scope (DESIGN §35) sees only the listed types: they
// are the only ones listed, read, written, updated and deleted, and it cannot
// propose new types.
func TestChatToolsRestricted(t *testing.T) {
	s := newStore(t)
	full := ChatTools{Store: s, Owner: "u", SessionID: "s1", TZ: "UTC"}
	out, err := run(t, full, toolname.RecordAdd, map[string]any{"type": "meal", "data": map[string]any{"meal": "lunch"}})
	if err != nil {
		t.Fatal(err)
	}
	var meal struct{ Record struct{ ID int64 } }
	json.Unmarshal([]byte(out), &meal)

	rs := ChatTools{Store: s, Owner: "u", SessionID: "s2", TZ: "UTC", Restricted: true, Allowed: []string{"weight"},
		Propose: func(context.Context, json.RawMessage) (tools.Result, error) { return tools.Result{Text: "p"}, nil }}
	if out, err := run(t, rs, toolname.RecordTypes, nil); err != nil || strings.Contains(out, `"meal"`) || !strings.Contains(out, `"weight"`) {
		t.Fatalf("record_types %s %v", out, err)
	}
	if _, err := run(t, rs, toolname.RecordAdd, map[string]any{"type": "meal", "data": map[string]any{"meal": "dinner"}}); err == nil {
		t.Error("wrote a meal")
	}
	if _, err := run(t, rs, toolname.RecordAdd, map[string]any{"type": "weight", "data": map[string]any{"kg": 70}}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, rs, toolname.RecordQuery, map[string]any{"type": "meal"}); err == nil {
		t.Error("read meals")
	}
	out, err = run(t, rs, toolname.RecordQuery, map[string]any{})
	if err != nil || strings.Contains(out, `"meal"`) || !strings.Contains(out, `"weight"`) {
		t.Fatalf("query without a type %s %v", out, err)
	}
	if _, err := run(t, rs, toolname.RecordUpdate, map[string]any{"id": meal.Record.ID, "data": map[string]any{"meal": "snack"}}); err == nil {
		t.Error("updated a meal")
	}
	if _, err := run(t, rs, toolname.RecordDelete, map[string]any{"id": meal.Record.ID}); err == nil {
		t.Error("deleted a meal")
	}
	if _, err := run(t, rs, toolname.ProposeRecordType, map[string]any{"definition": map[string]any{"name": "bp"}}); err == nil {
		t.Error("proposed a type")
	}
	// Nothing allowed: nothing listed or read.
	none := ChatTools{Store: s, Owner: "u", TZ: "UTC", Restricted: true}
	if out, err := run(t, none, toolname.RecordQuery, map[string]any{}); err != nil || !strings.Contains(out, `"records":[]`) {
		t.Fatalf("empty scope %s %v", out, err)
	}
}
