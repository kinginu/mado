package hub

import (
	"slices"
	"testing"
)

// The policy carries every name the hub is reached under and the identity
// provider's, so a worker that reaches the hub by another name still refuses them.
func TestBrowserPolicyHubHosts(t *testing.T) {
	b := newBrowserTest(t)
	b.h.cfg.BaseURL = "https://mado.example.org"
	b.h.cfg.OIDC.Issuer = "https://id.example.org/realms/x"
	b.h.cfg.OIDC.RedirectURL = "https://mado.example.org/callback"
	p := b.h.browserPolicy(b.sub, b.sid)
	if !slices.Equal(p.HubHosts, []string{"mado.example.org", "id.example.org"}) {
		t.Fatalf("hub hosts %v", p.HubHosts)
	}
}
