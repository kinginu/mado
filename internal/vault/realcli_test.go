package vault

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault/vaulttest"
)

// Cases found against a real bw and server (DESIGN §32.11), replayed on the fake.

const itemH = "aaaaaaaa-0000-4000-8000-000000000007" // "Can view, except passwords"

func addHidden(r *rig) {
	r.fx.Items = append(r.fx.Items, vaulttest.HidePasswords(vaulttest.LoginItem(itemH, "Hidden", collA, "h", "hidden-pw", "",
		vaulttest.URI("https://example.com", nil))))
	r.fx.Save(r.t)
}

func TestFillRealCLIBehaviour(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(r *rig)
		ref        string
	}{
		{name: "untrusted certificate", want: proto.VaultUnreachable,
			setup: func(r *rig) { r.fx.Fail = map[string]string{"login": "tls"}; r.fx.Save(r.t) }},
		{name: "unknown error text on get", want: proto.VaultInternal,
			setup: func(r *rig) { r.fx.Fail = map[string]string{"get": "error"}; r.fx.Save(r.t) }},
		{name: "unknown error text on unlock", want: proto.VaultLocked,
			setup: func(r *rig) { r.fx.Fail = map[string]string{"unlock": "error"}; r.fx.Save(r.t) }},
		{name: "unknown error text on sync", want: proto.VaultUnreachable,
			setup: func(r *rig) { r.fx.Fail = map[string]string{"sync": "error"}; r.fx.Save(r.t) }},
		{name: "can view except passwords", want: proto.VaultNotLogin, ref: itemH, setup: addHidden},
		{name: "a login without a seed has no TOTP", want: proto.VaultTOTPFailed,
			setup: func(r *rig) { r.fx.TOTP = nil; r.fx.Save(r.t) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, UsernameMasked)
			c.setup(r)
			ref := c.ref
			if ref == "" {
				ref = itemA
			}
			if res := r.fillRef(reqID, ref, "https://example.com"); res.OK || res.Code != c.want {
				t.Fatalf("got %+v, want %s", res, c.want)
			}
			if len(r.filler.got) != 0 {
				t.Errorf("filled anyway: %v", r.filler.got)
			}
			if !r.locked() {
				t.Error("the data dir stayed unlocked or logged in")
			}
		})
	}
}

// A data dir left logged in (an interrupted release) is logged out first.
func TestStaleLoginIsCleared(t *testing.T) {
	r := newRig(t, UsernameMasked)
	dir := r.appDir("alice")
	if err := os.WriteFile(filepath.Join(dir, "fake-state.json"), []byte(`{"logged_in":true,"key":"stale-session-key-0123456789"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if res := r.fill(reqID, "https://example.com"); !res.OK {
		t.Fatalf("fill: %+v", res)
	}
	calls := strings.Join(vaulttest.Calls(t, dir), "\n")
	if i, j := strings.Index(calls, "logout"), strings.Index(calls, "login --apikey"); i < 0 || j < i {
		t.Errorf("no logout before the login:\n%s", calls)
	}
	if !r.locked() {
		t.Error("left logged in")
	}
}

func TestPrepareRefusesHiddenPassword(t *testing.T) {
	r := newRig(t, UsernameMasked)
	addHidden(r)
	var out bytes.Buffer
	if err := r.b.Check(context.Background(), &out, "alice"); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"Can view, except passwords"`) {
		t.Errorf("check does not explain the hidden password:\n%s", out.String())
	}
	if pr := r.b.Handle(context.Background(), &proto.VaultPrepare{RequestID: reqID, User: userA, Ref: itemH}); pr.Code != proto.VaultNotLogin {
		t.Fatalf("prepare: %+v", pr)
	}
}

// `mado vault check` tells the owner what to fix.
func TestCheckHints(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *rig)
		want  []string
	}{
		{"bad api key", func(r *rig) { r.fx.ClientSecret = "rotated"; r.fx.Save(r.t) }, []string{"bad_api_key", "View API key"}},
		{"wrong master password", func(r *rig) { r.fx.Password = "changed"; r.fx.Save(r.t) }, []string{"wrong_password", "master_password"}},
		{"untrusted certificate", func(r *rig) { r.fx.Fail = map[string]string{"login": "tls"}; r.fx.Save(r.t) }, []string{"tls", "ca_file"}},
		{"server down", func(r *rig) { r.fx.Fail = map[string]string{"login": "network"}; r.fx.Save(r.t) }, []string{"network", "cannot reach"}},
		{"unknown error", func(r *rig) { r.fx.Fail = map[string]string{"sync": "error"}; r.fx.Save(r.t) }, []string{"unknown", "by hand"}},
		{"collection not shared", func(r *rig) {
			r.fx.Collections = map[string]string{collB: "someone else's"}
			r.fx.Save(r.t)
		}, []string{"does not see collection " + collA, collB + " (someone else's)", "Can view"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, UsernameMasked)
			c.setup(r)
			var out bytes.Buffer
			if err := r.b.Check(context.Background(), &out, "alice"); err == nil {
				t.Fatalf("check passed:\n%s", out.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("output lacks %q:\n%s", w, out.String())
				}
			}
			if !r.locked() {
				t.Error("left unlocked or logged in")
			}
		})
	}
}

func TestVaultFileExampleLoads(t *testing.T) {
	b, err := os.ReadFile("../../deploy/vault.toml.example")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "vault.toml")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if as, err := LoadAccounts(p); err != nil || len(as) != 1 {
		t.Fatalf("deploy/vault.toml.example: %v %+v", err, as)
	}
}

func TestNoCoreDumps(t *testing.T) {
	newRig(t, UsernameMasked)
	var rl syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_CORE, &rl); err != nil || rl.Cur != 0 {
		t.Fatalf("core limit %d (%v)", rl.Cur, err)
	}
}

func TestChildEnvironmentProxyAndCA(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	t.Setenv("https_proxy", "")
	os.Unsetenv("https_proxy")
	t.Setenv("SSL_CERT_FILE", "/etc/ssl/x.pem")
	t.Setenv("NODE_EXTRA_CA_CERTS", "/inherited.pem")
	env := strings.Join((&CLI{AppDir: "/x", CAFile: "/own-ca.pem"}).env(nil), "\n")
	if !strings.Contains(env, "https_proxy=http://proxy.example:3128") {
		t.Errorf("HTTPS_PROXY not passed as https_proxy:\n%s", env)
	}
	if strings.Contains(env, "SSL_CERT_FILE") {
		t.Errorf("SSL_CERT_FILE passed (bw ignores it):\n%s", env)
	}
	if i, j := strings.Index(env, "NODE_EXTRA_CA_CERTS=/inherited.pem"), strings.LastIndex(env, "NODE_EXTRA_CA_CERTS=/own-ca.pem"); j < 0 || j < i {
		t.Errorf("ca_file does not win:\n%s", env)
	}
}
