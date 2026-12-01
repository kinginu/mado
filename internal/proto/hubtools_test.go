package proto

import (
	"encoding/json"
	"strings"
	"testing"
)

// A hub since M31 always sends tool_defs, so a worker tells "no tools" ([]) from an
// old hub (absent); the new frame round-trips; an old decoder skips the new fields.
func TestToolDefsOnTheWire(t *testing.T) {
	for _, tc := range []struct {
		defs []ToolDef
		nil_ bool
	}{{nil, true}, {[]ToolDef{}, false}} {
		b, _ := Encode(&StartSession{SessionID: "s", ToolDefs: tc.defs})
		f, err := Decode(b)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.(*StartSession).ToolDefs; (got == nil) != tc.nil_ {
			t.Fatalf("%s decoded as %#v", b, got)
		}
	}
	old, _ := json.Marshal(map[string]any{"t": "start_session", "id": "x", "session_id": "s", "tools": []string{"web_search"}})
	f, _ := Decode(old)
	if f.(*StartSession).ToolDefs != nil {
		t.Fatal("an old hub's frame has definitions")
	}
	d := ToolDef{Name: "record_add", Description: "d", InputSchema: json.RawMessage(`{"type":"object"}`), TimeoutMS: 30000}
	b, _ := Encode(&SessionTools{SessionID: "s", Tools: []ToolDef{d}})
	if !strings.Contains(string(b), `"t":"session_tools"`) {
		t.Fatal(string(b))
	}
	f, err := Decode(b)
	if err != nil || f.(*SessionTools).Tools[0].Name != "record_add" {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestValidateToolDefs(t *testing.T) {
	ok := ToolDef{Name: "record_add", Description: "d", InputSchema: json.RawMessage(`{"type":"object"}`), TimeoutMS: 30000}
	if err := ValidateToolDefs([]ToolDef{ok}); err != nil {
		t.Fatal(err)
	}
	if ValidateToolDefs(nil) != nil {
		t.Fatal("an empty list is fine")
	}
	many := make([]ToolDef, MaxToolDefs+1)
	for i := range many {
		many[i] = ok
		many[i].Name = "t" + strings.Repeat("a", i%60) + string(rune('a'+i%26))
	}
	if ValidateToolDefs(many) == nil {
		t.Error("too many accepted")
	}
	for name, d := range map[string]ToolDef{
		"slow":   {Name: "a", InputSchema: ok.InputSchema, TimeoutMS: 16 * 60 * 1000},
		"fast":   {Name: "a", InputSchema: ok.InputSchema, TimeoutMS: 10},
		"schema": {Name: "a", InputSchema: json.RawMessage(`{"type":"string"}`), TimeoutMS: 1000},
		"name":   {Name: "mcp__x", InputSchema: ok.InputSchema, TimeoutMS: 1000},
		"utf8":   {Name: "a", Description: "\xff", InputSchema: ok.InputSchema, TimeoutMS: 1000},
	} {
		if ValidateToolDefs([]ToolDef{d}) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if !ValidUserKey("0123456789abcdef") || ValidUserKey("0123456789ABCDEF") || ValidUserKey("../x") {
		t.Error("user key")
	}
}
