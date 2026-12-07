package hub

import (
	"context"
	"testing"

	"github.com/kinginu/mado/internal/approval"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/toolname"
)

// M30 map integration: project maps with node statuses, and the pending structure
// proposals of a map with their operations (DESIGN §33.17).

func TestKBProjectMapRoutes(t *testing.T) {
	x, sub := newKBMapsHub(t)
	outline := map[string]any{"ja": "移行計画", "en": "Migration plan", "children": []any{
		map[string]any{"ja": "仮説", "en": "Hypotheses", "children": []any{
			map[string]any{"ja": "遅延は DB が原因", "en": "Latency comes from the DB"},
			map[string]any{"ja": "キャッシュで足りる", "en": "A cache is enough"}}},
		map[string]any{"ja": "マイルストーン", "en": "Milestones", "children": []any{
			map[string]any{"ja": "工程", "en": "Steps", "group": "sequence", "children": []any{
				map[string]any{"ja": "計測", "en": "Measure"}, map[string]any{"ja": "移行", "en": "Migrate"}}}}}}}
	var v kb.MapView
	if st := x.do(t, "POST", "/api/kb/maps", map[string]any{"id": "plan", "title_ja": "移行計画", "arrangement": "hybrid", "kind": "lab", "outline": outline}, nil); st != 400 {
		t.Fatalf("unknown kind %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/maps", map[string]any{"id": "plan", "title_ja": "移行計画", "arrangement": "hybrid", "kind": "project", "outline": outline}, &v); st != 201 ||
		v.Kind != kb.MapProject || len(v.Placements) != 8 {
		t.Fatalf("create %d %q %d", st, v.Kind, len(v.Placements))
	}
	var list struct {
		Maps []struct {
			ID   string
			Kind string
		}
	}
	x.getJSON(t, "/api/kb/maps", &list)
	kinds := map[string]string{}
	for _, m := range list.Maps {
		kinds[m.ID] = m.Kind
	}
	if kinds["plan"] != "project" || kinds["ca"] != "subject" {
		t.Fatalf("kinds %+v", kinds)
	}
	var s kb.NodeStatus
	if st := x.do(t, "PUT", "/api/kb/maps/plan/status/measure", map[string]any{"status": "done"}, &s); st != 200 || s.Status != "done" || s.ActorKind != kb.ActorPerson {
		t.Fatalf("set %d %+v", st, s)
	}
	if st := x.do(t, "PUT", "/api/kb/maps/plan/status/latency-comes-from-the-db", map[string]any{"status": "refuted", "note": "p99 is in the app"}, nil); st != 200 {
		t.Fatalf("refute %d", st)
	}
	if st := x.do(t, "PUT", "/api/kb/maps/plan/status/measure", map[string]any{"status": "perhaps"}, nil); st != 400 {
		t.Fatalf("bad status %d", st)
	}
	if st := x.do(t, "PUT", "/api/kb/maps/plan/status/nope", map[string]any{"status": "done"}, nil); st != 404 {
		t.Fatalf("unplaced %d", st)
	}
	if st := x.do(t, "PUT", "/api/kb/maps/ca/status/vm-tlb", map[string]any{"status": "verified"}, nil); st != 400 {
		t.Fatalf("subject map %d", st)
	}
	var all struct{ Statuses []kb.NodeStatus }
	if st := x.getJSON(t, "/api/kb/maps/plan/status", &all); st != 200 || len(all.Statuses) != 2 {
		t.Fatalf("statuses %d %+v", st, all)
	}
	var one struct {
		Status  *kb.NodeStatus
		History []kb.Event
	}
	if st := x.getJSON(t, "/api/kb/maps/plan/status/latency-comes-from-the-db", &one); st != 200 || one.Status == nil || one.Status.Note != "p99 is in the app" || len(one.History) != 1 {
		t.Fatalf("one %d %+v", st, one)
	}
	x.getJSON(t, "/api/kb/maps/plan", &v)
	if v.Nodes["measure"].Status != "done" || v.Nodes["migrate"].Status != "" {
		t.Fatalf("view nodes %+v", v.Nodes)
	}
	// A draft project map reshapes freely and freezes as a subject does.
	if st := x.do(t, "POST", "/api/kb/maps/plan/placements", map[string]any{"item_id": "rollback", "parent": "steps", "new": map[string]any{"ja": "切り戻し", "en": "Roll back"}}, nil); st != 200 {
		t.Fatalf("insert %d", st)
	}
	if st := x.do(t, "POST", "/api/kb/maps/plan/freeze", nil, &v); st != 200 || v.Map.State != kb.MapFrozen || v.Kind != kb.MapProject {
		t.Fatalf("freeze %d %+v", st, v.Map)
	}
	var m kb.Map
	if st := x.do(t, "PATCH", "/api/kb/maps/plan", map[string]any{"kind": "subject"}, &m); st != 200 {
		t.Fatalf("patch kind %d", st)
	}
	x.getJSON(t, "/api/kb/maps/plan", &v)
	if v.Kind != kb.MapSubject || v.Nodes["measure"].Status != "" {
		t.Fatalf("subject view %q %+v", v.Kind, v.Nodes["measure"])
	}
	if st := x.do(t, "DELETE", "/api/kb/maps/plan", nil, nil); st != 204 {
		t.Fatalf("delete %d", st)
	}
	if n, _ := x.store.KBStore().NodeStatuses(context.Background(), sub, "plan"); len(n) != 0 {
		t.Fatal("statuses left")
	}
}

func TestKBMapProposalsRoute(t *testing.T) {
	x, sub := newKBMapsHub(t)
	ctx := context.Background()
	sid := x.newChat(t, "glm-5.3", "")
	propose := func(p KBProposal) string {
		res, err := x.h.kbProposeStructure(ctx, sub, sid, "glm-5.3", p, "ja")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := x.h.requestApproval(ctx, sid, sub, toolname.KBPropose, res); err != nil {
			t.Fatal(err)
		}
		as, _ := x.store.toolApprovals(`session_id=? AND state=? ORDER BY created_at DESC`, sid, apPending)
		return as[0].ID
	}
	ins := KBProposal{Map: "ca", Reason: "局所予測", Changes: []kb.StructureOp{
		{Op: kb.OpInsert, Item: "bp-local", Parent: "bp-dir", At: ptrTo(1), New: &kb.Item{Ja: "局所予測器", En: "Local predictor"}}}}
	a1 := propose(ins)
	propose(KBProposal{Map: "os", Changes: []kb.StructureOp{{Op: kb.OpLink, Item: "os-walk", To: "vm-tlb", Ja: "引く"}}})
	var out struct {
		Proposals []kbMapProposal
	}
	if st := x.getJSON(t, "/api/kb/maps/ca/proposals", &out); st != 200 || len(out.Proposals) != 1 {
		t.Fatalf("proposals %d %+v", st, out)
	}
	p := out.Proposals[0]
	if p.ApprovalID != a1 || p.Model != "glm-5.3" || p.Reason != "局所予測" || len(p.Changes) != 1 || p.Changes[0].New == nil || p.Changes[0].Parent != "bp-dir" {
		t.Fatalf("proposal %+v", p)
	}
	// The listed operations preview through the structure route.
	var pv kb.StructureResult
	if st := x.do(t, "POST", "/api/kb/maps/ca/structure", map[string]any{"changes": p.Changes, "preview": true}, &pv); st != 200 || pv.Layout == nil || pv.Metrics.MaxRows > 1 {
		t.Fatalf("preview %d %+v", st, pv.Metrics)
	}
	if st := x.getJSON(t, "/api/kb/maps/nope/proposals", nil); st != 404 {
		t.Fatalf("unknown map %d", st)
	}
	// Decided proposals leave the list.
	if _, err := x.h.decideToolApproval(sub, a1, "reject", approval.Once, ""); err != nil {
		t.Fatal(err)
	}
	if x.getJSON(t, "/api/kb/maps/ca/proposals", &out); len(out.Proposals) != 0 {
		t.Fatalf("after reject %+v", out)
	}
}
