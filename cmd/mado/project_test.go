package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/hub"
	"github.com/kinginu/mado/internal/kb"
	"github.com/kinginu/mado/internal/proto"
)

func TestHubProjectCLI(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "hub.toml")
	db := filepath.Join(dir, "hub.db")
	os.WriteFile(cfg, []byte("base_url = \"https://mado.example.org\"\ndb_path = \""+db+"\"\n[archive]\ndir = \""+filepath.Join(dir, "cold")+"\"\n"), 0o600)
	st, err := hub.OpenStore(db)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	html := `<article data-type="project"><header><h1>Gamma</h1></header>
<section id="summary" data-role="summary"><h2>概要</h2><p>g．</p></section>
<section id="checkpoints" data-role="checkpoints"><h2>要点</h2><ul><li>一．</li><li>二．</li><li>三．</li></ul></section>
<section id="goal" data-role="goal"><h2>目的</h2><p>g．</p></section></article>`
	if _, err := st.KBStore().CreatePage(ctx, "u1", kb.NewPage{ID: "gamma", Path: "Projects/gamma/Gamma", HTML: html}, kb.Author{Kind: "person"}); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.NewArchiver(st, filepath.Join(dir, "files"), filepath.Join(dir, "cold")); err != nil { // the project columns
		t.Fatal(err)
	}
	sid := proto.NewID()
	if err := st.CreateSession(hub.Session{ID: sid, OwnerSub: "u1", Kind: hub.KindCode, State: proto.StateExited, Title: "g"}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		st.InsertEvent(sid, int64(i), []byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"`+strings.Repeat("words ", 200)+`"}]}}`))
	}
	st.SetSessionProject(sid, "gamma")
	st.Close()

	var out strings.Builder
	run := func(args ...string) string {
		t.Helper()
		out.Reset()
		if err := runHubProject(ctx, append(args, "--config", cfg, "--user", "u1"), &out); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	if p := run("plan", "gamma"); !strings.Contains(p, `"sessions"`) || !strings.Contains(p, sid) {
		t.Fatalf("plan %s", p)
	}
	var row hub.ArchiveRow
	json.Unmarshal([]byte(run("archive", "gamma")), &row)
	if row.State != "archived" || !row.BundleFound {
		t.Fatalf("archive %+v", row)
	}
	if l := run("list"); !strings.Contains(l, "Gamma") || !strings.Contains(l, row.Bundle) {
		t.Fatalf("list %s", l)
	}
	// The bundle moved to cold storage: the list says so; a restore by file works.
	moved := filepath.Join(dir, "moved"+filepath.Ext(row.Bundle))
	os.Rename(filepath.Join(dir, "cold", row.Bundle), moved)
	if l := run("list"); !strings.Contains(l, "bundle not found") {
		t.Fatalf("list %s", l)
	}
	json.Unmarshal([]byte(run("restore", "--file", moved)), &row)
	if row.State != "restored" {
		t.Fatalf("restore %+v", row)
	}
	if err := runHubProject(ctx, []string{"delete", "gamma", "--config", cfg, "--user", "u1", "--confirm", "nope"}, &out); err == nil {
		t.Fatal("delete without the title")
	}
	json.Unmarshal([]byte(run("delete", "gamma", "--confirm", "Gamma")), &row)
	if row.State != "deleted" {
		t.Fatalf("delete %+v", row)
	}
	out.Reset()
	if err := runHubCompact(ctx, []string{"--config", cfg}, &out); err != nil || !strings.Contains(out.String(), "database") {
		t.Fatalf("compact %v %s", err, out.String())
	}
}
