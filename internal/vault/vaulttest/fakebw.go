// Package vaulttest is a fake Bitwarden CLI: a test binary whose TestMain calls
// MaybeMain acts as bw, with the JSON and error texts of DESIGN §32.11.
package vaulttest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	envMode    = "MADO_FAKE_BW"
	envFixture = "MADO_FAKE_BW_FIXTURE"
)

// Fixture is the fake's server side: the agent account and its vault.
type Fixture struct {
	Email        string            `json:"email"`
	ClientID     string            `json:"client_id"`
	ClientSecret string            `json:"client_secret"`
	Password     string            `json:"password"`
	Items        []map[string]any  `json:"items"`
	TOTP         map[string]string `json:"totp"` // item id -> current code
	// Fail maps an operation (status, login, unlock, sync, list, get, totp, lock,
	// config) to network, timeout, garbage, premium or error.
	Fail map[string]string `json:"fail"`

	path string
}

// The note and custom field of every LoginItem, which must never leave the worker.
const (
	NoteText   = "note-recovery-codes-QX7"
	FieldValue = "field-pin-ZK93"
)

// LoginItem builds a login item in bw's JSON shape.
func LoginItem(id, name, collection, username, password, totp string, uris ...map[string]any) map[string]any {
	if uris == nil {
		uris = []map[string]any{}
	}
	var t any
	if totp != "" {
		t = totp
	}
	return map[string]any{"object": "item", "id": id, "organizationId": "11111111-1111-4111-8111-111111111111", "folderId": nil,
		"type": 1, "reprompt": 0, "name": name, "notes": NoteText, "favorite": false,
		"fields":        []map[string]any{{"name": "pin", "value": FieldValue, "type": 1}},
		"login":         map[string]any{"uris": uris, "username": username, "password": password, "totp": t, "passwordRevisionDate": nil},
		"collectionIds": []string{collection}, "revisionDate": "2026-11-20T10:00:00.000Z", "creationDate": "2026-11-01T10:00:00.000Z"}
}

// URI is one entry of login.uris; match nil = default.
func URI(uri string, match any) map[string]any { return map[string]any{"uri": uri, "match": match} }

// Save writes the fixture to its file (the fake reads it on every call).
func (f *Fixture) Save(t testing.TB) {
	t.Helper()
	b, _ := json.Marshal(f)
	if err := os.WriteFile(f.path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Install writes the fixture under dir and returns the bw path (this test binary) and
// the base environment that turns it into the fake.
func Install(t testing.TB, dir string, f *Fixture) (bin string, env []string) {
	t.Helper()
	f.path = filepath.Join(dir, "fake-bw-fixture.json")
	f.Save(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe, []string{"PATH=/usr/bin:/bin", envMode + "=1", envFixture + "=" + f.path}
}

// InstallScript is Install for a caller that builds bw's environment itself (the
// production allowlist): a small sh script that sets the markers and runs the fake.
func InstallScript(t testing.TB, dir string, f *Fixture) string {
	t.Helper()
	exe, env := Install(t, dir, f)
	script := filepath.Join(dir, "bw")
	body := "#!/bin/sh\nexec env " + env[1] + " " + env[2] + " " + exe + " \"$@\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

// Calls are the argv lines the fake saw in one data directory.
func Calls(t testing.TB, appDir string) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(appDir, "fake-calls.log"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// MaybeMain runs the fake and exits when this process was started as one.
func MaybeMain() {
	if os.Getenv(envMode) != "1" {
		return
	}
	os.Exit(fakeMain(os.Args[1:]))
}

type state struct {
	LoggedIn bool   `json:"logged_in"`
	Server   string `json:"server"`
	Key      string `json:"key"`
	LastSync string `json:"last_sync"`
}

func fail(msg string) int {
	fmt.Fprintln(os.Stderr, msg)
	return 1
}

func fakeMain(args []string) int {
	b, err := os.ReadFile(os.Getenv(envFixture))
	if err != nil {
		return fail("fake bw: no fixture")
	}
	var fx Fixture
	if err := json.Unmarshal(b, &fx); err != nil {
		return fail("fake bw: bad fixture")
	}
	dir := os.Getenv("BITWARDENCLI_APPDATA_DIR")
	if dir == "" || os.Getenv("HOME") != dir {
		return fail("fake bw: BITWARDENCLI_APPDATA_DIR and HOME must be the private data dir")
	}
	if lf, err := os.OpenFile(filepath.Join(dir, "fake-calls.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintln(lf, strings.Join(args, " "))
		lf.Close()
	}
	var st state
	statePath := filepath.Join(dir, "fake-state.json")
	if b, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	save := func() {
		b, _ := json.Marshal(st)
		_ = os.WriteFile(statePath, b, 0o600)
	}
	if !slices.Contains(args, "--nointeraction") && !(len(args) == 1 && args[0] == "--version") {
		return fail("fake bw: --nointeraction missing")
	}
	op := ""
	if len(args) > 0 {
		op = args[0]
	}
	if len(args) > 1 && (op == "list" || op == "get" || op == "config") {
		op = map[string]string{"list": "list", "get": map[string]string{"item": "get", "totp": "totp"}[args[1]], "config": "config"}[op]
	}
	switch fx.Fail[op] {
	case "network":
		return fail("FetchError: request to https://api.bitwarden.example/sync failed, reason: getaddrinfo ENOTFOUND api.bitwarden.example")
	case "timeout":
		time.Sleep(30 * time.Second)
		return 1
	case "garbage":
		fmt.Println("<html>proxy error</html>")
		return 0
	case "error":
		return fail("An error occurred.")
	}
	unlocked := st.Key != "" && os.Getenv("BW_SESSION") == st.Key
	needUnlocked := func() int {
		if !st.LoggedIn {
			return fail("You are not logged in.")
		}
		if !unlocked {
			return fail("Vault is locked.")
		}
		return 0
	}
	switch {
	case len(args) == 1 && args[0] == "--version":
		fmt.Println("2026.10.1")
	case op == "status":
		s := map[string]any{"serverUrl": nil, "lastSync": nil, "status": "unauthenticated"}
		if st.Server != "" {
			s["serverUrl"] = st.Server
		}
		if st.LoggedIn {
			s["userEmail"], s["userId"], s["lastSync"] = fx.Email, "22222222-2222-4222-8222-222222222222", st.LastSync
			s["status"] = "locked"
			if unlocked {
				s["status"] = "unlocked"
			}
		}
		b, _ := json.Marshal(s)
		fmt.Println(string(b))
	case op == "config":
		if len(args) < 3 || args[1] != "server" {
			return fail("fake bw: config server <url>")
		}
		if st.LoggedIn {
			return fail("Logout required before server config update.")
		}
		st.Server = args[2]
		save()
		fmt.Println("Saved setting `config`.")
	case op == "login":
		if !slices.Contains(args, "--apikey") {
			return fail("fake bw: only --apikey")
		}
		if st.LoggedIn {
			return fail("You are already logged in as " + fx.Email + ".")
		}
		if os.Getenv("BW_CLIENTID") != fx.ClientID || os.Getenv("BW_CLIENTSECRET") != fx.ClientSecret {
			return fail("client_id or client_secret is incorrect. Try again.")
		}
		st.LoggedIn = true
		save()
		fmt.Println("You are logged in!")
	case op == "unlock":
		i := slices.Index(args, "--passwordenv")
		if i < 0 || i+1 >= len(args) || !slices.Contains(args, "--raw") {
			return fail("fake bw: unlock --passwordenv NAME --raw")
		}
		if !st.LoggedIn {
			return fail("You are not logged in.")
		}
		if os.Getenv(args[i+1]) != fx.Password {
			return fail("Invalid master password.")
		}
		var k [32]byte
		_, _ = rand.Read(k[:])
		st.Key = hex.EncodeToString(k[:])
		save()
		fmt.Print(st.Key)
	case op == "sync":
		if rc := needUnlocked(); rc != 0 {
			return rc
		}
		st.LastSync = time.Now().UTC().Format(time.RFC3339)
		save()
		fmt.Println("Syncing complete.")
	case op == "list":
		if rc := needUnlocked(); rc != 0 {
			return rc
		}
		i := slices.Index(args, "--collectionid")
		if args[1] != "items" || i < 0 || i+1 >= len(args) {
			return fail("fake bw: list items --collectionid ID")
		}
		out := []map[string]any{}
		for _, it := range fx.Items {
			if cs, _ := it["collectionIds"].([]any); slices.ContainsFunc(cs, func(c any) bool { return c == args[i+1] }) {
				out = append(out, it)
			}
		}
		b, _ := json.Marshal(out)
		fmt.Println(string(b))
	case op == "get":
		if rc := needUnlocked(); rc != 0 {
			return rc
		}
		for _, it := range fx.Items {
			if it["id"] == args[2] {
				b, _ := json.Marshal(it)
				fmt.Println(string(b))
				return 0
			}
		}
		return fail("Not found.")
	case op == "totp":
		if rc := needUnlocked(); rc != 0 {
			return rc
		}
		if fx.Fail["totp"] == "premium" {
			return fail("Premium status is required to use this feature.")
		}
		code, ok := fx.TOTP[args[2]]
		if !ok {
			return fail("No TOTP available for this login.")
		}
		fmt.Println(code)
	case op == "lock":
		st.Key = ""
		save()
		fmt.Println("Your vault is locked.")
	default:
		return fail("fake bw: unknown command " + strings.Join(args, " "))
	}
	return 0
}
