package hub

import (
	"context"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// The access settings routes (DESIGN §33.19) and an ask branch through kb_map.
func TestKBAccessRoutesAndBranchAsk(t *testing.T) {
	x := newKBX(t)
	var acc struct {
		Labels     []string
		TypeLabels []typeLabelView `json:"type_labels"`
		Providers  []ProviderInfo
	}
	x.getJSON(t, "/api/kb/access", &acc)
	byType := map[string]typeLabelView{}
	for _, tl := range acc.TypeLabels {
		byType[tl.Type] = tl
	}
	if byType["weight"].Label != "ask" || byType["weight"].Stored || byType["chat_digest"].Label != "normal" || len(acc.Labels) != 3 {
		t.Fatalf("access %+v", acc)
	}
	var ids []string
	for _, p := range acc.Providers {
		ids = append(ids, p.ID)
	}
	if strings.Join(ids, ",") != "anthropic,chat:glm-5.3,chat:glm-flash,router:r/oc-a" {
		t.Errorf("providers %v", ids)
	}
	if c := x.do(t, "PUT", "/api/kb/access/types/weight", map[string]any{"label": "never"}, nil); c != 200 {
		t.Fatalf("type label %d", c)
	}
	if c := x.do(t, "PUT", "/api/kb/access/types/weight", map[string]any{"label": "maybe"}, nil); c != 400 {
		t.Errorf("bad label %d", c)
	}
	x.getJSON(t, "/api/kb/access", &acc)
	for _, tl := range acc.TypeLabels {
		if tl.Type == "weight" && (tl.Label != "never" || !tl.Stored) {
			t.Errorf("weight %+v", tl)
		}
	}
	x.do(t, "PUT", "/api/kb/access/types/weight", map[string]any{"label": ""}, nil)
	if l, _ := x.h.kb.store.TypeLabel(context.Background(), "local", "weight"); l != "ask" {
		t.Errorf("reset %s", l)
	}
	if c := x.do(t, "PUT", "/api/kb/access/maps/ca/branches/mp", map[string]any{"label": "ask"}, nil); c != 200 {
		t.Fatalf("branch %d", c)
	}
	var br struct{ Branches []branchView }
	x.getJSON(t, "/api/kb/access/maps/ca/branches", &br)
	for _, b := range br.Branches {
		if b.Item == "mp-coherence" && (b.Effective != "ask" || b.Own != "") || b.Item == "mp" && b.Own != "ask" {
			t.Errorf("branch %+v", b)
		}
	}
	if c := x.do(t, "PUT", "/api/kb/access/providers", map[string]any{"provider": "router:r/oc-a", "subject_kind": "label", "subject": "never", "effect": "never"}, nil); c != 400 {
		t.Errorf("label rule on never %d", c)
	}
	if c := x.do(t, "PUT", "/api/kb/access/providers", map[string]any{"provider": "router:r/oc-a", "subject_kind": "label", "subject": "ask", "effect": "never"}, nil); c != 200 {
		t.Errorf("rule %d", c)
	}

	// The ask branch: the outline shows one line; kb_map asks, approved it shows the subtree.
	sid, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "subscription"})
	x.ok(t, sid, toolname.KBOutline, `{"budget":8000}`, "\n mp マルチプロセッサ [ask]\n")
	r := x.call(t, sid, toolname.KBMap, `{"map":"ca","root":"mp"}`)
	if !strings.Contains(r.Content, "has NOT run") {
		t.Fatalf("branch ask %+v", r)
	}
	x.approve(t, r.Event, "once")
	if um := x.fw.next(proto.TUserMessage).(*proto.UserMessage); !strings.Contains(um.Text, "mp-coherence") {
		t.Fatalf("branch note %+v", um)
	}
	// For the router provider ask content is never: the branch is gone.
	rt, _ := x.createChat(t, map[string]any{"kind": "chat", "backend": "claude", "profile": "r"})
	if o := x.ok(t, rt, toolname.KBOutline, `{"budget":8000}`); strings.Contains(o, "マルチプロセッサ") {
		t.Errorf("router outline shows the ask branch")
	}
	var sa map[string]any
	if x.getJSON(t, "/api/kb/access/sessions/"+rt, &sa); sa["provider"] != "router:r/oc-a" || sa["model"] != "org/A" {
		t.Errorf("session access %v", sa)
	}
}
