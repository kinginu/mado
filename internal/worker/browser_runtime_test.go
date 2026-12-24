package worker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser"
	"github.com/kinginu/mado/internal/browser/browsertest"
	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/egress"
	"github.com/kinginu/mado/internal/proto"
)

func nextFrame(t *testing.T, ch chan proto.Frame) proto.Frame {
	t.Helper()
	select {
	case f := <-ch:
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
	return nil
}

func runtimeManager(t *testing.T) (*Daemon, chan proto.Frame, *browsertest.Runtime) {
	d, got := browserDaemon(t)
	d.cfg = &Config{HubURL: "wss://hub.tail1234.ts.net/ws/worker"}
	rt := browsertest.NewRuntime()
	rt.Endpoint = browser.Endpoint{Dial: browsertest.NoDial, WSPath: "/devtools/browser/x"}
	cfg := BrowserConfig{Enabled: true, Users: []string{"alice", "bob"}}
	cfg.browserDefaults(t.TempDir())
	cfg.Proxy.DenyHosts = []string{"vault.example.net"}
	d.browser = newBrowserManager(d, cfg, rt, d.log)
	d.browser.dial = fakeDial
	return d, got, rt
}

// fakeDial attaches an instance of the fake runtime over the fake CDP.
func fakeDial(context.Context, browser.Endpoint) (cdp.Conn, error) { return browsertest.NewCDP(), nil }

func TestBrowserRuntimeStartStopQuery(t *testing.T) {
	d, got, rt := runtimeManager(t)
	ctx := context.Background()
	alice := UserKeyOf("alice")
	d.browserFrame(ctx, &proto.BrowserStart{RequestID: "r1", User: "alice", BrowserSessionID: "b1", SessionID: "s1",
		Control: proto.ControlAgent, Policy: proto.BrowserPolicy{Allow: []string{"example.com"}, SessionAllow: []string{"www.example.com"},
			HubHosts: []string{"mado.example.org", "hub.tail1234.ts.net"}}})
	if r := nextResult(t, got); !r.OK {
		t.Fatal(r)
	}
	st := nextFrame(t, got).(*proto.BrowserStatus)
	if st.Users[0].State != proto.BrowserRunning || st.Users[0].BrowserSessionID != "b1" || st.Users[1].State != proto.BrowserStopped {
		t.Fatalf("%+v", st.Users)
	}
	rules := rt.Rules[alice]
	if !slices.Equal(rules.HubHosts, []string{"hub.tail1234.ts.net", "mado.example.org"}) || rules.Allow[0] != "example.com" || rules.SessionAllow[0] != "www.example.com" ||
		rules.Config.DenyHosts[0] != "vault.example.net" || len(rules.Config.Ports) != 2 || rules.Config.IdleTimeout != time.Minute {
		t.Fatalf("rules %+v", rules)
	}
	// another chat takes the browser over: the old session is told it stopped
	d.browserFrame(ctx, &proto.BrowserStart{RequestID: "r2", User: "alice", BrowserSessionID: "b2", SessionID: "s2"})
	ev := nextFrame(t, got).(*proto.BrowserEvent)
	if ev.BrowserSessionID != "b1" || ev.Kind != proto.EvStopped {
		t.Fatalf("%+v", ev)
	}
	if r := nextResult(t, got); !r.OK {
		t.Fatal(r)
	}
	nextFrame(t, got) // status
	// a late stop for b1 does not stop b2
	d.browserFrame(ctx, &proto.BrowserStop{RequestID: "r3", User: "alice", BrowserSessionID: "b1"})
	if r := nextResult(t, got); !r.OK || rt.Stops != 0 {
		t.Fatalf("%+v stops %d", r, rt.Stops)
	}
	nextFrame(t, got)
	// destinations and status
	rt.Dests = []egress.LogEntry{{Host: "example.com", Port: 443, Outcome: "ok"}, {Host: "10.0.0.1", Port: 80, Outcome: "private_address"}}
	d.browserFrame(ctx, &proto.BrowserQuery{RequestID: "r4", User: "alice", Kind: proto.QueryDestinations, Args: json.RawMessage(`{"n":5}`)})
	r := nextResult(t, got)
	if !r.OK || !strings.Contains(string(r.Data), `"private_address"`) {
		t.Fatalf("%+v %s", r, r.Data)
	}
	d.browserFrame(ctx, &proto.BrowserQuery{RequestID: "r5", User: "alice", Kind: proto.QueryStatus})
	r = nextResult(t, got)
	var qs queryStatus
	if json.Unmarshal(r.Data, &qs); qs.State != proto.BrowserRunning || qs.Attached != "b2" || qs.Image != "mado-browser:1" {
		t.Fatalf("%s", r.Data)
	}
	d.browserFrame(ctx, &proto.BrowserQuery{RequestID: "r6", User: "alice", Kind: proto.QueryDestinations, Args: json.RawMessage(`[1]`)})
	if r := nextResult(t, got); r.Code != proto.BrowserBadRequest {
		t.Fatal(r)
	}
	// stop with clear_profile
	d.browserFrame(ctx, &proto.BrowserStop{RequestID: "r7", User: "alice", ClearProfile: true})
	ev = nextFrame(t, got).(*proto.BrowserEvent)
	if ev.BrowserSessionID != "b2" || ev.Kind != proto.EvStopped {
		t.Fatalf("%+v", ev)
	}
	if r := nextResult(t, got); !r.OK || len(rt.Cleared) != 1 || rt.Cleared[0] != alice {
		t.Fatalf("%+v cleared %v", r, rt.Cleared)
	}
	st = nextFrame(t, got).(*proto.BrowserStatus)
	if st.Users[0].State != proto.BrowserStopped || st.Users[0].BrowserSessionID != "" {
		t.Fatalf("%+v", st.Users)
	}
}

func TestBrowserRuntimeStartFailure(t *testing.T) {
	d, got, rt := runtimeManager(t)
	rt.StartErr = context.DeadlineExceeded
	d.browserFrame(context.Background(), &proto.BrowserStart{RequestID: "r1", User: "bob", BrowserSessionID: "b1"})
	r := nextResult(t, got)
	if r.OK || r.Code != proto.BrowserInternal || r.Message != msgStartFailed || strings.Contains(r.Message, "deadline") {
		t.Fatalf("%+v", r)
	}
	st := nextFrame(t, got).(*proto.BrowserStatus)
	if st.Users[1].State != proto.BrowserError || st.Users[1].Error != msgStartFailed || st.Users[1].BrowserSessionID != "" {
		t.Fatalf("%+v", st.Users)
	}
}

func TestBrowserRuntimeEvents(t *testing.T) {
	d, got, _ := runtimeManager(t)
	m := d.browser
	alice := UserKeyOf("alice")
	d.browserFrame(context.Background(), &proto.BrowserStart{RequestID: "r1", User: "alice", BrowserSessionID: "b1"})
	nextResult(t, got)
	nextFrame(t, got)
	m.onRuntimeEvent(browser.RuntimeEvent{User: alice, Kind: browser.RtBlocked, Blocked: &egress.LogEntry{Host: "10.0.0.1", Outcome: "private_address"}})
	ev := nextFrame(t, got).(*proto.BrowserEvent)
	if ev.Kind != proto.EvBlocked || ev.Host != "10.0.0.1" || !strings.Contains(string(ev.Detail), "private_address") {
		t.Fatalf("%+v", ev)
	}
	m.onRuntimeEvent(browser.RuntimeEvent{User: alice, Kind: browser.RtCrashed})
	if ev := nextFrame(t, got).(*proto.BrowserEvent); ev.Kind != proto.EvCrashed || ev.BrowserSessionID != "b1" {
		t.Fatalf("%+v", ev)
	}
	if st := nextFrame(t, got).(*proto.BrowserStatus); st.Users[0].State != proto.BrowserStarting {
		t.Fatalf("%+v", st)
	}
	m.onRuntimeEvent(browser.RuntimeEvent{User: alice, Kind: browser.RtRestarted, Endpoint: browser.Endpoint{WSPath: "/devtools/browser/y"}})
	if st := nextFrame(t, got).(*proto.BrowserStatus); st.Users[0].State != proto.BrowserRunning || st.Users[0].BrowserSessionID != "b1" {
		t.Fatalf("%+v", st)
	}
	m.onRuntimeEvent(browser.RuntimeEvent{User: alice, Kind: browser.RtIdleStop})
	if ev := nextFrame(t, got).(*proto.BrowserEvent); ev.Kind != proto.EvStopped || !strings.Contains(string(ev.Detail), "idle") {
		t.Fatalf("%+v", ev)
	}
	if st := nextFrame(t, got).(*proto.BrowserStatus); st.Users[0].State != proto.BrowserStopped || st.Users[0].BrowserSessionID != "" {
		t.Fatalf("%+v", st)
	}
	// a blocked destination without an attached session sends nothing
	m.onRuntimeEvent(browser.RuntimeEvent{User: alice, Kind: browser.RtBlocked, Blocked: &egress.LogEntry{Host: "x"}})
	m.onRuntimeEvent(browser.RuntimeEvent{User: "ffffffffffffffff", Kind: browser.RtIdleStop})
	select {
	case f := <-got:
		t.Fatalf("unexpected %T", f)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestBrowserConfigValidate(t *testing.T) {
	ok := func() BrowserConfig {
		b := BrowserConfig{Enabled: true, Users: []string{"alice@example.org"}}
		b.browserDefaults("/tmp/x")
		return b
	}
	b := ok()
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	rc := b.RuntimeConfig()
	if rc.Memory != "2g" || rc.CPUs != "2" || rc.ShmSize != "1g" || rc.PidsLimit != 4096 || rc.TmpSize != "512m" || rc.Sandbox != "userns" ||
		rc.IdleTimeout != 15*time.Minute || rc.Proxy.MaxConns != 256 || rc.Proxy.IdleTimeout != time.Minute || rc.StateDir != "/tmp/x/browser" {
		t.Fatalf("%+v", rc)
	}
	for name, mod := range map[string]func(*BrowserConfig){
		"memory":                             func(b *BrowserConfig) { b.Memory = "lots" },
		"cpus":                               func(b *BrowserConfig) { b.CPUs = "two" },
		"pids":                               func(b *BrowserConfig) { b.PidsLimit = 10 },
		"sandbox":                            func(b *BrowserConfig) { b.Sandbox = "maybe" },
		"sandbox off without the second key": func(b *BrowserConfig) { b.Sandbox = "off" },
		"idle":                               func(b *BrowserConfig) { b.IdleTimeout = "10s" },
		"proxy idle":                         func(b *BrowserConfig) { b.Proxy.IdleTimeout = "x" },
		"ports":                              func(b *BrowserConfig) { b.Proxy.Ports = []int{0} },
		"test_allow":                         func(b *BrowserConfig) { b.Proxy.TestAllow = []string{"localhost:8781"} },
		"deny_hosts":                         func(b *BrowserConfig) { b.Proxy.DenyHosts = []string{"a b"} },
		"conns":                              func(b *BrowserConfig) { b.Proxy.ConnsPerHost = 1000 },
		"users":                              func(b *BrowserConfig) { b.Users = nil },
		"prefix":                             func(b *BrowserConfig) { b.ContainerPrefix = "-bad/name" },
	} {
		b := ok()
		mod(&b)
		if err := b.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	b = ok()
	b.Proxy.TestAllow = []string{"127.0.0.1:8781"}
	b.Sandbox, b.SandboxOffRiskAccepted, b.Memory, b.CPUs = "off", true, "3G", "1.5"
	b.ContainerPrefix = "mado-test-"
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	if rc := b.RuntimeConfig(); rc.ContainerPrefix != "mado-test-" {
		t.Fatalf("prefix %q", rc.ContainerPrefix)
	}
}

func TestBrowserReadyWithoutDocker(t *testing.T) {
	b := BrowserConfig{Enabled: true, Users: []string{"a"}, Docker: "/nonexistent/docker"}
	b.browserDefaults(t.TempDir())
	if err := browserReady(&b); err == nil || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("%v", err)
	}
}
