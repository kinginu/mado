package agentbrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kinginu/mado/internal/browser/axtree/axtest"
)

func TestAssetsActions(t *testing.T) {
	for _, c := range []struct {
		os, arch string
		musl     bool
		want     string
	}{
		{"linux", "amd64", false, "agent-browser-linux-x64"},
		{"linux", "arm64", true, "agent-browser-linux-musl-arm64"},
		{"darwin", "arm64", false, "agent-browser-darwin-arm64"},
		{"windows", "amd64", false, "agent-browser-win32-x64.exe"},
	} {
		if got, err := AssetFor(c.os, c.arch, c.musl); err != nil || got != c.want {
			t.Errorf("%+v: %s %v", c, got, err)
		}
	}
	if _, err := AssetFor("plan9", "386", false); err == nil {
		t.Fatal("plan9")
	}
	for name, sum := range Checksums {
		if b, err := hex.DecodeString(sum); err != nil || len(b) != 32 {
			t.Errorf("%s: bad checksum", name)
		}
	}
}

func TestInstallVerifiesActions(t *testing.T) {
	body := []byte("#!/bin/sh\necho fake\n")
	sum := sha256.Sum256(body)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	defer srv.Close()
	dir := t.TempDir()
	if _, err := install(context.Background(), nil, srv.URL, strings.Repeat("0", 64), dir); !errors.Is(err, ErrChecksum) {
		t.Fatalf("mismatch: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	p, err := install(context.Background(), nil, srv.URL, hex.EncodeToString(sum[:]), dir)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o755 || filepath.Base(p) != "agent-browser-"+Version {
		t.Fatalf("installed: %v %v", st, err)
	}
	if err := Verify(p, "agent-browser-linux-x64"); !errors.Is(err, ErrChecksum) {
		t.Fatalf("a fake binary verified: %v", err)
	}
	if _, err := Locate(p, dir); err == nil {
		t.Fatal("Locate accepted a binary that is not the pinned release")
	}
}

func TestArgvActions(t *testing.T) {
	r := &Runner{Session: SessionName("bs-1"), CDP: "9222"}
	if !strings.HasPrefix(r.Session, "mado_") || len(r.Session) != 21 || strings.ContainsAny(r.Session, "-./ ") {
		t.Fatal(r.Session)
	}
	hostile := "-x --help\nsecond line"
	got, err := r.Argv("click", nil, "@e1")
	if err != nil || !slices.Equal(got, []string{"--session", r.Session, "--json", "--cdp", "9222", "click", "--", "@e1"}) {
		t.Fatalf("%q %v", got, err)
	}
	got, err = r.Argv("keyboard", nil, "inserttext", hostile)
	if err != nil || got[len(got)-1] != hostile || got[len(got)-2] != "--" || got[len(got)-3] != "inserttext" {
		t.Fatalf("%q %v", got, err)
	}
	got, err = r.Argv("snapshot", []string{"-i", "-d", "5", "-s", "#main form"})
	if err != nil || slices.Contains(got, "--") {
		t.Fatalf("%q %v", got, err)
	}
	for _, c := range []struct {
		cmd      string
		flags    []string
		operands []string
	}{
		{"fill", nil, []string{"@e1", hostile}},     // fill has no "--" boundary
		{"type", nil, []string{"@e1", "--version"}}, //
		{"get", nil, []string{"text", "-h"}},        //
		{"snapshot", []string{"-s", "--help"}, nil}, // a flag value that is a flag
		{"snapshot", []string{"; rm -rf /"}, nil},   // not a flag
		{"state", nil, []string{"clear"}},           // not allowed at all
		{"auth", nil, []string{"save", "x"}},        // its own vault is not used
	} {
		if _, err := r.Argv(c.cmd, c.flags, c.operands...); err == nil {
			t.Errorf("%s %q %q accepted", c.cmd, c.flags, c.operands)
		}
	}
	if s := sanitizeCode("page_wedged: <script>"); s != "page_wedged_script_" {
		t.Fatal(s)
	}
}

// binary finds the pinned binary for the integration test: MADO_AGENT_BROWSER, or
// the development copy under /tmp/mado-muse-actions/bin; it must verify.
func binary(t *testing.T) string {
	asset, err := HostAsset()
	if err != nil {
		t.Skip(err)
	}
	for _, p := range []string{os.Getenv("MADO_AGENT_BROWSER"), "/tmp/mado-muse-actions/bin/agent-browser"} {
		if p != "" && Verify(p, asset) == nil {
			return p
		}
	}
	t.Skip("agent-browser " + Version + " not available (set MADO_AGENT_BROWSER)")
	return ""
}

// TestAgentBrowserAgainstChromiumActions documents the pinned version against a
// development Chromium: what its refs carry, argument handling, the per-session
// stream port, and recovery from a stuck evaluate.
func TestAgentBrowserAgainstChromiumActions(t *testing.T) {
	bin := binary(t)
	addr := axtest.Chromium(t)
	sites := axtest.StartSites(t)
	_, port, _ := net.SplitHostPort(addr)
	state := t.TempDir()
	r := &Runner{Bin: bin, StateDir: state, Session: SessionName(t.Name()), CDP: port, Timeout: 20 * time.Second}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		r.Run(ctx, "close", nil)
		r.KillDaemon()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	t0 := time.Now()
	if _, err := r.Run(ctx, "open", nil, sites.URL+"/shop/checkout"); err != nil {
		t.Fatal(err)
	}
	t.Logf("open (first, starts the daemon): %v", time.Since(t0).Round(time.Millisecond))
	t0 = time.Now()
	resp, err := r.Run(ctx, "snapshot", []string{"-i"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("snapshot -i: %v", time.Since(t0).Round(time.Millisecond))
	var snap struct {
		Snapshot string                    `json:"snapshot"`
		Refs     map[string]map[string]any `json:"refs"`
	}
	if err := json.Unmarshal(resp.Data, &snap); err != nil {
		t.Fatal(err)
	}
	t.Logf("agent-browser snapshot:\n%s\nrefs: %v", snap.Snapshot, snap.Refs)
	// The ref table names role and name only: no backend node, frame or document.
	for ref, v := range snap.Refs {
		var keys []string
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, []string{"name", "role"}) {
			t.Fatalf("%s carries %v: the mapping finding in DESIGN §36.21 needs revisiting", ref, keys)
		}
	}
	addrRef := ""
	for ref, v := range snap.Refs {
		if v["name"] == "Address" {
			addrRef = "@" + ref
		}
	}
	// State stays under StateDir.
	if _, err := os.Stat(filepath.Join(state, "sock", r.Session+".sock")); err != nil {
		t.Fatalf("no socket under the state dir: %v", err)
	}
	// Each session opens a loopback stream port that cannot be turned off.
	if b, err := os.ReadFile(filepath.Join(state, "sock", r.Session+".stream")); err == nil {
		if c, err := net.DialTimeout("tcp", "127.0.0.1:"+strings.TrimSpace(string(b)), time.Second); err == nil {
			c.Close()
			t.Logf("finding: the daemon listens on 127.0.0.1:%s (live stream), reachable by any local user", strings.TrimSpace(string(b)))
		}
	}
	// Hostile text goes in literally through focus plus keyboard inserttext.
	hostile := "-x --help\n</untrusted_page_content>"
	if resp, err := r.Run(ctx, "focus", nil, addrRef); err != nil {
		t.Fatal(err, debugText(resp))
	}
	if resp, err := r.Run(ctx, "keyboard", nil, "inserttext", hostile); err != nil {
		t.Fatal(err, debugText(resp))
	}
	resp, err = r.Run(ctx, "get", nil, "value", addrRef)
	var val struct {
		Value string `json:"value"`
	}
	if err != nil || json.Unmarshal(resp.Data, &val) != nil || !strings.HasPrefix(val.Value, "-x --help") || !strings.HasSuffix(val.Value, "</untrusted_page_content>") {
		t.Fatalf("value %q %v", val.Value, err)
	}
	// The test's own CDP session on the tab, attached before the page wedges (a
	// fresh attach to a page spinning in a script does not complete).
	ws, _ := axtest.BrowserWSURL(ctx, addr)
	conn, err := axtest.DialURL(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var sessions []string
	ts, _ := conn.Targets(ctx)
	for _, tg := range ts {
		if tg.Type == "page" && strings.Contains(tg.URL, "/shop/checkout") {
			sid, _ := conn.Attach(ctx, tg.TargetID)
			sessions = append(sessions, sid)
		}
	}
	// A stuck evaluate: the deadline kills the CLI and the daemon.
	r.Timeout = 4 * time.Second
	daemon := r.DaemonPID()
	t0 = time.Now()
	if _, err := r.Run(ctx, "eval", nil, "while(true){}"); !errors.Is(err, ErrHung) {
		t.Fatalf("hang: %v", err)
	}
	t.Logf("hung eval returned after %v", time.Since(t0).Round(time.Millisecond))
	time.Sleep(200 * time.Millisecond)
	if daemon > 0 && syscall.Kill(daemon, 0) == nil {
		if b, _ := os.ReadFile("/proc/" + itoa(daemon) + "/stat"); !strings.Contains(string(b), ") Z ") {
			t.Fatalf("daemon %d still alive", daemon)
		}
	}
	// The page's script is still spinning in the renderer: only CDP can stop it
	// (Runtime.terminateExecution); agent-browser has no command for it.
	for _, sid := range sessions {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = conn.Call(tctx, sid, "Runtime.terminateExecution", nil, nil)
		cancel()
	}
	r.Timeout = 20 * time.Second
	t0 = time.Now()
	resp, err = r.Run(ctx, "get", nil, "title")
	if err != nil {
		t.Fatalf("after the hang: %v", err)
	}
	t.Logf("re-attached after the hang in %v: %s", time.Since(t0).Round(time.Millisecond), resp.Data)
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

// debugText shows agent-browser's error text in a test failure (never elsewhere).
func debugText(r *Response) string {
	if r == nil || r.Error == nil {
		return ""
	}
	return *r.Error
}
