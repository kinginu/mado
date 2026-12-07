package hub

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/toolname"
)

// auto_allow_all (DESIGN §18.7) answers only claude's permission prompts: a hub tool's
// own approval (§31) and an [ask] knowledge page (§33) still put a card before the owner.
func TestAutoAllowAllKeepsHubToolGate(t *testing.T) {
	x := newKBX(t)
	ctx := context.Background()
	if err := x.h.kb.store.SetPageLabel(ctx, "local", "tlb", kb.LabelAsk); err != nil {
		t.Fatal(err)
	}
	p, err := x.store.Profile("r")
	if err != nil {
		t.Fatal(err)
	}
	p.AutoAllowAll = true
	if err := x.store.PutProfile(*p); err != nil {
		t.Fatal(err)
	}
	sid := proto.NewID()
	if err := x.store.CreateSession(Session{ID: sid, MachineID: x.mID, OwnerSub: "local", CWD: "/proj/a", Kind: KindCode,
		ProfileName: "r", MainModel: "oc-a", Title: "t", PermissionMode: "auto"}); err != nil {
		t.Fatal(err)
	}
	x.store.UpdateSessionState(x.mID, &proto.SessionState{SessionID: sid, State: proto.StateRunning, ClaudeSessionID: "55555555-5555-4555-8555-555555555555"})
	if s, _ := x.store.Session(sid); !x.h.autoOn(s) {
		t.Fatal("session not in mado auto mode")
	}
	// claude's own prompt is allowed by the profile.
	x.fw.send(bashReq(sid, "p1", "sudo rm -rf /etc/x"))
	if r := x.fw.next(proto.TApprovalResponse).(*proto.ApprovalResponse); r.RequestID != "p1" || r.Decision != proto.DecisionAllow {
		t.Fatalf("prompt %+v", r)
	}
	if a, _ := x.store.Approval(sid, "p1"); a.DecidedBy != "rule:"+ruleAllowAll {
		t.Fatalf("prompt stored %+v", a)
	}
	// The hub's gate still asks the owner: a card for the [ask] page...
	r := x.call(t, sid, toolname.KBRead, `{"page":"tlb"}`)
	if r.IsError || !strings.Contains(r.Content, "has NOT run") || !strings.Contains(string(r.Event), `"subtype":"mado_approval"`) {
		t.Fatalf("kb_read %+v", r)
	}
	var card struct {
		ApprovalID string `json:"approval_id"`
	}
	json.Unmarshal(r.Event, &card)
	if a, _ := x.store.toolApprovals(`id=?`, card.ApprovalID); len(a) != 1 || a[0].State != apPending {
		t.Fatalf("kb_read card %+v", a)
	}
	// ...and a proposal card for a new record type, which stays inactive.
	r = x.call(t, sid, toolname.ProposeRecordType, `{"definition":{"name":"mood","title":"Mood","fields":[{"key":"score","type":"integer"}]}}`)
	if r.IsError || !strings.Contains(string(r.Event), `"state":"proposed"`) || !strings.Contains(r.Content, "not active yet") {
		t.Fatalf("propose_record_type %+v", r)
	}
	if a, _ := x.store.toolApprovals(`session_id=? AND tool=? AND state=?`, sid, toolname.Propose, apPending); len(a) != 1 {
		t.Fatalf("proposal card %+v", a)
	}
	if reads, _ := x.h.kb.store.ReadAudit(ctx, "local", sid, "", 0); len(reads) != 0 {
		t.Fatalf("ask page read without approval %+v", reads)
	}
}
