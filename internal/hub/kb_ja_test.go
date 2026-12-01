package hub

import (
	"context"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
)

// The effective label's explanation for the person names the map and branch by title.
func TestKBLabelReasonJapanese(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	if err := st.SetBranchLabel(ctx, "local", "os", "os-paging", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	m, _ := st.Map(ctx, "local", "os")
	it, _ := st.Item(ctx, "local", "os-paging")
	var l struct {
		Effective string `json:"effective"`
		ReasonJa  string `json:"reason_ja"`
	}
	x.getJSON(t, "/api/kb/pages/tlb/label", &l)
	if l.Effective != kb.LabelAsk || !strings.Contains(l.ReasonJa, "「"+m.TitleJa+"」") || !strings.Contains(l.ReasonJa, "「"+it.Ja+"」") ||
		!strings.Contains(l.ReasonJa, "要承認") || strings.Contains(l.ReasonJa, "os-paging") {
		t.Errorf("label %+v", l)
	}
}

// A page lists the kinds of its items' maps and the statuses of its project nodes, so the
// page view shows a status where understanding means little.
func TestKBPageProjectStatuses(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	st := x.h.kb.store
	if err := st.SetMapKind(ctx, "local", "os", kb.MapProject); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetNodeStatus(ctx, "local", "os", "vm-tlb", kb.StatusDoing, "", kb.Author{Kind: kb.ActorPerson}); err != nil {
		t.Fatal(err)
	}
	var d struct {
		MapKinds map[string]string `json:"map_kinds"`
		Project  []kbPageStatus    `json:"project"`
	}
	x.getJSON(t, "/api/kb/pages/tlb", &d)
	if d.MapKinds["os"] != kb.MapProject {
		t.Errorf("kinds %v", d.MapKinds)
	}
	found := false
	for _, s := range d.Project {
		if s.MapID == "os" && s.ItemID == "vm-tlb" && s.Status == kb.StatusDoing && s.TitleJa != "" {
			found = true
		}
		if s.MapID != "os" {
			t.Errorf("a subject map in project statuses: %+v", s)
		}
	}
	if !found {
		t.Errorf("project %+v", d.Project)
	}
}
