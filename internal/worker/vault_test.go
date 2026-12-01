package worker

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

type nopFiller struct{}

func (nopFiller) TopURL(context.Context) (string, error)        { return "https://example.com/", nil }
func (nopFiller) Fill(context.Context, *vault.Credential) error { return nil }

// fakeHub accepts one worker and hands its frames to the test.
func fakeHub(t *testing.T) (url string, conns chan *websocket.Conn) {
	conns = make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conns <- c
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http"), conns
}

func readFrame(t *testing.T, c *websocket.Conn, want string) proto.Frame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %s: %v", want, err)
		}
		f, err := proto.Decode(b)
		if err == nil && proto.HeaderOf(f).T == want {
			return f
		}
	}
}

func vaultDaemon(t *testing.T, mode os.FileMode) (*Daemon, *websocket.Conn) {
	t.Helper()
	dir := t.TempDir()
	fx := &vaulttest.Fixture{ClientID: "i", ClientSecret: "s", Password: "p"}
	bin, _ := vaulttest.Install(t, dir, fx)
	file := filepath.Join(dir, "vault.toml")
	os.WriteFile(file, []byte(`[[account]]
name = "a"
user = "alice"
client_id = "i"
client_secret = "s"
master_password = "p"
collection_id = "33333333-3333-4333-8333-333333333333"
`), mode)
	os.Chmod(file, mode)
	url, conns := fakeHub(t)
	tok := filepath.Join(dir, "token")
	os.WriteFile(tok, []byte("t"), 0o600)
	cfg := &Config{HubURL: url, MachineName: "vm", TokenFile: tok, ProjectRoots: []string{dir}, RuntimeDir: filepath.Join(dir, "run"),
		SpoolDir: filepath.Join(dir, "spool"), TmuxBin: "/nonexistent/tmux", ClaudeBin: "/bin/true", ShimBin: "/bin/true",
		VaultFile: file, BWBin: bin, VaultDir: filepath.Join(dir, "vault")}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &Daemon{cfg: cfg, log: log, token: "t", tmux: Tmux{Bin: cfg.TmuxBin}, sessions: map[string]*session{}, starting: map[string]bool{}}
	d.fillers = &vault.Registry{}
	d.vault = newVault(cfg, d.fillers, log)
	d.fillers.OnChange(d.sendVaultStatus)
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

func TestWorkerVaultCapabilityAndFrames(t *testing.T) {
	d, c := vaultDaemon(t, 0o600)
	hello := readFrame(t, c, proto.THello).(*proto.Hello)
	if !slices.Contains(hello.Capabilities, proto.CapVault) {
		t.Fatalf("no vault capability: %v", hello.Capabilities)
	}
	st := readFrame(t, c, proto.TVaultStatus).(*proto.VaultStatus)
	if len(st.Users) != 1 || st.Users[0].User != "alice" || st.Users[0].Filler {
		t.Fatalf("status %+v", st)
	}
	write := func(f proto.Frame) {
		b, _ := proto.Encode(f)
		c.Write(context.Background(), websocket.MessageText, b)
	}
	write(&proto.VaultList{RequestID: "r1", User: "alice"})
	if r := readFrame(t, c, proto.TVaultResult).(*proto.VaultResult); r.RequestID != "r1" || r.Code != proto.VaultNoListing {
		t.Fatalf("list %+v", r)
	}
	write(&proto.VaultFill{RequestID: proto.NewID(), User: "alice", Ref: "aaaaaaaa-0000-4000-8000-000000000001", Origin: "https://example.com"})
	if r := readFrame(t, c, proto.TVaultResult).(*proto.VaultResult); r.Code != proto.VaultNoBrowser {
		t.Fatalf("fill without a browser %+v", r)
	}
	d.Fillers().Set("alice", nopFiller{})
	st = readFrame(t, c, proto.TVaultStatus).(*proto.VaultStatus)
	if !st.Users[0].Filler {
		t.Fatalf("status after attach %+v", st)
	}
}

func TestWorkerVaultOffOnAWideMode(t *testing.T) {
	d, c := vaultDaemon(t, 0o644)
	if d.vault != nil {
		t.Fatal("broker started with a 0644 vault file")
	}
	hello := readFrame(t, c, proto.THello).(*proto.Hello)
	if slices.Contains(hello.Capabilities, proto.CapVault) {
		t.Fatalf("vault capability with a 0644 file: %v", hello.Capabilities)
	}
	b, _ := proto.Encode(&proto.VaultFill{RequestID: "r2", User: "alice"})
	c.Write(context.Background(), websocket.MessageText, b)
	if r := readFrame(t, c, proto.TVaultResult).(*proto.VaultResult); r.RequestID != "r2" || r.Code != proto.VaultNotConfigured {
		t.Fatalf("%+v", r)
	}
}
