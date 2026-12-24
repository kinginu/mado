package worker

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/kinginu/mado/internal/browser"
)

// Instance keys: each served user's directories, sockets and container are named by
// a random key kept in <state_dir>/keys.json (0600), so they cannot be derived from
// the user's e-mail. A user whose directories still carry the old hashed key
// (UserKeyOf) keeps them: they are renamed to the new key once.

const keysFile = "keys.json"

// keyedDirs are the per-key directories of the runtime (DESIGN §36.3).
var keyedDirs = []string{"profiles", "downloads", "quarantine", "uploads", "run", "control"}

// BrowserKeys returns the key of every user, creating and recording a random one for
// a user without one when create is set (the worker); `mado browser` only reads.
func BrowserKeys(stateDir string, users []string, create bool) (map[string]browser.UserKey, error) {
	path := filepath.Join(stateDir, keysFile)
	keys := map[string]browser.UserKey{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &keys); err != nil {
			return nil, errors.New("browser: " + path + " is not valid")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	changed := false
	out := map[string]browser.UserKey{}
	for _, u := range users {
		if k, ok := keys[u]; ok && validKey(k) {
			out[u] = k
			continue
		}
		if !create {
			out[u] = UserKeyOf(u)
			continue
		}
		k := randomKey()
		adoptLegacy(stateDir, UserKeyOf(u), k)
		keys[u], out[u], changed = k, k, true
	}
	if changed {
		b, _ := json.MarshalIndent(keys, "", "  ")
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return nil, err
		}
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return nil, err
		}
		if err := os.Rename(tmp, path); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// adoptLegacy renames a user's directories from the hashed key to the new one.
func adoptLegacy(stateDir string, old, k browser.UserKey) {
	for _, d := range keyedDirs {
		_ = os.Rename(filepath.Join(stateDir, d, string(old)), filepath.Join(stateDir, d, string(k)))
	}
	for _, ext := range []string{".jsonl", ".jsonl.1"} {
		_ = os.Rename(filepath.Join(stateDir, "logs", string(old)+ext), filepath.Join(stateDir, "logs", string(k)+ext))
	}
}

func randomKey() browser.UserKey {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return browser.UserKey(hex.EncodeToString(b[:]))
}

func validKey(k browser.UserKey) bool {
	if len(k) != 16 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
