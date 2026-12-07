package history

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"time"
)

// Entry is what the continuous ingestion (DESIGN §34) reads from one transcript line.
// Every field is optional: the format is Claude Code's internal one, so a missing or
// differently typed field leaves its zero value and never fails the line.
type Entry struct {
	Type        string
	Class       Class
	UUID        string    // the line's "uuid", "" when absent
	TS          time.Time // the line's "timestamp" (RFC 3339), zero when absent or unparsable
	CWD         string
	Model       string // message.model of an assistant line
	CustomTitle string // a custom-title line (/rename)
	AITitle     string // an ai-title line (Claude Code's generated title)
	Prompt      string // the typed text of a human user line, "" otherwise
	Human       bool   // a user line typed by a person (not meta, not a tool result, not a wrapper)
	Valid       bool   // the line is a JSON object
	NUL         bool   // the line started with NUL bytes (crash residue)
	// ContentHash identifies what a line with a uuid says, without the bookkeeping fields
	// that differ between copies of it (see Key).
	ContentHash []byte
}

// Class sorts line types by how the hub treats them (DESIGN §34.2).
type Class int

const (
	ClassBookkeeping  Class = iota // anything else: kept, compact, hidden by default
	ClassConversation              // user, assistant, system
	ClassAttachment                // attachment: context Claude Code added to a turn
	ClassTitle                     // custom-title, ai-title
)

// ClassOf classifies a line type; an unknown type is bookkeeping, never an error.
func ClassOf(typ string) Class {
	switch typ {
	case "user", "assistant", "system":
		return ClassConversation
	case "attachment":
		return ClassAttachment
	case "custom-title", "ai-title":
		return ClassTitle
	}
	return ClassBookkeeping
}

type rawEntry struct {
	Type        string          `json:"type"`
	UUID        json.RawMessage `json:"uuid"`
	Timestamp   json.RawMessage `json:"timestamp"`
	CWD         json.RawMessage `json:"cwd"`
	CustomTitle json.RawMessage `json:"customTitle"`
	AITitle     json.RawMessage `json:"aiTitle"`
	IsMeta      bool            `json:"isMeta"`
	IsSidechain bool            `json:"isSidechain"`
	Message     json.RawMessage `json:"message"`
}

type rawMessage struct {
	Model   json.RawMessage `json:"model"`
	Content json.RawMessage `json:"content"`
}

func str(m json.RawMessage) string {
	var s string
	if json.Unmarshal(m, &s) != nil {
		return ""
	}
	return s
}

// volatileKeys differ between copies of one line (a resume's copy, a rewrite) while
// the line says the same thing; they are left out of a line's content hash.
var volatileKeys = map[string]bool{"cwd": true, "promptId": true, "slug": true, "parentUuid": true, "logicalParentUuid": true,
	"sessionId": true, "version": true, "gitBranch": true, "userType": true, "entrypoint": true, "timestamp": true,
	"isSidechain": true, "requestId": true}

// ParseEntry reads one transcript line. Leading NUL bytes (crash residue, DESIGN §14)
// are ignored.
func ParseEntry(line []byte) Entry {
	trimmed := bytes.TrimLeft(line, "\x00")
	var r rawEntry
	if json.Unmarshal(trimmed, &r) != nil {
		return Entry{NUL: len(trimmed) < len(line)}
	}
	e := Entry{Type: r.Type, Class: ClassOf(r.Type), UUID: str(r.UUID), CWD: str(r.CWD), CustomTitle: cleanTitle(str(r.CustomTitle)),
		AITitle: cleanTitle(str(r.AITitle)), Valid: true, NUL: len(trimmed) < len(line)}
	if ts := str(r.Timestamp); ts != "" {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			e.TS = t.UTC()
		}
	}
	var m rawMessage
	if len(r.Message) > 0 && r.Message[0] == '{' && json.Unmarshal(r.Message, &m) == nil {
		if r.Type == "assistant" {
			e.Model = str(m.Model)
		}
		if r.Type == "user" && !r.IsMeta && !r.IsSidechain {
			if p := promptText(m.Content); strings.TrimSpace(p) != "" {
				e.Prompt, e.Human = p, true
			}
		}
	}
	if e.UUID != "" {
		e.ContentHash = contentHash(r.Type, r.Message, trimmed)
	}
	return e
}

// contentHash is a hash of the line's type and message (in canonical form), or of the
// whole object without the volatile keys when it has no message.
func contentHash(typ string, msg json.RawMessage, line []byte) []byte {
	h := sha256.New()
	h.Write([]byte(typ + "\x00"))
	if len(msg) > 0 && !bytes.Equal(msg, []byte("null")) {
		h.Write(canonical(msg))
		return h.Sum(nil)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(line, &obj) != nil {
		h.Write(line)
		return h.Sum(nil)
	}
	for k := range obj {
		if volatileKeys[k] {
			delete(obj, k)
		}
	}
	b, _ := json.Marshal(obj) // map keys come out sorted
	h.Write(canonical(b))
	return h.Sum(nil)
}

// canonical re-encodes JSON with sorted keys and numbers kept as written.
func canonical(b []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return b
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return b
	}
	return buf.Bytes()
}

// Key identifies a line across files and rewrites. A line with a uuid is keyed by the
// uuid and what it says (copies of one line that differ only in bookkeeping fields
// share the key; a line that reuses a uuid for other content does not); a line without
// one by the session id and its bytes.
func Key(sessionID string, line []byte, e Entry) []byte {
	h := sha256.New()
	if e.UUID != "" {
		h.Write([]byte("m\x00" + e.UUID + "\x00"))
		h.Write(e.ContentHash)
	} else {
		h.Write([]byte("h\x00" + sessionID + "\x00"))
		h.Write(bytes.TrimLeft(line, "\x00"))
	}
	return h.Sum(nil)
}

// LegacyKey is the key the first ingestion release gave a line with a uuid (the uuid
// alone); the hub still honours it for lines stored by that release. Nil without a uuid.
func LegacyKey(e Entry) []byte {
	if e.UUID == "" {
		return nil
	}
	h := sha256.Sum256([]byte("u\x00" + e.UUID))
	return h[:]
}

// CleanTitle is the session title rule of the import: whitespace folded, at most 120
// characters.
func CleanTitle(s string) string { return cleanTitle(s) }
