package vault

import (
	"context"
	"errors"
	"sync"
)

// The boundary to the browser (DESIGN §32.10). The browser milestone supplies a
// Filler that types over CDP; until then the registry is empty in production.

// Credential is what a Filler types. The broker zeroes it after Fill returns.
type Credential struct {
	Username Secret
	Password Secret
	TOTP     Secret // empty when the item has no TOTP
	// TOTPSeed is the item's TOTP field, so a later step of the same sign-in can type a
	// fresh code (DESIGN §36.24); set only after bw produced a code for it.
	TOTPSeed Secret
	// Release is the release's non-secret context (DESIGN §36.24).
	Release Release
}

// Release says which approved release a Credential belongs to; nothing in it is secret.
type Release struct {
	RequestID, User, SessionID, Ref, Origin string
	URIs                                    []URI // the item's URIs, for the frame checks
}

// Zero overwrites every secret field.
func (c *Credential) Zero() {
	c.Username.Zero()
	c.Password.Zero()
	c.TOTP.Zero()
	c.TOTPSeed.Zero()
}

// Filler is one mado user's browser.
type Filler interface {
	// TopURL is the URL of the page's top frame now; the broker derives the origin.
	TopURL(ctx context.Context) (string, error)
	// Fill types c into the page's login form. It must not keep c itself; a copy for the
	// next steps of the same sign-in is the Filler's to bound and zero (DESIGN §36.24).
	Fill(ctx context.Context, c *Credential) error
}

// FillCoder is an error of Fill that names its own reason code, reported instead of
// fill_failed (the codes of DESIGN §36.24).
type FillCoder interface {
	error
	FillCode() string
}

// FillCode is the code err names, "" when it names none.
func FillCode(err error) string {
	var fc FillCoder
	if errors.As(err, &fc) {
		return fc.FillCode()
	}
	return ""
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

// OnChange registers the callback run after every Set (the worker resends vault_status).
func (r *Registry) OnChange(f func()) {
	r.mu.Lock()
	r.onChange = f
	r.mu.Unlock()
}
