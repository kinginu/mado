package kb_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/kb/kbtest"
)

func TestProjectStatuses(t *testing.T) {
	st := laidOut(t)
	ctx := context.Background()
	u := kbtest.User
	if k, err := st.MapKind(ctx, u, "ca"); err != nil || k != kb.MapSubject {
		t.Fatalf("default kind %q %v", k, err)
	}
	// A subject map refuses statuses.
	if _, err := st.SetNodeStatus(ctx, u, "ca", "vm-tlb", kb.StatusVerified, "", person()); err == nil {
		t.Fatal("status on a subject map")
	}
	if err := st.SetMapKind(ctx, u, "ca", "plan"); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if err := st.SetMapKind(ctx, u, "ca", kb.MapProject); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetNodeStatus(ctx, u, "ca", "vm-tlb", "maybe", "", person()); err == nil {
		t.Fatal("unknown status accepted")
	}
	if _, err := st.SetNodeStatus(ctx, u, "ca", "nope", kb.StatusVerified, "", person()); !errors.Is(err, kb.ErrNotFound) {
		t.Fatalf("unplaced item %v", err)
	}
	if _, err := st.SetNodeStatus(ctx, u, "ca", "vm-tlb", kb.StatusVerified, "", kb.Author{Kind: "robot"}); err == nil {
		t.Fatal("bad author accepted")
	}
	evs0, _ := st.MapEvents(ctx, u, "ca")
	if _, err := st.SetNodeStatus(ctx, u, "ca", "vm-tlb", kb.StatusVerified, "", person()); err != nil {
		t.Fatal(err)
	}
	model := kb.Author{Kind: kb.ActorModel, Model: "glm-5.3", SessionID: "s1"}
	n, err := st.SetNodeStatus(ctx, u, "ca", "vm-tlb", kb.StatusRefuted, "counter-example in the TLB test", model)
	if err != nil || n.Status != kb.StatusRefuted || n.Model != "glm-5.3" {
		t.Fatalf("set %+v %v", n, err)
	}
	// Setting the same status again records nothing.
	if _, err := st.SetNodeStatus(ctx, u, "ca", "vm-tlb", kb.StatusRefuted, "counter-example in the TLB test", model); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetNodeStatus(ctx, u, "ca", "pipe-ex", kb.StatusDoing, "", person()); err != nil {
		t.Fatal(err)
	}
	evs, _ := st.MapEvents(ctx, u, "ca")
	if len(evs) != len(evs0)+3 {
		t.Fatalf("events %d -> %d", len(evs0), len(evs))
	}
	h, err := st.StatusHistory(ctx, u, "ca", "vm-tlb")
	if err != nil || len(h) != 2 || h[0].ActorKind != kb.ActorPerson || h[1].Model != "glm-5.3" || !strings.Contains(h[1].Summary, "verified -> refuted") {
		t.Fatalf("history %+v %v", h, err)
	}
	v, err := st.MapView(ctx, u, "ca", "", 0)
	if err != nil || v.Kind != kb.MapProject {
		t.Fatalf("view kind %q %v", v.Kind, err)
	}
	if nv := v.Nodes["vm-tlb"]; nv.Status != kb.StatusRefuted || nv.StatusBy != "glm-5.3" || nv.StatusAt == 0 {
		t.Fatalf("node %+v", nv)
	}
	if v.Nodes["pipe-ex"].Status != kb.StatusDoing || v.Nodes["vm"].Status != "" {
		t.Fatal("other nodes")
	}
	// Clearing removes the row; a removed placement's status is not reported.
	if _, err := st.SetNodeStatus(ctx, u, "ca", "pipe-ex", "", "", person()); err != nil {
		t.Fatal(err)
	}
	sts, _ := st.NodeStatuses(ctx, u, "ca")
	if len(sts) != 1 {
		t.Fatalf("statuses %+v", sts)
	}
	if _, err := st.ApplyStructure(ctx, u, "ca", []kb.StructureOp{{Op: kb.OpRemove, Item: "vm-tlb", Subtree: true}}, person()); err != nil {
		t.Fatal(err)
	}
	if sts, _ = st.NodeStatuses(ctx, u, "ca"); len(sts) != 0 {
		t.Fatalf("status of a removed node %+v", sts)
	}
	// Back to a subject map: the view carries no status.
	if err := st.SetMapKind(ctx, u, "ca", kb.MapSubject); err != nil {
		t.Fatal(err)
	}
	ks, _ := st.MapKinds(ctx, u)
	if ks["ca"] != kb.MapSubject || ks["os"] != kb.MapSubject {
		t.Fatalf("kinds %+v", ks)
	}
}
