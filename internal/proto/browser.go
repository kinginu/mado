package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

// The browser frames (M33, DESIGN §36.6). Control traffic is JSON text like every
// other frame; screencast frames and download bytes travel as binary WebSocket
// messages on the same connection (EncodeMedia).

// Frame types.
const (
	TBrowserStatus  = "browser_status"  // worker -> hub: per user, the instance state
	TBrowserResult  = "browser_result"  // worker -> hub: the answer to start, stop, action, query
	TBrowserEvent   = "browser_event"   // worker -> hub: navigation, tabs, dialogs, downloads, crashes
	TBrowserStart   = "browser_start"   // hub -> worker: start or attach the user's browser for a session
	TBrowserStop    = "browser_stop"    // hub -> worker: stop the instance (optionally clear its profile)
	TBrowserAction  = "browser_action"  // hub -> worker: one model action (a browser_* tool)
	TBrowserQuery   = "browser_query"   // hub -> worker: status, destinations, downloads, a download's bytes
	TBrowserControl = "browser_control" // hub -> worker: the control state the hub decided
	TBrowserCast    = "browser_cast"    // hub -> worker: screencast on/off and its size and quality
	TBrowserInput   = "browser_input"   // hub -> worker: the person's input events
	TBrowserCancel  = "browser_cancel"  // hub -> worker: the asker of a browser_action gave up
)

// CapBrowser is the hello capability of a worker with [browser] enabled, Docker
// reachable and the image present.
const CapBrowser = "browser"

// CapBrowserOnly is the hello capability of a worker in the dedicated browser role:
// it runs no coding sessions and answers no fs frames (its hello lists no projects).
const CapBrowserOnly = "browser_only"

// CapBrowserCancel is the hello capability of a worker that answers browser_cancel:
// an action not yet dispatched is dropped, one in flight stops waiting.
const CapBrowserCancel = "browser_cancel"

// Control states of a browser session (DESIGN §36.9).
const (
	ControlAgent  = "agent"  // the model's actions run; the person watches
	ControlHuman  = "human"  // the person's input runs; the model's actions are refused
	ControlPaused = "paused" // nobody acts (an approval pending, a credential being filled)
)

// ValidControl accepts the three control states.
func ValidControl(s string) bool { return s == ControlAgent || s == ControlHuman || s == ControlPaused }

// Instance states in browser_status.
const (
	BrowserStopped  = "stopped"
	BrowserStarting = "starting"
	BrowserRunning  = "running"
	BrowserStopping = "stopping"
	BrowserError    = "error"
)

// Result codes of browser_result (and of the hub's own refusals).
const (
	BrowserOK             = "ok"
	BrowserNotConfigured  = "not_configured"    // no [browser] entry for this user on the worker
	BrowserNotRunning     = "not_running"       // the instance is stopped or the session is not attached
	BrowserOwnerControl   = "owner_has_control" // control is human: the model's action was not run
	BrowserPaused         = "paused"            // control is paused: nothing runs
	BrowserNeedsApproval  = "needs_approval"    // classified consequential: Pending says why; nothing ran
	BrowserRefused        = "refused"           // the navigation or action is against the policy
	BrowserSecretField    = "secret_field"      // typing into a password or card field is refused
	BrowserStaleRef       = "stale_ref"         // the element ref is not in the current snapshot
	BrowserNavigated      = "navigated"         // an approved action's page moved since the approval
	BrowserNoChooser      = "no_chooser"        // an upload without a pending file chooser
	BrowserLimit          = "limit"             // an action, size or rate cap was reached
	BrowserTimeout        = "timeout"
	BrowserCancelled      = "cancelled" // the asker gave up (Stop, interrupt) before the action ran
	BrowserNotImplemented = "not_implemented"
	BrowserBadRequest     = "bad_request"
	BrowserInternal       = "internal"
	BrowserOffline        = "offline" // hub only: no browser worker online for the user
	// BrowserNewSite: the tab is on (or a navigation was stopped before) a site not
	// sanctioned for the chat; Pending carries the allow-site card.
	BrowserNewSite = "new_site"
)

// BrowserUser is one mado user's instance on a worker. User is the string of the
// worker's [browser] users list (the sub or the e-mail, matched as for the vault).
type BrowserUser struct {
	User  string `json:"user"`
	State string `json:"state"`
	// BrowserSessionID is the hub's browser session attached now ("" = none).
	BrowserSessionID string `json:"browser_session_id,omitempty"`
	Error            string `json:"error,omitempty"`
}

// BrowserStatus is sent after hello and whenever an instance changes state.
type BrowserStatus struct {
	Header
	Users []BrowserUser `json:"users"`
	// Version of the image and of agent-browser, for the settings page.
	Image        string `json:"image,omitempty"`
	AgentBrowser string `json:"agent_browser,omitempty"`
}

// BrowserPolicy is what the worker enforces besides its own rules (DESIGN §36.5):
// the user's lists and the session's optional allowlist, as domain patterns.
type BrowserPolicy struct {
	Allow        []string `json:"allow,omitempty"`
	Deny         []string `json:"deny,omitempty"`
	SessionAllow []string `json:"session_allow,omitempty"`
	// MaxActions is the hub's per-session action limit; the worker's gate enforces it
	// too (0 = the gate's default).
	MaxActions int `json:"max_actions,omitempty"`
	// AskNewSites turns on the navigation rule (DESIGN §36.26); Sites are the
	// registrable domains sanctioned for the chat.
	AskNewSites bool     `json:"ask_new_sites,omitempty"`
	Sites       []string `json:"sites,omitempty"`
	// HubHosts are the hub's public names and its identity provider's; the worker's
	// proxy refuses them and their addresses besides the host of its own hub_url.
	HubHosts []string `json:"hub_hosts,omitempty"`
}

// BrowserStart starts (or resumes) the user's instance and attaches it to a chat
// session; a second start for another session replaces the attachment.
type BrowserStart struct {
	Header
	RequestID        string        `json:"request_id"`
	User             string        `json:"user"`
	BrowserSessionID string        `json:"browser_session_id"`
	SessionID        string        `json:"session_id"`
	Control          string        `json:"control"`
	Policy           BrowserPolicy `json:"policy"`
}

// BrowserStop stops the user's instance; ClearProfile deletes its profile after.
type BrowserStop struct {
	Header
	RequestID        string `json:"request_id"`
	User             string `json:"user"`
	BrowserSessionID string `json:"browser_session_id,omitempty"`
	ClearProfile     bool   `json:"clear_profile,omitempty"`
}

// BrowserCancel names the browser_action whose asker gave up. The worker still answers
// that action: cancelled when nothing was dispatched, else what it did.
type BrowserCancel struct {
	Header
	RequestID        string `json:"request_id"`
	User             string `json:"user"`
	BrowserSessionID string `json:"browser_session_id,omitempty"`
}

// BrowserApproved names an approval that lets exactly one classified action run.
type BrowserApproved struct {
	ApprovalID  string `json:"approval_id"`
	Fingerprint string `json:"fingerprint"` // BrowserPending.Fingerprint the owner saw
}

// BrowserAction is one model action. Action is the concrete action the tool call names
// (open, snapshot, click, …); Args is its input as the hub validated and rebuilt it.
type BrowserAction struct {
	Header
	RequestID        string           `json:"request_id"`
	User             string           `json:"user"`
	BrowserSessionID string           `json:"browser_session_id"`
	Action           string           `json:"action"`
	Args             json.RawMessage  `json:"args"`
	Approved         *BrowserApproved `json:"approved,omitempty"`
	// Sites are the chat's sanctioned sites as the hub knows them when it sends the
	// action (they reach the worker with the action, never after it).
	Sites []string `json:"sites,omitempty"`
	// Control is the hub's control state when it sent the action: agent here ends a
	// pause the worker has not heard the end of yet (frames are handled concurrently).
	Control string `json:"control,omitempty"`
}

// Query kinds.
const (
	QueryStatus       = "status"
	QueryDestinations = "destinations" // the proxy's recent destination hosts
	QueryDownloads    = "downloads"    // the quarantined downloads
	QueryDownload     = "download"     // one download's bytes, as blob messages
)

// BrowserQuery asks the worker for state that is not an action.
type BrowserQuery struct {
	Header
	RequestID        string          `json:"request_id"`
	User             string          `json:"user"`
	BrowserSessionID string          `json:"browser_session_id,omitempty"`
	Kind             string          `json:"kind"`
	Args             json.RawMessage `json:"args,omitempty"`
}

// BrowserPending describes a classified action that was not performed: what the
// approval card shows (DESIGN §36.8).
type BrowserPending struct {
	Class       string `json:"class"`  // payment, irreversible, credential, other
	Reason      string `json:"reason"` // a fixed reason code of the classifier
	Label       string `json:"label"`  // the element's accessible name, capped
	Role        string `json:"role"`
	Host        string `json:"host"`
	Title       string `json:"title"`
	Amount      string `json:"amount,omitempty"` // payments: the price found near the button
	Fingerprint string `json:"fingerprint"`      // element identity + page, re-validated on approval
	Crop        []byte `json:"crop,omitempty"`   // JPEG of the element and its surroundings
	// A navigation to a site not sanctioned for the chat (DESIGN §36.26): the full URL
	// (for the owner's card only), its site, how it came about ("typed", "link",
	// "form", "redirect") and on which host, and the request's method when known.
	NavURL      string `json:"nav_url,omitempty"`
	NavSite     string `json:"nav_site,omitempty"`
	NavFrom     string `json:"nav_from,omitempty"`
	NavFromHost string `json:"nav_from_host,omitempty"`
	NavMethod   string `json:"nav_method,omitempty"`
	// Path is the page's path (no query): a grant of a named button covers that page only.
	Path string `json:"path,omitempty"`
}

// BrowserResult answers start, stop, action and query. Data is the action's result
// (JSON, capped by the worker); Image a screenshot (PNG or JPEG, at most MaxBrowserImage).
type BrowserResult struct {
	Header
	RequestID string          `json:"request_id"`
	OK        bool            `json:"ok"`
	Code      string          `json:"code"`
	Message   string          `json:"message,omitempty"` // a fixed text of the worker, never page content
	Data      json.RawMessage `json:"data,omitempty"`
	Image     []byte          `json:"image,omitempty"`
	Pending   *BrowserPending `json:"pending,omitempty"`
	Host      string          `json:"host,omitempty"` // the active tab's host after the action
}

// Event kinds of browser_event.
const (
	EvNavigated   = "navigated"
	EvTabOpened   = "tab_opened"
	EvTabClosed   = "tab_closed"
	EvDialog      = "dialog"       // alert/confirm/prompt/beforeunload, auto-dismissed per policy
	EvFileChooser = "file_chooser" // a page asked for a file
	EvDownload    = "download"     // a download started, finished or was refused
	EvCrashed     = "crashed"
	EvBusy        = "busy" // Busy set or cleared (a credential fill in progress)
	EvStopped     = "stopped"
	EvBlocked     = "blocked" // the proxy or the policy refused a destination
	// Added by the cdp-view track: loading busy/idle (Detail {"loading":bool}) and
	// a blocked permission, HTTP auth or certificate error (Detail {"reason",…}).
	EvLoading = "loading"
	// Added at integration: the tab list after any change (Detail {"tabs":[{id,host,title,active}]}).
	EvTabs = "tabs"
)

// BrowserEvent is something that happened in the browser without a request.
type BrowserEvent struct {
	Header
	BrowserSessionID string          `json:"browser_session_id"`
	Kind             string          `json:"kind"`
	TabID            string          `json:"tab_id,omitempty"`
	Host             string          `json:"host,omitempty"`
	Secure           bool            `json:"secure,omitempty"` // https with a valid certificate
	Title            string          `json:"title,omitempty"`
	Busy             string          `json:"busy,omitempty"` // "credential" while a fill runs, "" after
	Detail           json.RawMessage `json:"detail,omitempty"`
}

// BrowserControl tells the worker the session's control state (the hub decides it).
type BrowserControl struct {
	Header
	BrowserSessionID string `json:"browser_session_id"`
	User             string `json:"user"`
	Control          string `json:"control"`
}

// BrowserCast turns the screencast on (somebody watches) or off.
type BrowserCast struct {
	Header
	BrowserSessionID string `json:"browser_session_id"`
	User             string `json:"user"`
	On               bool   `json:"on"`
	MaxWidth         int    `json:"max_width,omitempty"`
	MaxHeight        int    `json:"max_height,omitempty"`
	Quality          int    `json:"quality,omitempty"` // JPEG 1..100
	// The cast's caps for a slow link (DESIGN §36.25): frames per second and bytes per
	// second of this browser session's frames (0 = the worker's default).
	MaxFPS         int `json:"max_fps,omitempty"`
	MaxBytesPerSec int `json:"max_bytes_per_sec,omitempty"`
	// Seq orders the hub's cast and input frames of a browser session (the worker
	// handles frames concurrently); added by the cdp-view track.
	Seq int64 `json:"seq,omitempty"`
}

// Input event kinds.
const (
	InPointer = "pointer" // type: down, up, move; button; buttons; click_count
	InTouch   = "touch"   // type: start, move, end, cancel; points
	InWheel   = "wheel"   // dx, dy
	InKey     = "key"     // type: down, up; key, code; modifiers
	InText    = "text"    // committed text (Input.insertText)
	// Added by the cdp-view track: the person's answer to a JavaScript dialog (type
	// accept or dismiss; text for a prompt) and the person's choice of tab (text = tab id).
	InDialog = "dialog"
	InTab    = "tab"
)

// Tab operations of an InTab event (Type; empty is switch). Added at integration.
const (
	TabSwitch = "switch"
	TabClose  = "close"
	TabNew    = "new"
)

// TouchPoint is one finger, in the same coordinates as InputEvent.X/Y.
type TouchPoint struct {
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	ID int     `json:"id"`
}

// InputEvent is one input event of the person. X/Y are CSS pixels of the page's
// viewport (the SPA maps them from the frame's MediaHeader).
type InputEvent struct {
	Kind       string       `json:"k"`
	Type       string       `json:"type,omitempty"`
	X          float64      `json:"x,omitempty"`
	Y          float64      `json:"y,omitempty"`
	Button     string       `json:"button,omitempty"` // left, middle, right
	Buttons    int          `json:"buttons,omitempty"`
	ClickCount int          `json:"click_count,omitempty"`
	Modifiers  int          `json:"modifiers,omitempty"` // CDP bits: 1 Alt, 2 Ctrl, 4 Meta, 8 Shift
	DX         float64      `json:"dx,omitempty"`
	DY         float64      `json:"dy,omitempty"`
	Key        string       `json:"key,omitempty"`
	Code       string       `json:"code,omitempty"`
	Text       string       `json:"text,omitempty"`
	Points     []TouchPoint `json:"points,omitempty"`
	// ID names the dialog an InDialog event answers (0: the newest open one).
	ID int64 `json:"id,omitempty"`
}

// BrowserInput carries the person's events; the worker applies them only while the
// control state is human.
type BrowserInput struct {
	Header
	BrowserSessionID string       `json:"browser_session_id"`
	User             string       `json:"user"`
	Events           []InputEvent `json:"events"`
	Seq              int64        `json:"seq,omitempty"` // as BrowserCast.Seq
}

// Bounds.
const (
	MaxBrowserImage   = 2 << 20   // a screenshot or crop in a result
	MaxBrowserData    = 256 << 10 // an action's JSON result
	MaxInputEvents    = 64        // per browser_input frame
	MaxInputText      = 4096      // per text event
	MaxMediaPayload   = 4 << 20   // one binary message's payload
	MaxMediaHeader    = 1024
	BlobChunk         = 1 << 20 // download bytes per blob message
	MaxBrowserPattern = 253
)

var reBrowserSessionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidBrowserSessionID accepts the UUIDs the hub uses for browser sessions.
func ValidBrowserSessionID(s string) bool { return reBrowserSessionID.MatchString(s) }

func init() {
	for name, mk := range map[string]func() Frame{
		TBrowserStatus:  func() Frame { return &BrowserStatus{} },
		TBrowserResult:  func() Frame { return &BrowserResult{} },
		TBrowserEvent:   func() Frame { return &BrowserEvent{} },
		TBrowserStart:   func() Frame { return &BrowserStart{} },
		TBrowserStop:    func() Frame { return &BrowserStop{} },
		TBrowserAction:  func() Frame { return &BrowserAction{} },
		TBrowserQuery:   func() Frame { return &BrowserQuery{} },
		TBrowserControl: func() Frame { return &BrowserControl{} },
		TBrowserCast:    func() Frame { return &BrowserCast{} },
		TBrowserInput:   func() Frame { return &BrowserInput{} },
		TBrowserCancel:  func() Frame { return &BrowserCancel{} },
	} {
		typeOf[name] = mk
		nameOf[fmt.Sprintf("%T", mk())] = name
	}
}

// --- binary messages

// Media kinds: the first byte of a binary WebSocket message.
const (
	MediaFrame byte = 1 // a screencast JPEG (worker -> hub -> SPA)
	MediaBlob  byte = 2 // a chunk of a download's bytes (worker -> hub), answering a download query
)

// MediaHeader describes a binary message. For MediaFrame the fields are CDP's
// Page.screencastFrame metadata; for MediaBlob RequestID, Seq and Last.
type MediaHeader struct {
	BrowserSessionID string  `json:"b,omitempty"`
	Seq              int64   `json:"seq"`
	Width            int     `json:"w,omitempty"` // the JPEG's size in pixels
	Height           int     `json:"h,omitempty"`
	DeviceWidth      float64 `json:"dw,omitempty"` // the viewport in CSS pixels
	DeviceHeight     float64 `json:"dh,omitempty"`
	OffsetTop        float64 `json:"ot,omitempty"`
	PageScale        float64 `json:"ps,omitempty"`
	ScrollX          float64 `json:"sx,omitempty"`
	ScrollY          float64 `json:"sy,omitempty"`
	TS               int64   `json:"ts,omitempty"` // unix ms when captured
	RequestID        string  `json:"r,omitempty"`
	Last             bool    `json:"last,omitempty"`
	// DPR is the page's devicePixelRatio; URL the tab's full URL, for the person's
	// panel only (media never reaches the model). Added by the cdp-view track.
	DPR float64 `json:"dpr,omitempty"`
	URL string  `json:"u,omitempty"`
}

// ViewportPoint maps a point of the frame's JPEG (image pixels) to the viewport's
// CSS pixels for Input.dispatchMouseEvent (DESIGN §36.25). The JPEG is the viewport
// scaled uniformly by w/dw; offsetTop, pageScale and the scroll offsets do not enter.
// The SPA's mirror is pageOf in ui/browser/geom.js.
func (h MediaHeader) ViewportPoint(ix, iy float64) (x, y float64) {
	k := 1.0
	switch {
	case h.Width > 0 && h.DeviceWidth > 0:
		k = h.DeviceWidth / float64(h.Width)
	case h.Height > 0 && h.DeviceHeight > 0:
		k = h.DeviceHeight / float64(h.Height)
	}
	return ix * k, iy * k
}

// EncodeMedia builds a binary message: kind (1 byte), the header's JSON length
// (2 bytes, big endian), the header, then the payload unchanged.
func EncodeMedia(kind byte, h MediaHeader, payload []byte) ([]byte, error) {
	hb, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if len(hb) > MaxMediaHeader && h.URL != "" { // the page's URL never costs the frame
		h.URL = ""
		if hb, err = json.Marshal(h); err != nil {
			return nil, err
		}
	}
	if len(hb) > MaxMediaHeader || len(payload) > MaxMediaPayload {
		return nil, errors.New("proto: media message too large")
	}
	out := make([]byte, 3+len(hb)+len(payload))
	out[0] = kind
	binary.BigEndian.PutUint16(out[1:3], uint16(len(hb)))
	copy(out[3:], hb)
	copy(out[3+len(hb):], payload)
	return out, nil
}

// DecodeMedia splits a binary message; the payload aliases b.
func DecodeMedia(b []byte) (kind byte, h MediaHeader, payload []byte, err error) {
	if len(b) < 3 {
		return 0, h, nil, errors.New("proto: short media message")
	}
	n := int(binary.BigEndian.Uint16(b[1:3]))
	if n > MaxMediaHeader || len(b) < 3+n || len(b)-3-n > MaxMediaPayload {
		return 0, h, nil, errors.New("proto: bad media message")
	}
	if err := json.Unmarshal(b[3:3+n], &h); err != nil {
		return 0, h, nil, fmt.Errorf("proto: media header: %w", err)
	}
	if b[0] != MediaFrame && b[0] != MediaBlob {
		return 0, h, nil, fmt.Errorf("proto: unknown media kind %d", b[0])
	}
	return b[0], h, b[3+n:], nil
}
