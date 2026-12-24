package hub

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	brw "github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// The settings routes of the runtime track (DESIGN §36.13, §36.19) against a fake
// browser worker.

// answer waits for a frame of type want and answers it with ok and data.
func (x *m31) answer(t *testing.T, want string, data any) proto.Frame {
	t.Helper()
	f := x.fw.next(want)
	var id string
	switch m := f.(type) {
	case *proto.BrowserQuery:
		id = m.RequestID
	case *proto.BrowserStart:
		id = m.RequestID
	case *proto.BrowserStop:
		id = m.RequestID
	}
	b, _ := json.Marshal(data)
	x.fw.send(&proto.BrowserResult{RequestID: id, OK: true, Code: proto.BrowserOK, Data: b})
	return f
}

// async runs an API call while the test plays the worker.
func async(fn func() int) chan int {
	ch := make(chan int, 1)
	go func() { ch <- fn() }()
	return ch
}

func wait(t *testing.T, ch chan int) int {
	t.Helper()
	select {
	case st := <-ch:
		return st
	case <-time.After(10 * time.Second):
		t.Fatal("API call timed out")
	}
	return 0
}

func TestBrowserSettingsRoutes(t *testing.T) {
	x := newM31(t, allCaps)
	x.h.cfg.Browser.Deny = []string{"bank.example"}
	sub, _ := x.me(t)

	var v browserSettingsView
	if st := x.getJSON(t, "/api/browser", &v); st != 200 || v.Ready || v.State != proto.BrowserStopped || v.Allow == nil || !v.Enabled {
		t.Fatalf("%d %+v", st, v)
	}
	if st := x.do(t, "POST", "/api/browser/stop", nil, nil); st != 503 {
		t.Fatalf("stop without a worker: %d", st)
	}
	var d struct {
		Destinations []any `json:"destinations"`
		Offline      bool  `json:"offline"`
	}
	if st := x.getJSON(t, "/api/browser/destinations", &d); st != 200 || !d.Offline || d.Destinations == nil {
		t.Fatalf("%d %+v", st, d)
	}

	x.browserWorker(t, sub)
	ch := async(func() int { return x.getJSON(t, "/api/browser", &v) })
	q := x.answer(t, proto.TBrowserQuery, map[string]any{"state": "running", "image": "mado-browser:1", "profile_mb": 12}).(*proto.BrowserQuery)
	if st := wait(t, ch); st != 200 || q.Kind != proto.QueryStatus || q.User != sub || !v.Ready || v.Machine != "box" ||
		v.State != "running" || v.Image != "mado-browser:1" || v.Profile != 12 {
		t.Fatalf("%d %+v %+v", st, q, v)
	}

	// settings
	var out map[string]any
	if st := x.do(t, "PUT", "/api/browser/settings", map[string]any{"quality": 500}, &out); st != 400 {
		t.Fatalf("bad quality: %d", st)
	}
	ch = async(func() int {
		return x.do(t, "PUT", "/api/browser/settings", map[string]any{"new_chats_on": true, "quality": 70}, &v)
	})
	x.answer(t, proto.TBrowserQuery, map[string]any{"state": "stopped"})
	if st := wait(t, ch); st != 200 || !v.Settings.NewChatsOn || v.Settings.Quality != 70 {
		t.Fatalf("%d %+v", st, v)
	}

	// domains: a live browser session gets the new lists through browser_start
	var sess map[string]any
	if st := x.do(t, "POST", "/api/sessions", map[string]any{"kind": "chat", "backend": "light",
		"browser": map[string]any{"on": true, "allow": []string{"shop.example"}}}, &sess); st != 201 {
		t.Fatalf("create %d", st)
	}
	chatID := sess["id"].(string)
	bsid := proto.NewID()
	if _, err := x.h.br.store.CreateSession(brw.Session{ID: bsid, OwnerSub: sub, SessionID: chatID, MachineID: x.mID, Control: proto.ControlHuman}); err != nil {
		t.Fatal(err)
	}
	ch = async(func() int {
		return x.do(t, "POST", "/api/browser/domains", map[string]any{"list": "deny", "pattern": "Evil.EXAMPLE."}, &out)
	})
	start := x.answer(t, proto.TBrowserStart, nil).(*proto.BrowserStart)
	if st := wait(t, ch); st != 200 || out["pattern"] != "evil.example" {
		t.Fatalf("%d %v", st, out)
	}
	if start.BrowserSessionID != bsid || start.SessionID != chatID || start.Control != proto.ControlHuman ||
		!slices.Equal(start.Policy.Deny, []string{"bank.example", "evil.example"}) || !slices.Equal(start.Policy.SessionAllow, []string{"shop.example"}) {
		t.Fatalf("%+v", start)
	}
	if st := x.do(t, "POST", "/api/browser/domains", map[string]any{"list": "maybe", "pattern": "a.example"}, &out); st != 400 {
		t.Fatalf("bad list: %d", st)
	}
	if st := x.do(t, "POST", "/api/browser/domains", map[string]any{"list": "allow", "pattern": "not a domain"}, &out); st != 400 {
		t.Fatalf("bad pattern: %d", st)
	}
	ch = async(func() int { return x.do(t, "DELETE", "/api/browser/domains/deny/evil.example", nil, nil) })
	start = x.answer(t, proto.TBrowserStart, nil).(*proto.BrowserStart)
	if st := wait(t, ch); st != 204 || slices.Contains(start.Policy.Deny, "evil.example") {
		t.Fatalf("%d %+v", st, start.Policy)
	}
	if st := x.do(t, "DELETE", "/api/browser/domains/deny/evil.example", nil, nil); st != 404 {
		t.Fatalf("second delete %d", st)
	}
	if st := x.do(t, "DELETE", "/api/browser/domains/other/evil.example", nil, nil); st != 404 {
		t.Fatalf("bad list %d", st)
	}

	// destinations
	var dl struct {
		Destinations []struct {
			Host    string `json:"host"`
			Outcome string `json:"outcome"`
		} `json:"destinations"`
	}
	ch = async(func() int { return x.getJSON(t, "/api/browser/destinations", &dl) })
	q = x.answer(t, proto.TBrowserQuery, map[string]any{"destinations": []map[string]any{{"host": "10.0.0.1", "port": 80, "outcome": "private_address"}}}).(*proto.BrowserQuery)
	if st := wait(t, ch); st != 200 || q.Kind != proto.QueryDestinations || len(dl.Destinations) != 1 || dl.Destinations[0].Outcome != "private_address" {
		t.Fatalf("%d %+v", st, dl)
	}

	// clear-profile needs the confirmation; stop ends the live session
	if st := x.do(t, "POST", "/api/browser/clear-profile", map[string]any{}, nil); st != 400 {
		t.Fatalf("clear without confirm: %d", st)
	}
	ch = async(func() int {
		return x.do(t, "POST", "/api/browser/clear-profile", map[string]any{"confirm": "clear"}, nil)
	})
	stop := x.answer(t, proto.TBrowserStop, nil).(*proto.BrowserStop)
	if st := wait(t, ch); st != 204 || !stop.ClearProfile || stop.BrowserSessionID != bsid || stop.User != sub {
		t.Fatalf("%d %+v", st, stop)
	}
	if _, err := x.h.br.store.LiveOf(sub); err == nil {
		t.Fatal("the browser session is still live")
	}
	ch = async(func() int { return x.do(t, "POST", "/api/browser/stop", nil, nil) })
	stop = x.answer(t, proto.TBrowserStop, nil).(*proto.BrowserStop)
	if st := wait(t, ch); st != 204 || stop.ClearProfile || stop.BrowserSessionID != "" {
		t.Fatalf("%d %+v", st, stop)
	}

	// downloads: scoped to the caller
	if err := x.h.br.store.PutDownload(brw.DownloadRow{ID: "dl1", OwnerSub: sub, BrowserSessionID: bsid, SessionID: chatID, Name: "a.pdf"}); err != nil {
		t.Fatal(err)
	}
	x.h.br.store.PutDownload(brw.DownloadRow{ID: "dl2", OwnerSub: "someone-else", Name: "b.pdf"})
	var dls struct {
		Downloads []brw.DownloadRow `json:"downloads"`
	}
	if st := x.getJSON(t, "/api/browser/downloads?session_id="+chatID, &dls); st != 200 || len(dls.Downloads) != 1 || dls.Downloads[0].ID != "dl1" {
		t.Fatalf("%d %+v", st, dls)
	}
	if st := x.do(t, "POST", "/api/browser/downloads/dl2/attach", map[string]any{"session_id": chatID}, nil); st != 404 {
		t.Fatalf("another owner's download: %d", st)
	}
}
