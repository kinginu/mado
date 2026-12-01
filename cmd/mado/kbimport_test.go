package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/hub"
)

func TestHubKBImportVault(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "hub.toml")
	conf := "base_url = \"https://mado.example.org\"\ndb_path = \"" + filepath.Join(dir, "hub.db") + "\"\n[chat]\ndata_dir = \"" +
		filepath.Join(dir, "files") + "\"\n"
	if err := os.WriteFile(cfg, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	vault := filepath.Join("..", "..", "internal", "kbimport", "testdata", "vault")
	mapping := filepath.Join("..", "..", "internal", "kbimport", "testdata", "mapping.toml")
	report := filepath.Join(dir, "report.json")
	ctx := context.Background()
	var out strings.Builder
	if err := runHubKBImport(ctx, []string{"vault", vault, "--config", cfg, "--user", "u1", "--mapping", mapping, "--dry-run"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "dry run") || !strings.Contains(out.String(), "planned 20") {
		t.Errorf("dry run output:\n%s", out.String())
	}
	out.Reset()
	// flags may come before or after the directory
	if err := runHubKBImport(ctx, []string{"vault", "--config", cfg, "--user", "u1", "--prefix", "メモ", vault, "--mapping", mapping,
		"--report", report}, &out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	var rep struct{ Counts map[string]int }
	if err := json.Unmarshal(data, &rep); err != nil || rep.Counts["created"] != 20 {
		t.Fatalf("report %s %v", data, err)
	}
	st, err := hub.OpenStore(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if p, err := st.KBStore().Page(ctx, "u1", "deltafs"); err != nil || p.Path != "メモ/Projects/DeltaFS 移植計画" {
		t.Errorf("page %+v %v", p, err)
	}
	if as, _ := st.KBStore().Attachments(ctx, "u1", "deltafs"); len(as) != 1 {
		t.Errorf("attachments %+v", as)
	}
	if err := runHubKBImport(ctx, []string{"vault"}, &out); err == nil {
		t.Error("missing arguments accepted")
	}
}
