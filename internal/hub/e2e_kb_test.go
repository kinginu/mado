package hub

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/records"
	"github.com/kinginu/mado/internal/toolname"
)

// A record embed whose ref parses differently in the access check and the renderer
// ("010": octal 8 vs decimal 10) must not show the record the check never saw.
func TestKBReadRecordEmbedRefIsParsedOnce(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	if err := st.SetTypeLabel(ctx, "local", "weight", kb.LabelNormal); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTypeLabel(ctx, "local", "workout", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	add := func(typ, data string) int64 {
		r, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: typ, Data: json.RawMessage(data),
			When: records.When{Date: "2026-11-30"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	for add("weight", `{"kg":60}`) < 9 {
	}
	hidden := add("workout", `{"kind":"secret-run"}`)
	ref := "0" + strconv.FormatInt(hidden, 10)
	if v, err := strconv.ParseInt(ref, 8, 64); err != nil || v >= hidden {
		t.Skipf("record id %d has no octal twin", hidden)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	x.ok(t, sid, toolname.KBPageCreate, `{"type":"concept","id":"probe","path":"講義/CS6290/キャッシュ/probe","title":"probe"}`, "created page probe")
	html := `<section id="why" data-role="why"><h2>背景</h2><p>本文．</p><figure id="w"><div data-record="` + ref + `"></div><figcaption>x</figcaption></figure></section>`
	x.ok(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "probe", "summary": "s", "patches": []map[string]any{{"op": "insert", "after": "definition", "html": html}}}))
	if out := x.ok(t, sid, toolname.KBRead, `{"page":"probe"}`); strings.Contains(out, "secret-run") {
		t.Errorf("a never record leaked through %q:\n%s", ref, out)
	}
}

// A page named like an ask record type: approving that page opens the page only.
func TestKBPageGrantDoesNotOpenRecordType(t *testing.T) {
	x := newKBX(t)
	if _, err := x.h.records.Add("local", "UTC", records.NewRecord{Type: "weight", Data: json.RawMessage(`{"kg":77.7}`),
		When: records.When{Date: "2026-11-30"}, SourceKind: records.SourceUI}, records.Editor{Kind: records.EditorUser}); err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	x.ok(t, sid, toolname.KBPageCreate, `{"type":"concept","id":"weight","path":"講義/CS6290/キャッシュ/weight","title":"weight"}`, "created page weight")
	html := `<section id="why" data-role="why"><h2>背景</h2><p>本文．</p><figure id="w"><div data-record="type:weight"></div><figcaption>x</figcaption></figure></section>`
	x.ok(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "weight", "summary": "s", "patches": []map[string]any{{"op": "insert", "after": "definition", "html": html}}}))
	if err := x.h.kb.store.SetPageLabel(context.Background(), "local", "weight", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	r := x.call(t, sid, toolname.KBRead, `{"page":"weight"}`)
	if !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("no card: %s", r.Content)
	}
	x.approve(t, r.Event, "session")
	if out := x.ok(t, sid, toolname.KBRead, `{"page":"weight"}`); strings.Contains(out, "77.7") {
		t.Errorf("the page grant opened the ask type:\n%s", out)
	}
}

// kb_item find shows an ask branch's node, as kb_map does, but nothing under it.
func TestKBItemFindStopsAtAskBranch(t *testing.T) {
	x := newKBX(t)
	if err := x.h.kb.store.SetBranchLabel(context.Background(), "local", "ca", "ms", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	if out := x.call(t, sid, toolname.KBItem, `{"op":"find","q":"RAID"}`).Content; strings.Contains(out, "ms-raid") {
		t.Errorf("an item under an ask branch was listed:\n%s", out)
	}
	x.ok(t, sid, toolname.KBItem, `{"op":"find","q":"ms"}`, "ms ")
}

// A one-word fix on a fixture page changes that section only (the fixtures are stored
// with the same checker that hashes later saves).
func TestKBFixtureTextFixChangesOneSection(t *testing.T) {
	x := newKBX(t)
	v := x.sectionVersion(t, "tlb", "pitfalls")
	var res struct {
		Changed []string `json:"changed"`
	}
	if st := x.do(t, "POST", "/api/kb/pages/tlb/sections/pitfalls/text", map[string]any{"version": v, "old": "混同しない", "new": "混同してはいけない"}, &res); st != 200 {
		t.Fatalf("text fix %d", st)
	}
	if len(res.Changed) != 1 || res.Changed[0] != "pitfalls" {
		t.Errorf("changed %v", res.Changed)
	}
}

// An empty hybrid map takes its root (the hybrid plan had no case for zero regions).
func TestKBRootOnEmptyHybridMap(t *testing.T) {
	x := newKBX(t)
	if c := x.do(t, "POST", "/api/kb/maps", map[string]any{"id": "empty", "title_ja": "空", "arrangement": "hybrid"}, nil); c != 201 {
		t.Fatalf("create %d", c)
	}
	var ch map[string]any
	if c := x.do(t, "POST", "/api/kb/maps/empty/placements", map[string]any{"item_id": "empty-root", "parent": "", "new": map[string]any{"ja": "根", "en": "Root"}}, &ch); c != 200 {
		t.Fatalf("root %d %v", c, ch)
	}
	if c := x.do(t, "POST", "/api/kb/maps/empty/placements", map[string]any{"item_id": "empty-a", "parent": "empty-root", "new": map[string]any{"ja": "子", "en": "Child"}}, &ch); c != 200 {
		t.Fatalf("child %d %v", c, ch)
	}
}
