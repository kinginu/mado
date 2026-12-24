package worker

import (
	"os"
	"path/filepath"
	"testing"
)

// Keys are random, recorded privately and stable; a user with directories under the
// old hashed key keeps them under the new one; reading never creates.
func TestBrowserKeys(t *testing.T) {
	dir := t.TempDir()
	legacy := UserKeyOf("bob@example.org")
	os.MkdirAll(filepath.Join(dir, "profiles", string(legacy)), 0o700)
	os.WriteFile(filepath.Join(dir, "profiles", string(legacy), "Cookies"), []byte("c"), 0o600)
	os.MkdirAll(filepath.Join(dir, "logs"), 0o700)
	os.WriteFile(filepath.Join(dir, "logs", string(legacy)+".jsonl"), []byte("{}\n"), 0o600)

	ro, err := BrowserKeys(dir, []string{"alice@example.org"}, false)
	if err != nil || ro["alice@example.org"] != UserKeyOf("alice@example.org") {
		t.Fatalf("%v %v", ro, err)
	}
	if _, err := os.Stat(filepath.Join(dir, keysFile)); !os.IsNotExist(err) {
		t.Fatal("reading created the file")
	}
	keys, err := BrowserKeys(dir, []string{"alice@example.org", "bob@example.org"}, true)
	if err != nil {
		t.Fatal(err)
	}
	a, b := keys["alice@example.org"], keys["bob@example.org"]
	if a == UserKeyOf("alice@example.org") || b == legacy || !validKey(a) || !validKey(b) || a == b {
		t.Fatalf("keys %v", keys)
	}
	if st, err := os.Stat(filepath.Join(dir, keysFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	if c, err := os.ReadFile(filepath.Join(dir, "profiles", string(b), "Cookies")); err != nil || string(c) != "c" {
		t.Fatal("the legacy profile was not adopted")
	}
	if _, err := os.Stat(filepath.Join(dir, "logs", string(b)+".jsonl")); err != nil {
		t.Fatal("the legacy log was not adopted")
	}
	again, _ := BrowserKeys(dir, []string{"alice@example.org", "bob@example.org"}, true)
	ro, _ = BrowserKeys(dir, []string{"alice@example.org"}, false)
	if again["alice@example.org"] != a || again["bob@example.org"] != b || ro["alice@example.org"] != a {
		t.Fatalf("not stable: %v %v", again, ro)
	}
}
