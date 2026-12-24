package worker

import (
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/proto"
)

// A page that navigates, opens dialogs and tabs in a loop produces a bounded stream
// of events; the last navigation still arrives, and the drops are counted.
func TestEventBudgetBoundsPageStreams(t *testing.T) {
	old := rateReportEvery
	rateReportEvery = 200 * time.Millisecond
	t.Cleanup(func() { rateReportEvery = old })
	var mu sync.Mutex
	var sent []*proto.BrowserEvent
	b := newEventBudget(func(ev *proto.BrowserEvent) { mu.Lock(); sent = append(sent, ev); mu.Unlock() })
	defer b.close()
	now := 0
	for i := range 1000 {
		ev := &proto.BrowserEvent{Kind: proto.EvNavigated, Title: fmt.Sprint(i)}
		if b.admit(ev) {
			now++
		}
	}
	if now > 21 {
		t.Fatalf("%d navigations admitted at once", now)
	}
	dialogs := 0
	for range 1000 {
		if b.admit(&proto.BrowserEvent{Kind: proto.EvDialog, Detail: jsonOf(map[string]string{"action": "dismissed"})}) {
			dialogs++
		}
	}
	if dialogs > 10 {
		t.Fatalf("%d dialogs admitted", dialogs)
	}
	if !b.admit(&proto.BrowserEvent{Kind: proto.EvDialog, Detail: jsonOf(map[string]string{"action": "pending"})}) {
		t.Fatal("a pending dialog was held back")
	}
	time.Sleep(600 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	var lastNav string
	rate := map[string]int{}
	for _, ev := range sent {
		switch ev.Kind {
		case proto.EvNavigated:
			lastNav = ev.Title
		case proto.EvBlocked:
			var d struct {
				Reason, Kind string
				Count        int
			}
			_ = json.Unmarshal(ev.Detail, &d)
			if d.Reason == "rate" {
				rate[d.Kind] += d.Count
			}
		}
	}
	if lastNav != "999" {
		t.Fatalf("the newest navigation did not arrive: %q", lastNav)
	}
	if rate[proto.EvDialog] != 1000-dialogs {
		t.Fatalf("dropped dialogs reported %d, want %d", rate[proto.EvDialog], 1000-dialogs)
	}
	if len(sent) > 10 {
		t.Fatalf("%d deferred events", len(sent))
	}
}

// A page that opens tabs in a loop: beyond maxTabs each new one is closed.
func TestViewTabCap(t *testing.T) {
	r := newCVRig(t, proto.ControlAgent)
	for i := range maxTabs + 10 {
		id := fmt.Sprintf("N%d", i)
		r.f.AddTarget(cdpTarget(id, "https://popup.example/"))
		r.f.Emit("Target.targetCreated", "", map[string]any{"targetInfo": cdpTarget(id, "https://popup.example/")})
	}
	closed := map[string]bool{}
	for _, p := range r.params("Target.closeTarget") {
		closed[p["targetId"].(string)] = true
	}
	if len(closed) < 10 || closed["N0"] || !closed[fmt.Sprintf("N%d", maxTabs+9)] {
		t.Fatalf("closed %v", closed)
	}
}
