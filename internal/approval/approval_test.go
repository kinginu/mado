package approval

import (
	"strings"
	"testing"
	"time"
)

func TestNormalize(t *testing.T) {
	r := Request{Title: " Buy ", Risk: Other, GrantKey: "k", Scopes: []Scope{Timed, Session, Timed, "forever"}}
	if err := r.Normalize(); err != nil {
		t.Fatal(err)
	}
	if r.Title != "Buy" || r.TTL != DefaultTTL || r.Timeout != DefaultTimeout || r.TimedFor != DefaultTimedFor || r.NoteKind != "approval" {
		t.Errorf("defaults %+v", r)
	}
	if got := r.AllowedScopes(); len(got) != 3 || got[0] != Once || got[1] != Timed || got[2] != Session {
		t.Errorf("scopes %v", got)
	}
	// Payments and credentials, and requests without a grant key, are once only.
	for _, c := range []Request{
		{Title: "x", Risk: Payment, GrantKey: "k", Scopes: []Scope{Session, Timed}},
		{Title: "x", Risk: Credential, GrantKey: "k", Scopes: []Scope{Session}},
		{Title: "x", Risk: Irreversible, Scopes: []Scope{Session}},
	} {
		if err := c.Normalize(); err != nil || len(c.AllowedScopes()) != 1 {
			t.Errorf("%s: %v %v", c.Risk, c.AllowedScopes(), err)
		}
	}
	if Payment.Grantable() || Credential.Grantable() || !Other.Grantable() || !Irreversible.Grantable() {
		t.Error("grantable")
	}
	n := Request{Title: "x", Risk: Other, TTL: NoExpiry, TimedFor: time.Hour * 48, Timeout: time.Hour}
	if err := n.Normalize(); err != nil || n.TTL != NoExpiry || n.TimedFor != MaxTimedFor || n.Timeout != MaxTimeout {
		t.Errorf("clamps %+v %v", n, err)
	}
	for _, bad := range []Request{
		{Risk: Other},
		{Title: strings.Repeat("x", 121), Risk: Other},
		{Title: "x", Risk: "spicy"},
		{Title: "x"},
		{Title: "x", Risk: Other, Detail: Detail{Fields: []Field{{Key: "", Value: "v"}}}},
		{Title: "x", Risk: Other, Detail: Detail{Text: strings.Repeat("x", 4001)}},
		{Title: "x", Risk: Other, Continuation: []byte("{not json")},
	} {
		if err := bad.Normalize(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}
