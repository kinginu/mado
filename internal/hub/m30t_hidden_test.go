package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/toolname"
)

// A model's save names a hidden page or item exactly as it would name an absent one:
// the checker's problems confirm nothing. The person's check still knows them.
func TestKBModelSaveHidesHiddenTargets(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	if err := st.SetBranchLabel(ctx, "local", "ca", "ms", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPageLabel(ctx, "local", "tournament-vs-hierarchical", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	create := func(id, body string) string {
		return x.fails(t, sid, toolname.KBPageCreate, jsonArgs(map[string]any{"type": "note", "id": id, "path": "メモ/" + id, "title": id,
			"sections": []string{`<section id="body" data-role="part"><h2>本文</h2>` + body + `</section>`}}), "not saved")
	}
	same := func(name, hidden, absent string) {
		t.Helper()
		if strings.ReplaceAll(hidden, "HID", "X") != strings.ReplaceAll(absent, "zz-none", "X") {
			t.Errorf("%s: hidden and absent differ:\n%s\n%s", name, hidden, absent)
		}
	}
	for _, c := range []struct{ name, hid, tmpl string }{
		{"page link", "tournament-vs-hierarchical", `<p><a href="page:%s">x</a></p>`},
		{"item link", "ms-raid", `<p><a href="item:%s">x</a></p>`},
		{"data-item", "ms-raid", `<p data-item="%s">x</p>`},
	} {
		h := create("n-h", strings.ReplaceAll(c.tmpl, "%s", c.hid))
		a := create("n-a", strings.ReplaceAll(c.tmpl, "%s", "zz-none"))
		same(c.name, strings.ReplaceAll(h, c.hid, "HID"), a)
	}
	// A patch adding a link to the hidden page is refused like one to an absent page.
	v := x.sectionVersion(t, "tlb", "summary")
	patch := func(target string) string {
		return x.fails(t, sid, toolname.KBPatch, jsonArgs(map[string]any{"page": "tlb", "summary": "s", "patches": []any{map[string]any{
			"op": "replace", "id": "summary", "version": v,
			"html": `<section id="summary" data-role="summary"><h2>概要</h2><p>TLB は <a href="page:` + target + `">x</a> と違う．</p></section>`}}}), "not saved")
	}
	same("patch", strings.ReplaceAll(patch("tournament-vs-hierarchical"), "tournament-vs-hierarchical", "HID"), patch("zz-none"))

	// The person's check knows both.
	var res struct {
		OK       bool         `json:"ok"`
		Problems []kb.Problem `json:"problems"`
	}
	src := `<article data-type="note"><header><h1>t</h1></header><section id="body" data-role="part"><h2>本文</h2>` +
		`<p><a href="page:tournament-vs-hierarchical">x</a> <a href="item:ms-raid">y</a></p></section></article>`
	x.do(t, "POST", "/api/kb/check", map[string]any{"html": src}, &res)
	for _, p := range res.Problems {
		if strings.Contains(p.Code, "unknown") {
			t.Errorf("person's check: %+v", p)
		}
	}
}

// A session whose profile or chat model is gone has no provider id, which Decide treats
// as the most restricted reader.
func TestKBUnknownProviderIsEmpty(t *testing.T) {
	x := newKBX(t)
	for _, s := range []*Session{{Kind: KindChat, Model: "gone"}, {Kind: KindCode, ProfileName: "gone"}} {
		if p, _ := x.h.sessionModel(s); p != "" {
			t.Errorf("%+v: provider %q", s, p)
		}
	}
}

// Changing a session's scope forgets its kb_more handles.
func TestKBScopeChangeDropsHandles(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	h, err := x.h.kb.store.PutHandle(ctx, "local", sid, "", "outline")
	if err != nil {
		t.Fatal(err)
	}
	if err := x.h.store.SetSessionScope(sid, Scope{Mode: ScopeRestricted, Maps: []string{"os"}}); err != nil {
		t.Fatal(err)
	}
	x.fails(t, sid, toolname.KBMore, jsonArgs(map[string]any{"handle": h, "cursor": 0}), "not found: no handle")
}

// A subtree removal proposed by a model counts the nodes it cannot see on the owner's
// card; naming a hidden node is refused as absent.
func TestKBProposeRemoveCountsHidden(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	tr, err := st.Tree(ctx, "local", "ca")
	if err != nil {
		t.Fatal(err)
	}
	var under func(id string) int
	under = func(id string) int {
		n := 0
		for _, p := range tr.Placements {
			if p.Parent == id {
				n += 1 + under(p.ItemID)
			}
		}
		return n
	}
	want := 1 + under("ms-raid")
	if err := st.SetBranchLabel(ctx, "local", "ca", "ms-raid", kb.LabelNever); err != nil {
		t.Fatal(err)
	}
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	x.fails(t, sid, toolname.KBPropose, `{"map":"ca","reason":"r","changes":[{"op":"remove","item":"ms-raid","subtree":true}]}`, "not found")
	r := x.call(t, sid, toolname.KBPropose, `{"map":"ca","reason":"r","changes":[{"op":"remove","item":"ms","subtree":true}]}`)
	if r.IsError {
		t.Fatalf("propose %s", r.Content)
	}
	pend, _ := x.store.toolApprovals(`session_id=? AND state=?`, sid, apPending)
	if len(pend) != 1 {
		t.Fatalf("pending %+v", pend)
	}
	card, _ := json.Marshal(pend[0].Doc.Detail)
	if !strings.Contains(string(card), fmt.Sprintf("他に %d 個の非表示の項目を含む", want)) {
		t.Errorf("card %s, want %d hidden", card, want)
	}
	if strings.Contains(string(card), "RAID") {
		t.Errorf("card names a hidden node: %s", card)
	}
	var props struct {
		Proposals []kbMapProposal `json:"proposals"`
	}
	x.getJSON(t, "/api/kb/maps/ca/proposals", &props)
	if len(props.Proposals) != 1 || len(props.Proposals[0].Hidden) != 1 || props.Proposals[0].Hidden[0] != want {
		t.Errorf("proposals %+v", props.Proposals)
	}
}
