// Package browser holds the shared types, the seams and the pure logic of the browser
// the model drives (M33, DESIGN §36). Each seam lives in a file of its own, owned by
// one track; the worker and the hub compose them.
package browser

import (
	"errors"
	"time"
)

// ErrNotImplemented is what every stub returns until its track replaces it.
var ErrNotImplemented = errors.New("browser: not implemented yet")

// UserKey names a user's instance on the worker (container, profile, sockets): 16
// lowercase hex digits of SHA-256 over the worker's [browser] users entry.
type UserKey string

// ActionKind is a model action: the concrete action a browser tool call names.
type ActionKind string

const (
	ActOpen       ActionKind = "open"
	ActSnapshot   ActionKind = "snapshot"
	ActClick      ActionKind = "click"
	ActFill       ActionKind = "fill"
	ActType       ActionKind = "type"
	ActPress      ActionKind = "press"
	ActSelect     ActionKind = "select"
	ActScroll     ActionKind = "scroll"
	ActWait       ActionKind = "wait"
	ActBack       ActionKind = "back"
	ActTabs       ActionKind = "tabs"
	ActRead       ActionKind = "read"
	ActScreenshot ActionKind = "screenshot"
	ActDownload   ActionKind = "download"
	ActUpload     ActionKind = "upload"
)

// Actions are the kinds browser_action carries (handoff and the logins are hub-only).
var Actions = []ActionKind{ActOpen, ActSnapshot, ActClick, ActFill, ActType, ActPress, ActSelect, ActScroll,
	ActWait, ActBack, ActTabs, ActRead, ActScreenshot, ActDownload, ActUpload}

// Mutating reports whether the action can change the page or the world, so the
// classifier sees it and control human or paused refuses it.
func (a ActionKind) Mutating() bool {
	switch a {
	case ActSnapshot, ActRead, ActScreenshot, ActWait:
		return false
	}
	return true
}

// Class is the classifier's verdict on one action (DESIGN §36.8).
type Class string

const (
	ClassNone         Class = ""             // runs without approval
	ClassPayment      Class = "payment"      // pay, purchase, order, confirm a booking with a price
	ClassIrreversible Class = "irreversible" // delete, cancel a booking, send, post, submit an application
	ClassCredential   Class = "credential"   // a password field: only the broker fills it
	ClassOther        Class = "other"        // account settings, permissions, uploads, executable downloads
	ClassRefused      Class = "refused"      // never allowed for the model (typing into card fields)
)

// Target is the element an action addresses, as the snapshot provider resolved it.
type Target struct {
	Ref          string // the snapshot's ref ("e12")
	Role         string // accessible role
	Name         string // accessible name, capped at 200 runes
	Tag          string // lowercase tag name
	InputType    string // type attribute of an input ("password", "submit", …)
	Autocomplete string // autocomplete tokens ("cc-number", "current-password", …)
	Value        string // the visible value or text, never a secret field's value
	NearbyText   string // text around the element (prices, labels), capped at 500 runes
	FormAction   string // the owning form's action URL host and path, "" without a form
	FormMethod   string // the owning form's method, lower case ("get", "post"); "" = unknown
	FormFields   []FormField
	Href         string // a link's resolved target (host and path), "" otherwise
	FrameOrigin  string // origin of the frame holding the element
	BackendNode  int64  // CDP backend node id (identity within the document)
	Fingerprint  string // stable identity: frame, backend node, role, name, document URL

	// Added by the actions track (DESIGN §36.21).
	NameAttr     string   // the name attribute
	IDAttr       string   // the id attribute
	Label        string   // the field's label, aria-label, placeholder or title
	Secret       string   // SecretPassword, SecretCard, SecretCardMeta, SecretOTP or ""
	Disabled     bool     // disabled, aria-disabled or in a disabled fieldset
	Visible      bool     // has a box and is not hidden
	InForm       bool     // inside a form (FormAction may still be "")
	FormPassword bool     // the form has a password field
	FormCard     bool     // the form has cc-* or card-named fields
	Prices       []string // amounts found in NearbyText and the name ("¥3,980", "8,800円")
	TopFrame     bool     // the element is in the top frame
	FrameID      string   // CDP frame id
	DocumentID   string   // the frame's loader id (the document)
	LinkHost     string   // an anchor's (or its enclosing anchor's) target host
	LinkPath     string   // and path, never the query
	LinkURL      string   `json:"-"` // the full href, the worker's only (the navigation rule reads its query)
	Box          Rect     // CSS pixels of the top-level viewport (the approval crop's centre)
	FormTarget   string   // the effective form target ("_blank", a name), "" = this tab
	// SubmitOnChange: a native select whose change handler submits its form.
	SubmitOnChange bool
	// FilledForm: a field the credential broker filled, or in that field's form, in
	// this document (the post-fill submission is exempt only there).
	FilledForm bool
	// LinkScripted: the link acts by script or the element is a control inside the
	// anchor (no plain navigation); InList: inside a list, article, navigation, header
	// or footer (where headlines and menus live).
	LinkScripted, InList bool
	// FormHidden counts the form's hidden inputs (FormFields leaves them out).
	FormHidden int
	// Editable: a contenteditable host.
	Editable bool
}

// Rect is a box in CSS pixels.
type Rect struct{ X, Y, W, H float64 }

// Secret kinds of Target.Secret and FormField.Secret.
const (
	SecretPassword = "password"  // type=password or a *-password autocomplete token
	SecretCard     = "card"      // card number or security code (cc-number, cc-csc, card-named fields)
	SecretCardMeta = "card_meta" // card expiry: value hidden
	SecretOTP      = "otp"       // one-time-code: value hidden
)

// FormField summarises a field of the element's form (for payment detection).
type FormField struct {
	Tag, InputType, Autocomplete, Name string
	Secret                             string // added by the actions track: the field's secret kind
}

// PageContext is the page an action runs on.
type PageContext struct {
	URL            string // the top frame's URL (scheme, host, path; the query is kept for the worker only)
	Host           string
	Title          string
	Lang           string
	CredentialFill bool // a credential was filled into this document by the broker
	NavigatedSince bool // set when re-validating an approved action
	DocumentID     string
}

// Action is one requested action with its arguments as the classifier sees them.
type Action struct {
	Kind ActionKind
	Key  string // press: the key ("Enter")
	Text string // type/fill: the text the model wants typed (never logged in full)
	URL  string // open: the destination
	File string // upload: the chat file's id; download: the file's name
	// Person: an upload the owner chose in the panel and approved (it runs while the
	// owner has control).
	Person bool
}

// Verdict is the classifier's answer.
type Verdict struct {
	Class  Class
	Reason string // a fixed reason code, such as "payment_words", "card_field", "password_field"
	Amount string // payments: the price found near the target, as shown on the page
}

// Untrusted-content markers around page text and snapshots (DESIGN §36.7). Fixed
// strings, so the prompt line and the tool descriptions can name them.
const (
	UntrustedOpen  = "<untrusted_page_content>"
	UntrustedClose = "</untrusted_page_content>"
)

// Limits are the caps of one session (hub config, DESIGN §36.11).
type Limits struct {
	ActionsPerTurn    int
	ActionsPerSession int
	MaxToolRounds     int
	SnapshotChars     int // the size the inputs tree is condensed to when it is longer
}

// DefaultLimits are used where the config says nothing.
var DefaultLimits = Limits{ActionsPerTurn: 40, ActionsPerSession: 400, MaxToolRounds: 60, SnapshotChars: 20000}

// LookCeiling is the most page text one look keeps: bytes of a tree, characters of the
// main text. The hub hands it out in parts through read more:; what lies past it is cut.
const LookCeiling = 64000

// IdleTimeout is the default idle stop of an instance.
const IdleTimeout = 15 * time.Minute
