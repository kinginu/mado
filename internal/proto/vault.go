package proto

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// The credential broker's frames (DESIGN §32.5): refs, reason codes and item metadata
// the owner allows; never a secret.

// Frame types.
const (
	TVaultStatus  = "vault_status"  // worker -> hub: who has an account here, who has a browser
	TVaultList    = "vault_list"    // hub -> worker: the listing for site_logins
	TVaultPrepare = "vault_prepare" // hub -> worker: what the approval card shows
	TVaultFill    = "vault_fill"    // hub -> worker: an approved release
	TVaultResult  = "vault_result"  // worker -> hub: the answer to the three above
)

// CapVault is the hello capability of a worker that runs the broker: the feature is
// configured, its secrets file is private and bw was found.
const CapVault = "vault"

// Reason codes of a vault_result (and of the hub's own refusals).
const (
	VaultOK               = "ok"
	VaultNotConfigured    = "not_configured"    // no agent account for this mado user here
	VaultNoBrowser        = "no_browser"        // no browser (Filler) attached for this user
	VaultNoListing        = "no_listing"        // the metadata cache is empty; run `mado vault check`
	VaultItemGone         = "item_gone"         // not (any more) in the agent account's collection
	VaultNotLogin         = "not_login"         // not a login item, or one without a password
	VaultReprompt         = "reprompt"          // the item asks for the master password again
	VaultOriginMismatch   = "origin_mismatch"   // the page's origin is not one of the item's URIs
	VaultMatchUnsupported = "match_unsupported" // only a regular-expression URI could have matched
	VaultNavigated        = "navigated"         // the page is no longer on the approved origin
	VaultLoginFailed      = "vault_login_failed"
	VaultLocked           = "vault_locked" // unlock failed (wrong master password)
	VaultUnreachable      = "vault_unreachable"
	VaultTOTPFailed       = "totp_failed"
	VaultFillFailed       = "fill_failed"
	VaultTimeout          = "timeout"
	VaultReplay           = "replay"
	VaultRateLimited      = "rate_limited"
	VaultBadRequest       = "bad_request"
	VaultInternal         = "internal"
	// The browser's filler (DESIGN §36.24). next_step is a success: one step was filled,
	// and the sign-in window stays open for the next page of the same login.
	VaultNextStep     = "next_step"
	VaultFrameOrigin  = "frame_origin"  // the form is in a frame of a site the login does not match
	VaultFramedLogin  = "framed_login"  // the login's site is framed inside a page of another site
	VaultSignupForm   = "signup_form"   // the form asks for a new password (sign-up, change password)
	VaultNoFields     = "no_fields"     // nothing on the page mado can fill
	VaultClosedShadow = "closed_shadow" // the form is inside a closed shadow root mado cannot reach
	VaultPasskeyOnly  = "passkey_only"  // the page offers a passkey only: the person signs in
	VaultCodeNeeded   = "code_needed"   // the page asks for a one-time code the login does not have
	VaultWindowClosed = "window_closed" // no open sign-in window for this login: a new approval is needed
	// Hub only: refused before anything was sent, or the worker is gone.
	VaultNotApproved = "not_approved"
	VaultOffline     = "offline"
)

// The filler's actions, carried by browser_action on the user's browser session
// (DESIGN §36.24): a probe of the page for the card, and the next step of a sign-in
// under the window an approved release opened. Args are {"ref"}; results carry a vault
// reason code in Code and FillReport in Data.
const (
	VaultActionProbe = "vault_probe"
	VaultActionStep  = "vault_step"
)

// FillReport is what the filler says about a page or a step: kinds and counts only,
// never a value. Title is the page's own title, for the person's card.
type FillReport struct {
	Step        string   `json:"step,omitempty"`  // username, password, login, otp, none
	Kinds       []string `json:"kinds,omitempty"` // filled (step) or found (probe): username, password, otp
	Frame       string   `json:"frame,omitempty"` // top, same_origin, cross_origin
	FrameOrigin string   `json:"frame_origin,omitempty"`
	Title       string   `json:"title,omitempty"`
	Window      bool     `json:"window,omitempty"` // a sign-in window is open after this
	Steps       int      `json:"steps,omitempty"`  // steps used in the window so far
}

// VaultUser is one mado user with an agent account on the worker. User is the sub or
// the e-mail written in the worker's vault file; Filler says a browser is attached.
type VaultUser struct {
	User   string `json:"user"`
	Filler bool   `json:"filler,omitempty"`
}

// VaultStatus is sent after hello and whenever a browser comes or goes.
type VaultStatus struct {
	Header
	Users []VaultUser `json:"users"`
}

// VaultList asks for the item references of a user, for one origin or all ("").
type VaultList struct {
	Header
	RequestID string `json:"request_id"`
	User      string `json:"user"`
	Origin    string `json:"origin,omitempty"`
}

// VaultPrepare asks for an item's card fields and the origin the browser shows now.
type VaultPrepare struct {
	Header
	RequestID string `json:"request_id"`
	User      string `json:"user"`
	SessionID string `json:"session_id"`
	Ref       string `json:"ref"`
}

// VaultFill is an approved release: RequestID is the approval's id, Origin the one the
// owner saw. The worker refuses a request id it has seen before.
type VaultFill struct {
	Header
	RequestID string `json:"request_id"`
	User      string `json:"user"`
	SessionID string `json:"session_id"`
	Ref       string `json:"ref"`
	Origin    string `json:"origin"`
}

// VaultItem is an item reference. Username is set only where the owner opted in
// (DESIGN §32); otherwise it is absent or masked.
type VaultItem struct {
	Ref      string   `json:"ref"`
	Name     string   `json:"name"`
	Origins  []string `json:"origins"`
	HasTOTP  bool     `json:"has_totp,omitempty"`
	Username string   `json:"username,omitempty"`
}

// VaultResult answers vault_list (Items), vault_prepare (Item, Origin) and vault_fill
// (Code only).
type VaultResult struct {
	Header
	RequestID string      `json:"request_id"`
	OK        bool        `json:"ok"`
	Code      string      `json:"code"`
	Items     []VaultItem `json:"items,omitempty"`
	Item      *VaultItem  `json:"item,omitempty"`
	Origin    string      `json:"origin,omitempty"`
}

func init() {
	typeOf[TVaultStatus] = func() Frame { return &VaultStatus{} }
	typeOf[TVaultList] = func() Frame { return &VaultList{} }
	typeOf[TVaultPrepare] = func() Frame { return &VaultPrepare{} }
	typeOf[TVaultFill] = func() Frame { return &VaultFill{} }
	typeOf[TVaultResult] = func() Frame { return &VaultResult{} }
	for _, name := range []string{TVaultStatus, TVaultList, TVaultPrepare, TVaultFill, TVaultResult} {
		nameOf[fmt.Sprintf("%T", typeOf[name]())] = name
	}
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ValidVaultRef accepts a Bitwarden item id (a UUID).
func ValidVaultRef(s string) bool { return uuidRe.MatchString(s) }

// ValidRequestID accepts the UUIDs mado uses for request and approval ids.
func ValidRequestID(s string) bool { return uuidRe.MatchString(s) }

// CanonicalOrigin returns scheme://host[:port] for an http(s) URL or origin, with the
// default port dropped and the host lower-cased; "" when s is not one.
func CanonicalOrigin(s string) string {
	if s == "" || len(s) > 2048 || strings.ContainsAny(s, " \t\r\n\\") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.Opaque != "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return u.Scheme + "://" + host
}
