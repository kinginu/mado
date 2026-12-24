package fill

import (
	"strings"
	"time"

	"github.com/kinginu/mado/internal/proto"
	"github.com/kinginu/mado/internal/vault"
)

// The sign-in window (DESIGN §36.24): what later pages of one approved login need,
// bounded by time, steps, tab, chat session and origin; closing zeroes it.

const (
	// WindowTTL is how long a window lasts after the approved release.
	WindowTTL = 2 * time.Minute
	// MaxSteps counts the fills of one window, the approved release's first one included.
	MaxSteps = 3
)

type window struct {
	rel         vault.Release
	tabID       string
	origin      string // the approved top origin
	frameOrigin string // where the last step's form was
	frameID     string
	opened      time.Time
	steps       int
	pwDone      bool // a password was filled: the next navigation away ends the window
	// What a later step may still need; nil once not needed any more.
	user, pw, totp, seed vault.Secret
	timer                *time.Timer
}

func zeroSecret(s *vault.Secret) {
	s.Zero()
	*s = nil
}

// zero drops every held secret; the window itself may stay open as the marker.
func (w *window) zero() {
	zeroSecret(&w.user)
	zeroSecret(&w.pw)
	zeroSecret(&w.totp)
	zeroSecret(&w.seed)
}

// holds reports a held secret.
func (w *window) holds() bool {
	return !w.user.Empty() || !w.pw.Empty() || !w.totp.Empty() || !w.seed.Empty()
}

func (w *window) expired(now time.Time) bool { return now.Sub(w.opened) >= WindowTTL }

// admit checks a later step against the window's bounds; "" lets it run.
func (w *window) admit(now time.Time, tabID, sessionID, ref string) string {
	switch {
	case w == nil, w.expired(now), w.steps >= MaxSteps, tabID != w.tabID,
		!strings.EqualFold(ref, w.rel.Ref), sessionID != "" && w.rel.SessionID != "" && sessionID != w.rel.SessionID,
		!w.holds():
		return proto.VaultWindowClosed
	}
	return ""
}

// keep records a step that filled kinds and drops what the login no longer needs: the
// username and password once a password went in, the code once a code went in.
func (w *window) keep(kinds []string) {
	w.steps++
	for _, k := range kinds {
		switch k {
		case "password":
			w.pwDone = true
			zeroSecret(&w.user)
			zeroSecret(&w.pw)
		case "otp":
			zeroSecret(&w.totp)
			zeroSecret(&w.seed)
		}
	}
	if w.pwDone && w.seed.Empty() && w.totp.Empty() {
		w.zero()
	}
}

// Marker bounds the post-fill submission the safety gate allows (DESIGN §36.24): this
// tab, top origin and frame origin, until Until.
type Marker struct {
	TabID        string    `json:"tab_id"`
	Origin       string    `json:"origin"`       // the approved top origin
	FrameOrigin  string    `json:"frame_origin"` // the origin of the frame holding the form
	FrameID      string    `json:"frame_id"`
	Until        time.Time `json:"until"`
	PasswordDone bool      `json:"password_done"`
	Steps        int       `json:"steps"`
}

// Covers says whether an action on tabID, with the page's top origin and the target's
// frame origin, at now, is the bounded post-fill submission.
func (m Marker) Covers(tabID, topOrigin, frameOrigin string, now time.Time) bool {
	return m.TabID != "" && tabID == m.TabID && proto.CanonicalOrigin(topOrigin) == m.Origin &&
		proto.CanonicalOrigin(frameOrigin) == m.FrameOrigin && now.Before(m.Until)
}

func (w *window) marker() Marker {
	return Marker{TabID: w.tabID, Origin: w.origin, FrameOrigin: w.frameOrigin, FrameID: w.frameID,
		Until: w.opened.Add(WindowTTL), PasswordDone: w.pwDone, Steps: w.steps}
}
