package worker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/proto"
)

// An instance stopped for its disk use ends its browser session with reason quota
// and reports a fixed text that says what to do.
func TestBrowserQuotaStop(t *testing.T) {
	d, got, _ := runtimeManager(t)
	ctx := context.Background()
	d.browserFrame(ctx, &proto.BrowserStart{RequestID: "r1", User: "alice", BrowserSessionID: "b1", SessionID: "s1"})
	if r := nextResult(t, got); !r.OK {
		t.Fatal(r)
	}
	nextFrame(t, got) // status
	d.browser.onRuntimeEvent(browser.RuntimeEvent{User: UserKeyOf("alice"), Kind: browser.RtQuota, Error: "the profile takes 5000 MB"})
	ev := nextFrame(t, got).(*proto.BrowserEvent)
	if ev.Kind != proto.EvStopped || ev.BrowserSessionID != "b1" || !strings.Contains(string(ev.Detail), "quota") {
		t.Fatalf("%+v", ev)
	}
	st := nextFrame(t, got).(*proto.BrowserStatus)
	if st.Users[0].State != proto.BrowserError || st.Users[0].Error != msgOverQuota || st.Users[0].BrowserSessionID != "" {
		t.Fatalf("%+v", st.Users[0])
	}
}

// Without the sandbox the status says so, where the settings page shows it.
func TestBrowserSandboxOffWarns(t *testing.T) {
	d, got, _ := runtimeManager(t)
	d.browser.cfg.Sandbox = "off"
	d.browserFrame(context.Background(), &proto.BrowserQuery{RequestID: "q", User: "alice", Kind: proto.QueryStatus})
	r := nextResult(t, got)
	var q queryStatus
	if err := json.Unmarshal(r.Data, &q); err != nil || q.Error != msgSandboxOff {
		t.Fatalf("%s %v", r.Data, err)
	}
}

func TestBrowserQuotaConfig(t *testing.T) {
	b := BrowserConfig{Enabled: true, Users: []string{"a"}}
	b.browserDefaults(t.TempDir())
	if b.ProfileMaxMB != 4096 || b.DownloadsTotalMB != 500 || b.validate() != nil {
		t.Fatalf("%+v", b)
	}
	if rc := b.RuntimeConfig(); rc.ProfileMaxMB != 4096 || rc.DownloadsMaxMB != 500 {
		t.Fatalf("%+v", rc)
	}
	b.DownloadsTotalMB = 10 // under download_max_mb
	if b.validate() == nil {
		t.Fatal("downloads_total_mb under download_max_mb accepted")
	}
}
