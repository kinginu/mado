package browser

import (
	"context"
	"sync"

	"github.com/kinginu/mado/internal/browser/cdp"
	"github.com/kinginu/mado/internal/browser/fill"
	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

// FillerImpl is the real vault.Filler over CDP (DESIGN §36.12, §36.24), a thin face of
// fill.Engine built on first use; OnBusy brackets every fill.
type FillerImpl struct {
	Conn   cdp.Conn
	Tab    Tab
	OnBusy func(busy bool)
	// SessionID is a flatten session already attached to Tab; "" = the filler attaches
	// its own.
	SessionID string
	// OnStep receives each step's non-secret facts for the worker's release log.
	OnStep func(fill.StepFact)

	once sync.Once
	eng  *fill.Engine
}

// ErrFrameOrigin: the login form is in a cross-origin frame the item does not match;
// the broker reports it as its own reason code (frame_origin).
var ErrFrameOrigin error = frameOriginErr{}

type frameOriginErr struct{}

func (frameOriginErr) Error() string {
	return "browser: the login form is in a frame of another origin"
}
func (frameOriginErr) FillCode() string { return proto.VaultFrameOrigin }

var (
	_ vault.Filler     = (*FillerImpl)(nil)
	_ fill.SecretNodes = (*FillerImpl)(nil)
)

// Engine is the filler's engine (the window, the marker and the secret nodes).
func (f *FillerImpl) Engine() *fill.Engine {
	f.once.Do(func() {
		f.eng = fill.New(fill.Options{Conn: f.Conn, TabID: f.Tab.ID, SessionID: f.SessionID, OnBusy: f.OnBusy, OnStep: f.OnStep})
	})
	return f.eng
}

// TopURL is the pinned tab's top frame URL now.
func (f *FillerImpl) TopURL(ctx context.Context) (string, error) { return f.Engine().TopURL(ctx) }

// Fill types c into the page's login form; a refusal is a vault.FillCoder error.
func (f *FillerImpl) Fill(ctx context.Context, c *vault.Credential) error {
	err := f.Engine().Fill(ctx, c)
	if vault.FillCode(err) == proto.VaultFrameOrigin {
		return ErrFrameOrigin
	}
	return err
}

// Step fills the next page of the sign-in under the open window (no new approval).
func (f *FillerImpl) Step(ctx context.Context, sessionID, ref string) (proto.FillReport, string) {
	return f.Engine().Step(ctx, sessionID, ref)
}

// Probe reports what a fill would do on the page now, for the approval card.
func (f *FillerImpl) Probe(ctx context.Context, match func(string) bool) (proto.FillReport, string) {
	return f.Engine().Probe(ctx, match)
}

// SetTab follows a tab switch; the sign-in window closes.
func (f *FillerImpl) SetTab(t Tab, sessionID string) {
	e := f.Engine() // built from the first tab before the fields change
	f.Tab, f.SessionID = t, sessionID
	e.SetTab(t.ID, sessionID)
}

// Marker is the post-fill submission marker for the safety gate.
func (f *FillerImpl) Marker() (fill.Marker, bool) { return f.Engine().Marker() }

// SecretNodes lists the filled elements of the tab (for the redaction of captures).
func (f *FillerImpl) SecretNodes(tabID string) []fill.Node { return f.Engine().SecretNodes(tabID) }

// HasSecrets reports filled elements on the tab (screenshots for the model are refused then).
func (f *FillerImpl) HasSecrets(tabID string) bool { return f.Engine().HasSecrets(tabID) }

// Close zeroes the window and stops listening.
func (f *FillerImpl) Close() { f.Engine().Close() }
