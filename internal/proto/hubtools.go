package proto

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kinginu/mado/internal/toolname"
)

// Hub tools for Claude Code sessions (M31, DESIGN §35): the hub computes the list a
// session is offered and sends the definitions; the worker passes them to the mado
// MCP server without knowing any tool itself.

// Frame types.
const (
	// TSessionTools replaces the tool list of a live session (hub -> worker). Sent only
	// to CapHubTools workers; an older worker logs the unknown frame and keeps its list.
	TSessionTools = "session_tools"
)

// Hello capabilities.
const (
	// CapHubTools: the worker takes StartSession.ToolDefs and session_tools.
	CapHubTools = "hub_tools"
	// CapChat: the worker runs Claude Code chat sessions (StartSession.Chat).
	CapChat = "chat"
	// CapChatSubscription: the chat config dir holds a subscription login.
	CapChatSubscription = "chat_subscription"
)

// ToolDef is one hub tool as the mado MCP server lists it.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
	// TimeoutMS is how long the hub runs the call; the worker waits ToolMargin more.
	TimeoutMS int64 `json:"timeout_ms"`
	// Ask: claude asks its own permission prompt before the call (fetch_url in a code
	// session). Otherwise the call runs without one and the hub's gate decides.
	Ask bool `json:"ask,omitempty"`
}

// ToolMargin is the worker's wait on top of a tool's own timeout, for the answer to
// travel back.
const ToolMargin = 15 * time.Second

// Bounds of tool lists from the hub (untrusted input on the worker).
const (
	MaxToolDefs      = 64
	MaxToolDefBytes  = 64 << 10
	MaxToolListBytes = 512 << 10
	MinToolTimeout   = time.Second
	MaxToolTimeout   = 15 * time.Minute
)

var reToolName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ValidToolName accepts the names the MCP server may list (approve is its own).
func ValidToolName(s string) bool {
	return reToolName.MatchString(s) && s != toolname.Approve && !strings.Contains(s, "__")
}

// Timeout is the hub's timeout of the tool, clamped to the allowed range.
func (d ToolDef) Timeout() time.Duration {
	t := time.Duration(d.TimeoutMS) * time.Millisecond
	return min(max(t, MinToolTimeout), MaxToolTimeout)
}

// ValidateToolDefs checks a list from the hub: names, sizes, JSON object schemas,
// timeouts and no duplicates.
func ValidateToolDefs(defs []ToolDef) error {
	if len(defs) > MaxToolDefs {
		return fmt.Errorf("at most %d hub tools", MaxToolDefs)
	}
	seen := map[string]bool{}
	total := 0
	for _, d := range defs {
		if !ValidToolName(d.Name) || seen[d.Name] {
			return fmt.Errorf("bad or repeated hub tool name %q", d.Name)
		}
		seen[d.Name] = true
		var schema map[string]any
		if json.Unmarshal(d.InputSchema, &schema) != nil || schema["type"] != "object" {
			return fmt.Errorf("hub tool %s: the input schema is not a JSON object schema", d.Name)
		}
		n := len(d.Name) + len(d.Description) + len(d.InputSchema)
		if n > MaxToolDefBytes || !utf8.ValidString(d.Description) {
			return fmt.Errorf("hub tool %s: definition too long or not text", d.Name)
		}
		if t := time.Duration(d.TimeoutMS) * time.Millisecond; t < MinToolTimeout || t > MaxToolTimeout {
			return fmt.Errorf("hub tool %s: timeout must be 1s..15m", d.Name)
		}
		total += n
	}
	if total > MaxToolListBytes {
		return errors.New("the hub tool list is too long")
	}
	return nil
}

// ChatSpec turns a start_session into a Claude Code chat (M31, DESIGN §35): a neutral
// cwd per user under the worker's chat dir, an isolated config dir, no local tools.
type ChatSpec struct {
	// UserKey names the user's directory: 16 lowercase hex digits, derived by the hub.
	UserKey string `json:"user_key"`
	// System is --append-system-prompt; the hub keeps it byte-stable (no dates).
	System string `json:"system"`
}

var reUserKey = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidUserKey accepts a ChatSpec.UserKey.
func ValidUserKey(s string) bool { return reUserKey.MatchString(s) }

// SessionTools replaces the hub tools of a live session (refresh, DESIGN §35).
type SessionTools struct {
	Header
	SessionID string    `json:"session_id"`
	Tools     []ToolDef `json:"tool_defs"`
}

func init() {
	typeOf[TSessionTools] = func() Frame { return &SessionTools{} }
	nameOf[fmt.Sprintf("%T", typeOf[TSessionTools]())] = TSessionTools
}
