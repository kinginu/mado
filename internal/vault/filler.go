package vault

import (
	"context"
	"slices"
	"sync"
)

// The boundary to the browser (DESIGN §32.10). The browser milestone supplies a
// Filler that types over CDP; until then the registry is empty in production.

// Credential is what a Filler types. The broker zeroes it after Fill returns.
type Credential struct {
	Username Secret
	Password Secret
	TOTP     Secret // empty when the item has no TOTP
}

// Zero overwrites every field.
func (c *Credential) Zero() {
	c.Username.Zero()
	c.Password.Zero()
	c.TOTP.Zero()
}

// Filler is one mado user's browser.
type Filler interface {
	// TopURL is the URL of the page's top frame now; the broker derives the origin.
	TopURL(ctx context.Context) (string, error)
	// Fill types c into the page's login form. It must not keep c or any copy of it.
	Fill(ctx context.Context, c *Credential) error
}

// Registry holds the attached browsers by mado user (the vault file's user string).
type Registry struct {
	mu       sync.Mutex
	m        map[string]Filler
	onChange func()
}

// Set attaches a browser for user; nil detaches it.
func (r *Registry) Set(user string, f Filler) {
	r.mu.Lock()
	if r.m == nil {
		r.m = map[string]Filler{}
	}
	if f == nil {
		delete(r.m, user)
	} else {
		r.m[user] = f
	}
	cb := r.onChange
	r.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// Get is user's browser, nil without one.
func (r *Registry) Get(user string) Filler {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.m[user]
}

// Users lists the users with a browser.
func (r *Registry) Users() []string {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for u := range r.m {
		out = append(out, u)
	}
	slices.Sort(out)
	return out
}

// OnChange registers the callback run after every Set (the worker resends vault_status).
func (r *Registry) OnChange(f func()) {
	r.mu.Lock()
	r.onChange = f
	r.mu.Unlock()
}
