package hub

import (
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/messages"
	"github.com/kinginu/mado/internal/policy"
	"github.com/kinginu/mado/internal/proto"
)

// A router profile with auto_allow_all (DESIGN §18.7): in mado auto mode every request
// is allowed at once, even one a deny rule would stop, without calling the classifier;
// questions still go to the user; without auto mode the user still decides.
func TestAutoAllowAll(t *testing.T) {
	x := newM2(t)
	fc := newFakeClassifier(t)
	x.th.h.classifier = &policy.Classifier{Upstream: messages.Upstream{BaseURL: fc.srv.URL}, Model: "m", Timeout: 3 * time.Second}
	p, err := x.th.store.Profile("r")
	if err != nil {
		t.Fatal(err)
	}
	p.Name, p.AutoAllowAll = "yolo", true
	if err := x.th.store.PutProfile(*p); err != nil {
		t.Fatal(err)
	}
	sid := x.autoSession(t, "yolo")
	for i, cmd := range []string{"git push origin main", "sudo rm -rf /etc/x"} {
		rid := "a" + string(rune('1'+i))
		x.fw.send(bashReq(sid, rid, cmd))
		r := x.fw.next(proto.TApprovalResponse).(*proto.ApprovalResponse)
		if r.RequestID != rid || r.Decision != proto.DecisionAllow {
			t.Fatalf("%s: %+v", cmd, r)
		}
		a, _ := x.th.store.Approval(sid, rid)
		if a.State != "decided" || a.DecidedBy != "rule:"+ruleAllowAll || a.Auto != "allow" {
			t.Fatalf("%s: stored %+v", cmd, a)
		}
	}
	if fc.count() != 0 {
		t.Errorf("classifier called %d times", fc.count())
	}
	x.fw.send(askReq(sid, "q1", askFixture(t)))
	x.fw.quiet(300 * time.Millisecond)
	if a, _ := x.th.store.Approval(sid, "q1"); a.State != "pending" || a.Reason != reasonQuestion {
		t.Fatalf("question %+v", a)
	}
	// The same profile in default mode: the user decides.
	def := proto.NewID()
	x.th.store.CreateSession(Session{ID: def, MachineID: x.mID, OwnerSub: "local", CWD: "/proj/a", ProfileName: "yolo",
		MainModel: "oc-a", Title: "t", PermissionMode: "default"})
	x.fw.send(bashReq(def, "d1", "git status"))
	x.fw.quiet(200 * time.Millisecond)
	if a, _ := x.th.store.Approval(def, "d1"); a.State != "pending" || a.Auto != "" {
		t.Fatalf("default mode %+v", a)
	}
}

func TestAutoAllowAllConfig(t *testing.T) {
	ok := ProfileConfig{Name: "r", Kind: proto.KindRouter, Main: "a", AutoAllowAll: true,
		Upstreams: map[string]UpstreamConfig{"a": {BaseURL: "http://x", Model: "m"}}}
	if p, err := ok.toProto(); err != nil || !p.AutoAllowAll {
		t.Fatalf("router %+v %v", p, err)
	}
	if _, err := (ProfileConfig{Name: "s", Kind: proto.KindSubscription, AutoAllowAll: true}).toProto(); err == nil ||
		!strings.Contains(err.Error(), "auto_allow_all") {
		t.Errorf("subscription: %v", err)
	}
	p, err := ParseProfile([]byte(`{"name":"r","kind":"router","main":"a","auto_allow_all":true,"upstreams":{"a":{"base_url":"http://x","model":"m"}}}`), &Secrets{})
	if err != nil || !p.AutoAllowAll || !docOf(p).AutoAllowAll {
		t.Fatalf("editor %+v %v", p, err)
	}
	if _, err := ParseProfile([]byte(`{"name":"s","kind":"subscription","auto_allow_all":true}`), &Secrets{}); err == nil {
		t.Error("editor accepted auto_allow_all on a subscription profile")
	}
}
