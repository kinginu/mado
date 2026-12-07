package worker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIngestConfigDefaults(t *testing.T) {
	home := shortHome(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	p := filepath.Join(home, "worker.toml")
	base := "hub_url = \"ws://h/ws/worker\"\nmachine_name = \"m\"\nproject_roots = [\"/tmp\"]\nclaude_bin = \"/usr/bin/true\"\n"
	os.WriteFile(p, []byte(base), 0o600)
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Ingest.On() || c.Ingest.PollEvery().String() != "10s" || c.Ingest.BatchKB != 1024 || c.Ingest.MaxKBPerSec != 0 || c.Ingest.Pace != "auto" ||
		c.Ingest.StateFile != filepath.Join(home, ".local/state/mado/ingest.json") || c.Ingest.BackfillDays != 0 {
		t.Fatalf("defaults %+v", c.Ingest)
	}
	os.MkdirAll(filepath.Join(home, ".mado", "claude-glm"), 0o700)
	os.WriteFile(p, []byte(base+"[ingest]\nconfig_dirs = [\"~/.claude-chat\"]\nexclude = [\"~/secret\"]\n"), 0o600)
	if c, err = LoadConfig(p); err != nil {
		t.Fatal(err)
	}
	dirs := ingestDirs(c)
	if len(dirs) != 3 || !dirs[0].Default || dirs[1].Path != filepath.Join(home, ".claude-chat") || dirs[2].Path != filepath.Join(home, ".mado", "claude-glm") {
		t.Fatalf("dirs %+v", dirs)
	}
	// Claude Code chats keep their config dirs in chat_dir: never scanned.
	os.MkdirAll(filepath.Join(home, ".mado", "claude-chat", "config", "subscription"), 0o700)
	os.WriteFile(p, []byte(base+"chat_dir = \"~/.mado/claude-chat\"\n"), 0o600)
	if lc, err := LoadConfig(p); err != nil || len(ingestDirs(lc)) != 2 || ingestDirs(lc)[1].Path != filepath.Join(home, ".mado", "claude-glm") {
		t.Fatalf("chat_dir under claude_config_base: %v %+v", err, ingestDirs(lc))
	}
	os.WriteFile(p, []byte(base+"chat_dir = \"~/chat\"\n[ingest]\nconfig_dirs = [\"~/chat/config/subscription\"]\n"), 0o600)
	if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), "inside chat_dir") {
		t.Fatalf("config_dirs inside chat_dir: %v", err)
	}
	if c.Ingest.Exclude[0] != filepath.Join(home, "secret") {
		t.Fatalf("exclude %v", c.Ingest.Exclude)
	}
	for _, bad := range []string{"poll = \"10ms\"", "batch_kb = 1", "pace = \"fast\"", "backfill_days = -1", "exclude = [\"rel/dir\"]", "config_dirs = [\"x\"]"} {
		os.WriteFile(p, []byte(base+"[ingest]\n"+bad+"\n"), 0o600)
		if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), "[ingest]") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	// `mado local` leaves it off unless the file says otherwise.
	lc, err := LocalConfig(filepath.Join(home, "none.toml"), "ws://127.0.0.1:9/ws/worker", "mac", filepath.Join(home, "tok"))
	if err != nil || lc.Ingest.On() {
		t.Fatalf("local: %v %+v", err, lc.Ingest)
	}
}

func TestIngestDeferLiveConversations(t *testing.T) {
	d := &Daemon{sessions: map[string]*session{}, starting: map[string]bool{}}
	if d.ingestDefer("c1", true) || d.ingestDefer("c1", false) {
		t.Fatal("deferred with no shims")
	}
	d.sessions["s1"] = &session{id: "s1", claudeSID: "c1"}
	if !d.ingestDefer("c1", false) || d.ingestDefer("c2", true) {
		t.Fatal("live conversation rule")
	}
	d.sessions["s2"] = &session{id: "s2"} // has not reported its conversation id yet
	if !d.ingestDefer("c2", true) || d.ingestDefer("c2", false) {
		t.Fatal("new files wait while a shim starts")
	}
}
