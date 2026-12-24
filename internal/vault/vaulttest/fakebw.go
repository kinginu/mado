// Package vaulttest is a fake Bitwarden CLI: a test binary whose TestMain calls
// MaybeMain acts as bw. Its answers copy what bw 2026.11.1 printed against a real
// server (DESIGN §32.11): --response envelopes on stdout, unrelated noise on stderr.
package vaulttest

import (
	"crypto/rand"
	"encoding/base64"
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

// OrgID is the organization of every LoginItem.
const OrgID = "11111111-1111-4111-8111-111111111111"

// Fixture is the fake's server side: the agent account and its vault.
type Fixture struct {
	Email        string            `json:"email"`
	ClientID     string            `json:"client_id"`
	ClientSecret string            `json:"client_secret"`
	Password     string            `json:"password"`
	Items        []map[string]any  `json:"items"`
	TOTP         map[string]string `json:"totp"` // item id -> current code
	// Collections the agent sees (id -> name); nil = the collections of Items.
	Collections map[string]string `json:"collections"`
	// Fail maps an operation (status, login, unlock, sync, list, get, totp, lock,
	// logout, config, collections) to network, tls, timeout, garbage, premium or error.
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
	login := map[string]any{"uris": uris, "fido2Credentials": []any{}, "username": username, "passwordRevisionDate": nil}
	if password != "" {
		login["password"] = password
	}
	if totp != "" {
		login["totp"] = totp
	}
	return map[string]any{"type": 1, "favorite": false, "reprompt": 0, "id": id, "collectionIds": []string{collection},
		"object": "item", "organizationId": OrgID, "name": name, "notes": NoteText,
		"fields":          []map[string]any{{"type": 0, "name": "pin", "value": FieldValue}},
		"login":           login,
		"passwordHistory": []map[string]any{{"lastUsedDate": "2026-11-01T10:00:00.000Z", "password": "old-" + password}},
		"creationDate":    "2026-11-01T10:00:00.000Z", "revisionDate": "2026-11-20T10:00:00.000Z", "attachments": []any{}}
}

// HidePasswords turns item into what bw shows from a "Can view, except passwords"
// collection: password and totp null, no password history.
func HidePasswords(item map[string]any) map[string]any {
	l := item["login"].(map[string]any)
	l["password"], l["totp"] = nil, nil
	delete(item, "passwordHistory")
	return item
}

// URI is one entry of login.uris; bw omits match for the default (nil here).
func URI(uri string, match any) map[string]any {
	if match == nil {
		return map[string]any{"uri": uri}
	}
	return map[string]any{"uri": uri, "match": match}
}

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
	// A -race test binary sleeps a second at exit unless told otherwise.
	return exe, []string{"PATH=/usr/bin:/bin", envMode + "=1", envFixture + "=" + f.path, "GORACE=atexit_sleep_ms=0"}
}

// InstallScript is Install for a caller that builds bw's environment itself (the
// production allowlist): a small sh script that sets the markers and runs the fake.
func InstallScript(t testing.TB, dir string, f *Fixture) string {
	t.Helper()
	exe, env := Install(t, dir, f)
	script := filepath.Join(dir, "bw")
	body := "#!/bin/sh\nexec env " + strings.Join(env[1:], " ") + " " + exe + " \"$@\"\n"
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

// Env is the environment the fake saw on its last call in appDir, variable names only.
func Env(t testing.TB, appDir string) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(appDir, "fake-env.log"))
	return strings.Fields(string(b))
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

// fail answers like bw --response does: the envelope on stdout, exit status 1.
func fail(msg string) int {
	b, _ := json.Marshal(map[string]any{"success": false, "message": msg})
	os.Stdout.Write(b)
	return 1
}

func ok(data any) int {
	b, _ := json.Marshal(map[string]any{"success": true, "data": data})
	os.Stdout.Write(b)
	return 0
}

func message(title string, msg any) map[string]any {
	return map[string]any{"noColor": false, "object": "message", "title": title, "message": msg}
}

// noise is what bw writes to stderr when it cannot fetch the server's config.
const noise = "Unable to fetch ServerConfig from https://vault.example/api FetchError: request to https://vault.example/api/config failed, reason: connect ECONNREFUSED 127.0.0.1:1\n    at ClientRequest.<anonymous> (/snapshot/clients/node_modules/node-fetch/lib/index.js:1501:11)\n"

func sessionMessage(title, key string) map[string]any {
	m := message(title, "\nTo unlock your vault, set your session key to the `BW_SESSION` environment variable. ex:\n$ export BW_SESSION=\""+key+"\"")
	m["raw"] = key
	return m
}

func newKey() string {
	var k [64]byte
	_, _ = rand.Read(k[:])
	return base64.StdEncoding.EncodeToString(k[:])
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
	var names []string
	for _, kv := range os.Environ() {
		names = append(names, strings.SplitN(kv, "=", 2)[0])
	}
	_ = os.WriteFile(filepath.Join(dir, "fake-env.log"), []byte(strings.Join(names, "\n")), 0o600)
	var st state
	statePath := filepath.Join(dir, "fake-state.json")
	if b, err := os.ReadFile(statePath); err == nil {
		_ = json.Unmarshal(b, &st)
	} else {
		fmt.Fprintf(os.Stderr, "Could not find data file, %q; creating it instead.\n", filepath.Join(dir, "data.json"))
	}
	save := func() {
		b, _ := json.Marshal(st)
		_ = os.WriteFile(statePath, b, 0o600)
	}
	defer save()
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("2026.11.1")
		return 0
	}
	if !slices.Contains(args, "--nointeraction") {
		return fail("fake bw: --nointeraction missing")
	}
	if !slices.Contains(args, "--response") {
		return fail("fake bw: --response missing")
	}
	op := ""
	if len(args) > 0 {
		op = args[0]
	}
	if len(args) > 1 && (op == "list" || op == "get" || op == "config") {
		op = map[string]string{"list": map[string]string{"items": "list", "collections": "collections", "organizations": "collections"}[args[1]],
			"get": map[string]string{"item": "get", "totp": "totp"}[args[1]], "config": "config"}[op]
	}
	switch fx.Fail[op] {
	case "network":
		os.Stderr.WriteString(noise)
		if op == "sync" {
			return fail("Syncing failed: FetchError: request to https://vault.example/api/accounts/revision-date failed, reason: connect ECONNREFUSED 127.0.0.1:1")
		}
		return fail("FetchError: request to https://vault.example/identity/connect/token failed, reason: connect ECONNREFUSED 127.0.0.1:1")
	case "tls":
		return fail("FetchError: request to https://vault.example/identity/connect/token failed, reason: unable to verify the first certificate")
	case "timeout":
		time.Sleep(30 * time.Second)
		return 1
	case "garbage":
		fmt.Println("<html>proxy error</html>")
		return 0
	case "error":
		return fail("An unexpected thing happened.")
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
		return ok(map[string]any{"object": "template", "template": s})
	case op == "config":
		if len(args) < 3 || args[1] != "server" {
			return fail("fake bw: config server <url>")
		}
		if st.LoggedIn {
			return fail("Logout required before server config update.")
		}
		st.Server = strings.TrimRight(args[2], "/")
		return ok(message("Saved setting `config`.", nil))
	case op == "login":
		if !slices.Contains(args, "--apikey") {
			return fail("fake bw: only --apikey")
		}
		if st.LoggedIn {
			return fail("You are already logged in as " + fx.Email + ".")
		}
		switch {
		case os.Getenv("BW_CLIENTID") == "":
			return fail("client_id is required.")
		case os.Getenv("BW_CLIENTID") != fx.ClientID:
			return fail("Invalid client_id")
		case os.Getenv("BW_CLIENTSECRET") != fx.ClientSecret:
			return fail("Incorrect client_secret")
		}
		st.LoggedIn = true
		st.LastSync = time.Now().UTC().Format(time.RFC3339)
		os.Stderr.WriteString("[UserKeyIdBackfillMigration] Could not determine whether user 22222222-2222-4222-8222-222222222222 needs migration: KeyIdBackfillError: User key is not available in key store\n")
		// bw prints a session key here that unlocks nothing.
		return ok(sessionMessage("You are logged in!", newKey()))
	case op == "unlock":
		i := slices.Index(args, "--passwordenv")
		if i < 0 || i+1 >= len(args) {
			return fail("fake bw: unlock --passwordenv NAME")
		}
		if !st.LoggedIn {
			return fail("You are not logged in.")
		}
		if os.Getenv(args[i+1]) == "" {
			fmt.Fprintf(os.Stderr, "Warning: Provided passwordenv %s is not set\n", args[i+1])
			return fail("Master password is required. Try again in interactive mode or provide a password file or environment variable.")
		}
		if os.Getenv(args[i+1]) != fx.Password {
			os.Stderr.WriteString("ERROR bitwarden_crypto::keys::master_key: error=The decryption operation failed\n")
			return fail("Cryptography error, The decryption operation failed")
		}
		st.Key = newKey() // a new unlock makes an earlier session key useless
		return ok(sessionMessage("Your vault is now unlocked!", st.Key))
	case op == "sync":
		if !st.LoggedIn { // sync needs the login, not the session
			return fail("You are not logged in.")
		}
		st.LastSync = time.Now().UTC().Format(time.RFC3339)
		return ok(message("Syncing complete.", nil))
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
		return ok(map[string]any{"object": "list", "data": out}) // an unknown collection is []
	case op == "collections":
		if rc := needUnlocked(); rc != 0 {
			return rc
		}
		out := []map[string]any{}
		if args[1] == "organizations" {
			out = append(out, map[string]any{"object": "organization", "id": OrgID, "name": "Org", "status": 2, "type": 2, "enabled": true})
			return ok(map[string]any{"object": "list", "data": out})
		}
		colls := fx.Collections
		if colls == nil {
			colls = map[string]string{}
			for _, it := range fx.Items {
				cs, _ := it["collectionIds"].([]any)
				for _, c := range cs {
					colls[c.(string)] = "collection " + c.(string)[:4]
				}
			}
		}
		for id, name := range colls {
			out = append(out, map[string]any{"object": "collection", "id": id, "organizationId": OrgID, "name": name})
		}
		return ok(map[string]any{"object": "list", "data": out})
	case op == "get":
		if rc := needUnlocked(); rc != 0 {
			return rc
		}
		for _, it := range fx.Items {
			if it["id"] == args[2] {
				return ok(it)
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
		code, found := fx.TOTP[args[2]]
		if !found {
			return fail("Not found.") // also what bw says for a login without a seed
		}
		return ok(map[string]any{"object": "string", "data": code})
	case op == "lock":
		st.Key = ""
		return ok(message("Your vault is locked.", nil))
	case op == "logout":
		if !st.LoggedIn {
			return fail("You are not logged in.")
		}
		st.LoggedIn, st.Key, st.LastSync = false, "", ""
		return ok(message("You have logged out.", nil))
	}
	return fail("fake bw: unknown command " + strings.Join(args, " "))
}
