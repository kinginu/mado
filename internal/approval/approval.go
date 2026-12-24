// Package approval is the owner's decision on a chat tool call (DESIGN §31): a tool
// returns a Request instead of acting, and its Handler runs once the owner approves.
package approval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Risk is what kind of consequence the call has. The card shows it plainly.
type Risk string

const (
	Payment      Risk = "payment"
	Credential   Risk = "credential"
	Irreversible Risk = "irreversible"
	Other        Risk = "other"
)

// Grantable reports whether a grant beyond one call may cover the risk; payments
// and credential releases are decided one by one, whatever the tool asks for.
func (r Risk) Grantable() bool { return r != Payment && r != Credential }

func (r Risk) valid() bool { return r == Payment || r == Credential || r == Irreversible || r == Other }

// Scope is how far an approval reaches.
type Scope string

const (
	// Once approves this call only; always allowed.
	Once Scope = "once"
	// Session lets later calls with the same tool and grant key run without a card
	// for the rest of the session.
	Session Scope = "session"
	// Timed is Session limited to Request.TimedFor.
	Timed Scope = "timed"
)

// Field is one line of the card's detail, shown as text.
type Field struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Detail is the card's body: key/value lines and optional plain text. The SPA never
// renders it as HTML.
type Detail struct {
	Fields []Field `json:"fields"`
	Text   string  `json:"text,omitempty"`
	// Image is the id of one of the session owner's image files shown on the card
	// (a browser action's crop, DESIGN §36.8); the SPA loads it from /files/{id}.
	Image string `json:"image,omitempty"`
}

// Defaults and bounds.
const (
	DefaultTTL      = time.Hour
	MaxTTL          = 7 * 24 * time.Hour
	DefaultTimedFor = time.Hour
	MaxTimedFor     = 24 * time.Hour
	DefaultTimeout  = 2 * time.Minute
	MaxTimeout      = 15 * time.Minute
	// NoExpiry as TTL keeps the request until it is decided.
	NoExpiry time.Duration = -1

	maxTitle        = 120
	maxFields       = 20
	maxKey          = 60
	maxValue        = 2000
	maxText         = 4000
	maxContinuation = 64 << 10
)

// Request asks the owner to decide one call.
type Request struct {
	Title string // short, e.g. "Buy 2 tickets"
	// ModelTitle is the title in mado's notes to the model when the card's title holds
	// text the model must not read as mado's (a page's button names); "" = Title.
	ModelTitle string
	Detail     Detail
	Risk       Risk
	// Scopes the owner may choose besides Once. Ignored for non-grantable risks and
	// without a GrantKey.
	Scopes   []Scope
	TimedFor time.Duration // the length of a Timed grant; 0 = DefaultTimedFor
	// GrantKey names what a grant covers (for a browser, the origin and an action
	// class). A grant matches the same tool, key and risk only; "" = never grantable.
	GrantKey string
	TTL      time.Duration // how long the card waits; 0 = DefaultTTL, NoExpiry
	Timeout  time.Duration // for Handler.Resume; 0 = DefaultTimeout
	// Continuation is opaque to the hub and handed back to Resume.
	Continuation json.RawMessage

	// Ref is the tool's own id for a card of its own (returned as tools.Result.Event,
	// stored instead of the generic card).
	Ref string
	// ReplaceKey: a newer request of the same tool and key in the session replaces
	// one still pending.
	ReplaceKey string
	// NoteKind is the "mado_note" of the outcome note; "" = "approval".
	NoteKind string
	// Inline runs Resume inside the decision request (quick local actions), so the
	// decision's answer already carries the outcome.
	Inline bool
}

// Normalize checks the request and applies the defaults and the hub's rules: a
// non-grantable risk or an empty grant key leaves Once alone.
func (r *Request) Normalize() error {
	r.Title = strings.TrimSpace(r.Title)
	if r.Title == "" || utf8.RuneCountInString(r.Title) > maxTitle || !utf8.ValidString(r.Title) {
		return fmt.Errorf("title: 1..%d characters", maxTitle)
	}
	r.ModelTitle = strings.TrimSpace(r.ModelTitle)
	if len(r.ModelTitle) > 4*maxTitle || !utf8.ValidString(r.ModelTitle) {
		return fmt.Errorf("model title: at most %d bytes", 4*maxTitle)
	}
	if !r.Risk.valid() {
		return fmt.Errorf("risk %q: payment, credential, irreversible or other", r.Risk)
	}
	if len(r.Detail.Fields) > maxFields {
		return fmt.Errorf("at most %d detail fields", maxFields)
	}
	for _, f := range r.Detail.Fields {
		if f.Key == "" || len(f.Key) > maxKey || len(f.Value) > maxValue || !utf8.ValidString(f.Key) || !utf8.ValidString(f.Value) {
			return fmt.Errorf("detail field %q: key 1..%d bytes, value at most %d", f.Key, maxKey, maxValue)
		}
	}
	if len(r.Detail.Text) > maxText || !utf8.ValidString(r.Detail.Text) {
		return fmt.Errorf("detail text: at most %d bytes", maxText)
	}
	if len(r.Detail.Image) > 64 || strings.ContainsAny(r.Detail.Image, "/?#% \t\r\n") {
		return errors.New("detail image: a file id")
	}
	if len(r.Continuation) > maxContinuation || (len(r.Continuation) > 0 && !json.Valid(r.Continuation)) {
		return errors.New("continuation: JSON of at most 64 KB")
	}
	var scopes []Scope
	if r.Risk.Grantable() && r.GrantKey != "" {
		for _, s := range r.Scopes {
			if (s == Session || s == Timed) && !slices.Contains(scopes, s) {
				scopes = append(scopes, s)
			}
		}
	}
	r.Scopes = scopes
	switch {
	case r.TTL == 0:
		r.TTL = DefaultTTL
	case r.TTL < 0:
		r.TTL = NoExpiry
	case r.TTL < time.Minute:
		r.TTL = time.Minute
	case r.TTL > MaxTTL:
		r.TTL = MaxTTL
	}
	if r.TimedFor <= 0 {
		r.TimedFor = DefaultTimedFor
	}
	r.TimedFor = min(max(r.TimedFor, time.Minute), MaxTimedFor)
	if r.Timeout <= 0 {
		r.Timeout = DefaultTimeout
	}
	r.Timeout = min(max(r.Timeout, time.Second), MaxTimeout)
	if r.NoteKind == "" {
		r.NoteKind = "approval"
	}
	return nil
}

// AllowedScopes is Once followed by the grant scopes the request allows.
func (r *Request) AllowedScopes() []Scope { return append([]Scope{Once}, r.Scopes...) }

// Call is a decided request handed back to its tool.
type Call struct {
	ID, SessionID, Owner, Tool, Title, Ref string
	Scope                                  Scope
	Continuation                           json.RawMessage
	ModelTitle                             string // the title as the model reads it
	// ByGrant: a grant answered the call; the owner never saw this card.
	ByGrant bool
}

// Outcome is what an approved call produced: Text is its result (DESIGN §31.3), Note
// replaces mado's note to the model, Quiet stores the note without a turn.
type Outcome struct {
	Text  string
	Note  string
	Quiet bool
}

// Handler runs approved calls of one tool. A grant runs it inside the turn, an
// approval out of band; either way with the request's Timeout.
type Handler interface {
	Resume(ctx context.Context, c Call) (Outcome, error)
}

// Closer is an optional Handler hook for a request that ends without running
// ("rejected", "expired", "superseded"); Note and Quiet apply as for Resume.
type Closer interface {
	Closed(c Call, state, reason string) Outcome
}
