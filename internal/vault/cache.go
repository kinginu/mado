package vault

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/proto"
)

// The listing cache (DESIGN §32.6): metadata written while a release or a check has the
// vault open, so listing never unlocks; usernames only in the policy's form.

const cacheName = "items.json"

type cacheDoc struct {
	Version     int         `json:"version"`
	Policy      string      `json:"username_policy"`
	RefreshedAt time.Time   `json:"refreshed_at"`
	Items       []cacheItem `json:"items"`
}

type cacheItem struct {
	Ref      string `json:"ref"`
	Name     string `json:"name"`
	URIs     []URI  `json:"uris"`
	TOTP     bool   `json:"totp,omitempty"`
	Username string `json:"username,omitempty"` // masked or plain, per Policy
	Reprompt bool   `json:"reprompt,omitempty"`
	// NoPassword: none saved, or the collection is "Can view, except passwords".
	NoPassword bool `json:"no_password,omitempty"`
}

// maskUsername keeps the first character and the shape of an e-mail domain's end.
func maskUsername(u []byte) string {
	if len(u) == 0 {
		return ""
	}
	r, _ := utf8.DecodeRune(u)
	s := string(r) + "•••"
	if at := strings.LastIndexByte(string(u), '@'); at > 0 {
		dom := u[at+1:]
		if dot := strings.LastIndexByte(string(dom), '.'); dot >= 0 {
			s += "@•••" + string(dom[dot:])
		} else {
			s += "@•••"
		}
	}
	return s
}

// usernameFor is the username form the policy lets leave the worker.
func usernameFor(policy string, u Secret) string {
	if policy == UsernameCard || policy == UsernameModel {
		return string(u)
	}
	return maskUsername(u)
}

// buildCache turns a collection listing into cache items; it keeps logins of the
// collection only.
func buildCache(items []Item, a Account) []cacheItem {
	out := []cacheItem{}
	for i := range items {
		it := &items[i]
		if !itemInScope(it, a) || it.Type != ItemTypeLogin || it.Login == nil {
			continue
		}
		name := it.Name
		if utf8.RuneCountInString(name) > 200 {
			name = string([]rune(name)[:200])
		}
		out = append(out, cacheItem{Ref: it.ID, Name: name, URIs: it.Login.URIs, TOTP: !it.Login.TOTP.Empty(),
			Username: usernameFor(a.Username, it.Login.Username), Reprompt: it.Reprompt != 0, NoPassword: it.Login.Password.Empty()})
	}
	return out
}

// itemInScope: the item is in the account's collection (and organization).
func itemInScope(it *Item, a Account) bool {
	if a.OrganizationID != "" && !strings.EqualFold(it.OrganizationID, a.OrganizationID) {
		return false
	}
	for _, c := range it.CollectionIDs {
		if strings.EqualFold(c, a.CollectionID) {
			return proto.ValidVaultRef(it.ID)
		}
	}
	return false
}

func writeCache(dir string, policy string, items []cacheItem, now time.Time) error {
	b, err := json.MarshalIndent(cacheDoc{Version: 1, Policy: policy, RefreshedAt: now.UTC(), Items: items}, "", " ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".items-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, cacheName))
}

var errNoCache = errors.New("no listing yet")

func readCache(dir string) (*cacheDoc, error) {
	b, err := os.ReadFile(filepath.Join(dir, cacheName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoCache
	}
	if err != nil {
		return nil, err
	}
	var d cacheDoc
	if err := json.Unmarshal(b, &d); err != nil || d.Version != 1 {
		return nil, errNoCache
	}
	return &d, nil
}
