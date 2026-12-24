package worker

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kinginu/mado/internal/proto"
)

func roleDaemon(t *testing.T, allow bool) (*Daemon, *websocket.Conn) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "proj", "a"), 0o700)
	url, conns := fakeHub(t)
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("t"), 0o600)
	cfg := &Config{HubURL: url, MachineName: "vm", TokenFile: tok, ProjectRoots: []string{filepath.Join(dir, "proj")},
		RuntimeDir: filepath.Join(dir, "run"), SpoolDir: filepath.Join(dir, "spool"), TmuxBin: "/nonexistent/tmux",
		ClaudeBin: "/bin/true", ShimBin: "/bin/true"}
	cfg.Browser = BrowserConfig{Enabled: true, Users: []string{"alice"}, AllowCodingSessions: allow}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	d := &Daemon{cfg: cfg, log: slog.New(slog.NewTextHandler(io.Discard, nil)), token: "t", tmux: Tmux{Bin: cfg.TmuxBin},
		sessions: map[string]*session{}, starting: map[string]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { d.connectOnce(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case c := <-conns:
		return d, c
	case <-time.After(5 * time.Second):
		t.Fatal("the worker did not connect")
	}
	return nil, nil
}

// fsCaps are the hello capabilities of the fs frames.
var fsCaps = []string{proto.CapFS, proto.CapFSRead, proto.CapFSList, proto.CapFSWrite, proto.CapFSRange}

// With [browser] on, the machine offers no projects and no fs capabilities, refuses
// coding sessions and file requests with a clear text, and still runs chats.
func TestBrowserDedicatedRole(t *testing.T) {
	d, c := roleDaemon(t, false)
	hello := readFrame(t, c, proto.THello).(*proto.Hello)
	if len(hello.Projects) != 0 || len(hello.Roots) != 0 || !slices.Contains(hello.Capabilities, proto.CapBrowserOnly) {
		t.Fatalf("hello %+v", hello)
	}
	for _, capa := range fsCaps {
		if slices.Contains(hello.Capabilities, capa) {
			t.Errorf("hello offers %s: %v", capa, hello.Capabilities)
		}
	}
	err := d.startSession(context.Background(), &proto.StartSession{SessionID: proto.NewID(), CWD: d.cfg.ProjectRoots[0]})
	if err == nil || !strings.Contains(err.Error(), "serves browsers") {
		t.Fatalf("coding session: %v", err)
	}
	// A chat is not refused by the role (it fails later here: no chat dir).
	err = d.startSession(context.Background(), &proto.StartSession{SessionID: proto.NewID(), Chat: &proto.ChatSpec{UserKey: "k"}})
	if err != nil && strings.Contains(err.Error(), "serves browsers") {
		t.Fatalf("chat refused by the role: %v", err)
	}
	home, _ := os.UserHomeDir()
	frames := map[string]proto.Frame{
		"read":     &proto.FSRead{RequestID: "read", Path: "/etc/hostname"},
		"download": &proto.FSRead{RequestID: "download", Path: "/etc/hostname", Download: true},
		"range":    &proto.FSRead{RequestID: "range", Path: "/etc/hostname", Download: true, Offset: 1, Chunk: 4},
		"list":     &proto.FSList{RequestID: "list", Path: home},
		"write": &proto.FSWrite{RequestID: "write", Upload: "u1", Dir: d.cfg.ProjectRoots[0], Name: "x.txt",
			Data: []byte("x"), Last: true},
		"inspect": &proto.FSInspect{RequestID: "inspect", Kind: proto.InspectListProjects},
		"prepare": &proto.FSPrepare{RequestID: "prepare"},
	}
	for name, f := range frames {
		b, _ := proto.Encode(f)
		c.Write(context.Background(), websocket.MessageText, b)
		r := readFrame(t, c, proto.TFSResult).(*proto.FSResult)
		if r.OK || r.RequestID != name || len(r.Data) != 0 || !strings.Contains(r.Error, "serves browsers") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if _, err := os.Stat(filepath.Join(d.cfg.ProjectRoots[0], "x.txt")); err == nil {
		t.Error("fs_write wrote a file")
	}
}

func TestBrowserRoleAllowsCodingWhenAsked(t *testing.T) {
	_, c := roleDaemon(t, true)
	hello := readFrame(t, c, proto.THello).(*proto.Hello)
	if len(hello.Roots) != 1 || slices.Contains(hello.Capabilities, proto.CapBrowserOnly) {
		t.Fatalf("hello %+v", hello)
	}
	for _, capa := range fsCaps {
		if !slices.Contains(hello.Capabilities, capa) {
			t.Errorf("hello lacks %s: %v", capa, hello.Capabilities)
		}
	}
}
