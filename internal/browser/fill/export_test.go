package fill

import "github.com/kinginu/mado/internal/vault"

// HeldForTest returns the window's held buffers themselves (not copies), so a test can
// see them zeroed after the window lets go of them.
func HeldForTest(e *Engine) []vault.Secret {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.win == nil {
		return nil
	}
	return []vault.Secret{e.win.user, e.win.pw, e.win.totp, e.win.seed}
}
