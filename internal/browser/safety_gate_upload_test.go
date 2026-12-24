package browser

import (
	"testing"

	"github.com/kinginu/mado/internal/proto"
)

// The owner's own upload, approved on a card, runs in human control; nothing else
// does.
func TestGatePersonUploadInHumanControl(t *testing.T) {
	g := NewGate()
	cls := NewClassifier()
	in := func(person bool, approved *proto.BrowserApproved, busy string) GateInput {
		return GateInput{BrowserSessionID: "b1", TabID: "T1", Control: proto.ControlHuman, Busy: busy, Approved: approved,
			Action: Action{Kind: ActUpload, File: "f1", Person: person}, Page: PageContext{URL: "https://a.example/upload"}}
	}
	if d := g.Check(cls, in(true, &proto.BrowserApproved{ApprovalID: "p1"}, "")); !d.Run || d.Verdict.Reason != ReasonUpload {
		t.Fatalf("person upload: %+v", d)
	}
	if d := g.Check(cls, in(true, &proto.BrowserApproved{ApprovalID: "p1"}, "")); d.Run || d.Code != proto.BrowserRefused {
		t.Fatalf("approval used twice: %+v", d)
	}
	for name, x := range map[string]GateInput{
		"unapproved":    in(true, nil, ""),
		"the model's":   in(false, &proto.BrowserApproved{ApprovalID: "p2"}, ""),
		"while filling": in(true, &proto.BrowserApproved{ApprovalID: "p3"}, "credential"),
	} {
		if d := g.Check(cls, x); d.Run {
			t.Fatalf("%s upload ran in human control: %+v", name, d)
		}
	}
	// Another action marked person gets nothing from it.
	x := in(true, &proto.BrowserApproved{ApprovalID: "p4"}, "")
	x.Action.Kind = ActClick
	if d := g.Check(cls, x); d.Run || d.Code != proto.BrowserOwnerControl {
		t.Fatalf("click: %+v", d)
	}
}
