package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kinginu/mado/internal/vault/vaulttest"
)

func TestMain(m *testing.M) {
	vaulttest.MaybeMain()
	os.Exit(m.Run())
}

func TestVaultCheckCommand(t *testing.T) {
	dir := t.TempDir()
	coll := "33333333-3333-4333-8333-333333333333"
	fx := &vaulttest.Fixture{Email: "agent@example.org", ClientID: "user.agent", ClientSecret: "cs-Secret-1", Password: "mp-Secret-2",
		Items: []map[string]any{vaulttest.LoginItem("aaaaaaaa-0000-4000-8000-000000000001", "Example", coll, "agent-user", "pw-Secret-3", "",
			vaulttest.URI("https://example.com", nil))}}
	bin := vaulttest.InstallScript(t, dir, fx)
	vf := filepath.Join(dir, "vault.toml")
	os.WriteFile(vf, []byte(`[[account]]
name = "agent"
user = "me@example.org"
client_id = "user.agent"
client_secret = "cs-Secret-1"
master_password = "mp-Secret-2"
collection_id = "`+coll+`"
`), 0o600)
	wt := filepath.Join(dir, "worker.toml")
	os.WriteFile(wt, []byte(`hub_url = "wss://hub.example/ws/worker"
machine_name = "vm"
project_roots = ["`+dir+`"]
vault_file = "`+vf+`"
bw_bin = "`+bin+`"
vault_dir = "`+filepath.Join(dir, "vault")+`"
`), 0o600)
	var out bytes.Buffer
	if err := runVault(context.Background(), []string{"check", "--config", wt}, &out); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	for _, want := range []string{"account agent (mado user me@example.org)", "login and unlock: ok", "visible logins: 1 (0 with TOTP)", "locked and logged out again"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	for _, s := range []string{"cs-Secret-1", "mp-Secret-2", "pw-Secret-3", "agent-user"} {
		if strings.Contains(out.String(), s) {
			t.Errorf("check printed %q", s)
		}
	}
	out.Reset()
	if err := runVault(context.Background(), []string{"log", "--config", wt}, &out); err != nil || out.Len() != 0 {
		t.Fatalf("log: %v %q", err, out.String())
	}
	if err := runVault(context.Background(), []string{"check", "--config", wt, "--account", "nobody"}, &out); err == nil {
		t.Fatal("unknown account passed")
	}
	os.Chmod(filepath.Join(dir, "vault.toml"), 0o640)
	if err := runVault(context.Background(), []string{"check", "--config", wt}, &out); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("a 0640 vault file: %v", err)
	}
}
