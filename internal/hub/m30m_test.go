package hub

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/toolname"
)

// M30 maps-backend: the map, placement, edition and hue routes, the item detail and
// the approval of a model's structure proposal (DESIGN §33.11).

func newKBMapsHub(t *testing.T) (*chatHub, string) {
	t.Helper()
	x, sub := newKBHub(t)
	if err := kb.LayOutFixtures(context.Background(), x.store.KBStore(), sub); err != nil {
		t.Fatal(err)
	}
	return x, sub
}

func TestKBMapRoutes(t *testing.T) {
	x, _ := newKBMapsHub(t)
	var list struct{ Maps []kb.Map }
	if st := x.getJSON(t, "/api/kb/maps", &list); st != 200 || len(list.Maps) != 2 {
		t.Fatalf("maps %d %+v", st, list)
	}
	var raw map[string]json.RawMessage
	if st := x.getJSON(t, "/api/kb/maps/ca", &raw); st != 200 {
		t.Fatalf("map %d", st)
	}
	for _, k := range []string{"map", "placements", "links", "regions", "items", "nodes", "grid", "diagnostics", "warnings", "proposed_editions"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("map view lacks %s", k)
		}
	}
	var view kb.MapView
	x.getJSON(t, "/api/kb/maps/ca", &view)
	if len(view.Placements) != 155 || view.Map.State != kb.MapFrozen || view.Items["vm-tlb"].Ja == "" || view.Grid.LaneWidth == 0 {
		t.Fatalf("view %+v", view.Map)
	}
	if st := x.getJSON(t, "/api/kb/maps/ca/subtree/vm?depth=1", &view); st != 200 || len(view.Placements) != 7 {
		t.Fatalf("subtree %d %d", st, len(view.Placements))
	}
	if st := x.getJSON(t, "/api/kb/maps/nope", nil); st != 404 {
		t.Fatalf("missing map %d", st)
	}
	// Placements: insert in the middle of a list, regroup, reorder, links, remove.
	var ch struct {
		Placement kb.Placement
		Positions []kb.Position
		Overflow  []string
		Metrics   kb.Stab
	}
	body := map[string]any{"item_id": "bp-local", "parent": "bp-dir", "at": 1, "new": map[string]any{"ja": "局所予測器", "en": "Local predictor"}}
	if st := x.do(t, "POST", "/api/kb/maps/ca/placements", body, &ch); st != 200 || ch.Placement.Row == nil || len(ch.Positions) < 2 ||
		ch.Metrics.OrderViolations != 0 || ch.Metrics.MaxRows > 1 {
		t.Fatalf("insert %d %+v", st, ch)
	}
	if st := x.do(t, "POST", "/api/kb/maps/ca/placements", map[string]any{"item_id": "c-third", "parent": "c-write", "new": map[string]any{"ja": "三つ目"}}, nil); st != 400 {
		t.Fatalf("third trade-off side %d", st)
	}
	if st := x.do(t, "PATCH", "/api/kb/maps/ca/placements/perf-bench", map[string]any{"group": "sequence", "expect": 6}, &ch); st != 200 || ch.Placement.Group != "sequence" {
		t.Fatalf("regroup %d %+v", st, ch.Placement)
	}
	if st := x.do(t, "PUT", "/api/kb/maps/ca/children/pipe-hazards", map[string]any{"order": []string{"pipe-forward", "pipe-stall", "pipe-flush"}}, nil); st != 200 {
		t.Fatalf("reorder %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/maps/ca/links", map[string]any{"from": "perf-amdahl", "to": "mp-coherence", "ja": "限界"}, nil); st != 204 {
		t.Fatalf("link %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/maps/ca/links?from=perf-amdahl&to=mp-coherence", nil, nil); st != 204 {
		t.Fatalf("unlink %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/maps/ca/placements/c-misses", nil, nil); st != 409 {
		t.Fatalf("remove with children %d", st)
	}
	if st := x.do(t, "DELETE", "/api/kb/maps/ca/placements/c-misses?subtree=1", nil, nil); st != 204 {
		t.Fatalf("remove subtree %d", st)
	}
	var prev kb.StructureResult
	if st := x.do(t, "POST", "/api/kb/maps/ca/structure", map[string]any{"preview": true, "changes": []map[string]any{{"op": "remove", "item": "perf-amdahl"}}}, &prev); st != 200 || len(prev.Tree.Placements) != 151 {
		t.Fatalf("preview %d", st)
	}
	// Frozen maps are not laid out afresh; drafts need a confirmed return.
	if st := x.do(t, "POST", "/api/kb/maps/os/layout", nil, nil); st != 409 {
		t.Fatalf("relayout frozen %d", st)
	}
	if st := x.do(t, "PATCH", "/api/kb/maps/os", map[string]any{"state": "draft"}, nil); st != 400 {
		t.Fatalf("unconfirmed draft %d", st)
	}
	if st := x.do(t, "PATCH", "/api/kb/maps/os", map[string]any{"state": "draft", "confirm": true}, nil); st != 200 {
		t.Fatalf("draft %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/maps/os/layout", nil, nil); st != 200 {
		t.Fatalf("relayout draft %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/maps/os/freeze", nil, nil); st != 200 {
		t.Fatalf("freeze %d", st)
	}
	// Editions: propose, look, adopt.
	var ed kb.EditionView
	if st := x.do(t, "POST", "/api/kb/maps/ca/editions", map[string]any{"kind": "grow-only"}, &ed); st != 201 || ed.Metrics.Moved != 0 || ed.Kind != "grow-only" {
		t.Fatalf("propose %d %+v", st, ed.Metrics)
	}
	n := ed.Edition.Edition
	if st := x.getJSON(t, "/api/kb/maps/ca/editions/"+itoa(n), &ed); st != 200 || ed.Current == nil || len(ed.Snapshot.Positions) == 0 {
		t.Fatalf("edition %d", st)
	}
	var m kb.Map
	if st := x.do(t, "POST", "/api/kb/maps/ca/editions/"+itoa(n), map[string]any{"decision": "adopt"}, &m); st != 200 || m.Edition != n {
		t.Fatalf("adopt %d %+v", st, m)
	}
	var eds struct{ Editions []kb.EditionView }
	if st := x.getJSON(t, "/api/kb/maps/ca/editions", &eds); st != 200 || len(eds.Editions) != 2 {
		t.Fatalf("editions %d %d", st, len(eds.Editions))
	}
	// A map from an outline gets hues; the hue report explains them.
	out := map[string]any{"id": "net", "title_ja": "ネットワーク", "outline": map[string]any{"ja": "ネットワーク", "en": "Networks", "children": []any{
		map[string]any{"en": "Layers", "children": []any{map[string]any{"en": "Physical"}}}, map[string]any{"id": "vm-tlb"}}}}
	var nv kb.MapView
	if st := x.do(t, "POST", "/api/kb/maps", out, &nv); st != 201 || len(nv.Placements) != 4 || len(nv.Map.Hues) != 2 {
		t.Fatalf("outline %d %+v", st, nv.Map)
	}
	var hues struct {
		Hues   map[string]int
		Report []kb.HueReportRow
	}
	if st := x.getJSON(t, "/api/kb/maps/os/hues", &hues); st != 200 || hues.Hues["os-paging"] != 290 || len(hues.Report) != 5 {
		t.Fatalf("hues %d %+v", st, hues)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestKBItemDetailAndMerge(t *testing.T) {
	x, _ := newKBMapsHub(t)
	var one struct {
		Contexts []kb.ItemContext
	}
	if st := x.getJSON(t, "/api/kb/items/vm-fault", &one); st != 200 || len(one.Contexts) != 2 {
		t.Fatalf("item %d %+v", st, one)
	}
	for _, c := range one.Contexts {
		if c.MapID == "os" && (c.Group != "sequence" || c.Index != 3 || len(c.Breadcrumb) == 0) {
			t.Fatalf("context %+v", c)
		}
	}
	if st := x.do(t, "POST", "/api/kb/items", map[string]any{"id": "walker", "ja": "ウォーカ"}, nil); st != 201 {
		t.Fatalf("create %d", st)
	}
	var it kb.Item
	if st := x.do(t, "POST", "/api/kb/items/walker/merge", map[string]any{"into": "os-walk"}, &it); st != 200 || it.ID != "os-walk" {
		t.Fatalf("merge %d %+v", st, it)
	}
	if st := x.do(t, "POST", "/api/kb/items/vm-tlb/merge", map[string]any{"into": "os-walk"}, nil); st != 409 {
		t.Fatalf("merge of a described item %d", st)
	}
	if st := x.do(t, "PATCH", "/api/kb/items/vm-fault", map[string]any{"home_map": "os"}, &it); st != 200 || it.HomeMap != "os" {
		t.Fatalf("home %d %+v", st, it)
	}
}

func TestKBProposalApproval(t *testing.T) {
	x, sub := newKBMapsHub(t)
	ctx := context.Background()
	sid := x.newChat(t, "glm-5.3", "")
	p := KBProposal{Map: "ca", Reason: "1 ビット予測器の前に局所予測を置く", Changes: []kb.StructureOp{
		{Op: kb.OpInsert, Item: "bp-local", Parent: "bp-dir", At: ptrTo(1), New: &kb.Item{Ja: "局所予測器", En: "Local predictor"}},
		{Op: kb.OpLink, Item: "bp-local", To: "bp-history", Ja: "履歴を使う"}}}
	// An invalid proposal is refused before any card.
	if _, err := x.h.kbProposeStructure(ctx, sub, sid, "glm-5.3", KBProposal{Map: "ca", Changes: []kb.StructureOp{{Op: kb.OpMove, Item: "ca", Parent: "perf"}}}, "ja"); err == nil {
		t.Fatal("invalid proposal accepted")
	}
	propose := func() *toolApproval {
		res, err := x.h.kbProposeStructure(ctx, sub, sid, "glm-5.3", p, "ja")
		if err != nil || res.Approval == nil {
			t.Fatalf("propose %+v %v", res, err)
		}
		d := res.Approval.Detail
		if res.Approval.GrantKey != "kb_structure:ca" || res.Approval.Risk != approval.Other || !strings.Contains(d.Fields[1].Value, "局所予測器") {
			t.Fatalf("request %+v", res.Approval)
		}
		out, err := x.h.requestApproval(ctx, sid, sub, toolname.KBPropose, res)
		if err != nil || !strings.Contains(out.Text, "has NOT run") {
			t.Fatalf("gate %+v %v", out, err)
		}
		as, _ := x.store.toolApprovals(`session_id=? AND state=?`, sid, apPending)
		if len(as) != 1 {
			t.Fatalf("pending %d", len(as))
		}
		return as[0]
	}
	st := x.store.KBStore()
	// Rejected: the map is untouched.
	a := propose()
	if _, err := x.h.decideToolApproval(sub, a.ID, "reject", "", "no"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Placement(ctx, sub, "ca", "bp-local"); err == nil {
		t.Fatal("rejected proposal applied")
	}
	if _, err := st.Item(ctx, sub, "bp-local"); err == nil {
		t.Fatal("rejected proposal created its item")
	}
	evs0, _ := st.MapEvents(ctx, sub, "ca")
	// Approved: applied at once with a provenance event naming the model.
	a = propose()
	if _, err := x.h.decideToolApproval(sub, a.ID, "approve", approval.Once, ""); err != nil {
		t.Fatal(err)
	}
	done := x.waitApproval(t, a.ID, apDone, apFailed)
	if done.State != apDone || !strings.Contains(done.Outcome, "Applied 2 change") {
		t.Fatalf("outcome %+v", done)
	}
	if pl, err := st.Placement(ctx, sub, "ca", "bp-local"); err != nil || pl.Row == nil || pl.Ord != 1 {
		t.Fatalf("placement %+v %v", pl, err)
	}
	evs, _ := st.MapEvents(ctx, sub, "ca")
	if len(evs) != len(evs0)+1 || evs[len(evs)-1].ActorKind != kb.ActorModel || evs[len(evs)-1].SessionID != sid || evs[len(evs)-1].Model != "glm-5.3" {
		t.Fatalf("events %+v", evs)
	}
	// The same proposal again no longer applies (the item is placed): refused up front.
	if _, err := x.h.kbProposeStructure(ctx, sub, sid, "glm-5.3", p, "en"); err == nil {
		t.Fatal("stale proposal accepted")
	}
}

func ptrTo[T any](v T) *T { return &v }
